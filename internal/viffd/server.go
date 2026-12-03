// Package viffd is the viff instance as one process: the entity store, the trigger engine, the task
// runtime and the door that says who a request is from, assembled behind one HTTP surface that
// the `viff` CLI drives (Server).
//
// The model lives elsewhere — entity, trigger, task, io, mirror — and this package is where it
// is wired together, made durable, and served. Start restores the live half of every durable
// record in named phases (startup.go): the perms mirror, suspensions, tasks, the charter and its
// packages, selections, clocks, asks and sources; a phase whose read did not happen is asked
// again rather than taken as empty. Handler registers the routes and publishes the table it
// built (routes.go); every request passes the principals middleware, which verifies a bearer,
// admits what a header may assert, and refuses a write naming nobody. The surface keeps
// observation (watch, reads) distinct from control (answering, steering, cancelling), per
// docs/deployment-and-steering.md.
package viffd

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/resolver"
	"go.viff.dev/viff/internal/trigger"
	"go.viff.dev/viff/internal/trigger/asking"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/answer"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// Server is the monolith's in-process assembly: one store, one engine, one gate
// registry, and the task runtime, behind one HTTP surface.
type Server struct {
	// seedErr is what the permission seed refused with: a server holding one has no policy and
	// must not serve (SeedError).
	seedErr error

	// SystemCharter is the path of the charter file installed at start as the system, when the
	// deployment names one (config.Config.SystemCharter).
	SystemCharter string
	// SystemCharters are charters installed at start as the system beside that file, each a
	// text with a name for the log: what `viff up` renders from the config for charters viff
	// ships at the system level (internal/repocharters), which the engine knows nothing of.
	SystemCharters []SystemCharter
	// systemWaiting are those of SystemCharters refused at start, tried again as iods and
	// runners are registered (installWaitingSystemCharters); systemMu orders the two.
	systemMu      sync.Mutex
	systemWaiting []SystemCharter
	Store         entity.Store
	// Zone is the zone a schedule's ticks are spelled in, and the one a period of whole days
	// steps in; nil is time.Local, which a deployment sets with TZ (schedule.go).
	Zone *time.Location
	// clock is where the server reads the time and sets its timers: the wall clock, or the
	// one a test moves (clock.go).
	clock Clock
	// clocks is the schedule timers this process holds (schedule.go).
	clocks clocks
	// AskKeep is how long a settled ask stands when it says nothing itself; zero is a week
	// (askttl.go).
	AskKeep time.Duration
	// expiries is the settled asks' timers this process holds (askttl.go).
	expiries expiryTimers
	// charterExpiries is the charters' ttl timers this process holds, by declaration id
	// (charterttl.go).
	charterExpiries expiryTimers
	// asks is the person's asks this process waits on (asks.go).
	asks asksWaiting
	// users is every principal this process has recorded as `mirror.principal.user.<principal>`; see noteUser.
	users sync.Map
	// slides is, by task id, the last slide the control route relayed — who for, and which
	// autonomy, by its summary (mirror.Meta.SlidBy).
	slides sync.Map
	// replacing is, by task id, the lock an autonomy replacement holds from viff's copy to the
	// runner's answer, so a refused change rolls back to the autonomy it replaced and not over
	// one that came after it.
	replacing sync.Map
	Reg       *task.Registry
	Eng       *trigger.Engine
	// localRunner is whether a `local` registration is this viff's (RegisterLocalRunner), so
	// `viff status` says how it is.
	localRunner bool
	// DefaultAgent is the agent a prompt naming none is for, bound at the spawn; empty is
	// DefaultAgent (`defaultAgent` in the config).
	DefaultAgent string
	// runnerTokens is the tokens this viff instance has minted toward its runners, one per audience,
	// kept until they are about to expire (runnerauth.go).
	runnerTokens runnerTokens
	// helloing is the registrations a hello is describing right now, by name: one describe in
	// flight per registration, so a runner announcing itself in a loop cannot make this viff instance
	// dial it in one.
	helloing sync.Map
	// keptRegistrations is the runners' registrations as the door last read them (runnerauth.go).
	keptRegistrations keptRegistrations
	// hosted is what viff knows of each task it launched that the runner does not carry: the
	// scope its records live in, what it is about, whom it acts for, and whom its questions
	// naming nobody go to. Keyed by task id; read when the task's runner raises a question.
	hosted sync.Map
	// hostedMu orders the writes to hosted (host, repolicy, retire); reads take none. It guards
	// hostedSerial, the serial of the last run hosted.
	hostedMu     sync.Mutex
	hostedSerial uint64
	// HostedRetention is how long what viff hosted of a task stands after the task ends; zero is
	// an hour (hostedRetentionDefault).
	HostedRetention time.Duration

	// Addr is this viff instance's OWN listen address, the operator API, published on /status so a
	// client can discover where viff listens, as the docd address is published. Set by the
	// task that binds it (cmd/viff up); empty until then.
	Addr string
	// AdminAddr is the out-of-band pprof/stacks face (adminface), published on /status
	// because its default is DERIVED from the API address rather than fixed — knowable,
	// but not something an operator should have to re-derive during an incident.
	AdminAddr string

	// LLM is a secrets-safe summary of the task runtime's LLM config, published on
	// /status so you can see whether agent creds are configured on THIS server (the one
	// that hosts the runtime) — the common gotcha. Set by `up`; nil when unconfigured.
	LLM *api.LLM

	// DocdClient is the client-face address of the docd this viff instance is backed by, when
	// store-kind is docd. It is published on GET /status so a store client run beside this
	// viff can find docd without guessing the ephemeral port `up` chose.
	//
	// It is what a CLIENT should dial, which is not necessarily what viffd dialled:
	// `up --docd-advertise-addr` sets it when the two differ, as they do in a cluster,
	// where viffd reaches docd by a Service name that resolves nowhere else. The server
	// never connects to it — it is handed an open store — so there is one reader, and
	// it is somewhere else.
	DocdClient string

	// ctx is the lifetime captured at Start; scoped engines start under a child of it.
	ctx context.Context
	// Per-scope engines. A trigger installed under ?scope=<s> runs on a dedicated
	// engine observing store.Scope(s) — the reactivity for one scope
	// lives in its own copy-on-write overlay, isolated from baseline and
	// from other scopes. Created lazily on the first scoped trigger, stopped when the
	// scope is dropped (POST /scope/delete).
	// restored reports that Start's phases have finished. /healthz answers with it, so a
	// probe can tell STARTING from wedged — the two looked identical while nothing listened
	// until Start returned.
	restored  atomic.Bool
	scopeMu   sync.Mutex
	scopeEngs map[string]*scopeEngine
	// stopping is the charter packages being stopped, by the owner prefix of their ids, each
	// with the tasks it still waits on: no engine is made for one (stop.go). Guarded by scopeMu.
	stopping map[string]*stopState
	// uninstalls is the uninstalls under way, by the engine key of their package (uninstall.go).
	// Guarded by scopeMu.
	uninstalls map[string]*uninstalling
	stopWait   time.Duration
	// left is the tasks the viff instance before this one left in baseline, re-attached, each with the
	// engine it was handed to since (resumeLeft, handTasks); leftIn is closed once they are all
	// here and the root package's are handed over (reconcileTasks).
	leftMu   sync.Mutex
	left     []*resumedRun
	leftIn   chan struct{}
	leftOnce sync.Once
	// resuming says a start is re-attaching, or has re-attached, what the last viff left: an
	// engine made from then on waits for its share (handTasks).
	resuming atomic.Bool
	// packagesRestored says the charter's packages are all in: which there are is known, and a
	// package with no engine is one that is not there (settleTasks).
	packagesRestored atomic.Bool
	// charterMu serializes charter MUTATION — one operation at a time, across every address
	// and scope. A capacity-one channel rather than a mutex, so it can be waited for with a
	// deadline; see charterlock.go for what it does and does not promise.
	charterMu chan struct{}
	// charterWait overrides charterLockWait, for a test that has to observe the refusal
	// rather than sit out the real one. Zero is the constant, which is every other caller.
	charterWait time.Duration
	// waiting is the phases of Start whose store read did not happen and that are being asked
	// again (startup.go); status shows them as `restoring`. Guarded by waitMu.
	waitMu  sync.Mutex
	waiting map[string]bool
	// retryWait is the first pause before a phase is asked again; it doubles per attempt up to
	// retryWaitMax. restoreWait is how long a phase waits for a charter to be read from its
	// records before it is asked again. Zero is the constant, which is every caller but a test.
	retryWait   time.Duration
	restoreWait time.Duration
	// Per-registration reflectors. An installed source runs one, under a child of ctx, and it
	// is the only handle on a goroutine that WRITES a slice — so a remove that forgets to stop
	// one leaks a second writer past the disjointness check the install just made.
	srcMu  sync.Mutex
	ioRuns map[string]*sourceRun

	// tripPace is the cycle throttle's D, applied to every engine this server owns. Guarded by
	// scopeMu because scopeEngine reads it when it builds a scope's engine, lazily.
	tripPace    time.Duration
	tripPaceSet bool

	// routes is the published route table, filled in by Handler as it registers each
	// route — never maintained separately. See routes.go.
	routes []api.Route
	// unattributed is the patterns a request may write through naming nobody (router.handleUnattributed).
	unattributed map[string]bool
	// control is the patterns a trusted io may act through for a person it relays (router.handleControl).
	control map[string]bool
	// auth is how people are authenticated at the door (SetAuth); nil verifies nobody.
	auth *authn
	// issuer signs tokens as this viff instance and publishes the keys that verify them (SetIssuer); nil
	// issues none.
	issuer *issuer

	// susp is baseline's suspension table, which baseline's engine and every package's ask; a
	// scope's is beside its engine. suspMu is the one writer's lock: a suspension's record and
	// its table change under it, in that order (suspend.go).
	susp   *suspend.Table
	suspMu sync.Mutex
}

// SetTripPace sets the cycle throttle's pace D on this server's engines — the baseline one now,
// and every scope engine as it is created. Zero refuses a tripped firing outright instead of
// pacing it. Unset leaves each engine on trigger.DefaultTripPace.
//
// It is here rather than a NewWithStore argument because a scope engine is built lazily, on first
// use, and a pace applied only to the baseline would leave a scope running
// a different autonomy from the viff instance it overlays.
func (s *Server) SetTripPace(d time.Duration) {
	s.scopeMu.Lock()
	s.tripPace, s.tripPaceSet = d, true
	engs := make([]*trigger.Engine, 0, len(s.scopeEngs))
	for _, se := range s.scopeEngs {
		engs = append(engs, se.eng)
	}
	s.scopeMu.Unlock()
	s.Eng.SetTripPace(d)
	for _, e := range engs {
		e.SetTripPace(d)
	}
}

// scopeEngine is a per-scope engine plus the cancel that stops it (on scope delete).
type scopeEngine struct {
	eng    *trigger.Engine
	ctx    context.Context // the scope's lifetime: what its watches, and its perms mirror, run under
	cancel context.CancelFunc
	// restore runs the scope's durable charter back into eng, exactly once and off the
	// scope lock — see scopeEngine (the method).
	restore sync.Once
	// susp is the scope's suspension table; nil for a package's engine, which asks baseline's.
	susp *suspend.Table
}

// Option is a deployment's say in how the server is assembled. Variadic because what a
// deployment sets is what its config named and nothing else: a test that says none gets the
// viff the check describes on its own.
type Option func(*options)

type options struct {
	perms Perms
	clock Clock
}

// WithPerms carries the permission policy a deployment set — the root's default and its admins.
// It is read BEFORE the seed runs, since the seed writes the records it describes; a viff instance
// assembled without it is the open one.
func WithPerms(p Perms) Option { return func(o *options) { o.perms = p } }

// WithClock has the server read the time and set its timers on c in place of the wall clock:
// for a test outside the package, which moves the clock rather than waiting on it (Clock).
func WithClock(c Clock) Option { return func(o *options) { o.clock = c } }

// NewWithStore assembles the server over a store. The engine resolves trigger gates through the
// shared registry, so a human answers them out-of-band via POST /asks/{id}/answer; a trigger's
// spawn action is routed to a registered runner and mirrored into the viff. No task runs in
// this process.
func NewWithStore(store entity.Store, opts ...Option) *Server {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	// THE STORE ACTS AS THE SYSTEM unless a request or a firing says otherwise. A mirror's
	// projection, a question posed, the charter restored at start: none of these was asked for
	// by anybody outside viff, and a write that names nobody would leave what it creates
	// ownerless. scopedStore re-derives a view per request, and a firing's causal store stamps
	// its rule, so this default is what remains when neither applies.
	store = entity.As(store, entity.SystemDefault)
	// The root's default, BEFORE the seed: the records the seed writes hold out what it says,
	// and setting it afterwards left a deployment's own default reaching nothing the seed
	// wrote — which is the order this fixes rather than documents.
	// NIL IS UNSET AND EMPTY IS A SETTING: `perms: {child-grants: {}}` is a viff instance where what anybody
	// creates is theirs alone, and reading it as "not set" made a viff instance configured private
	// create everything readable by everyone, with nothing said.
	// A root default that cannot be one is refused as a seed is: fatal, saying why.
	rootDefault := entity.CheckChildGrants(o.perms.ChildGrants)
	if rootDefault != nil {
		rootDefault = fmt.Errorf("the root's default (perms child-grants): %w", rootDefault)
	} else if o.perms.ChildGrants != nil {
		entity.PolicyOf(store).SetRootChildGrants(o.perms.ChildGrants)
	}
	// And what the system holds out, written before anything is asked of the store on
	// anybody's behalf: a request that arrived before the seed would be checked against a
	// autonomy admitting nobody.
	// A FAILED SEED IS FATAL, and it is kept here for StartServing to refuse on. The seed IS the
	// autonomy — the root's record is what admits anybody at all — so a viff instance that serves without
	// it refuses every request from every person, which looks like a viff instance that has lost its
	// data.
	seedErr := rootDefault
	if seedErr == nil {
		seedErr = seedPerms(store, o.perms)
	}
	reg := task.NewRegistry()
	eng := trigger.New(store, reg)
	// Baseline's suspensions. A server that has not begun its restore has none to restore, so
	// the table starts empty and loaded; Start unloads it before anything else and its first
	// phase reads it back, and until then it holds everything this engine would start.
	susp := suspend.NewTable()
	susp.Load(nil)
	eng.SetSuspensions(susp)
	clock := Clock(wallClock{})
	if o.clock != nil {
		clock = o.clock
	}
	s := &Server{Store: store, Reg: reg, Eng: eng, susp: susp, clock: clock,
		seedErr:   seedErr,
		leftIn:    make(chan struct{}),
		scopeEngs: map[string]*scopeEngine{}, stopping: map[string]*stopState{}, uninstalls: map[string]*uninstalling{}, stopWait: stopWait, ioRuns: map[string]*sourceRun{},
		charterMu: make(chan struct{}, 1),
		// Replaced by Start's, which is the real lifetime. A default here rather than a nil
		// check at every use: a source installed on a server nobody started still needs a
		// context to run under, and one that is never cancelled would be worse than one
		// cancelled at task exit.
		ctx: context.Background()}

	// Publish every posed question as `gate:question:<id>`, from both places questions are
	// raised: the engine's own registry for a firing's gates, and each hosted task for a
	// run's. One record shape either way — the docket, a charter predicate and an auditor all
	// read the same fact, and neither source is privileged.
	// A question's clock, where it has one: stamped when it is posed, and armed.
	arm := func(st entity.Store, q task.GateQuestion) {
		if q.Deadline != nil {
			s.armQuestion(st, q)
		}
	}
	reg.OnPost(func(p task.Pending) {
		// WHERE this one goes is the ASKER's to say, exactly as it is on the task seam
		// below — one registry serves baseline and every scoped engine, so a publisher
		// closed over the baseline store put every scope's firing gates on everybody's
		// docket, each naming a subject only the scope that raised it can read. That was
		// git-issue kwxxm8cth12ksn99fhn0 on the task side; a firing's gates are the same
		// question asked one plane over, and "no task, therefore no scope" was never true
		// of them: the TRIGGER has a scope whether or not a task exists yet.
		store := s.storeForScope(p.Question.Scope)
		if mirror.PostQuestion(store, p, "") {
			arm(store, p.Question)
			// A question posed again under a claim is one whose answer is decided and not
			// yet heard: now something waits on it, it is delivered (finishSettle).
			_ = s.finishSettle(store, p.Question.ID, "")
		}
	})
	// And the counterpart. A question whose last waiter stopped waiting leaves the registry
	// silently; without this the record it published stays `pending` on the docket, offering
	// a decision nothing is left to receive. The reason comes with it, because "the task died"
	// and "an operator redirected the run" retire a question the same way and read to an
	// answerer completely differently.
	// …and the retraction goes to the store the post went to, or a scope's question is
	// published in one place and retired in another, leaving it `pending` forever.
	reg.OnDropCause(func(q task.GateQuestion, why string, cause error) {
		// A suspension's withdrawal is kept to be asked again when it lifts; anything else
		// retires the question.
		if task.Suspends(cause) {
			mirror.HoldQuestion(s.storeForScope(q.Scope), q.ID, why)
			return
		}
		mirror.DropQuestion(s.storeForScope(q.Scope), q.ID, why)
	})
	// NOBODY ANSWERS AN ASK ABOUT SOMETHING THEY CANNOT READ (9ce3bva0, D3): an ask naming
	// answerers who may not read its subject is refused before it is posed, to the firing or the
	// action that asked it.
	reg.OnCheck(func(q task.GateQuestion) error {
		return checkAudience(s.storeForScope(q.Scope), q)
	})

	// The Spawner owns the full lifecycle: host it via the runner, then mirror
	// its state into the viff instance so triggers can react to its completion.
	eng.SetSpawner(s.spawnerFor(store, "", eng))
	eng.SetDeadlineMover(s.moveDeadline)
	eng.SetOfferCheck(s.offerCheck())
	return s
}

// offerCheck is what an install checks a charter's spawn against: whether some runner offers its
// doer and takes it, as the runners described themselves (fits). The launch is the spawn as
// written, its templated values standing in and its environment unbound
// (runnerd.CheckOfferAsWritten), so a spawn no runner would take is refused with the author
// present. The firing routes it again, bound.
func (s *Server) offerCheck() func(l runner.Launch) error {
	return func(l runner.Launch) error {
		return s.fits(&l, nil, runnerd.CheckOfferAsWritten)
	}
}

// hostedQuestion is a hosted task's question as the docket poses it: about the task's subject where
// it names none; held out, where it names nobody, to whom the launch says such questions go
// (task.Launch.Answerers), and otherwise to the docket; and with task.PrincipalAnswerer put as
// whom the task acts for (mirror.WithPrincipal).
//
// A task gate's question knows what it would DO but not what it is about: the flow belongs to the
// task, not to the action. FROM THE LAUNCH, not from the task's record: both spawn paths start the
// task and then write its record, and a task that asks straight away asks before the record lands
// (git-issue nkptp9b3h12ksx3kg9n0).
func hostedQuestion(ht hostedTask, q task.GateQuestion) task.GateQuestion {
	if q.Subject == "" {
		q.Subject = ht.subject
	}
	if len(q.Answerers) == 0 {
		q.Answerers = ht.answerers
	}
	q.Answerers = mirror.WithPrincipal(q.Answerers, mirror.ActsFor(ht.principal))
	// Viff's part of the row's ask: what silence settles on, and what the question says about
	// itself. The runner read the deadline's duration and nothing else.
	if r, ok := ht.autonomy.Named(q.Gate); ok && r.Then.Ask != nil {
		a := r.Then.Ask
		if a.Within != "" || a.Default != "" {
			d := task.Deadline{}
			if q.Deadline != nil {
				d = *q.Deadline
			}
			d.Within = cmp.Or(d.Within, a.Within)
			d.Default = cmp.Or(d.Default, a.Default)
			q.Deadline = &d
		}
		if len(a.Labels) > 0 && len(q.Labels) == 0 {
			q.Labels = a.Labels
		}
	}
	return q
}

// hostedTask is what viff keeps of a task it launched, beside what the runner carries: the
// scope its records live in (its questions land there too), what it is about, whom it acts
// for, and whom its questions naming nobody are held out to. The runner never reads any of it:
// the runner says which row matched, and viff adds the rest.
type hostedTask struct {
	scope, subject, principal string
	answerers                 []string
	autonomy                  task.Autonomy // the launch's, for what the runner never reads of it
	// launched is what the launch reached, for what an ask the task raises may spawn to be held
	// within (taskBound): written at the launch, and read back off the task's record when a
	// restart resumes it. nil where the record says no launch.
	launched *launched
	// serial tells this entry from a later run's under the same id (host), so retiring one never
	// drops the other.
	serial uint64
}

// launched is what a task's launch reached: its environment, the runner it went to and the
// model credential it spends. The task's record carries the same (mirror.Meta).
type launched struct {
	environment systems.Environment
	runner      string // the registration's ref (runnerEntityRef), "" for this viff instance's own runtime
	virtualKey  string // the credential's address as the spawn named it, never the key
}

// hostedRetentionDefault is how long viff keeps what it hosted of a task after the task ends
// (retire), where the Server says nothing. Nothing reads the entry past the end but late settles
// of what the task left; the task's record is what answers after that.
const hostedRetentionDefault = time.Hour

// hostedRetention is the Server's HostedRetention, or the default.
func (s *Server) hostedRetention() time.Duration {
	if s.HostedRetention > 0 {
		return s.HostedRetention
	}
	return hostedRetentionDefault
}

// host records what viff keeps of a task it is about to launch, before the launch, so the
// first question the task raises finds it, and answers the run's serial, which its reflection
// retires the entry by.
func (s *Server) host(id string, ht hostedTask) uint64 {
	s.hostedMu.Lock()
	defer s.hostedMu.Unlock()
	s.hostedSerial++
	ht.serial = s.hostedSerial
	s.hosted.Store(id, ht)
	return ht.serial
}

// retire drops what viff hosted of a run of task id a retention after the run ended
// (hostedRetention): the entry of that run, by its serial, and not a later run's under the same
// id. Serial 0 is a run viff hosted nothing of, and retires nothing.
func (s *Server) retire(id string, serial uint64) {
	if serial == 0 {
		return
	}
	s.clock.AfterFunc(s.hostedRetention(), func() {
		s.hostedMu.Lock()
		defer s.hostedMu.Unlock()
		if v, ok := s.hosted.Load(id); ok && v.(hostedTask).serial == serial {
			s.hosted.Delete(id)
		}
	})
}

// repolicy keeps a task's new autonomy where its questions are posed from (hostedTask), for a
// task viff hosts: what a `task autonomy` slide set, viff's part with it.
func (s *Server) repolicy(id string, p task.Autonomy) {
	s.hostedMu.Lock()
	defer s.hostedMu.Unlock()
	if v, ok := s.hosted.Load(id); ok {
		ht := v.(hostedTask)
		ht.autonomy = p
		s.hosted.Store(id, ht)
	}
}

// hostedOf is what viff kept of a task, or nothing for one it did not launch.
func (s *Server) hostedOf(id string) hostedTask {
	if v, ok := s.hosted.Load(id); ok {
		return v.(hostedTask)
	}
	return hostedTask{}
}

// hostedScope is the scope a task viff launched lives in, and whether viff launched it.
func (s *Server) hostedScope(id string) (string, bool) {
	v, ok := s.hosted.Load(id)
	if !ok {
		return "", false
	}
	return v.(hostedTask).scope, true
}

// checkAudience is mirror.CheckAudience for a question as it will be posed.
func checkAudience(store entity.Store, q task.GateQuestion) error {
	return mirror.CheckAudience(store, q.Subject, entity.Canonical(q.Answerers))
}

// viffdActor is the name viffd acts under on a task's handle when nobody else is named: who
// cancelled a scope's tasks, for the record.
const viffdActor = "system:viffd"

// mintNonce returns an unguessable path segment.
func mintNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// spawnerFor builds a Spawner that hosts a task via the runner and mirrors its
// state into st — the baseline store for the baseline engine, a scoped store for a
// per-scope engine, so a scoped flow's task state stays in that scope. content (nil
// for baseline) routes a spawned agent's read_file through the viff.
// scope is the scope st belongs to (empty for baseline). It is passed rather than
// derived from st because a task must be able to say where it lives before it exists: viff
// records it beside the launch (hostedTask), since the runner never reads it — see git-issue
// kwxxm8cth12ksn99fhn0 for what publishing without it cost.
func (s *Server) spawnerFor(st entity.Store, scope string, eng *trigger.Engine) trigger.Spawner {
	return func(id string, spec launch.Spec) task.Handle {
		// WHO THIS SPAWN IS BY: the rule that fired, as the engine spells it. Every record of
		// the task is written as the rule, so the task is owned by whoever owns the rule, and
		// the runner is told the same name as the caller it is working for.
		by := eng.Principal(spec.Chain)
		// AND WHO ASKED, where the rule said `as: subject`: the task acts as the pair, on the
		// asker's authority (entity.Pair). The engine set the asker from the subject's owner
		// record and nothing else sets it. A system asker is no party, so the rule acts alone, as
		// it would without `as`.
		if spec.ActsFor != "" && !entity.IsSystem(spec.ActsFor) {
			by = entity.Pair(spec.ActsFor, by)
		}
		base := st
		st := entity.As(st, by)
		// THE TASK'S RECORD IS KEPT AS ITS OWNER. It is the asker's where the task acts for one
		// (the pair resolves to them), and what the mirror writes on it after — running, done, its
		// result — is bookkeeping about their task, not an act of it. Written as the pair, every
		// write after the first would need the rule's installer to hold the asker's record too,
		// which they do not, and the task would stand `running` forever. What the TASK does still
		// acts as the pair (the launch's principal).
		rec := st
		if spec.ActsFor != "" && !entity.IsSystem(spec.ActsFor) {
			rec = entity.As(base, spec.ActsFor)
		}
		// NOT UNDER SOMEBODY ELSE'S ID. A rule's task id is a function of what fired, so anybody
		// can run a task under it first; the record this spawn writes would go over theirs, and
		// the task — its gate with it, through the link under it — would be theirs. Refused
		// before anything starts, and NOT mirrored: the record at that id is not this spawn's
		// to write a failure onto.
		if owner, other, err := entity.OwnedByOther(st, mirror.Ref(id), by); err != nil || other {
			why := fmt.Sprintf("spawn %s: the id stands as %s's, and an id names one party's work", id, owner)
			if err != nil {
				why = fmt.Sprintf("spawn %s: whose the id is could not be read: %v", id, err)
			}
			fmt.Fprintf(os.Stderr, "viff: %s\n", why)
			return task.FailedHandle(why)
		}
		// The agent a prompt naming none is for, bound now, so the launch, the routing and the
		// record name the agent that runs it.
		spec = s.withDefaultAgent(spec)
		// The provenance every reflection of this spawn carries, envelope included: what the
		// launch may do. Built once so the failure path and the running path cannot disagree
		// about what was attempted. Where it runs is said once it is routed, below.
		meta := mirror.Meta{
			Subject: spec.Subject, Lease: spec.Lease,
			Chain: spec.Chain, Prompt: spec.Prompt, Agent: recordAgent(spec.Agent), Script: spec.Script != "", Occurrence: spec.Occurrence,
			Git: (&runner.Launch{Environment: spec.Environment}).Repos(), ActsFor: spec.ActsFor,
			Autonomy:    spec.Autonomy,
			Environment: &spec.Environment, VirtualKey: spec.VirtualKey, // the address, before it is resolved below
			HeldBy: func() []string { return eng.HeldBy(id) },
		}
		// A LAUNCH THE ENGINE REFUSED starts nothing, and is a failed task with the reason like
		// every refusal below: a reference in its strings reached past what the firing bound
		// (trigger's launch). Recorded here so the task id says why, with its occurrence.
		if spec.Refusal != "" {
			h := task.FailedHandle(fmt.Sprintf("spawn %s: %s", id, spec.Refusal))
			s.reflect(rec, id, 0, h, meta)
			return h
		}
		// A RULE A TASK INSTALLED launches within the task, as its record says it was launched,
		// bound as this firing bound it (chartertask.go).
		if rule, ok := eng.Rule(ids.ChainRule(spec.Chain)); ok {
			if err := s.heldByItsTask(rule, spec); err != nil {
				h := task.FailedHandle(fmt.Sprintf("spawn %s: %v", id, err))
				s.reflect(rec, id, 0, h, meta)
				return h
			}
		}
		// WHICH CREDENTIAL, resolved as the rule that named it — before the launch, so a spawn
		// that may not spend what it asked for never starts.
		key, kerr := credentialAt(st, by, spec.VirtualKey)
		if kerr != nil {
			h := task.FailedHandle(fmt.Sprintf("spawn %s: %v", id, kerr))
			s.reflect(rec, id, 0, h, meta)
			return h
		}
		spec.VirtualKey = key
		// THE LAUNCH AS BOUND, checked before anything is minted for it: its shape, as the runner
		// will check it (a value the firing bound can make it one the runner refuses), and what
		// the runner offers (one that described itself since the install may offer less). A
		// spawn refused here is a failed task with the reason, and no credential went out for it.
		l, err := launchOf(id, spec, by)
		if err == nil {
			err = l.Check()
		}
		// WHERE it runs, routed by what the launch asks of a runner (route.go): a spawn that no
		// runner takes is a failed task with the reason, and runs nowhere else instead.
		var place placed
		if err == nil {
			place, err = s.route(&l, nil)
		}
		if err != nil {
			h := task.FailedHandle(fmt.Sprintf("spawn %s: %v", id, err))
			s.reflect(rec, id, 0, h, meta)
			return h
		}
		meta.Runner, meta.RunnerName, meta.RunnerSubject = place.launcher.Ref(), place.name, place.subject
		l.Occurrence = spec.Occurrence // which run it is, so the process can say so too
		// A TASK ACTING FOR SOMEBODY ASKS THEM: `as: subject` runs on the asker's authority, so
		// its own questions naming nobody are theirs, and a gate naming $principal asks them. A
		// rule's task acts for nobody, and such a gate is refused rather than left to the docket.
		// Before the credential, so a refused spawn mints none.
		actsFor := mirror.ActsFor(by)
		if err := mirror.CheckPrincipal(spec.Autonomy, actsFor); err != nil {
			h := task.FailedHandle(fmt.Sprintf("spawn %s: %v", id, err))
			s.reflect(rec, id, 0, h, meta)
			return h
		}
		// AND THE GATE'S CREDENTIAL, where the spawn asks for one: minted now, for this task, from
		// what the firing's gates settled (gatecredential.go). A spawn that asks for one it cannot be
		// given does not run without it, since the work it names would reach for it and fail later.
		if spec.Credential != nil {
			token, minted, cerr := s.mintCredential(base, eng, id, spec, by)
			if cerr != nil {
				h := task.FailedHandle(fmt.Sprintf("spawn %s: %v", id, cerr))
				s.reflect(rec, id, 0, h, meta)
				return h
			}
			// On the task's record from its first write: what it is good for and until when.
			l.Credential, meta.Credential = token, minted
		}
		ht := hostedTask{scope: scope, subject: spec.Subject, principal: by, autonomy: spec.Autonomy, launched: &launched{spec.Environment, place.name, meta.VirtualKey}} // where this task's records live, so its questions land there too
		if actsFor != "" {
			ht.answerers = []string{task.PrincipalAnswerer}
			meta.Answerers = ht.answerers
		}
		serial := s.host(id, ht)
		h := place.launcher.Launch(l)
		s.reflect(rec, id, serial, h, meta)
		return h
	}
}

// credentialAt resolves the ADDRESS a spawn named for its model credential to the credential
// itself, reading the node AS WHOEVER NAMED IT.
//
// THE READ IS THE AUTHORITY. Spending a credential has a cost, so who may spend it is a
// permission — and the permissions model viff already has answers it, rather than a group or a
// list invented for keys. Checked against the namer and not against the runtime: a runner reads
// as itself, so a charter naming an address its own owner may not read would otherwise work, and
// the whole property would evaporate.
//
// THE NODE HOLDS THE KEY. That makes the store hold bearer strings, which is a real cost —
// backups, snapshots, and any rule that may read one may also derive it into an io's place and
// have it said out loud. It is taken deliberately, because the alternative (a reference to a
// name the runtime allowlists) bought less than it looked: whoever may read a credential may
// already SPEND it by naming it in a spawn, so the reference only moved where the key was typed,
// at the price of a third name, an allowlist per runtime to keep in step, and a deploy to
// rotate. A Portkey virtual key is bounded by its own budget and route, which is what makes that
// trade payable; a provider key would not be.
//
// So: one write rotates a key, perms decide who may spend it, and a node holding one wants the
// same fencing viff's own half has, or a stray `--below` grant reaches it.
//
// The refusal cannot tell "not there" from "not yours" (git-issue 65xaf72n), so it says both.
func credentialAt(store entity.Store, principal, at string) (string, error) {
	if at == "" {
		return "", nil
	}
	ref, err := entity.ParseAddr(at)
	if err != nil {
		return "", fmt.Errorf("virtualKey %q is not an address: %w", at, err)
	}
	e, ok, err := entity.As(store, principal).Get(ref)
	if err != nil {
		return "", fmt.Errorf("reading the credential at %s: %w", at, err)
	}
	if !ok {
		return "", fmt.Errorf("no credential stands at %s, or it is not %s's to read: a spawn "+
			"spends what its namer may read, and this one may not", at, principalOrNobody(principal))
	}
	key := entity.Str(e.Payload, "key")
	if key == "" {
		return "", fmt.Errorf("the credential at %s holds no `key`: the node IS the credential, "+
			"and one that carries nothing would run this work on a budget nobody named", at)
	}
	return key, nil
}

// principalOrNobody names the namer in a refusal, for a spawn that named nobody.
func principalOrNobody(p string) string {
	if p == "" {
		return "nobody"
	}
	return p
}

// launchOf turns a bound launch.Spec into the runner-facing launch (runner.Launch): the prompt or
// script, the agent, the environment, its autonomy, and the provenance the runner's
// effects carry. The engine resolves what it can before the spawn crosses the seam: the answer
// contract is parsed here as well as at the runner, so a charter that wrote one it cannot mean
// fails its firing now rather than after a run, and the model credential viff resolved rides
// as the agent's annotation, the key's name and never the address.
func launchOf(id string, spec launch.Spec, principal string) (runner.Launch, error) {
	if err := launch.CheckAnnotations(spec.Agent); err != nil {
		return runner.Launch{}, err
	}
	l := runner.Launch{
		ID: id, Prompt: spec.Prompt, Script: spec.Script, Agent: spec.Agent, Person: spec.Person,
		Environment: spec.Environment, Autonomy: spec.Autonomy,
		Answer: spec.Answer, Timeout: spec.Timeout, Lease: spec.Lease,
		// A firing has no launcher, so its principal is the rule that fired — the address of
		// its record, which the runner can read back. See trigger.Engine.Principal.
		Provenance: runner.Provenance{Principal: principal, Subject: spec.Subject, Chain: spec.Chain},
	}
	if spec.Answer != nil {
		if _, err := answer.Parse(spec.Answer); err != nil {
			return runner.Launch{}, fmt.Errorf("answer contract: %w", err)
		}
	}
	if spec.VirtualKey != "" {
		// The prompt's agent, the runner's default where it names none: the key is the model's.
		a := runner.Agent{}
		if l.Agent != nil {
			a = *l.Agent
		}
		a.Annotations = withAnnotation(a.Annotations, AnnotationVirtualKey, spec.VirtualKey)
		l.Agent = &a
	}
	return l, nil
}

// recordAgent is a spawn's agent as a task's record keeps it: its name and settings, never its
// annotations, which are the runner's plumbing (the virtual key's name among them).
func recordAgent(a *runner.Agent) *runner.Agent {
	if a == nil {
		return nil
	}
	return &runner.Agent{Name: a.Name, Settings: a.Settings}
}

// AnnotationVirtualKey is the agent annotation the viff runner reads its Portkey virtual key
// from (launch.AnnotationVirtualKey).
const AnnotationVirtualKey = launch.AnnotationVirtualKey

// withAnnotation is m with k set, copied so a launch never writes into a charter's map.
func withAnnotation(m map[string]string, k, v string) map[string]string {
	out := make(map[string]string, len(m)+1)
	for kk, vv := range m {
		out[kk] = vv
	}
	out[k] = v
	return out
}

// resumeLeft runs on Start, first: for each non-terminal task:instance of baseline, either
// RESUME (the record names a runner's url — re-attach and re-mirror from the record's runner,
// and let the mirror hear how the task stands) or END it as failed and orphaned (its runtime
// was this process, which died with the previous run).
//
// A resumed task is mirrored from here and is no engine's yet: reconcileTasks hands it over
// once the suspensions are in. An end its record takes meanwhile is taken by its engine when it
// is handed the task (trigger's reapEnded).
func (s *Server) resumeLeft() error {
	resumed, err := s.resumeTasks(s.Store, "", func(string) bool { return true }, s.packageOf)
	if err != nil {
		return err
	}
	s.leftMu.Lock()
	s.left = resumed
	s.leftMu.Unlock()
	return nil
}

// reconcileTasks hands each task resumeLeft re-attached to the engine of its rule's charter
// package, which does not open until its tasks are in (trigger.Engine.AwaitTasks): the root
// package's here, and each other package's when its engine is made (handTasks). What its end
// owes is looked up when it ends. After the suspensions, since a task is held by one as it is
// handed over, and until they have loaded they hold every task.
func (s *Server) reconcileTasks() error {
	if err := s.awaiting(phaseResume, phaseSuspensions); err != nil {
		return err
	}
	s.handTasks(s.Eng)
	s.leftOnce.Do(func() { close(s.leftIn) })
	s.reconcileQuestions() // AFTER the above: it reads the statuses this just settled
	return nil
}

// handTasks hands eng the tasks resumed at start that are its own, and says they are in: the
// ones whose id carries its owner prefix, and for the root package's engine the ones run by
// hand, which are of no rule. A task about no subject is the flow of its own id, as at spawn.
func (s *Server) handTasks(eng *trigger.Engine) {
	s.leftMu.Lock()
	defer s.leftMu.Unlock()
	for _, r := range s.left {
		if r.eng != nil || r.stopped {
			continue
		}
		if r.chain == "" && eng != s.Eng || r.chain != "" && ids.OwnerOf(r.id) != eng.Owner() {
			continue
		}
		r.adopt(eng)
	}
	eng.TasksIn()
}

func (r *resumedRun) adopt(eng *trigger.Engine) {
	flow := r.subject
	if flow == "" {
		flow = r.id
	}
	// An engine stopped meanwhile takes nothing, and the task is left for what stops its
	// package's work (stopWork).
	if eng.AdoptChain(flow, r.id, r.chain, r.h) {
		r.eng = eng
	}
}

// packageOf is the engine of the charter package a task or a claim belongs to, among the
// packages of baseline: the one whose owner prefix its id carries, the root package's being
// empty. nil where the id names a package that has no engine.
func (s *Server) packageOf(id string) *trigger.Engine {
	owner := ids.OwnerOf(id)
	if s.Eng.Owner() == owner {
		return s.Eng
	}
	for _, eng := range s.packageEngines() {
		if eng.Owner() == owner {
			return eng
		}
	}
	return nil
}

// settleTasks stops what the last viff left to a charter package that is not there. It follows
// the packages' restore, which is what says which there are.
//
// A TASK WHOSE PACKAGE HAS NO ENGINE IS STOPPED, as the tasks of a package being uninstalled are
// (stop.go): its rule is not here to say what its end owes, and no other package's rules speak
// for it. That is a package removed while viff was down, or one that could not be brought back.
// The claims of such a package come off once its tasks have ended, and at once where it left
// none. Where the packages could not be restored at all, nothing says which packages there are,
// so such a task is left running and its claim standing, for the next start.
//
// Every other claim is its engine's to settle, as the engine opens (trigger's settleLeft).
func (s *Server) settleTasks() error {
	if err := s.awaiting(phaseTasks, phasePackages); err != nil {
		return err
	}
	if s.ctxOrBackground().Err() != nil {
		return nil // stopping: the restore above ended without its charters
	}
	restored := s.packagesRestored.Load()
	// The packages with no engine that the last viff left a task of, by the owner prefix of
	// their ids. Each is marked as stopping under the lock an engine is made under, so that an
	// engine made meanwhile either is found here, and takes its tasks itself (handTasks), or is
	// refused. The stop takes the tasks (stopWork).
	gone := map[string]*stopState{}
	s.scopeMu.Lock()
	has := map[string]bool{s.Eng.Owner(): true}
	for _, pe := range s.scopeEngs {
		has[pe.eng.Owner()] = true
	}
	s.leftMu.Lock()
	for _, r := range s.left {
		owner := ids.OwnerOf(r.id)
		switch {
		case r.eng != nil || r.stopped:
		case r.chain == "" || has[owner]:
			// Its engine is there and has not taken it yet: an engine is handed its tasks
			// before it opens (handTasks), which nothing orders ahead of this.
		case restored:
			fmt.Fprintf(os.Stderr, "viff: task %s is being stopped: its charter package has no engine\n", r.id)
			if s.stopping[owner] == nil { // else a stop of the package is under way, and takes it
				gone[owner] = &stopState{done: make(chan struct{})}
				s.stopping[owner] = gone[owner]
			}
		default:
			fmt.Fprintf(os.Stderr, "viff: task %s is watched and belongs to no engine: the charter packages were not restored\n", r.id)
		}
	}
	s.leftMu.Unlock()
	stopping := map[string]bool{}
	for owner := range s.stopping {
		stopping[owner] = true
	}
	s.scopeMu.Unlock()
	if !restored {
		return nil
	}
	for owner, st := range gone {
		s.stopWork(owner, st, nil, noPackage)
	}
	// And the claims of a package that is gone and left no task.
	claims, err := entity.BelowErr(s.Store, func(r entity.Ref) bool {
		return r.ChildOf(entity.ViffRoot, mirror.System, mirror.ClaimKind)
	}, 1, entity.ViffRoot, mirror.System, mirror.ClaimKind)
	if err != nil {
		return entity.Unread(fmt.Errorf("claims could not be read, so none of a package that is gone were removed: %w", err))
	}
	for _, claim := range claims {
		if stopping[ids.OwnerOf(claim.Ref.Name())] || s.packageOf(claim.Ref.Name()) != nil {
			continue // the stop's to remove, or its engine's to settle
		}
		fmt.Fprintf(os.Stderr, "viff: claim %s is removed: its charter package has no engine\n", claim.Ref.Name())
		if _, _, err := s.Store.Write(entity.Write{At: claim.Ref.At(), When: []entity.Require{{Pattern: entity.Unchanged(claim.Payload)}}}); err != nil {
			fmt.Fprintf(os.Stderr, "viff: claim %s: %v\n", claim.Ref.Name(), err)
		}
	}
	return nil
}

// noPackage is why a task resumed at start is stopped: its rule's package is not there.
const noPackage = "the charter package of the rule that started this task could not be restored"

// resumeScope is the start's resume for one scope, made when the scope's engine is: a restart
// cannot list the scopes there are, so a scope's tasks are re-attached when somebody comes back
// to it. Until then its tasks are watched by nobody here, and its records and claims stand as
// the last viff left them. The scope's engine does not open until this has handed it its
// tasks, so it is asked again for as long as the engine runs.
//
// The scope's own are the ids that carry its prefix, which every id its rules mint does. A
// scoped read answers baseline's records with the scope's, and the prefix is what tells them
// apart: a task run by hand in the scope carries none, and is not resumed.
func (s *Server) resumeScope(ctx context.Context, eng *trigger.Engine, scope string) {
	own := func(id string) *trigger.Engine {
		if ids.OwnerOf(id) == eng.Owner() {
			return eng
		}
		return nil
	}
	for wait := 250 * time.Millisecond; ; wait = min(2*wait, 8*time.Second) {
		resumed, err := s.resumeTasks(s.Store.Scope(scope), scope, func(id string) bool { return own(id) != nil }, own)
		if err == nil {
			for _, r := range resumed {
				r.adopt(eng)
			}
			eng.TasksIn()
			return
		}
		fmt.Fprintf(os.Stderr, "viff: scope %s: %v\n", scope, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// resumeTasks is resumeLeft over one store, for the tasks mine selects by id: baseline's,
// or those of scope. engineOf is the engine a task's holds are read from, by its id.
func (s *Server) resumeTasks(store entity.Store, scope string, mine func(id string) bool, engineOf func(id string) *trigger.Engine) ([]*resumedRun, error) {
	var resumed []*resumedRun
	// The task slice, not the viff. This read at the root was 18.9s of staging's startup.
	tasks, err := entity.BelowErr(store, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System)
	if err != nil {
		// Not "no tasks outlived us": orphaning nothing is right, and resuming nothing is not.
		// Reported as the read it is, and the phase asks again.
		return nil, entity.Unread(fmt.Errorf("tasks could not be read, so none were resumed or orphaned: %w", err))
	}
	for _, ent := range tasks {
		if !mine(ent.Ref.Name()) {
			continue
		}
		if ent.Ref.Under(entity.ViffRoot, mirror.System, mirror.RunKind) {
			// A record of a run that HAPPENED, not a task that is running. Named explicitly
			// for the reason the claim below is: it carries a `status` like an instance does,
			// so nothing later would catch it, and reconcile would try to resume history —
			// dialling a runner about a run that ended, or stamping `orphaned` on the record
			// of one that did not.
			continue
		}
		if ent.Ref.Under(entity.ViffRoot, mirror.System, mirror.ClaimKind) {
			// A claim, not a task: settled as its engine opens (trigger's settleLeft). Named
			// explicitly so it is not merely skipped by accident (a claim carries no
			// `status`, so it would fall through the check that follows).
			continue
		}
		// Only a task its record says is live is one the last viff left running. A record
		// with any other status is of a task that is over, whatever the status is.
		if status := task.Status(entity.Str(ent.Payload, "status")); status != task.Running && status != task.Paused {
			continue
		}
		runnerRef := entity.Str(ent.Payload, "runner")
		subject := entity.Str(ent.Payload, "flow")
		// Reflect REPLACES the entity's payload, so provenance it does not carry is lost on
		// re-attach. Read the chain back off the entity and hand it straight in: it is the
		// address of the action that spawned this task, and a resumed task should not
		// forget where it came from. Its end is looked up by that address
		// (trigger's applyHook) — see docs/trigger-model.md.
		chain := entity.Str(ent.Payload, "chain")
		// What can still be re-attached is what did not die with this process, and the entity
		// says which by naming where it ran.
		if runnerRef != "" && runnerRef != "local" { // the work may have outlived viff
			// The URL is what this attaches with, and that is the whole reason it is stamped
			// beside the name. A restart that resolved the name instead would depend on the
			// runner ENTITY still existing, so removing one would orphan work that is running
			// perfectly well — a deletion with an action at a distance, and the thing that
			// would make step 1's `--leave` a lie.
			place := task.Runner(s.dialAt(runnerRef))
			if h := attachOn(place, ent.Ref.Name()); h != nil {
				// re-attach: observe
				recAgent, recScript := mirror.AgentOf(ent.Payload)
				env := mirror.EnvironmentOf(ent.Payload)
				// Hosted again, as at its launch, and before it is reflected, as every launch is:
				// a slide of its autonomy is kept where its questions are posed from, whose it is
				// reads the same as before the restart, and what it was launched with is read back
				// off its record.
				ht := hostedTask{scope: scope, subject: subject, principal: entity.Str(ent.Payload, "actsFor"),
					answerers: entity.Strs(ent.Payload, "answerers"), autonomy: mirror.AutonomyOf(ent.Payload)}
				if env != nil {
					ht.launched = &launched{*env, entity.Str(ent.Payload, "runnerName"), entity.Str(ent.Payload, "virtualKey")}
				}
				serial := s.host(ent.Ref.Name(), ht)
				s.reflect(store, ent.Ref.Name(), serial, h, mirror.Meta{
					Subject: subject, Runner: runnerRef, Chain: chain,
					// Carried for the same reason chain is: Reflect REPLACES the payload, so
					// provenance this does not hand back is provenance the resumed task
					// forgets. `viff ps --runner <name>` reads this field, and a task
					// that lost it on restart would drop out of the answer while still
					// running there.
					RunnerName: entity.Str(ent.Payload, "runnerName"),
					// And the subject the door holds a relaying runner to, for the same reason.
					RunnerSubject: entity.Str(ent.Payload, "runnerSubject"),
					// And its lease, so its clocks are the ones it was launched with.
					Lease: entity.Str(ent.Payload, "lease"),
					// Carried, not re-stamped: a resumed task did not start again.
					StartedAt: entity.Str(ent.Payload, "startedAt"),
					Started:   entity.Str(ent.Payload, "started"),
					// And whose authority it runs with beside its rule: the runner still
					// holds the pair it launched with, and the record says so across the
					// restart rather than forgetting on the first re-reflection.
					ActsFor:   entity.Str(ent.Payload, "actsFor"),
					Answerers: entity.Strs(ent.Payload, "answerers"),
					// And the autonomy it runs under, viff's part with it: the questions it
					// raises from here on are posed under it as they were before.
					Autonomy: mirror.AutonomyOf(ent.Payload),
					// And what else the record carries of its launch, which the runner still
					// holds: the job, the agent, the repositories, the credential minted for it,
					// and which run it is, so the resumed record is not stamped as a new one.
					Prompt:     entity.Str(ent.Payload, "prompt"),
					Agent:      recAgent,
					Script:     recScript,
					Git:        mirror.GitOf(ent.Payload),
					Credential: mirror.CredentialOf(ent.Payload),
					Occurrence: mirror.OccurrenceOf(ent.Payload),
					// And its launch, which a `then` it raises is held within.
					Environment: env, VirtualKey: entity.Str(ent.Payload, "virtualKey"),
					HeldBy: func() []string {
						if eng := engineOf(ent.Ref.Name()); eng != nil {
							return eng.HeldBy(ent.Ref.Name())
						}
						return nil
					},
				})
				resumed = append(resumed, &resumedRun{id: ent.Ref.Name(), subject: subject, chain: chain, h: h})
				continue
			}
		}
		// Its runtime was this process: the task ended with the viff instance that ran it, and its
		// record says so. Only how it ended is written;
		// the rest of what the task recorded stands.
		if _, _, err := store.Write(entity.Write{At: ent.Ref.At(), Value: mirror.Orphaned(mirror.OrphanedWithViff).Payload()}); err != nil {
			fmt.Fprintf(os.Stderr, "viff: reconcile: write %s: %v\n", ent.Ref, err)
		}
	}
	return resumed, nil
}

// reconcileQuestions settles the questions nobody is waiting on any more.
//
// A question is a durable record and its WAITER is not: whatever blocked on the answer was a
// goroutine in the viff instance that just died. So the record outliving the restart is only useful
// where something can still receive an answer, and the docket has to say which is which —
// listing a question nobody will read asks a person to decide something into a void.
//
// Two cases, and the second is the one that is easy to miss:
//
//   - A TASK raised it. It survives exactly as its task does, which is the distinction
//     resumeLeft already draws: resumed behind a runner that is still there, orphaned
//     when the runtime died with us. The question does not get its own opinion.
//   - A FIRING raised it, before anything spawned. That waiter was in this viff instance, always, so
//     a restart ends it unconditionally. If the rule still matches, its replay poses the
//     question again under the same deterministic id and it comes back answerable within
//     milliseconds — which is what a deterministic id is for. If it no longer matches, the
//     question was about a world that has moved on, and it should not be on a docket.
//   - A PERSON raised it: an ask. Its waiter is viffd on the asker's behalf, and the asker is
//     still here whatever became of the process, so it is waited on again (resumeAsks) and
//     left as it stands.
func (s *Server) reconcileQuestions() {
	for _, ent := range pendingQuestions(s.Store) {
		if mirror.PrincipalFrom(ent.Payload) != "" {
			continue
		}
		taskID := mirror.TaskFrom(ent.Payload)
		if taskID != "" {
			e, ok, err := s.Store.Get(mirror.Ref(taskID))
			if err != nil {
				continue // the store is unwell; leave the record alone rather than guess
			}
			if ok && !task.TerminalStatus(entity.Str(e.Payload, "status")) {
				continue // its task is still believed alive, so the answer still has a reader
			}
		}
		s.write(ent.Ref.At("status"), entity.Val(mirror.QuestionOrphaned))
		s.write(ent.Ref.At("orphanedAt"), entity.Val(s.now().UTC().Format(time.RFC3339)))
		s.write(ent.Ref.At("why"), entity.Val("the runtime that raised it did not survive a restart"))
	}
}

// write applies a value at a path during startup reconciliation, reporting a failure on
// stderr. Reconcile runs before the server serves, with no request to fail: a write that did
// not land leaves the viff instance claiming something untrue about a task, and the operator
// deserves to see that at the point it happens rather than to deduce it later.
func (s *Server) write(at entity.Path, v entity.Payload) {
	if _, _, err := s.Store.Write(entity.Write{At: at, Value: v}); err != nil {
		fmt.Fprintf(os.Stderr, "viff: reconcile: write %s: %v\n", at, err)
	}
}

// attachOn re-attaches to a task on p, tolerating a p that is not there. A nil runner is a
// runtime that did not outlive the restart, and it re-attaches to nothing rather than panicking
// on the way to the same answer.
func attachOn(p task.Runner, id string) task.Handle {
	if p == nil {
		return nil
	}
	return p.Attach(id)
}

// resumedRun is a task re-attached at start: its id, the subject and the chain its record names,
// and its handle on the runner that has it.
type resumedRun struct {
	id, subject, chain string
	h                  task.Handle
	eng                *trigger.Engine // the engine it was handed to, nil until it is
	stopped            bool            // cancelled for want of one (settleTasks)
}

// engFor returns the engine serving a scope for read/manage operations: the baseline
// engine for the empty scope, the scope's engine if one exists, or nil if that scope
// has no engine yet (reads treat nil as empty — never create an engine on a GET).
func (s *Server) engFor(scope string) *trigger.Engine {
	if scope == "" {
		return s.Eng
	}
	s.scopeMu.Lock()
	defer s.scopeMu.Unlock()
	if se, ok := s.scopeEngs[scope]; ok {
		return se.eng
	}
	return nil
}

// engineOf is the engine that holds a scope's live work: baseline's for the empty scope, the
// scope's own otherwise, opened if nobody has yet.
func (s *Server) engineOf(scope string) *trigger.Engine {
	if scope == "" {
		return s.Eng
	}
	return s.scopeEngine(scope)
}

// scopeEngine returns the engine for a scope, creating and starting it on first use.
// It observes store.Scope(scope) — one copy-on-write overlay — and spawns
// into that same scope. Requires Start to have captured the lifetime ctx.
//
// The scope's own charter is RESTORED into it, which is what makes `viff c -a
// --scope me` durable in the sense the word usually carries: the rule was always written
// down, and until this it was written down and then interpreted by nobody, because a scope's
// engine is created on demand and restored nothing. A dev came back from a restart to a
// scope whose charter listed fine and fired at nothing.
//
// Baseline's rules, which the scoped store reads through, are NOT installed here — the engine
// places only the records stamped with its scope (internal/trigger/follow.go). That is a decision about
// what a scope means and it is still open; what is not open is that a scope's own rules must run.
func (s *Server) scopeEngine(scope string) *trigger.Engine {
	s.scopeMu.Lock()
	se, ok := s.scopeEngs[scope]
	if !ok {
		scoped := s.Store.Scope(scope)
		eng := trigger.New(scoped, s.Reg)
		eng.SetScope(scope) // before anything is installed: it is stamped on what this engine writes
		// The scope's own suspensions, which hold the scope's work and nobody else's, loaded
		// below with the charter and before it arms anything.
		susp := suspend.NewTable()
		eng.SetSuspensions(susp)
		if s.tripPaceSet { // same throttle policy as the baseline it overlays (see SetTripPace)
			eng.SetTripPace(s.tripPace)
		}
		eng.SetSpawner(s.spawnerFor(scoped, scope, eng))
		eng.SetDeadlineMover(s.moveDeadline)
		eng.SetOfferCheck(s.offerCheck())
		sctx, cancel := context.WithCancel(s.ctx)
		// Per-trigger observation: no root watch. Each scoped trigger watches exactly the
		// (system,kind) subtree it matches, scoped to this scope. cancel stops them.
		eng.AwaitTasks() // its tasks are handed over as it is restored (resumeScope)
		eng.ObserveScoped(sctx)
		se = &scopeEngine{eng: eng, ctx: sctx, cancel: cancel, susp: susp}
		s.scopeEngs[scope] = se
	}
	s.scopeMu.Unlock()
	// OFF THE LOCK, and once. Restoring reads the store and opens a watch per rule — network
	// work — and holding scopeMu across it would stall every other scope's lookup behind one
	// dev connecting. The sync.Once is what makes that safe to do unlocked: a second caller
	// arriving mid-restore waits for the first rather than installing the charter twice.
	//
	// The scope's PERMS MIRROR is loaded and watched here too, on the scope's own view of the
	// store: a scope's checks read its own mirror (entity.Attribution), which holds baseline's
	// grants through the overlay and the scope's own on top. Until it loads — and if it cannot —
	// the scope's checks read the store per key, which is right and slower, so a mirror that
	// did not load is logged rather than fatal, as the charter is.
	//
	// The scope's SUSPENSIONS load before the charter arms a rule, and unlike the mirror they
	// FAIL CLOSED: a table that has not loaded holds everything, so a load that did not happen
	// is asked again until it does (loadScopeSuspensions) rather than logged and left.
	se.restore.Do(func() {
		if err := entity.Track(se.ctx, s.Store.Scope(scope)); err != nil {
			fmt.Fprintf(os.Stderr, "viff: perms mirror (scope %s): %v\n", scope, err)
		}
		s.loadScopeSuspensions(se, scope)
		// The scope's tasks are handed to its engine, which opens once they and its charter
		// are in.
		go s.resumeScope(se.ctx, se.eng, scope)
		s.restoreScopeCharter(se.ctx, se.eng, scope)
	})
	return se.eng
}

// Handler returns the HTTP surface. Observation (read plane) and control are
// deliberately distinct routes.
func (s *Server) Handler() http.Handler {
	rt := &router{mux: http.NewServeMux()}
	// observation (read plane). The response of every route is declared as one/list/stream
	// (or nothing), which is what the published table needs to be right about a listing and
	// what the root schema is derived from — see rootSignature.
	rt.handle("GET /status", s.status, "", one("viff-status"))
	rt.handle("GET /healthz", s.healthz, "", one("viff-health"))
	rt.handle("GET /watch", s.watch, "", stream("viff-event"))
	// With `?paths` the answer is the paths beneath the address instead (viff-paths): one route,
	// two readings of the same tree, the table naming the one without the parameter.
	rt.handle("GET /state", s.state, "", one("viff-state"))
	rt.handle("GET /entity", s.getEntity, "", one("viff-entity"))
	// A node's permissions, as its owner reads and sets them. The mirror itself is the
	// system's and not readable over the entity routes; this is the owner's window onto their
	// own record, and the one verb by which a person writes to it.
	rt.handle("GET /perms", s.getPerms, "", one("viff-perms-record"))
	rt.handle("GET /perms/records", s.listPerms, "", list("viff-perms-record"))
	// Groups: a named set of principals, a grantee whose address admits its members.
	rt.handle("GET /groups", s.listGroups, "", list("viff-group-row"))
	rt.handle("POST /groups", s.putGroup, "viff-group", one("viff-group-row"))
	rt.handle("GET /groups/{name}", s.getGroup, "", one("viff-group-row"))
	rt.handle("DELETE /groups/{name}", s.removeGroup, "", nothing)
	// THE ASKS, both sides of each: the asker raises, changes and withdraws one and lists theirs;
	// whom it asks lists the questions waiting on them and answers. Every question is an ask at
	// mirror.ask.<id>, so there is one tree of routes, and `viff ask` and `viff question` are its
	// two readings.
	// The caller's own asks, or with `?waiting=me`, `?all=true` or `?served=true` the docket's
	// rows (viff-docket-row): the table names the first.
	rt.handle("GET /asks", s.listAsks, "", list("viff-ask-row"))
	rt.handle("POST /asks", s.postAsk, "viff-ask", one("viff-asked"))
	rt.handle("GET /asks/{id}", s.getAsk, "", one("viff-entity"))
	rt.handle("DELETE /asks/{id}", s.deleteAsk, "", nothing)
	rt.handle("PATCH /asks/{id}", s.patchAsk, "viff-ask-change", one("viff-asked"))
	rt.handleControl("POST /asks/{id}/answer", s.answerAsk, "viff-resolve", one("viff-recorded"))
	rt.handleControl("POST /asks/{id}/say", s.sayOnAsk, "viff-gate-say", nothing)
	rt.handle("PUT /perms", s.putPerms, "viff-perms-edit", one("viff-perms-record"))
	// The live tasks and the suspensions a selection names (flows.go): the work in flight and
	// the work held from now on, one listing narrowed by the flags an act takes.
	rt.handle("GET /flows", s.listFlows, "", list("viff-flow-row"))
	rt.handle("GET /schedules", s.listSchedules, "", list("viff-schedule-row"))
	rt.handle("GET /flow/tree", s.flowTree, "", list("viff-flow-tree"))
	// ONE ROUTE FOR THE CHARTER: the tree at an address, and one rule or one level by name
	// inside it. `/triggers` and `/strata` were two surfaces over one idea — see internal/viffd/charter.go.
	rt.handle("GET /charter", s.getCharter, "", nothing)
	// A rule's name answers the rule (viff-trigger); a level's answers the level (viff-stratum).
	rt.handle("GET /charter/{name}", s.getCharterItem, "", one("viff-trigger"))
	// the API describing itself: the route table, and the schema its entries name
	rt.handle("GET /api", s.serveAPI, "", one("viff-routes"))
	rt.handle("GET /schema", s.serveSchema, "", nothing)
	rt.handle("GET /schema/{name}", s.serveDefinition, "", nothing)
	// mutation + control (out-of-band from observation; priority-serviced)
	rt.handle("POST /entity", s.putEntity, "viff-put-entity", one("viff-entity"))
	rt.handle("DELETE /entity", s.deleteEntity, "", nothing)
	// The body is one or more documents (codec.ReadNodes): charter files, bare rules, or lists of
	// either. No one signature is that, so none is declared.
	rt.handle("POST /charter", s.addCharter, "", one("viff-installed"))
	// The charter check: what an install of the same documents would do, with nothing installed
	// (chartercheck.go). A question beside the install, and never part of it.
	rt.handle("POST /charter/check", s.checkCharter, "", one("viff-charter-check"))
	rt.handle("POST /schedules/{id}/tick", s.tickSchedule, "viff-schedule-tick", one("viff-ticked"))
	rt.handle("DELETE /charter/{name}", s.deleteCharterItem, "", nothing)
	rt.handle("DELETE /charter", s.deleteCharter, "", nothing)
	// resolvers — who answers a question. A resolver is installed rather than declared in a
	// charter, because it outlives any one rule and is managed by whoever supervises rather
	// than by whoever wrote the work.
	rt.handle("GET /resolvers", s.listResolvers, "", list("viff-resolver-row"))
	rt.handle("POST /resolvers", s.addResolver, "viff-installed-resolver", one("viff-resolver-row"))
	rt.handle("GET /resolvers/{name}", s.getResolver, "", one("viff-installed-resolver"))
	rt.handle("DELETE /resolvers/{name}", s.removeResolver, "", nothing)
	rt.handle("POST /resolvers/{name}/grant", s.grantResolver, "viff-answer-for", nothing)
	rt.handle("GET /resolvers/{name}/asks", s.servedAsks, "", list("viff-served-ask"))
	rt.handle("GET /asks/{id}/served", s.askServed, "", one("viff-ask-served"))
	rt.handle("POST /resolvers/{name}/revoke", s.revokeResolver, "viff-answer-for", nothing)
	// sources — what REFLECTS an external system into the viff instance, as against where work runs.
	// Addressed by the slice reflected, because that is a question viff already asks: who
	// writes `git:*`. See docs/io.md.
	rt.handle("GET /iods", s.listIOs, "", list("viff-iod-row"))
	rt.handle("POST /iods", s.addIO, "viff-installed-iod", one("viff-iod-row"))
	rt.handle("GET /iods/{name}", s.getIO, "", one("viff-installed-iod"))
	rt.handle("GET /iods/{name}/check", s.checkIO, "", one("viff-iod-check"))
	rt.handle("DELETE /iods/{name}", s.removeIO, "", one("viff-removed"))
	// What a package declared it sends to an io's out place (outbox.go), asked by that io.
	rt.handle("GET /outboxes", s.listOutboxes, "", list("viff-outbox"))
	// The hint: a delivery that carries WHICH SLICE and nothing else, so it can cost at most
	// a reconcile of a slice its sender does not choose the contents of.
	rt.handleUnattributed("POST /iods/{name}/hint", s.hintIO, "", nothing)
	// And the out half's counterpart. Viff dials a reflection and therefore knows how it is
	// doing; it never dials an out half, so the only way it can know is to be told.
	rt.handleUnattributed("POST /iods/{name}/pass", s.passIO, "viff-iod-pass", nothing)
	// accounts — which account in an external system is which principal (identity.go). A person
	// claims an account and proves it; the system binds it; an io looks a comment's author up.
	// Viff as an issuer: the discovery document and the key set a relying party verifies its
	// tokens against (issuer.go). Reads that name nobody, answered in JSON as OIDC writes them.
	rt.handle("GET "+issuerDiscoveryPath, s.serveIssuerDiscovery, "", nothing)
	rt.handle("GET "+issuerKeysPath, s.serveIssuerKeys, "", nothing)
	// Who the request is from, and how viffd knows: the provider that verified them, or their
	// own say-so (auth.go).
	rt.handle("GET /whoami", s.whoami, "", one("viff-whoami"))
	rt.handle("GET /accounts", s.listAccounts, "", list("viff-account"))
	rt.handle("POST /accounts/{provider}", s.claimAccount, "viff-account-claim", one("viff-account-claimed"))
	rt.handle("POST /accounts/github/verify", s.verifyAccount, "viff-account-verify", one("viff-account"))
	rt.handle("POST /accounts/{provider}/heard", s.heardAccount, "viff-account-heard", one("viff-account"))
	rt.handle("POST /accounts/{provider}/link", s.linkAccount, "viff-account-link", one("viff-account"))
	rt.handle("GET /accounts/{provider}/who", s.whoIsAccount, "", one("viff-account"))
	rt.handle("DELETE /accounts/{provider}/{sub}", s.revokeAccount, "", nothing)
	// runners — WHERE work runs, as against who answers for it. Installed rather than chosen
	// at startup, so a drive can add one for work this viff instance does not otherwise need to know
	// about.
	rt.handle("GET /runners", s.listRunners, "", list("viff-runner-row"))
	rt.handle("POST /runners", s.addRunner, "viff-installed-runner", one("viff-runner-row"))
	rt.handle("GET /runners/{name}", s.getRunner, "", one("viff-installed-runner"))
	rt.handle("GET /runners/{name}/check", s.checkRunner, "", one("viff-runner-check"))
	// A runner saying it is here, with its token (runnerauth.go): the check, asked by the runner
	// itself, so a pod that comes up after its registration is verified without anyone asking.
	rt.handle("POST /runners/hello", s.helloRunner, "", one("viff-runner-check"))
	rt.handle("DELETE /runners/{name}", s.removeRunner, "", one("viff-removed"))
	rt.handle("POST /scope/delete", s.deleteScope, "", nothing)
	// Holding a run or a suspension, and lifting it; saying to live work, and cancelling a run
	// (flows.go).
	rt.handle("POST /flow/suspend", s.flowSuspend, "viff-flow-select", one("viff-flow-row"))
	rt.handle("POST /flow/resume", s.flowResume, "viff-flow-select", one("viff-flow-row"))
	rt.handleControl("POST /flow/say", s.flowSay, "viff-flow-select", one("viff-steered"))
	rt.handle("POST /flow/cancel", s.flowCancel, "viff-flow-select", one("viff-steered"))
	// The tasks. Every route a runner serves is registered here, so viffd answers each itself:
	// the reads are the task records, and the control routes reach a task through its handle
	// wherever it runs.
	rt.handle("GET /tasks", s.listTasks, "", list("viff-instance"))
	rt.handle("POST /tasks", s.spawnTask, "viff-spawn", one("viff-spawned"))
	rt.handle("GET /tasks/{id}", s.getTask, "", one("viff-instance"))
	rt.handle("GET /tasks/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		s.taskEvents(w, r)
	}, "", stream("viff-task-event"))
	// cancel/say are runner-agnostic: local tasks go to the runtime, remote
	// ones to the runner's handle — so `task cancel`/`say` work wherever a task runs.
	rt.handle("POST /tasks/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		s.taskControl(w, r, "cancel")
	}, "viff-cancel", nothing)
	rt.handleControl("POST /tasks/{id}/say", func(w http.ResponseWriter, r *http.Request) {
		s.taskControl(w, r, "say")
	}, "viff-say", one("viff-asked"))
	// pause/resume the same way: held at the task's next boundary wherever it runs, and asked
	// of the task's scope and of control first, as every control verb is.
	rt.handle("POST /tasks/{id}/pause", func(w http.ResponseWriter, r *http.Request) {
		s.taskControl(w, r, "pause")
	}, "", nothing)
	rt.handle("POST /tasks/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		s.taskControl(w, r, "resume")
	}, "", nothing)
	// Answering is the ONE path (answerQuestion), not a case of taskControl: this route
	// differs from `/asks/{id}/answer` only in being TOLD which task holds the question
	// instead of working it out. Everything that follows — attribution, delivery, the record,
	// a stale answer — is the same act and must not have two implementations.
	rt.handleControl("POST /tasks/{id}/resolve", func(w http.ResponseWriter, r *http.Request) {
		var body api.Resolve
		if err := codec.Read(r, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.answerQuestion(w, r, body, r.PathValue("id"), s.scopedStore(r))
	}, "viff-resolve", one("viff-recorded"))
	// a new autonomy for a running task — runner-agnostic like cancel/say: the handle relays
	// it, in process or over the wire, and it applies to the task's later steps and not to a
	// question already waiting.
	rt.handle("PUT /tasks/{id}/autonomy", func(w http.ResponseWriter, r *http.Request) {
		s.taskControl(w, r, "autonomy")
	}, "viff-set-autonomy", nothing)
	s.routes = rt.routes
	s.unattributed = rt.unattributed
	s.control = rt.control
	// Every answer says which viff gave it, and a client that cannot be talking to this one
	// is turned away before any of the above runs. See versioned.
	return versioned(s.principals(rt.mux, rt.unattributed))
}

// principals notes every principal that presents itself, once: `mirror.principal.<kind>.<id>`
// is the record that a party has acted here, which is what `viff d mirror principal` lists. Written
// under an absence precondition so the first sighting is the one on record, and remembered
// per process so that a listing costs one write per party rather than one per request.
//
// It is a middleware rather than a line in scopedStore because reads present a principal too,
// and a party that only ever looked is still a party the viff instance has met.
//
// WHO A REQUEST IS FROM is its bearer's, where it carries one: an id_token from an identity
// provider the deployment names is verified, and the principal its account is bound to is set on
// the request, so every write and check below reads it where it reads the header (auth.go).
//
// WHAT A REQUEST MAY PRESENT without one is `user:`, `agent:` or `runner:`, self-asserted within
// the three, and a bare email, which is respelled `user:` on the request itself so every write and
// check below reads the one form. Where the deployment admits people only verified (the mode
// `required`), a `user:` presented this way is refused 401. A `runner:` presented this way is
// refused under every mode: a runner proves itself with its token (runnerauth.go). `agent:` is
// taken as asserted until its own authentication is built. A name the grammar does not read is refused. So are the names viffd
// makes — `via:` when a rule fires, a source reflects or a resolver answers, `system:` when viffd
// acts — since a header saying either is precisely the assertion that was fine while nothing was
// refused and is a way to hold what it names once something is. What installs a system-owned
// charter is viffd itself, from the file its deployment names (Server.SystemCharter). `group:`
// does not parse as a principal, since nobody acts as a group.
//
// AND A REQUEST THAT IS NOT A READ PRESENTS ONE. A write naming nobody is not a write by nobody:
// somewhere behind the route it reaches a part of viff whose own store is the system's, and an
// empty name there means "mine" — a charter installed with no header is persisted by the engine,
// as the engine, and its rules fire as the system. Refusing `system:` in the header is worth
// nothing while leaving the header off says the same thing. So it is refused HERE, before any
// route runs and by default: every method but GET and HEAD, on every pattern the mux holds,
// mounted ones included, except the routes registered as acting for a party the route itself
// names (router.handleUnattributed). A route added tomorrow refuses until somebody decides
// otherwise.
func (s *Server) principals(mux *http.ServeMux, unattributed map[string]bool) http.Handler {
	var h http.Handler = mux
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A bearer is who the request is from, verified, and it is read ahead of the header: the
		// header then names the same principal or nobody (auth.go).
		if token := bearerOf(r); token != "" {
			_, pattern := mux.Handler(r)
			// A read, a registered control act, or no route at all, which the router answers.
			ctl := pattern == "" || r.Method == http.MethodGet || r.Method == http.MethodHead || s.control[pattern]
			taskID := r.Header.Get(api.TaskHeader)
			who, provider, via, refused := s.authenticate(r.Context(), token, principalOf(r),
				r.Header.Get(api.ForPrincipalHeader), taskID, act{method: r.Method, pattern: pattern, control: ctl})
			if refused != nil {
				// The door's refusal, of the credential or of what it may carry, as against the
				// handler's of the request (RFC 6750): a runner tells its fault from a no by it.
				switch refused.code {
				case http.StatusUnauthorized:
					w.Header().Set("WWW-Authenticate", "Bearer")
				case http.StatusForbidden:
					w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
				}
				http.Error(w, refused.msg, refused.code)
				return
			}
			r = authenticated(r, provider)
			if via != "" {
				r = relayed(r, via)
			}
			if taskID != "" { // admitted only through the task's record (relayTask)
				r = relayingTask(r, taskID)
			}
			r.Header.Set(api.PrincipalHeader, who)
		} else if id := r.Header.Get(api.TaskHeader); id != "" {
			// A task named with no bearer is a runner's claim nobody proved: refused, not read as
			// the request of whoever the header beside it says.
			http.Error(w, fmt.Sprintf("%s names task %s with no bearer: only the runner hosting a "+
				"task carries a request for it, beside its own token", api.TaskHeader, id), http.StatusUnauthorized)
			return
		}
		p := principalOf(r)
		if p == "" && r.Method != http.MethodGet && r.Method != http.MethodHead {
			if _, pattern := mux.Handler(r); !unattributed[pattern] {
				http.Error(w, fmt.Sprintf("%s is required: a request that writes names who makes it — "+
					"user:, agent: or runner: (the CLI sends its config's `user:` or `agent:`, and "+
					"`-as` names somebody else)", api.PrincipalHeader), http.StatusBadRequest)
				return
			}
		}
		if p != "" {
			g, err := entity.ParsePrincipal(p)
			if err != nil {
				http.Error(w, api.PrincipalHeader+": "+err.Error(), http.StatusBadRequest)
				return
			}
			switch g.Kind {
			case entity.ViaKind, entity.SystemKind:
				http.Error(w, fmt.Sprintf("%s: %q is a name viffd makes — via: when a rule fires, a "+
					"source reflects or a resolver answers, system: when viffd acts — and not one a "+
					"request presents; a request is user:, agent: or runner:. A charter the system "+
					"stands behind is installed from the file the deployment names (systemCharter "+
					"in its config)", api.PrincipalHeader, p), http.StatusBadRequest)
				return
			}
			// Where people are admitted only verified, a person's name with no proof beside it is
			// refused and not served as nobody: an answer with nothing in it reads as an empty
			// viff, and a refusal says to log in.
			if g.Kind == entity.UserKind && s.verifiesPeople() && authenticatedBy(r) == claimantAsserted {
				w.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(w, fmt.Sprintf("this viff instance admits a person only from an identity provider's "+
					"token (auth.principal.mode is %s), and this request names %s with none: log in "+
					"(`viff account login`). People are verified first; an agent is taken as given "+
					"until its own authentication is built, a runner is always verified by its token, "+
					"and a request that names nobody still reads what everyone may",
					AuthRequired, g.String()),
					http.StatusUnauthorized)
				return
			}
			// A runner is never taken at its word, under any mode: every registration names the
			// token that proves it, and this request carries none (runnerauth.go). Refused on the
			// name alone, without reading the registrations: no runner is admitted bare.
			if g.Kind == entity.RunnerKind && authenticatedBy(r) == claimantAsserted {
				w.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(w, fmt.Sprintf("%s names a runner with no token that proves it, and a runner is "+
					"never taken at its word: the runner presents its own token (its workload token, or the "+
					"static token its registration names), and a request made as it by hand cannot",
					g.String()), http.StatusUnauthorized)
				return
			}
			if p = g.String(); p != principalOf(r) {
				r.Header.Set(api.PrincipalHeader, p)
			}
			s.notePrincipal(p)
		}
		if name := r.Header.Get(api.ResolverHeader); name != "" {
			via, err := s.actAsResolver(p, name)
			if err != nil {
				http.Error(w, api.ResolverHeader+": "+err.Error(), http.StatusForbidden)
				return
			}
			r.Header.Set(api.PrincipalHeader, via)
		}
		h.ServeHTTP(w, r)
	})
}

// actAsResolver is who a request presented as p acts as when it names a resolver: `via:` the
// resolver, where p installed it, and a refusal otherwise.
func (s *Server) actAsResolver(p, name string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("a resolver is acted as by whoever installed it, and this request names nobody")
	}
	ref := resolver.Ref(strings.TrimPrefix(name, entity.ViffRoot+"."+resolver.System+"."))
	owner, err := entity.OwnerOf(s.Store, ref)
	if err != nil {
		return "", err
	}
	if owner == "" || owner != p {
		return "", fmt.Errorf("%s acts as %s only if it installed it", p, ref)
	}
	return entity.Via(ref), nil
}

// notePrincipal records p under the kind its name carries, the first time this process sees
// them.
func (s *Server) notePrincipal(p string) {
	if _, seen := s.users.Load(p); seen {
		return
	}
	if err := entity.Note(s.Store, p); err != nil {
		return // the store did not answer, or the name is none to meet; the next request asks again
	}
	s.users.Store(p, struct{}{})
}

// deleteScope drops the ?scope copy-on-write overlay and all its data —
// teardown. It runs against the baseline store (only baseline may delete a scope), so it
// is independent of scopedStore.
func (s *Server) deleteScope(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("scope")
	if name == "" {
		http.Error(w, "scope delete: ?scope required", http.StatusBadRequest)
		return
	}
	// Stop the scope's SOURCES before its data goes away: a reflector writing into a scope
	// that no longer exists would be re-creating an overlay nobody asked for, one converge at
	// a time. This is what makes a scoped source's lifetime free — it has no deregistration
	// path to forget, because the scope going away takes it.
	s.stopScopeSources(name)
	// Stop the scope's engine (if any) before its data goes away, so it isn't
	// observing a store whose scope is being deleted.
	s.scopeMu.Lock()
	se, ok := s.scopeEngs[name]
	delete(s.scopeEngs, name)
	s.scopeMu.Unlock()
	var eng *trigger.Engine
	if ok {
		se.cancel()
		eng = se.eng
	}
	// And its live work, which the shared runtime would otherwise go on running for a scope that
	// no longer exists, with no records and no store to reflect into. After the engine stops, so
	// no rule starts more of it.
	s.cancelScopeTasks(name, eng)
	// And its perms mirror: the grants the overlay held go with it.
	if p := entity.PolicyOf(s.Store); p != nil {
		p.DropScope(name)
	}
	if err := s.Store.DeleteScope(name); err != nil {
		http.Error(w, "scope delete: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// cancelScopeTasks cancels every live task a scope owns (docs/reference/scopes.md#what-a-scope-owns):
// what its engine tracks — its rules' tasks and `task run --scope`, wherever they run — and
// what no engine does is none of this process's to reach. The engine's go without
// their completion hooks, which would act inside the scope being deleted (Engine.CancelLive).
func (s *Server) cancelScopeTasks(scope string, eng *trigger.Engine) {
	if eng != nil {
		eng.CancelLive("scope " + scope + " was deleted")
	}
}

// scopedStore returns the store view for the request's ?scope (baseline if absent).
// The seam for a sandbox — the logd-backed store isolates the scope (see
// docs/deployment-and-steering.md).
// storeForScope is the store a scope's records belong in: the scope's own overlay, or
// baseline when the scope is empty. It is the non-HTTP half of scopedStore — same question,
// asked by machinery that has a task rather than a request.
func (s *Server) storeForScope(scope string) entity.Store {
	if scope == "" {
		return s.Store
	}
	return s.Store.Scope(scope)
}

// scopedStore is the store a request writes through: the scope it named, or baseline, acting as
// the principal the request carried. Every write a handler makes through it is attributed to
// that principal, and every entity one creates is owned by them — which is what makes a raw
// `viff d -put` the same kind of write as a `task run`, with no exception to remember.
func (s *Server) scopedStore(r *http.Request) entity.Store {
	store := s.Store
	if sc := r.URL.Query().Get("scope"); sc != "" {
		store = s.Store.Scope(sc)
	}
	return entity.As(store, principalOf(r))
}

// asDocket is the store the docket's OWN acts go through on a request's behalf, in the
// request's scope: the clock settling an overdue question, the layer rule handing one on when a
// reader arrives or a resolver is removed. Whoever read the docket did not decide those, and a
// write carrying their name would say they did.
func (s *Server) asDocket(r *http.Request) entity.Store {
	return entity.As(s.scopedStore(r), entity.SystemDocket)
}

// actor is who an act that records a `by` is BY: the principal the request is made as, which is
// the one the check admitted. A body may say `by` too — the CLI sends both — and then it names
// the same principal or the request is refused: checked as one party and recorded as another,
// one permitted answerer cast every ballot a threshold needed under three names, the last of
// them `system:docket`, and the record said the system decided.
func actor(w http.ResponseWriter, store entity.Store, by string) (string, bool) {
	who := entity.PrincipalOf(store)
	if who == "" {
		http.Error(w, api.PrincipalHeader+" is required: an act names who made it", http.StatusBadRequest)
		return "", false
	}
	if by == "" || by == who {
		return who, true
	}
	if g, err := entity.ParsePrincipal(by); err == nil && g.String() == who {
		return who, true
	}
	http.Error(w, fmt.Sprintf("by names %s and the request is made as %s: what an act records is who "+
		"made it, so the two are one name (`-as` sets both)", by, who), http.StatusBadRequest)
	return "", false
}

// principalOf is who a request is made by (api.PrincipalHeader), and "" for a request that did
// not say. Past the door it is the principal a verified bearer proved, where the request carried
// one, and otherwise what the request asserted (authenticatedBy says which).
func principalOf(r *http.Request) string { return r.Header.Get(api.PrincipalHeader) }

// putGroup writes a group — its maker's, by the seed's grant beneath mirror.principal.group —
// or replaces the members of one its requester owns. A member is a grantee in the grammar — a
// principal, `<kind>:*`, `*`, `group:<name>` or a place acting — stored as the grammar spells
// it; membership is read when it is checked, so a group may name a member nobody has met.
func (s *Server) putGroup(w http.ResponseWriter, r *http.Request) {
	var body api.Group
	if err := codec.Read(r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.Name == "" {
		http.Error(w, "a group has a name", http.StatusBadRequest)
		return
	}
	if g, err := entity.ParseGrantee(entity.GroupKind + ":" + body.Name); err != nil || g.Kind != entity.GroupKind {
		http.Error(w, fmt.Sprintf("group %q: a group's name is what follows group: in a grantee, and "+
			"holds no space or `*`", body.Name), http.StatusBadRequest)
		return
	}
	members := make([]string, 0, len(body.Members))
	for _, m := range body.Members {
		g, err := entity.ParseGrantee(m)
		if err != nil {
			http.Error(w, "member "+err.Error(), http.StatusBadRequest)
			return
		}
		members = append(members, g.String())
	}
	ref := entity.GroupRef(body.Name)
	stored := make([]any, len(members))
	for i, m := range members {
		stored[i] = m
	}
	_, _, err := s.scopedStore(r).Write(entity.Write{At: ref.At(), Value: entity.Obj{entity.MembersField: stored}.Payload()})
	if refused(w, err) {
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeOut(w, r, http.StatusCreated, api.GroupRow{Group: api.Group{Name: body.Name, Members: members}, At: ref.String()})
}

func (s *Server) listGroups(w http.ResponseWriter, r *http.Request) {
	store := s.scopedStore(r)
	ents, err := entity.BelowErr(store, func(ref entity.Ref) bool { return entity.IsGroup(ref) },
		1, entity.ViffRoot, entity.PrincipalSystem, entity.GroupKind)
	if unreadable(w, r, err) {
		return
	}
	out := make([]api.GroupRow, 0, len(ents))
	for _, e := range ents {
		out = append(out, groupRow(e.Ref, e.Payload))
	}
	writeOut(w, r, http.StatusOK, out)
}

func (s *Server) getGroup(w http.ResponseWriter, r *http.Request) {
	ref := entity.GroupRef(r.PathValue("name"))
	e, ok, err := s.scopedStore(r).Get(ref)
	if unreadable(w, r, err) {
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeOut(w, r, http.StatusOK, groupRow(ref, e.Payload))
}

// groupRow is a stored group as the group routes answer it.
func groupRow(ref entity.Ref, payload *ir.Node) api.GroupRow {
	return api.GroupRow{Group: api.Group{Name: ref.Name(), Members: entity.Strs(payload, entity.MembersField)}, At: ref.String()}
}

func (s *Server) removeGroup(w http.ResponseWriter, r *http.Request) {
	ref := entity.GroupRef(r.PathValue("name"))
	if _, _, err := s.scopedStore(r).Write(entity.Write{At: ref.At()}); refused(w, err) {
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getPerms answers a node's perms record to somebody who may READ the node: who owns what you
// can read, and what it holds out, is yours to know, the way a file you can read shows its
// mode. Nobody reads the mirror as a whole; setting a record is its owner's (putPerms).
func (s *Server) getPerms(w http.ResponseWriter, r *http.Request) {
	ref, err := addressOrRoot(r.URL.Query().Get("at"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if refused(w, entity.Check(s.scopedStore(r), principalOf(r), entity.Read, ref, "reading its record")) {
		return
	}
	s.answerPerms(w, r, ref)
}

// listPerms is bare `viff perms`: every record whose node the requester may read, in address
// order — who owns what they can see, and what each place holds out.
//
// THE MIRROR IS LISTED AS THE SYSTEM and filtered here, node by node, with the same check
// getPerms makes for one: the mirror itself is the system's with nothing held out on it, so
// listed through the request's own view it would answer nothing, and a person reads their
// records through this verb rather than through `viff data mirror perms` for exactly that
// reason. The check per record costs a walk through the cache and no read.
func (s *Server) listPerms(w http.ResponseWriter, r *http.Request) {
	ents, err := entity.BelowErr(entity.As(s.scopedStore(r), entity.SystemPerms), nil, 1,
		entity.ViffRoot, entity.PermsSystem, entity.PermsKind)
	if unreadable(w, r, err) {
		return
	}
	store, who := s.scopedStore(r), principalOf(r)
	out := make([]api.PermsRecord, 0, len(ents)+1)
	// THE ROOT'S FIRST, since it is what every other record hangs from — and it stands beside
	// the mirror rather than in it, so the listing above cannot carry it.
	if e, ok, err := entity.As(store, entity.SystemPerms).Get(entity.PermsRef(entity.RefAt())); err == nil && ok {
		if entity.Check(store, who, entity.Read, entity.RefAt(), "reading its record") == nil {
			out = append(out, permsRecordOf(entity.RefAt(), e.Payload))
		}
	}
	for _, e := range ents {
		ref, err := entity.ParseAddr(e.Ref.Name())
		if err != nil {
			continue // a record keyed by something that is not an address is nobody's to see
		}
		if entity.Check(store, who, entity.Read, ref, "reading its record") != nil {
			continue
		}
		out = append(out, permsRecordOf(ref, e.Payload))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At < out[j].At })
	writeOut(w, r, http.StatusOK, out)
}

// putPerms takes a place and sets what it holds out. The requester must hold `owner` at the
// node already: this is a place being taken by whoever may take it, never a way to take one
// from its owner — and a record already somebody else's refuses the edit the same way.
func (s *Server) putPerms(w http.ResponseWriter, r *http.Request) {
	var body api.PermsEdit
	if err := codec.Read(r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ref, err := addressOrRoot(body.At)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	who := principalOf(r)
	if who == "" {
		http.Error(w, "a place is taken by somebody: set `user:` in the CLI's config, or --as", http.StatusBadRequest)
		return
	}
	// What the edit would hand down is read before the place is taken, so a refused one takes
	// nothing.
	var childLevels entity.Levels
	if body.ChildGrants != nil && ir.Uncomment(body.ChildGrants).Type != ir.NullType {
		var perr error
		if childLevels, _, perr = entity.ParseLevels(entity.Obj{entity.ChildGrantsField: body.ChildGrants}.Payload(), entity.ChildGrantsField); perr != nil {
			http.Error(w, perr.Error(), http.StatusBadRequest)
			return
		}
		if childLevels == nil {
			childLevels = entity.Levels{}
		}
		if err := entity.CheckChildGrants(childLevels); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	store := s.scopedStore(r)
	if refused(w, entity.CheckTake(store, who, ref, "setting its record")) {
		return
	}
	if err := entity.Claim(store, ref, who); refused(w, err) {
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	// Taking the place may have found a record standing that is somebody else's; the check
	// above passed on co-ownership, so they are a co-owner of it and may edit it. Owner
	// records never move: what the edit touches is what the node holds out.
	if body.ChildGrants != nil {
		if err := entity.SetChildGrants(store, ref, childLevels); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	}
	if body.Grants != nil {
		gs, err := grantsAt(ref, body.Grants)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := entity.SetGrants(store, ref, gs); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	}
	if body.Grant != nil {
		levels, _, err := entity.ParseLevels(entity.Obj{"grant": body.Grant}.Payload(), "grant")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(levels) == 0 {
			http.Error(w, "a grant holds out a level: read, read-write, "+entity.ChildOwnerKey+" or control", http.StatusBadRequest)
			return
		}
		for _, g := range entity.GrantsOf(ref.Segs(), body.Below, levels) {
			if err := entity.AddGrant(store, ref, g); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		}
	}
	if body.Revoke != nil {
		levels, _, err := entity.ParseLevels(entity.Obj{"revoke": body.Revoke}.Payload(), "revoke")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(levels) == 0 {
			http.Error(w, "a revoke names grantees by level: {read: [who]}", http.StatusBadRequest)
			return
		}
		if err := entity.Revoke(store, ref, levels); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	}
	s.answerPerms(w, r, ref)
}

// grantsAt reads a `--grants` list as the grants of the record at ref: what an owner sets on
// their node's record (putPerms), and what a creator gives the node they create (putEntity) —
// one reading, so a creator may say exactly what an owner may. `[]` is a list holding nothing,
// never the absence that would mean the default.
func grantsAt(ref entity.Ref, list entity.Payload) ([]entity.Grant, error) {
	gs, err := entity.ParseGrants(entity.SegsOf(ref), entity.Obj{entity.GrantsField: list}.Payload())
	if err != nil {
		return nil, err
	}
	if gs == nil {
		gs = []entity.Grant{}
	}
	return gs, nil
}

// answerPerms writes a node's record back, read as the system since the mirror is not the
// requester's to read; the caller has established that the requester owns the node.
//
// THROUGH THE SCOPE THE EDIT WENT THROUGH. A scope's mirror is its own, layered as the store is,
// so a record written in a scope stands in the overlay — and reading it back from baseline
// answered 404 for a record that had just been written, or worse, baseline's older one.
func (s *Server) answerPerms(w http.ResponseWriter, r *http.Request, ref entity.Ref) {
	rec, ok, err := entity.As(s.scopedStore(r), entity.SystemPerms).Get(entity.PermsRef(ref))
	if unreadable(w, r, err) {
		return
	}
	if !ok {
		codec.HTTPError(w, r, http.StatusNotFound, fmt.Sprintf("%s has no record of its own: it is "+
			"owned by whoever owns the node above it, and holds out what that node does", ref))
		return
	}
	writeOut(w, r, http.StatusOK, permsRecordOf(ref, rec.Payload))
}

// permsRecordOf is a record as the surface shows it. The grants are spelled for the node they
// are on — a line about the node itself says no `at` — whatever spelling the store holds, so
// a record written before that was the spelling reads the same as one written after; a
// grants field that will not parse is shown as it is, since what is wrong with it is the
// thing to see.
func permsRecordOf(ref entity.Ref, payload entity.Payload) api.PermsRecord {
	grants := entity.Get(payload, entity.GrantsField)
	if gs, err := entity.ParseGrants(entity.SegsOf(ref), payload); err == nil && grants != nil {
		grants = entity.GrantsPayload(ref.Segs(), gs)
	}
	return api.PermsRecord{
		At: ref.String(), Owner: entity.Str(payload, entity.OwnerField),
		Grants: grants, ChildGrants: entity.Get(payload, entity.ChildGrantsField),
	}
}

// readableAt is the check a listing or a watch AT a path makes before reading beneath it: the
// path itself must be the reader's to read, as it would be for a Get. A listing at a readable
// path then leaves out what may not be seen beneath it; a listing at a path that is not
// readable at all is refused, and says so, rather than answered empty. A selector naming no
// path reads at the root, which is everyone's.
func readableAt(store entity.Store, principal string, sel selector) error {
	prefix, _ := entity.LiteralPrefix(sel.at)
	if len(prefix) == 0 {
		return nil
	}
	return entity.CheckInto(store, principal, entity.RefAt(prefix...))
}

// refused answers a write the permission check turned away: 403, with the check's own words,
// which name who wanted what and the record that decided. It is the caller's answer and not
// the store's — nothing failed downstream and a retry changes nothing — so it is not the 502
// a store that could not be reached gets.
func refused(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, entity.ErrForbidden) {
		return false
	}
	http.Error(w, err.Error(), http.StatusForbidden)
	return true
}

// addressOrRoot is addressAt where the ROOT is a legal answer: the empty path names it, and the
// perms routes are where a caller says so — the top's own record is set like any other node's.
// The entity routes keep addressAt, since a write with no address is a write of the whole
// document and is a typo far more often than it is a request.
func addressOrRoot(at string) (entity.Ref, error) {
	if at == "" {
		return entity.RefAt(), nil
	}
	return addressAt(at)
}

// addressAt reads an address off the wire: one kinded path, at whatever depth, as the segments
// it stands at.
//
// PathSegs is the reader rather than a dot split, because the quoting is what makes the path a
// spelling at all — an id may hold a dot (`demo.pr."a.b"`), and splitting would make that entity
// two. It refuses a WILDCARD, which is right for every caller here: this is where something is
// read or written, and a `*` names no one place.
func addressAt(at string) (entity.Ref, error) {
	segs, err := entity.PathSegs(at)
	if err != nil {
		return entity.Ref{}, fmt.Errorf("address %q: %w", at, err)
	}
	ref, ok := entity.RefOfAny(segs)
	if !ok {
		return entity.Ref{}, fmt.Errorf("address %q does not name a place: a segment is a name, "+
			"and none of them may be empty", at)
	}
	return ref, nil
}

// conditions maps the wire's preconditions onto the store's. A condition that asks nothing
// is refused rather than silently dropped: sending one means intending a guard, and a guard
// that is quietly not applied is worse than a rejected request.
func conditions(cs []api.Condition) ([]entity.Require, error) {
	out := make([]entity.Require, 0, len(cs))
	for _, c := range cs {
		var at entity.Path
		if c.At != "" {
			ref, err := addressAt(c.At)
			if err != nil {
				return nil, fmt.Errorf("condition: %w", err)
			}
			at = ref.At()
		}
		switch {
		case c.Pattern != nil:
			out = append(out, entity.Require{At: at, Pattern: c.Pattern})
		case c.Exists != nil && *c.Exists:
			out = append(out, entity.Require{At: at, Pattern: entity.Present()})
		case c.Exists != nil:
			out = append(out, entity.Require{At: at, Absent: true})
		default:
			return nil, fmt.Errorf("condition asks nothing: set `exists` or `pattern`")
		}
	}
	return out, nil
}

// listDocket is the unified pending-gate view: engine (trigger) gates raised by a firing AND
// per-task gates (an agent blocked on write/shell/delegate). Both are published as
// `gate:question:<id>` records, and both are resolvable by id.
func (s *Server) listDocket(w http.ResponseWriter, r *http.Request) {
	// The docket is a slice of the store, not a walk of two in-memory registries. That is
	// what makes it survive a restart for work that outlived the daemon, and what lets it
	// say what each question is ABOUT rather than only what it is called: the record carries
	// the tool, the derived effects and the subject, which is the difference between a name
	// and something a person can answer.
	//
	// Absent keys stay absent, as they did when this compacted a map: a missing key is
	// visible, an empty one is camouflage. The record is written that way, so nothing here
	// has to strip.
	// A reader arriving is when a deadline is evaluated: the docket a person opens is the
	// docket as of now, and `⊤` is a person reading.
	out := make([]api.DocketRow, 0)
	ents, readErr := pendingQuestionsErr(s.scopedStore(r))
	if s.settleOverdueIn(s.asDocket(r), ents) {
		ents, readErr = pendingQuestionsErr(s.scopedStore(r))
	}
	// WHAT A RESOLVER SERVES FOR YOU is its to answer, so the docket leaves it out; `?served`
	// puts it back, saying which resolver serves it (9ce3bva0, stage 5).
	withServed := r.URL.Query().Get("served") == "true" || r.URL.Query().Get("all") == "true"
	// THE QUESTIONS PUT TO YOU, with `?waiting=me`: what waits on the caller rather than every
	// pending ask they may read, which is the whole docket (`viff question` against `--all`).
	waiting := r.URL.Query().Get("waiting") == "me"
	for _, ent := range ents {
		if waiting && !waitsOn(s.scopedStore(r), principalOf(r), ent.Payload) {
			continue
		}
		servedBy, err := s.servedFor(principalOf(r), ent.Payload)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if servedBy != "" && !withServed {
			continue
		}
		if mirror.TaskTo(ent.Payload) != "" {
			continue // words to a task, which asks no person
		}
		// The question as stored, nothing taken out: `status` and `posedAt` are on every pending
		// question, and a reader deciding by age reads `posedAt` here (the git iod's obsolete
		// sweep, which skipped every question while the docket left it out).
		row := api.DocketRow{AskRow: askRowAt(ent), ServedBy: servedBy}
		// where says which plane raised it, and is derived rather than stored: a question
		// from a task is a run's, one from anybody else is a firing's or a person's. Storing it
		// would be a second spelling of what `from` already says.
		row.Where = "engine"
		if row.From != nil && row.From.Task != "" && row.From.Principal == "" {
			row.Where = "task" // one a task raised for its owner is the owner's, and viffd waits on it
		}
		out = append(out, row)
	}
	// A FAILED READ IS NOT AN EMPTY LIST. List answers nil when the read did not happen, so
	// without this a store that could not be read renders as "nothing is installed" — and
	// `viff iod` answered `[]` on a viff instance holding three sources, which is the one shape an
	// operator acts on. Same guard /state has carried all along, for the same reason.
	if unreadable(w, r, readErr) {
		return
	}
	writeOut(w, r, http.StatusOK, out)
}

// waitsOn reports whether a question waits on who: its waitingOn names them as the answer line it
// was copied from would (entity.Names) — themselves, a whole kind, everyone, a place they may
// write — and it is not their own ask, which its asker answers only where they named themselves
// (askedBy). A line that cannot be read waits on nobody here, as the docket's other readers
// would take it.
func waitsOn(store entity.Store, who string, q entity.Payload) bool {
	names := entity.Strs(q, mirror.WaitingOnField)
	if s := entity.Str(q, mirror.WaitingOnField); s != "" {
		names = append(names, s)
	}
	if len(names) == 0 || askedBy(q, who) {
		return false
	}
	ok, err := entity.Names(store, names, entity.ReadWrite, who)
	return err == nil && ok
}

// ownerOf says which task holds a question, empty for a firing's gate.
//
// The RECORD is asked first, and it is the only source that answers while the runner holding
// the work is down. The alternatives all interrogate the fleet — is this id a task, does
// any snapshot hold this gate — so an unreachable runner made every question on it look like
// a question about nothing, and the operator was sent hunting a typo for a gate that was open
// and waiting. Which is the one case where retrying is exactly right.
//
// The fallbacks remain for a question this viff instance never published: the id's own prefix (a
// runtime gate is `<task-id>~dN`), then a sweep of the snapshots for an executor-raised
// gate, whose id carries no owner by construction.
func (s *Server) ownerOf(store entity.Store, questionID string) string {
	if e, ok, err := store.Get(mirror.QuestionRef(questionID)); err == nil && ok {
		// A person's ask is viffd's to wait on, whoever raised it: one a task raised for its
		// owner names the task beside the owner, and its answer goes to viffd's wait.
		if p := mirror.TaskFrom(e.Payload); p != "" && mirror.PrincipalFrom(e.Payload) == "" {
			return p
		}
		// The record exists and names no task: a firing raised it, and the registry is
		// where it lives. Answering that is not a fleet question at all.
		return ""
	}
	owner := questionID
	if i := strings.Index(owner, task.GateSep); i >= 0 {
		owner = owner[:i]
	}
	if s.isTask(owner) {
		return owner
	}
	return ""
}

// pendingQuestions selects the open questions: the docket, as a slice of the store.
//
// One selector, because `viff question --all` and `viff status` must name the same set. They did not
// before — status counted the engine registry, which never held a task's questions and
// holds nothing at all after a restart, so it could report no gates beside a docket listing
// several.
func pendingQuestions(store entity.Store) []entity.Entity {
	out, _ := pendingQuestionsErr(store)
	return out
}

// pendingQuestionsErr is the same read, reporting the error IT failed with — see entity.ListErr.
func pendingQuestionsErr(store entity.Store) ([]entity.Entity, error) {
	var out []entity.Entity
	// At the questions subtree. This is on the READINESS path (`/status` reports the count),
	// and a List(pred) is a Match on the root — so a probe every five seconds read the entire
	// viff to count what was pending.
	ents, err := entity.BelowErr(store, mirror.IsQuestion, 1,
		entity.ViffRoot, mirror.AskSystem)
	if err != nil {
		return nil, err
	}
	for _, ent := range ents {
		if p := entity.ToObj(ent.Payload); p != nil && p["status"] == mirror.QuestionPending {
			out = append(out, ent)
		}
	}
	return out, nil
}

func (s *Server) answerAsk(w http.ResponseWriter, r *http.Request) {
	var body api.Resolve
	if err := codec.Read(r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !pathID(w, r, &body.ID) {
		return
	}
	s.answerQuestion(w, r, body, "", s.scopedStore(r))
}

// pathID puts the ask the path names into a body's id, and refuses a body naming another: the path
// is which ask a request is about.
func pathID(w http.ResponseWriter, r *http.Request, id *string) bool {
	path := r.PathValue("id")
	if *id != "" && *id != path {
		http.Error(w, fmt.Sprintf("the path names ask %s and the body %s", path, *id), http.StatusBadRequest)
		return false
	}
	*id = path
	return true
}

// getAsk is one ask, read as its record is (getEntity): what the caller may not read is refused,
// and what does not stand is 404.
func (s *Server) getAsk(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	q.Set("at", mirror.AskRef(r.PathValue("id")).KPath())
	r.URL.RawQuery = q.Encode()
	s.getEntity(w, r)
}

// listAsks is GET /asks, as each side reads the asks. Bare, the caller's own, whatever became of
// them (`viff ask`); `?waiting=me`, the questions waiting on them (`viff question`); `?all=true`,
// every pending ask they may read, the docket (`viff question --all`). `?ask=<id or name>` keeps
// only the caller's own that one names, by its id or the name it was asked under, so reading one
// back (`viff-ask-get`) costs that ask, not every ask they have.
func (s *Server) listAsks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	waiting, all, named, raisedBy := q.Get("waiting"), q.Get("all") == "true", q.Get("ask"), q.Get("task")
	switch {
	case raisedBy != "" && (waiting != "" || all || named != ""):
		http.Error(w, "task lists the asks one task raised, and goes with none of waiting, all or ask", http.StatusBadRequest)
		return
	case raisedBy != "":
		s.listRaisedBy(w, r, raisedBy)
		return
	case named != "" && (waiting != "" || all):
		http.Error(w, "ask names one of the caller's own asks, and goes with neither waiting nor all", http.StatusBadRequest)
		return
	case waiting != "" && waiting != "me":
		http.Error(w, "waiting names whom the questions wait on, and only `me` is asked for", http.StatusBadRequest)
		return
	case waiting != "" && all:
		http.Error(w, "waiting=me and all=true are two listings; ask for one", http.StatusBadRequest)
		return
	case waiting != "" || all:
		s.listDocket(w, r)
		return
	}
	who := principalOf(r)
	ents, err := entity.BelowErr(s.scopedStore(r), mirror.IsAsk, 1, entity.ViffRoot, mirror.AskSystem)
	if unreadable(w, r, err) {
		return
	}
	out := make([]api.AskRow, 0)
	for _, e := range ents {
		if mirror.PrincipalFrom(e.Payload) != who {
			continue
		}
		if named != "" && e.Ref.Name() != named && entity.Str(e.Payload, "name") != named {
			continue
		}
		out = append(out, askRowAt(e))
	}
	writeOut(w, r, http.StatusOK, out)
}

// listRaisedBy is GET /asks?task=<id>: every ask the task raised (`from.task`), whatever became of
// it and whoever it is for, oldest first by when it was posed — what reads a task's question by
// the task, rather than by an id nobody knows ahead of the run that asks it (the GitHub io's
// `asksOf`). Only what the caller may read.
func (s *Server) listRaisedBy(w http.ResponseWriter, r *http.Request, taskID string) {
	ents, err := entity.BelowErr(s.scopedStore(r), mirror.IsAsk, 1, entity.ViffRoot, mirror.AskSystem)
	if unreadable(w, r, err) {
		return
	}
	var raised []entity.Entity
	for _, e := range ents {
		if mirror.TaskFrom(e.Payload) == taskID {
			raised = append(raised, e)
		}
	}
	slices.SortStableFunc(raised, func(a, b entity.Entity) int {
		return strings.Compare(entity.Str(a.Payload, "posedAt"), entity.Str(b.Payload, "posedAt"))
	})
	out := make([]api.AskRow, 0, len(raised))
	for _, e := range raised {
		out = append(out, askRowAt(e))
	}
	writeOut(w, r, http.StatusOK, out)
}

// sayOnAsk records what somebody said ABOUT a question, answering nothing.
//
// Admitted to whoever may READ the question, which is wider than who may answer it on purpose: the
// person who cannot decide this is often the one who knows why it is waiting, and a docket that
// took words only from its answerers would lose them. The words are written by viffd, as the
// docket, so a reader who holds no write on the question can still leave a line on it — and cannot
// write anything else there.
func (s *Server) sayOnAsk(w http.ResponseWriter, r *http.Request) {
	var body api.GateSay
	if err := codec.Read(r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !pathID(w, r, &body.ID) {
		return
	}
	if strings.TrimSpace(body.Say) == "" {
		http.Error(w, "say is required: a say with no words is nothing said", http.StatusBadRequest)
		return
	}
	store := s.scopedStore(r)
	var ok bool
	if body.By, ok = actor(w, store, body.By); !ok {
		return
	}
	// Read as the sayer, which is the permission check: a question they cannot see is one they
	// cannot leave a line on, and the refusal is the store's own words.
	if _, found, err := store.Get(mirror.QuestionRef(body.ID)); err != nil {
		codec.HTTPError(w, r, http.StatusForbidden, err.Error())
		return
	} else if !found {
		http.Error(w, "no question "+body.ID+" stands", http.StatusNotFound)
		return
	}
	mirror.SayOn(s.asDocket(r), body.ID, body.By, body.Say)
	w.WriteHeader(http.StatusNoContent)
}

// posed reads a question, and says whether it is POSED: its own perms record stands, which says
// who may answer it, and so does the question, which says what may be chosen and how many it
// takes. Until both do, an answer is checked against the docket's row — every person — and
// tallied with the default two options at one apiece, so a stranger's single ballot settles a
// gate that named five people and needed three of them. The record is written first
// (mirror.PostQuestion), so this asks the record and then the question, and waits a moment for a
// question somebody is known to have raised: the gap is two writes wide, and whoever answers
// inside it is better served by a wait than by a refusal to retry.
//
// WHAT THE RECORD SAYS, not what a registry says about it. Who raised a question and how — the
// engine's registry, a hosted task's own, a worker's frame — decides nothing here: every one of
// them poses through the mirror, and a question none of them has finished posing is not
// answerable, whatever it would have restricted.
//
// raised is whether anybody is known to be asking it, so that an id nobody raised is told so at
// once rather than after the wait.
func (s *Server) posed(store entity.Store, id string, raised func() bool) (q entity.Entity, posed bool, err error) {
	ref := mirror.QuestionRef(id)
	// AND IT STANDS PENDING, where somebody is waiting on it. A question asked again under the
	// id it had — one withdrawn and asked again, or a poser posting over its own id — has a
	// record standing from the asking before until this one lands: settled, with that asking's
	// options. Answered against those, one ballot releases a waiter this asking says needs
	// three. A settled question nobody is waiting on is simply answered already, and is told so
	// below.
	read := func() (entity.Entity, bool, error) {
		if ok, err := entity.Recorded(store, ref); err != nil || !ok {
			return entity.Entity{}, false, err
		}
		q, ok, err := store.Get(ref)
		if err != nil || !ok {
			return q, false, err
		}
		if entity.Str(q.Payload, "status") != mirror.QuestionPending && raised() {
			return q, false, nil
		}
		return q, true, nil
	}
	if q, posed, err = read(); err != nil || posed || !raised() {
		return q, posed, err
	}
	deadline := time.Now().Add(2 * time.Second)
	for !posed && err == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		q, posed, err = read()
	}
	return q, posed, err
}

// answerQuestion is the ONE answering path. Both routes reach it — `/asks/{id}/answer`, which
// finds the owner from the id, and `/tasks/{id}/resolve`, which is told it — because the
// two differ in how the question is addressed and in nothing else. Having had two
// implementations is how `decisionId`/`proceed` drifted from `id`/`approve` unnoticed, and an
// answer's attribution and its record are exactly the things that must not drift.
//
// taskID is the task the answer is addressed to, empty when the caller did not say and the
// id must be read for it.
//
// store is the view the answerer acts through: the request's principal, or a resolver answering
// for a party it serves (answeringFor), which then answers as that party. Whether they may answer
// is asked of the store BEFORE the answer is delivered, since the record is written only
// afterwards and a refusal then would be an answer that reached the work with no record of it.
// The answer is theirs to give when they co-own the question — the task's owner, or the
// charter's — or hold `read-write` on it.
func (s *Server) answerQuestion(w http.ResponseWriter, r *http.Request, body api.Resolve, taskID string, store entity.Store) {
	if body.ID == "" {
		http.Error(w, "id is required: an answer names the question it answers", http.StatusBadRequest)
		return
	}
	// Attribution is required, not defaulted: a default is a name on the record that belongs to
	// nobody, and an answer is a durable entry on the question, so an unattributable one is a
	// permanent unattributable one. A decision is an act; acts have actors.
	//
	// AND THE ACTOR IS WHOEVER THE REQUEST IS MADE AS — the person, or the resolver a verdict
	// came through — which is who the check below admits (actor).
	var ok bool
	if body.By, ok = actor(w, store, body.By); !ok {
		return
	}
	if body.Choice == "" {
		http.Error(w, "choice is required: an answer names the option it chooses", http.StatusBadRequest)
		return
	}
	res := task.Choose(body.Choice, body.By)
	res.Steer = body.Say
	res.Edit = body.Edit
	// How the answerer was authenticated, from the door (auth.go): what a ballot guarantees is
	// no more than the name on it, so it says how that name was known — and through which io,
	// where a trusted io relayed them (iod.go).
	res.Authenticated = authenticatedBy(r)
	res.Via = relayedBy(r)

	// THE SCOPE'S OWN, first. The awaiter is delivered to out-of-band and the record is written
	// through `store` afterwards, and the two are in different scopes the moment a question is
	// answered from a scope that did not pose it: delivered to baseline's awaiter, recorded as
	// answered in the overlay, baseline's record still pending. A scope owns what it creates
	// (owns.go), so that answer is refused naming whose the question is.
	holder, found, err := s.questionScope(body.ID, r.URL.Query().Get("scope"))
	if !s.ownHere(w, r, "question "+body.ID, holder, found, err) {
		return
	}
	// NOT UNTIL IT IS POSED (posed): a question is answered against its own record and its own
	// options, and one that has neither yet is not answered against the docket's row and the
	// default two.
	// Whether anybody is WAITING on this id now: the engine's registry, or a task holding it as
	// a pending gate. Not whether the id looks like a task's — every id on the task route does,
	// and a question nobody raised would be waited for and then called "still being posed".
	raised := func() bool {
		for _, p := range s.Reg.Pending() {
			if p.Question.ID == mirror.RunnerID(body.ID) {
				return true
			}
		}
		return s.taskHoldsGate(body.ID)
	}
	q, found, err := s.posed(store, body.ID, raised)
	if unreadable(w, r, err) {
		return
	}
	// SETTLED WITH NO DECISION: orphaned by its run's end, withdrawn by its task, or held by a
	// suspension until it is asked again. Nothing waits on an answer to it, and none is taken —
	// said as what it is, which is neither "no such question" nor somebody else's answer.
	if entity.Str(q.Payload, "status") == mirror.QuestionOrphaned {
		http.Error(w, settledWithoutAnswer(body.ID, q.Payload), http.StatusConflict)
		return
	}
	// ASKED BY AN EARLIER RUN, while its task is on a later one: the run that would hear an answer
	// to it is not the one running, and the live run's question of the same number is a record of
	// its own (signadot/viff#22). Refused, and the record left standing for its run's end.
	if earlier, ok := s.earlierRun(holder, body.ID, q.Payload); ok {
		http.Error(w, earlier, http.StatusConflict)
		return
	}
	if !found {
		if !raised() {
			http.Error(w, "no such question", http.StatusNotFound)
			return
		}
		http.Error(w, "question "+body.ID+" is still being posed: it was raised a moment ago, and "+
			"who may answer it and how many it takes are not written down yet — ask again",
			http.StatusServiceUnavailable)
		return
	}
	// A RESOLVER ANSWERS FOR A PARTY (9ce3bva0, stage 4): made as a resolver with a match, the
	// answer is the party's — whoever it serves the ask for, as they granted it — and is held
	// from here on to everything that party's own answer would be. The ballot names both.
	if party, acting, err := s.answeringFor(entity.PrincipalOf(store), q.Payload, body.For); err != nil {
		http.Error(w, fmt.Sprintf("%s: %v", body.ID, err), http.StatusForbidden)
		return
	} else if acting {
		res.Via = body.By
		body.By, res.By = party, party
		// The party authenticated nothing: the resolver answered for them, and `via` says so.
		res.Authenticated = ""
		// And made on their authority from here: the ballot and the answer are the party's, so
		// what the resolver may not write — it reads the ask, and no more — they may.
		store = entity.As(store, party)
	} else if body.For != "" {
		http.Error(w, "`for` names whom a resolver answers for, and this answer is not made as one", http.StatusBadRequest)
		return
	} else if !body.Force {
		// THE PARTY CHOSE ITS RESOLVER (9ce3bva0, stage 5): answering as yourself what one
		// serves for you is said, and done only when you say so.
		if by, err := s.servedFor(body.By, q.Payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		} else if by != "" {
			http.Error(w, fmt.Sprintf("%s answers %s for you; answer with force (--force) to answer "+
				"it yourself", by, body.ID), http.StatusConflict)
			return
		}
	}
	if refused(w, entity.Check(store, body.By, entity.ReadWrite, mirror.QuestionRef(body.ID), "answering it")) {
		return
	}
	// AN ANSWER IS TO THE ASK AS IT STANDS. One naming an earlier edit of a person's ask consented
	// to words no longer asked; one naming none answers the edit standing now. The registry
	// checks again at delivery, which is where the race with an edit is closed (Registry.Deliver).
	if current := mirror.EditOf(q.Payload); current != 0 {
		if res.Edit != 0 && res.Edit != current {
			http.Error(w, fmt.Sprintf("ask %s was asked again: you answered edit %d, and it now stands at edit %d (%s); read it and answer again",
				body.ID, res.Edit, current, entity.Str(q.Payload, "pose")), http.StatusConflict)
			return
		}
		res.Edit = current
	}
	// AN ASK IS ANSWERED BY WHOM IT ASKS. A person's ask is its asker's record, so the asker holds
	// it at owner and would pass the check above; answering it is still not theirs, unless they
	// named themselves among whom it asks.
	if askedBy(q.Payload, body.By) {
		http.Error(w, fmt.Sprintf("%s asked %s, and an ask is answered by whom it asks, not by its asker",
			body.By, body.ID), http.StatusForbidden)
		return
	}
	// NOBODY ANSWERS AN ASK ABOUT SOMETHING THEY CANNOT READ (9ce3bva0, D3), asked again here and
	// not only when it was posed: the subject's reading may have narrowed since.
	if err := mirror.CheckAudience(store, entity.Str(q.Payload, "subject"), []string{body.By}); err != nil {
		http.Error(w, fmt.Sprintf("%s: %v", body.ID, err), http.StatusForbidden)
		return
	}
	// The options are the RECORD's, and a choice that is not one of them is refused before
	// anything is delivered or recorded: a ballot for an option nobody offered is not dissent,
	// it is a typo, and the refusal lists what could have been chosen.
	opts := mirror.OptionsOf(q.Payload)
	need, isOption := task.Need(opts, body.Choice)
	if !isOption {
		http.Error(w, fmt.Sprintf("%q is not an option here; the options are %s",
			body.Choice, strings.Join(task.OptionIDs(opts), ", ")), http.StatusBadRequest)
		return
	}
	owner := taskID
	if owner == "" {
		owner = s.ownerOf(store, body.ID)
	}

	// A threshold above one is a TALLY. The ballot is recorded and the question stays open
	// until the choice has as many as it needs; only the ballot that reaches the threshold
	// goes on to settle, and that one is written by the settle itself, so the record never
	// shows a threshold reached without saying so. Counted forward from the read for the
	// common case, then read back after the write for the race two ballots landing at once
	// would otherwise lose (see mirror.CastBallot).
	if need > 1 && entity.Str(q.Payload, "status") == mirror.QuestionPending {
		count := mirror.Tally(q.Payload)[body.Choice]
		if entity.Str(entity.Get(entity.Get(q.Payload, "ballots"), body.By), "choice") != body.Choice {
			count++ // this ballot is new, or changes its answerer's mind
		}
		if count < need {
			count, err = mirror.CastBallot(store, body.ID, res)
			if unreadable(w, r, err) {
				return
			}
			if count < need {
				writeOut(w, r, http.StatusAccepted, api.Recorded{Count: count, Need: need, Choice: body.Choice})
				return
			}
		}
	}

	err = s.settle(store, body.ID, res, owner)
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// The answer took the question and nobody heard it: recorded, as a ballot short of its
	// threshold is, and said so, since it is delivered when the question is asked again.
	var unheard *unheardErr
	if errors.As(err, &unheard) {
		writeOut(w, r, http.StatusAccepted, api.Recorded{Choice: res.Chosen(), Note: unheard.Error()})
		return
	}

	// Nothing took the answer, and WHY is three different facts. Two of them used to be one
	// 404 and the third had no way to be said at all.
	//
	// The runner could not be reached. Nothing is known about the question — it may be open
	// and waiting — so this is not an answer about the question at all, and calling it "no
	// such question" sent the operator hunting a typo for a runner that was simply down.
	if errors.Is(err, task.ErrUnreachable) {
		http.Error(w, "the runner holding this question could not be reached: "+err.Error(),
			http.StatusBadGateway)
		return
	}
	if errors.Is(err, task.ErrUnsupported) {
		http.Error(w, "the runner does not support answering a task's questions", http.StatusNotImplemented)
		return
	}
	if errors.Is(err, task.ErrStaleEdit) {
		http.Error(w, fmt.Sprintf("ask %s was asked again while you answered: read it and answer again", body.ID),
			http.StatusConflict)
		return
	}
	// Somebody was here first. The loser is recorded rather than dropped: two people at a
	// docket answering at once is normal, and a docket that keeps only the winner cannot
	// show that the question was contested.
	won, settled, readErr := mirror.SettledBy(store, body.ID)
	// Not folded into "nobody was here first": telling an answerer they won a race that could
	// not be read is the one answer there is no recovering from.
	if unreadable(w, r, readErr) {
		return
	}
	if settled || errors.Is(err, task.ErrAlreadyAnswered) {
		// Not stale if it COUNTED: two ballots that reached a threshold together both tried
		// to settle, one did, and the other's ballot is on the record under the outcome it
		// chose. That answerer decided the same thing the question settled on, and telling
		// them they lost a race would report a decision they were part of as one they missed.
		if mirror.Counted(store, body.ID, res) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// Settled by its claim before its answer was heard: the claim says whose (settle).
		var settling *settlingErr
		if won == "" && errors.As(err, &settling) && settling.By != "" {
			won = settling.By
		}
		if won == "" {
			won = "an earlier answer"
		}
		mirror.StaleAnswer(store, body.ID, res)
		http.Error(w, "already answered by "+won+"; your answer was recorded as stale", http.StatusConflict)
		return
	}
	http.Error(w, "no such question", http.StatusNotFound)
}

// The openings of answerQuestion's refusals, fixed so a client tells them apart by them as well as
// by status: "no such question" (404), "already answered by " (409), and these two (409).
const (
	settledWithoutAnswerSays = "settled without an answer: "
	askedByEarlierRunSays    = "asked by an earlier run: "
)

// settledWithoutAnswer is the refusal of an answer to a question that settled with no decision:
// its status, whether a suspension holds it, and why it settled, where its record says.
func settledWithoutAnswer(id string, q entity.Payload) string {
	says := settledWithoutAnswerSays + "question " + id + " is " + entity.Str(q, "status")
	if held, _ := entity.ToObj(q)[mirror.SuspendedField].(bool); held {
		says += ", held by a suspension"
	}
	if why := entity.Str(q, "why"); why != "" {
		says += ": " + why
	}
	return says
}

// earlierRun is the refusal of an answer to a pending question its task's earlier run asked, while
// the task's record, in the question's scope, stands at a later run; false where the question
// names no run (an old-shape record, answered as before), its task's record names none, or they
// are the same run.
func (s *Server) earlierRun(scope, id string, q entity.Payload) (string, bool) {
	if entity.Str(q, "status") != mirror.QuestionPending {
		return "", false
	}
	asked, taskID := mirror.RunFrom(q), mirror.TaskFrom(q)
	if asked == 0 || taskID == "" {
		return "", false
	}
	e, ok, err := s.storeForScope(scope).Get(mirror.Ref(taskID))
	if err != nil || !ok {
		return "", false
	}
	now := mirror.OccurrenceOf(e.Payload)
	if now == 0 || now == asked {
		return "", false
	}
	return fmt.Sprintf("%squestion %s was asked by run %d of %s, which is now on run %d; it stays pending until that run ends",
		askedByEarlierRunSays, id, asked, taskID, now), true
}

// settle delivers a resolution to whatever is waiting on a question and records it. It is the
// one place a question SETTLES, whoever decided: a person or a resolver through
// answerQuestion, or the clock through settleByDeadline. owner is the task holding the
// question, empty for a firing's gate, which the engine's registry answers here.
//
// THE CLAIM IS THE ANSWER. A question is settled by the first resolution written on its record
// as `followed` (consequence.go), and by nothing else: what follows it runs as whoever asked
// before the answer reaches them, and the delivery is of that resolution, now or, where it
// fails, when the question is posed again (finishSettle). Two answers landing together both
// come here; the one whose claim fails delivers nothing, runs nothing, and is told another
// answer is settling the question, so the record, what ran and what the asker hears are one
// resolution's. The same answer again, by the same hand, is that resolution's own retry.
func (s *Server) settle(store entity.Store, id string, res task.Resolution, owner string) error {
	// NOT CLAIMED WHERE NOBODY WAITS. A claim is an answer, and a question withdrawn from the
	// registry, or settled already, has nobody for one to go to: refused as the delivery would
	// refuse it, and the record untouched. A task's question is asked of the task, which says.
	if owner == "" && s.Reg.WaiterCount(id) == 0 {
		// A question still pending under a claim, its waiter gone, has its answer: the claim's,
		// said as a task's question says it (unheardErr), and delivered when it is posed again.
		standing, ok, err := standingClaim(store, id)
		if err != nil {
			return err
		}
		if !ok || !standing.pending || standing.By == "" {
			return task.ErrNoSuchDecision
		}
		if standing.of(res) {
			return &unheardErr{task.ErrNoSuchDecision}
		}
		return &settlingErr{By: standing.By}
	}
	claimed, standing, err := s.consequence(store, id, res)
	if err != nil {
		return err
	}
	if !claimed {
		// Another answer is settling it. Its delivery is tried again here where it failed, since
		// whoever answered again is whoever would have, and the same answer by the same hand is
		// that delivery's own result. A claim with no note is its settle between the claim and
		// the delivery, whose delivery is not this one's to race.
		var err error
		if standing.pending && standing.undelivered {
			err = s.finishSettle(entity.As(store, entity.SystemDocket), id, owner)
		}
		if standing.of(res) {
			return err
		}
		return &settlingErr{By: standing.By}
	}
	return s.deliver(store, id, res, owner, false)
}

// unheardErr is a claim that stands with nobody waiting to hear it: the answer is the question's,
// and is delivered when the question is asked again (finishSettle).
type unheardErr struct{ err error }

func (e *unheardErr) Error() string {
	return "the answer stands, and nothing waits on the question now: it is delivered when the question is asked again (" + e.err.Error() + ")"
}
func (e *unheardErr) Unwrap() error { return e.err }

// settlingErr is a settle refused because another resolution claimed the question first: an
// answer already, by whom.
type settlingErr struct{ By string }

func (e *settlingErr) Error() string {
	by := e.By
	if by == "" {
		by = "an earlier answer"
	}
	return "another answer, by " + by + ", is settling it"
}
func (e *settlingErr) Unwrap() error { return task.ErrAlreadyAnswered }

// deliver hands a question's resolution to whatever waits on it and records the answer. A
// delivery that fails is said on the claim (undelivered) and tried again when the question is
// posed again; the record stays pending, which is the truth, and the claim stands, which is
// the answer. One that takes after a failure takes the note with it. The error is the
// delivery's, for the caller to say in its own terms.
func (s *Server) deliver(store entity.Store, id string, res task.Resolution, owner string, again bool) error {
	var err error
	if owner != "" {
		err = s.resolveTaskDecision(owner, id, res)
	} else {
		err = s.Reg.Deliver(id, res)
	}
	if err != nil {
		s.undelivered(store, id, err)
		if errors.Is(err, task.ErrNoSuchDecision) {
			// The claim stands and nobody heard: the waiter left between the check and the
			// claim, or the task's decision closed. Said as what it is, since "no such
			// question" would send the answerer looking for a typo in an answer that stands.
			return &unheardErr{err}
		}
		return err
	}
	mirror.AnswerQuestion(store, id, res)
	if again {
		s.delivered(store, id)
	}
	return nil
}

// finishSettle delivers the resolution a question's claim holds, where the question stands
// pending with a claim on it: a delivery that failed, or a crash between the claim and the
// delivery, left the answer decided and not heard. Called where the question is posed again,
// which is when something waits on it once more, and by a settle that found the claim standing.
// Nothing to finish is nil. store is the question's, a scope's question being recorded in its
// scope, and the answer is recorded through it: as the system where the one asking is not the
// claim's own answerer, since the answer is theirs and not whoever happened to post or answer
// next.
func (s *Server) finishSettle(store entity.Store, id, owner string) error {
	ent, ok, err := entity.As(store, entity.SystemDocket).Get(mirror.AskRef(id))
	if err != nil || !ok || entity.Str(ent.Payload, "status") != mirror.QuestionPending {
		return err
	}
	res, claimed := mirror.ClaimOf(ent.Payload)
	if !claimed {
		return nil
	}
	// What follows it first, as at the claim: the marks it writes keep it to once, so what ran
	// before a crash does not run again, and what did not yet runs now.
	s.followAsk(mirror.AskRef(id))
	return s.deliver(store, id, res, owner, true)
}

// armDeadline starts the clock on a question posed with a deadline: the instant is stamped on
// the record once (a stamp already standing wins, so a re-pose after a restart arms against
// the original instant rather than a fresh one), and a timer fires the settle at it.
//
// A timer rather than a sweep, because a deadline SETTLES: it releases a firing or a task
// loop that is blocked, and those do not read the docket. The docket read still settles an
// overdue question it finds (settleOverdueIn), for the daemon whose timer died with it.
func (s *Server) armDeadline(store entity.Store, id, within string) {
	d, err := time.ParseDuration(within)
	if err != nil || d < 0 {
		return // refused where the question was written; nothing to arm here
	}
	s.armAt(store, id, s.now().Add(d))
}

// armQuestion arms a posed question's clock: at the date it carries where the gate read one from
// its subject, and `within` from now otherwise.
//
// THE DATE IS READ AGAIN HERE. The firing resolved it before the question was written, and an
// edit landing in between is followed by the gate's watch before there is a record to move — so
// the move is refused, and the question would stand at the date it was fired with. Read at the
// arming, the subject's current date is the one stamped; an edit after this is the watch's.
func (s *Server) armQuestion(store entity.Store, q task.GateQuestion) {
	d := q.Deadline
	if d.At == "" {
		s.armDeadline(store, q.ID, d.Within)
		return
	}
	want, err := time.Parse(time.RFC3339Nano, d.At)
	if err != nil {
		return
	}
	if d.AtFrom != "" && q.Subject != "" {
		if ref, perr := entity.ParseAddr(q.Subject); perr == nil {
			if e, ok, gerr := store.Get(ref); gerr == nil && ok {
				if at, derr := asking.DateAt(e.Payload, d.AtFrom); derr == nil {
					want = at
				}
			}
		}
	}
	s.armAt(store, q.ID, want)
}

// armAt stamps want as the question's instant, unless one stands already, and sets a timer for
// whichever instant the record then holds.
func (s *Server) armAt(store entity.Store, id string, want time.Time) {
	at, err := mirror.StampDeadline(store, id, want)
	if err != nil {
		return
	}
	fires, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return
	}
	s.at(fires, func() { s.settleByDeadline(store, id) })
}

// armDeadlines re-arms, at startup, every pending question that carries a stamped deadline.
// A firing's question is orphaned by the reconcile and re-posed by the charter's replay,
// which arms it again through the ordinary path; a surviving task's question is re-posed by
// nobody, so it is armed from the record here.
//
// A docket that did not answer armed nothing, and says so (entity.IsUnread) so the phase asks
// again: a clock that is never set is a question that never settles.
func (s *Server) armDeadlines() error {
	if err := s.awaiting(phaseTasks, phaseCharter, phasePackages); err != nil {
		return err
	}
	ents, err := pendingQuestionsErr(s.Store)
	if err != nil {
		return entity.Unread(fmt.Errorf("the docket could not be read, so no deadline was armed: %w", err))
	}
	for _, ent := range ents {
		// A STAMPED instant is armed as it stands — a dated question's date, or a moved one —
		// and only a question armed nowhere yet starts its clock from `within` now.
		within, _, at := mirror.DeadlineOf(ent.Payload)
		if stamped, err := time.Parse(time.RFC3339Nano, at); err == nil {
			s.armAt(s.Store, ent.Ref.Name(), stamped)
		} else if within != "" {
			s.armDeadline(s.Store, ent.Ref.Name(), within)
		}
	}
	return nil
}

// moveDeadline is the engines' way to move a standing question's clock, when a gate reading its
// date from the subject sees the date edited: the record moves if the question is still pending,
// and a timer is set for the new instant.
func (s *Server) moveDeadline(scope, id string, at time.Time) error {
	store := s.storeForScope(scope)
	moved, err := mirror.MoveDeadline(store, id, at)
	if err != nil || !moved {
		return err
	}
	s.at(at, func() { s.settleByDeadline(store, id) })
	return nil
}

// settleByDeadline settles one question whose deadline has passed, on its default option, as
// `deadline`. A question already settled, or whose stamped instant is still ahead, is left
// alone — the timer that fired may be one an earlier arming set, and the record is what says
// whether the clock has run out.
func (s *Server) settleByDeadline(store entity.Store, id string) {
	e, ok, err := store.Get(mirror.QuestionRef(id))
	if err != nil || !ok || entity.Str(e.Payload, "status") != mirror.QuestionPending {
		return
	}
	_, dflt, at := mirror.DeadlineOf(e.Payload)
	fires, err := time.Parse(time.RFC3339Nano, at)
	if err != nil || s.now().Before(fires) {
		return
	}
	if dflt == "" {
		dflt = task.NoOption
	}
	res := task.Choose(dflt, task.ByDeadline)
	res.Note = "the deadline passed with no decision"
	// A settle nobody can take — the waiter is gone, the runner is down — is left for the
	// next timer or the next reader; the record still says pending, which is the truth.
	_ = s.settle(store, id, res, s.ownerOf(store, id))
}

// settleOverdueIn settles the questions in a docket read whose deadline has passed, and
// reports whether it settled any, so the reader can list what is true now rather than what
// was true a moment ago.
func (s *Server) settleOverdueIn(store entity.Store, pending []entity.Entity) bool {
	now := s.now()
	var any bool
	for _, ent := range pending {
		_, _, at := mirror.DeadlineOf(ent.Payload)
		if at == "" {
			continue
		}
		if fires, err := time.Parse(time.RFC3339Nano, at); err == nil && !now.Before(fires) {
			s.settleByDeadline(store, ent.Ref.Name())
			any = true
		}
	}
	return any
}

// reflect mirrors a task, filling in the provenance every call site shares rather than
// asking each to remember it.
func (s *Server) reflect(store entity.Store, id string, serial uint64, h task.Handle, m mirror.Meta) {
	m.Arm = func(id, within string) { s.armDeadline(store, id, within) }
	// A question the task poses, or poses again, takes an answer decided and not yet heard.
	m.Posed = func(qid string) { _ = s.finishSettle(store, qid, id) }
	// Its end retires what viff hosted of this run, by the serial host answered (0 for a spawn
	// refused before it hosted anything, whose end must leave whatever stands under its id).
	m.Ended = func() { s.retire(id, serial) }
	// The autonomy as it stands, where viff hosts the task: a slide changes it while it runs.
	m.AutonomyNow = func() task.Autonomy {
		if v, ok := s.hosted.Load(id); ok {
			return v.(hostedTask).autonomy
		}
		return nil
	}
	m.SlidBy = func() (by, mode string) {
		v, _ := s.slides.Load(id)
		slide, _ := v.([2]string)
		return slide[0], slide[1]
	}
	// Who the runner acts as, when it is one reached by url: a spawn and a resume both name
	// the runner entity, and the entity names the principal.
	if m.As == "" {
		m.As = runnerIdentity(store, m.RunnerName)
	}
	// Followed while this viff instance runs: the one that comes next follows it again (resume).
	m.Done = s.ctxOrBackground().Done()
	mirror.Reflect(store, id, h, m)
}

// ── resolvers: who answers ───────────────────────────────────────────────────

// addResolver installs a resolver at `mirror.resolvers.<name>`.
//
// A VERB rather than a raw write: installing one is where a new match is held to every place
// the resolver already answers for (answerConflict), and a raw write has nowhere to put that.
func (s *Server) addResolver(w http.ResponseWriter, r *http.Request) {
	// Read as a DOCUMENT first, so a field the decoder would drop can be named. `metod:`
	// decodes to nothing and installs a resolver that answers over no protocol, reporting
	// success — the same silence trigger.CheckFields exists to break.
	node, err := codec.ReadNode(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := resolver.CheckFields(node); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var res resolver.Resolver
	if err := codec.FromNode(node, &res); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := res.Check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ref := resolver.Ref(res.Name)
	method := entity.Obj{"driver": res.Method.Driver}
	if res.Method.URL != "" {
		method["url"] = res.Method.URL
	}
	body := entity.Obj{"name": res.Name, "method": method}
	if res.Match != nil {
		m := entity.Obj{}
		if !res.Match.About.IsEmpty() {
			about, err := res.Match.About.ToTonyIR()
			if err != nil {
				http.Error(w, "match.about: "+err.Error(), http.StatusBadRequest)
				return
			}
			m["about"] = about
		}
		if len(res.Match.Labels) > 0 {
			labels := entity.Obj{}
			for k, v := range res.Match.Labels {
				labels[k] = v
			}
			m["labels"] = labels
		}
		body["match"] = m
		// Installed again with a new match, it is held to what a grant is held to, at every
		// place it already answers for.
		ats, err := entity.AnswerGrantsOf(s.Store, entity.Via(resolver.Ref(res.Name)))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		for _, at := range ats {
			if err := s.answerConflict(s.scopedStore(r), res, at); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
		}
	}
	store := s.scopedStore(r)
	before, err := entity.ActsAs(store, ref)
	if unreadable(w, r, err) {
		return
	}
	_, stood, err := store.Get(ref)
	if unreadable(w, r, err) {
		return
	}
	if _, _, err := store.Write(entity.Write{At: ref.At(), Value: body.Payload()}); refused(w, err) {
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// A resolver answers as whoever its record says (actsAsInstaller).
	if err := actsAsInstaller(store, ref, principalOf(r), before); err != nil {
		s.takeBackOut(r, ref, stood)
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeOut(w, r, http.StatusCreated, resolver.Row{Resolver: res, At: ref.String()})
}

func (s *Server) listResolvers(w http.ResponseWriter, r *http.Request) {
	out := make([]resolver.Row, 0)
	resolvers, bad, readErr := readRegistrations[resolver.Resolver](s.scopedStore(r), resolver.System, resolver.IsResolver)
	for _, res := range resolvers {
		out = append(out, resolver.Row{Resolver: res, At: resolver.Ref(res.Name).String()})
	}
	for _, b := range bad {
		out = append(out, resolver.Row{Resolver: resolver.Resolver{Name: b.Ref.Name()}, At: b.Ref.String(), Unreadable: b.Err.Error()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	// A FAILED READ IS NOT AN EMPTY LIST. List answers nil when the read did not happen, so
	// without this a store that could not be read renders as "nothing is installed" — and
	// `viff iod` answered `[]` on a viff instance holding three sources, which is the one shape an
	// operator acts on. Same guard /state has carried all along, for the same reason.
	if unreadable(w, r, readErr) {
		return
	}
	writeOut(w, r, http.StatusOK, out)
}

func (s *Server) getResolver(w http.ResponseWriter, r *http.Request) {
	ref := resolver.Ref(r.PathValue("name"))
	e, ok, err := s.scopedStore(r).Get(ref)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	var out resolver.Resolver
	if err := codec.FromNode(e.Payload, &out); err != nil {
		http.Error(w, fmt.Sprintf("resolver %s is stored in a shape this viff instance can't read: %v", ref, err), http.StatusInternalServerError)
		return
	}
	writeOut(w, r, http.StatusOK, out)
}

// grantResolver lets a resolver answer for the caller, or for a place the caller owns: an `answer`
// grant naming it, at `viff.for.<caller>` or at the place (entity.Answer). revokeResolver takes
// it back.
//
// A PERSON'S NODE IS MADE FOR THEM. Viff's half holds nothing out, so nobody can take
// `viff.for.<anyone>`; the first grant a person makes creates theirs, owned by them, and from
// then on it is theirs as any place is, `viff perms` included.
func (s *Server) grantResolver(w http.ResponseWriter, r *http.Request) {
	s.answerFor(w, r, true)
}

func (s *Server) revokeResolver(w http.ResponseWriter, r *http.Request) {
	s.answerFor(w, r, false)
}

func (s *Server) answerFor(w http.ResponseWriter, r *http.Request, grant bool) {
	var body api.AnswerFor
	if err := codec.Read(r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	who, ok := actor(w, s.scopedStore(r), "")
	if !ok {
		return
	}
	ref := resolver.Ref(r.PathValue("name"))
	res, found := resolver.Find(s.scopedStore(r), ref.String())
	// A revoke needs no resolver standing: a grant to one since removed is still yours to take back.
	if !found && grant {
		http.Error(w, fmt.Sprintf("no resolver %s", ref), http.StatusNotFound)
		return
	}
	if grant && res.Match == nil {
		http.Error(w, fmt.Sprintf("%s has no `match`: it stands from before resolvers watched asks, "+
			"and answers for nobody by grant; install it again with a match", ref), http.StatusConflict)
		return
	}
	at := entity.ForRef(who)
	if body.For != "" {
		var err error
		if at, err = entity.ParseAddr(body.For); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	} else if grant {
		if owner, err := entity.OwnerOf(s.Store, at); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		} else if owner == "" {
			if err := entity.Establish(s.Store, at, who, entity.Ref{}, []entity.Grant{}); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		}
	}
	if held, err := entity.Holds(s.Store, who, entity.OwnerLevel, at); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	} else if !held {
		http.Error(w, fmt.Sprintf("%s does not own %s, so it lets nobody answer for it", who, at), http.StatusForbidden)
		return
	}
	// A GRANT IS ITS PARTY'S: a resolver's answer for a place is given as the place's owner on
	// record (partyPrincipal), so only they grant it. An owner above co-owns the place and may do
	// anything there, but a grant of theirs would record answers as somebody who never gave them.
	// Taking one back is any owner's, as cleaning up is.
	if grant {
		if owner, err := entity.OwnerOf(s.Store, at); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		} else if owner == "" {
			http.Error(w, fmt.Sprintf("%s is nobody's yet: a resolver answers for a place as its owner on record, "+
				"so a grant there waits until somebody's it is", at), http.StatusForbidden)
			return
		} else if owner != who {
			http.Error(w, fmt.Sprintf("%s is %s's: a resolver answers for it as its owner on record, so only %s "+
				"grants one there", at, owner, owner), http.StatusForbidden)
			return
		}
	}
	if grant {
		if err := s.answerConflict(s.scopedStore(r), res, at); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
	}
	names, err := entity.LevelAt(s.Store, at, entity.Answer)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	via := entity.Via(ref)
	names = slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == via })
	if grant {
		names = append(names, via)
	}
	if err := entity.SetLevel(s.Store, at, entity.Answer, names); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// answerConflict refuses res answering for at where another resolver already does, on an ask both
// could match: TWO RESOLVERS NEVER ANSWER FOR ONE PARTY ON ONE ASK (9ce3bva0, Q2). Refused on
// the party's side only, so a match declared anywhere costs nobody anything, and none can be
// claimed ahead of the resolver the party wants.
func (s *Server) answerConflict(store entity.Store, res resolver.Resolver, at entity.Ref) error {
	names, err := entity.AnswerersMeeting(s.Store, at)
	if err != nil {
		return err
	}
	self := entity.Via(resolver.Ref(res.Name))
	for _, n := range names {
		g, err := entity.ParseGrantee(n)
		if n == self || err != nil || g.Kind != entity.ViaKind {
			continue
		}
		other, ok := resolver.Find(store, entity.RefAt(g.Path...).String())
		if !ok || other.Match == nil || !other.Match.Overlaps(res.Match) {
			continue
		}
		return fmt.Errorf("%s and %s would both answer for %s on an ask both match; narrow one's "+
			"match (its about or its labels), or revoke the other", resolver.Ref(res.Name), n, at)
	}
	return nil
}

func (s *Server) removeResolver(w http.ResponseWriter, r *http.Request) {
	ref := resolver.Ref(r.PathValue("name"))
	if _, ok, err := s.scopedStore(r).Get(ref); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	} else if !ok {
		http.NotFound(w, r)
		return
	}
	// WHAT IT WAS GRANTED GOES FIRST. A grant names the resolver's address, not whoever installed
	// it, so one left standing would pass to whoever installs that name next: their service would
	// answer as everyone who granted this one. Taken back before the record goes, so there is no
	// moment when the name is free and the grants are not.
	if err := s.revokeAnswering(entity.Via(ref)); err != nil {
		http.Error(w, "the grants to it were not taken back, so it stands: "+err.Error(), http.StatusBadGateway)
		return
	}
	if _, _, err := s.scopedStore(r).Write(entity.Write{At: ref.At(), Value: nil}); err != nil {
		if refused(w, err) {
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Nothing it serves moves: the asks are their askers', and whoever granted it answers for
	// themselves again. What it raised goes with it — an onward ask nobody is left to carry back.
	s.withdrawRaisedBy(entity.Via(ref), fmt.Sprintf("the resolver that raised it, %s, was removed", ref))
	w.WriteHeader(http.StatusNoContent)
}

// revokeAnswering takes via off every `answer` line that names it: each person's and each place's
// grant to a resolver being removed.
func (s *Server) revokeAnswering(via string) error {
	ats, err := entity.AnswerGrantsOf(s.Store, via)
	if err != nil {
		return err
	}
	for _, at := range ats {
		names, err := entity.LevelAt(s.Store, at, entity.Answer)
		if err != nil {
			return err
		}
		if err := entity.SetLevel(s.Store, at, entity.Answer,
			slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == via })); err != nil {
			return err
		}
	}
	return nil
}

// engForRequest is the engine a LISTING is about: baseline, a scope's, or a charter package's.
//
// `?at=` was accepted by the install and ignored by the listing, so the rules of a package
// answered with baseline's rules — an empty list, for a package that had three, which reads as
// "the package installed nothing" rather than as "you asked the wrong engine". A listing and an
// install have to mean the same thing by the same query parameter.
//
// It does NOT create an engine: a listing is a question, and a package nobody has installed
// anything into has no rules to answer with rather than an engine to bring into being.
func (s *Server) engForRequest(r *http.Request) (*trigger.Engine, error) {
	at := r.URL.Query().Get("at")
	if at == "" {
		return s.engFor(r.URL.Query().Get("scope")), nil
	}
	confine, err := match.ParseAt(at)
	if err != nil {
		return nil, err
	}
	s.scopeMu.Lock()
	defer s.scopeMu.Unlock()
	if pe, ok := s.scopeEngs["at:"+confine.Stamp()]; ok {
		return pe.eng, nil
	}
	return nil, nil
}

// taskLister is task.Lister: a runner that keeps its OWN task registry, as one reached by url
// does (isTask asks it through placeOf).
//
// The declaration moved to the task package so both implementations assert against it and
// a signature change is a compile error where the implementation is. Asserting it structurally
// here, as this did, meant a widened signature made the assertion report false rather than
// fail to build — which is how the same mistake took out gate resolution once already.
type taskLister = task.Lister

// gateResolver is a Handle that can answer a gate its worker raised, by relaying the
// outcome to that worker. It is optional on Handle because only a runner with a worker leg
// has one to relay to — a local task resolves through its own registry instead.
//
// It is NAMED, and that is the point. It was written inline at both of its call sites, and a
// structural assertion is checked with `, ok`: widening the signature on one side alone does
// not fail to compile, it makes the assertion silently report false and gate resolution stop
// working. Which is exactly what happened — adding `by` updated one site, and the other kept
// asserting the three-argument shape and started answering 501. One declaration means one
// thing to change, and every implementer breaks loudly when it does.
type gateResolver interface {
	Resolve(decision, choice, say, by string) error
}

// spawnTask is the ad-hoc `task run` path. Unlike a trigger spawn it has no
// subject/flow, but it goes through the SAME seam: host it via the runner (so a run
// honors --runner, not just trigger spawns) and mirror it into the store (so a run
// is a task:instance entity — observable, and its completion can drive triggers) — the
// consistency the "tasks are entities" model wants.
// spawnID settles what a run is called, and refuses an id that would break the surfaces an id
// crosses.
//
// `~` is the separator between a task and its questions (task.GateSep), and answering one
// recovers the owner by cutting at the FIRST occurrence — so `a~b` raises `a~b~d1` and hands it
// to a task called `a`, which is either nothing or somebody else's run. The rest are the
// characters an id cannot survive in a URL path, since ids are addressed at `/tasks/{id}`.
// The trigger side has stripped exactly these from subject-derived ids all along (safeSeg); the
// ad-hoc face never had to, because until `--name` it never let a caller near one.
//
// A NAME is the safe way to say what a run is: it is sanitised and made unique here, so the
// caller gets a readable id back rather than choosing an address.
func spawnID(body api.Spawn) (string, error) {
	if body.ID != "" {
		if bad := strings.IndexAny(body.ID, badInID); bad >= 0 {
			return "", fmt.Errorf("task id %q may not contain %q: it is the prefix of every "+
				"gate question this run raises (<id>~d1) and it is addressed in a URL path. "+
				"Use `name` instead and the id is derived from it", body.ID, body.ID[bad:bad+1])
		}
		return body.ID, nil
	}
	nonce := mintNonce()[:12]
	if body.Name == "" {
		return "run-" + nonce, nil
	}
	label := strings.Map(func(r rune) rune {
		if strings.ContainsRune(badInID, r) {
			return '_'
		}
		return r
	}, body.Name)
	return label + "-" + nonce, nil
}

// badInID is `~` plus what an id cannot survive in a URL path.
const badInID = "~/\\#?% \t\n"

func (s *Server) spawnTask(w http.ResponseWriter, r *http.Request) {
	// Read STRICTLY, as a charter's spawn is at install: a key the spawn does not have is refused
	// rather than dropped, which would run the task without what it said.
	var body api.Spawn
	if err := codec.ReadStrict(r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// WHO IS ANSWERABLE FOR THE RUN is whoever the request is made as (actor). The name travels
	// — to a remote runner, and onto the commits a runner delivers, as their
	// `Viff-Principal:` trailer — so a body naming somebody else is a run signed by a party
	// who never asked for it.
	var ok bool
	if body.Principal, ok = actor(w, s.scopedStore(r), body.Principal); !ok {
		return
	}
	id, err := spawnID(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// NOT UNDER SOMEBODY ELSE'S ID: an id names one party's work, and a run under one that
	// stands writes over the record the last run left.
	if owner, other, err := entity.OwnedByOther(s.scopedStore(r), mirror.Ref(id), body.Principal); unreadable(w, r, err) {
		return
	} else if other {
		http.Error(w, fmt.Sprintf("task id %q stands as %s's: an id names one party's work, so run "+
			"this under another id (or a `name`, and the id is derived from it)", id, owner), http.StatusConflict)
		return
	}
	// Honor --scope: mirror the task:instance into that scope's copy-on-write view, not
	// baseline — else a scoped run leaks into baseline (a baseline watch would see it). On the
	// memory store Scope is a passthrough, so isolation only applies to the docd/logd store.
	// And whose it is: the record of a task somebody typed is owned by whoever typed it.
	scope := r.URL.Query().Get("scope")
	store := s.scopedStore(r)
	spec := body.Spawn
	if err := spec.CheckByHand(); err != nil {
		http.Error(w, "spawn."+err.Error(), http.StatusBadRequest)
		return
	}
	spec = s.withDefaultAgent(spec)
	if err := spec.Autonomy.Check(); err != nil {
		http.Error(w, "spawn.autonomy"+err.Error(), http.StatusBadRequest)
		return
	}
	// Whom it acts for: whoever ran it, where that is a person or an agent. Its rows name
	// nobody to ask the docket, and $principal to ask them.
	actsFor := mirror.ActsFor(body.Principal)
	if err := mirror.CheckPrincipal(spec.Autonomy, actsFor); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.engineOf(scope).CheckAutonomyAnswerers(spec.Autonomy); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The credential this run spends, read as WHOEVER ASKED — the same rule a charter's spawn
	// gets, and the reason typing an address buys nothing a person could not already read. The
	// refusal is a 400 rather than a task that fails, because somebody is standing here.
	named := spec.VirtualKey // the address the launch is held to, before it is resolved
	credential, err := credentialAt(store, body.Principal, spec.VirtualKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	spec.VirtualKey = credential
	// The launch as a firing's is made (launchOf): its answer contract parsed before a model
	// call is paid for, the credential on the agent. Somebody typed this, and the principal is
	// theirs; a firing's is the rule that fired.
	l, err := launchOf(id, spec, body.Principal)
	if err != nil {
		http.Error(w, "spawn: "+err.Error(), http.StatusBadRequest)
		return
	}
	l.Converse = body.Converse
	// Its shape, as the runner checks it (neither a prompt nor a script, or both, an agent for a
	// script, an environment the documents refuse, repositories that collide), and what the
	// runner offers, as it described itself: an agent it does not offer, a model it does not
	// take, a system it does not hold, repos its ceiling refuses. Refused here, with the
	// reason, rather than by the runner after a record of a failed task is written. And each row
	// reaches what the environment gives, as where any spawn is written.
	err = l.Check()
	if err == nil {
		err = runner.CheckReach(l.Autonomy, l.Environment)
	}
	if err != nil {
		http.Error(w, "spawn: "+err.Error(), http.StatusBadRequest)
		return
	}
	// WHERE it runs, routed by what it asks of a runner (route.go), and refused BEFORE the
	// spawn where no runner takes it, so nothing is started and nothing is mirrored.
	place, err := s.route(&l, nil)
	if err != nil {
		http.Error(w, "spawn: "+err.Error(), http.StatusBadRequest)
		return
	}
	// The same scope the record above goes to, so this run's questions reach the docket of
	// whoever asked for it rather than everybody's; and whom it acts for, which its rows naming
	// nobody ask.
	serial := s.host(id, hostedTask{scope: scope, subject: spec.Subject, principal: body.Principal, autonomy: spec.Autonomy, launched: &launched{spec.Environment, place.name, named}})
	h := place.launcher.Launch(l)
	eng := s.engineOf(scope)
	s.reflect(store, id, serial, h, mirror.Meta{
		Runner: place.launcher.Ref(), RunnerName: place.name, RunnerSubject: place.subject,
		// What it was asked and what ran it, on the record as a rule's spawn puts them: the
		// two facts a reader of this task wants beside its status, and for a task on a named
		// runner the record is the only place they can be read without that runner.
		Prompt: spec.Prompt, Agent: recordAgent(spec.Agent), Script: spec.Script != "",
		Subject: spec.Subject, Autonomy: spec.Autonomy, ActsFor: actsFor, Git: l.Repos(), Lease: spec.Lease,
		Environment: &spec.Environment, VirtualKey: named,
		HeldBy: func() []string { return eng.HeldBy(id) },
		// No Occurrence: nothing caused this one, so there is no commit to name and the
		// mirror stamps the revision its own first write landed at instead. Reading
		// Store.Rev() here looked obvious and is a store ROUND TRIP — it opens a watch when
		// none is live — which put a network call in front of the record write and let the
		// task's first gate question arrive before the record it is about.
	})
	// A FLOW, like a rule's task: tracked by the engine of the scope that spawned it, so `viff
	// flow` lists it, the flow verbs reach it, and what holds a subject's work holds this too. A
	// flow is a query over live tasks' subjects, and a task about no subject is the flow of its
	// own id, the one address it has.
	flow := spec.Subject
	if flow == "" {
		flow = id
	}
	eng.Adopt(flow, id, h)
	writeOut(w, r, http.StatusOK, api.Spawned{ID: id})
}

// listTasks is the task list: the task records, each stamped with its runner so a client sees
// where a task runs.
func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	out, err := s.taskSnapshots(s.scopedStore(r))
	if err != nil {
		codec.HTTPError(w, r, http.StatusBadGateway, err.Error())
		return
	}
	// `viff ps --runner <name>`: the question a drive asks. It selects on the NAME stamped at
	// spawn, not on what is installed now, so it keeps answering for a runner that has since
	// been removed — which is when an operator most wants it, since that is exactly the case
	// `viff runner` can no longer show. The runner is named as `viff runner` lists it, by its
	// address or its bare name: `--runner local` is the local runner, `mirror.runners.local`.
	if want := r.URL.Query().Get("runner"); want != "" {
		if name, ok := runnerNameOf(want); ok {
			want = runnerEntityRef(name).String()
		}
		kept := make([]api.Task, 0, len(out))
		for _, inst := range out {
			if inst.RunnerName == want {
				kept = append(kept, inst)
			}
		}
		out = kept
	}
	writeOut(w, r, http.StatusOK, out)
}

// taskSnapshots is the task list for one store view (baseline, or a ?scope overlay): the task
// records, each stamped with its runner.
//
// The runtime and a runner are scope-blind — they hold every task globally — so a
// bare list would leak a scope's tasks into baseline (and across
// scopes). The one record that carries scope is the task:instance:<id> entity that
// mirror.Reflect writes (synchronously, at spawn) into the spawning scope's copy-on-write
// store. So a task belongs to this view iff its instance entity is visible here: the
// overlay's own writes, plus baseline seen through the overlay. On a store without real
// scopes every instance would be visible in every scope, making this a no-op — the
// isolation boundary is the store's (real on docd/logd).
//
// The ROWS come from the task:instance mirror alone, and nothing here asks a runner anything:
// a task on a named runner is reached through its record, not through a union of registries,
// so no runner being up or down changes what is listed. The mirror is written at spawn and is
// complete without asking anybody.
//
// It also settles what an unreachable runner used to cost here: ROWS, silently (git-issue
// 6mnmxj6mh12krz3ae1n0), and then — once ListTasks could say so — the whole list. Now it costs
// nothing, because nothing here is asked to answer.
func (s *Server) taskSnapshots(store entity.Store) ([]api.Task, error) {
	out := make([]api.Task, 0)
	for _, ent := range taskRows(store) {
		rec := entity.ToObj(ent.Payload)
		if rec == nil {
			continue
		}
		out = append(out, taskOf(ent.Ref.Name(), ent.Payload))
	}
	return out, nil
}

// taskRows is the docket as this view sees it: the task:instance mirror, which is the record
// written at spawn and complete without asking any runtime. Both the list and the count come
// through here, so that they are the same rows by construction rather than by agreement.
func taskRows(store entity.Store) []entity.Entity {
	return entity.Below(store, mirror.IsTask,
		1, entity.ViffRoot, mirror.System, mirror.InstanceKind)
}

// taskCount is how many tasks this viff instance has a record of — the number `viff task` lists.
//
// It counts the mirror rather than the in-process runtime, and the difference is the whole
// point: the runtime's map holds the tasks THIS PROCESS hosts, so a viff instance that runs its work
// on a remote runner hosts none of them and would report 0 over a full docket. `status` is
// read as the cheap orientation and `viff task` as the detail, in that order, by somebody
// deciding whether anything is happening at all — so the two must not be able to disagree.
//
// It skips a row whose payload is not an object for the reason the list does: such a row is
// not a task anybody can be told about, and counting it would promise a line that never comes.
func taskCount(store entity.Store) int {
	n := 0
	for _, ent := range taskRows(store) {
		if entity.ToObj(ent.Payload) != nil {
			n++
		}
	}
	return n
}

// taskOf is a task as viff reports it (api.Task), built from the record alone (task:instance):
// where it ran and under what autonomy, which run it is, when it started and ended, its status,
// its result and what it refused — everything a listing or a get answers is what viff
// mirrored, not a live read of a runner.
//
// Reading the record rather than a runner is what makes this work for a task on a named
// runner without asking that runner anything, and keeps answering for one whose runner has
// since been removed, which is when an operator most wants it.
func taskOf(id string, payload entity.Payload) api.Task {
	rec := entity.ToObj(payload)
	str := func(k string) string { v, _ := rec[k].(string); return v }
	num := func(k string) int64 { v, _ := rec[k].(int64); return v }
	t := api.Task{
		ID: id, Prompt: str("prompt"),
		Status: task.Status(str("status")), Result: str("result"), Err: str("err"),
		Runner: str("runner"),
	}
	t.Agent, t.Script = mirror.AgentOf(payload)
	// A pause is a hold, recorded beside the lifecycle status (`paused`), and reported as the
	// status it is while the task runs.
	if t.Status == task.Running && rec["paused"] == true {
		t.Status = task.Paused
	}
	t.RunnerName = str("runnerName")
	if occ := num("occurrence"); occ != 0 {
		t.Occurrence = occ
	}
	if t.Started == "" {
		t.Started = str("started")
	}
	if t.Ended == "" {
		t.Ended = str("ended")
	}
	t.Autonomy, t.AutonomyBy = mirror.AutonomyOf(payload), str("autonomyBy")
	// What its proxy turned away, once the runner no longer holds it to say.
	if t.Refused == nil {
		if n := entity.Get(payload, "refused"); n != nil {
			var refused map[string]int
			if codec.FromNode(n, &refused) == nil && len(refused) > 0 {
				t.Refused = refused
			}
		}
	}
	return t
}

// scopeMembers returns the set of task ids whose task:instance entity is visible in
// store — the scope's membership.
func (s *Server) scopeMembers(store entity.Store) map[string]bool {
	ids := map[string]bool{}
	for _, e := range entity.Below(store, func(ref entity.Ref) bool {
		return mirror.IsTask(ref)
	}, 1, entity.ViffRoot, mirror.System, mirror.InstanceKind) {
		ids[e.Ref.Name()] = true
	}
	return ids
}

// isTask reports whether id names a task the runner its record names holds.
//
// A runner that did not answer reports false here, which is not the same fact and is the best
// this signature can hold. It is bounded: the one caller uses this to decide whether a gate id
// is addressed to a task, having already consulted the mirror's question record, and it
// falls through to the same answer it would have given anyway. Widening it would widen the
// gate-routing chain above for a case that chain cannot act on.
func (s *Server) isTask(id string) bool {
	if l, ok := s.placeOf(id).(taskLister); ok {
		_, err := l.TaskSnapshot(id)
		return err == nil
	}
	return false
}

// placeOf is the runner a task actually ran on, as its record says: routing picks one per task,
// and that is the whole feature, read where the task lives. nil when the task is not one this
// viff knows.
//
// Everything that reached across the seam used to consult `s.runner` alone, so work sent
// somewhere by name was invisible to it: a gate raised on a per-spawn runner could be LISTED
// and not answered, because the owner lookup could not see the task and the answer was offered
// to the local registry, which had never heard of the question. Listing worked because it reads
// the mirror; answering did not because it read a field.
//
// The url is read off task:instance for the same reason a restart reads it there — it is
// stamped beside the NAME precisely so reaching the work does not depend on the runner entity
// still existing, which is what keeps removing a runner from orphaning work that is running
// perfectly well (see reconcileTasks, and docs/runners.md on what a restart does).
func (s *Server) placeOf(id string) task.Runner {
	p, _ := s.placeAndRunOf(id)
	return p
}

// placeAndRunOf is placeOf, and the run the task's record stands at (its occurrence, 0 where it
// says none): what the docket's spelling of the task's questions carries (mirror.QualifyID).
func (s *Server) placeAndRunOf(id string) (task.Runner, int64) {
	// In the scope the task lives in, where viff launched it: a scoped task's record is in its
	// scope's overlay, and baseline holds none.
	store := s.Store
	if sc, ok := s.hostedScope(id); ok {
		store = s.storeForScope(sc)
	}
	e, ok, err := store.Get(mirror.Ref(id))
	if err != nil || !ok {
		return nil, 0
	}
	ref := entity.Str(e.Payload, "runner")
	if ref == "" {
		return nil, 0
	}
	return s.dialAt(ref), mirror.OccurrenceOf(e.Payload)
}

// taskHoldsGate is whether the task a gate id names, by its owner prefix, is waiting on that gate,
// as its runner says now. A runner's frame reaches whoever follows the task's events as soon as
// the mirror does, and a person answering from the stream can be faster than the mirror's record
// of the question: the runner is asked, rather than the answer refused as no such question.
//
// AS THE DOCKET SPELLS IT: the runner's id qualified with the run the task's record stands at
// (mirror.QualifyID), and compared whole. A bare id, or an earlier run's, is no question the task
// is asking now, and is not waited on as one still being posed.
func (s *Server) taskHoldsGate(questionID string) bool {
	owner, _, ok := strings.Cut(questionID, task.GateSep)
	if !ok {
		return false
	}
	place, run := s.placeAndRunOf(owner)
	l, isLister := place.(taskLister)
	if !isLister {
		return false
	}
	snap, err := l.TaskSnapshot(owner)
	if err != nil {
		return false
	}
	for _, pg := range snap.Pending {
		if mirror.QualifyID(pg.ID, run) == questionID {
			return true
		}
	}
	return false
}

// resolveTaskDecision answers a task's pending gate (write/shell/delegate), through the handle of
// the runner hosting it. The runner holds the id it minted, so the run the docket's spelling
// carries is stripped here (mirror.RunnerID), on every delivery to a runner.
func (s *Server) resolveTaskDecision(taskID, decisionID string, res task.Resolution) error {
	if h := s.attach(taskID); h != nil {
		// by is carried across this seam, not dropped: a gate that lost the answerer would be
		// recorded as answered by nobody.
		if rh, ok := h.(gateResolver); ok {
			return rh.Resolve(mirror.RunnerID(decisionID), res.Chosen(), strings.Join(res.Steer, " "), res.By)
		}
		return task.ErrUnsupported
	}
	return task.ErrNoSuchTask
}

// attach reaches a task wherever it actually runs: the runner its own task:instance records.
//
// One helper rather than the same two lines at each call site, because "reach this task" was
// written three times and every copy assumed one runner: answering a gate, streaming a read
// plane, and deciding whether an id is a task at all.
func (s *Server) attach(id string) task.Handle {
	if p := s.placeOf(id); p != nil {
		return p.Attach(id)
	}
	return nil
}

// mayReadTask asks the permission check whether the request may read a task, and answers the
// request when it may not: refused in the check's words, or the store's error when the record
// could not be read.
//
// A TASK IS READ AS ITS RECORD IS. The snapshot, the event stream and the inbox are the task's
// prompt, its transcript, its result and the answers queued for its worker; the record
// (`mirror.task.instance.<id>`) holds less than any of them, and is the one of the four the
// check reaches by itself. So each is asked through the record, in the scope the request names.
//
// A worker that has claimed nothing holds nothing on the record, and reads none of these: what
// it needs before the claim is where to dial, which taskDial answers.
func (s *Server) mayReadTask(w http.ResponseWriter, r *http.Request, id string) bool {
	_, _, err := s.scopedStore(r).Get(mirror.Ref(id))
	return !unreadable(w, r, err)
}

// getTask is one task as its record says it, so `task get <id>` works wherever the task runs.
func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.mayReadTask(w, r, id) {
		return
	}
	// The record: a task runs on a registered runner, and viff's account of it is what it
	// mirrored.
	var rec entity.Payload
	if e, ok, _ := s.scopedStore(r).Get(mirror.Ref(id)); ok && entity.ToObj(e.Payload) != nil {
		rec = e.Payload
	}
	if rec == nil {
		noSuchTask(w, r, id)
		return
	}
	writeOut(w, r, http.StatusOK, taskOf(id, rec))
}

// noSuchTask is the 404 every task route ends at, and it says which id space it is about.
//
// It used to be `http.NotFound`, which answers `404 page not found` — Go's default, about a URL,
// in nobody's voice, naming neither the id nor what was looked in. The routes above go to real
// trouble NOT to 404 wrongly (a runner that did not answer is not a runner without the task) and
// then threw that reasoning away at the last line.
//
// The clause about subjects is there because a subject and a task id both carry `@` and `:`, so
// nothing about their shape tells them apart, which is exactly why the answer has to.
func noSuchTask(w http.ResponseWriter, r *http.Request, id string) {
	codec.HTTPError(w, r, http.StatusNotFound, fmt.Sprintf(
		"no task %q — not in this viff instance's runtime, not on its runner, and no record of one. "+
			"A SUBJECT is not a task id: a trigger names its task `<chain>@<subject>`. "+
			"`viff flow` lists live tasks by id; "+
			"`viff flow show %s` reads the flow.", id, id))
}

// taskEvents streams one task's events as SSE, bridged through its runner's handle (Subscribe,
// which replays the merged log then goes live) and re-emitted here, wherever the task runs.
func (s *Server) taskEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.mayReadTask(w, r, id) {
		return
	}
	// IN THE REQUEST'S VIEW, as `GET /tasks/{id}` answers: a task whose record this store does not
	// hold is no task here, though the runner hosting it would stream it to whoever reached it. A
	// scope's task read from baseline, or from another scope, is not found.
	if _, ok, _ := s.scopedStore(r).Get(mirror.Ref(id)); !ok {
		noSuchTask(w, r, id)
		return
	}
	s.streamEvents(w, r, id)
}

// streamEvents serves one task's read plane over SSE, from `?since=` if it carries one.
//
// It is factored out because an answerer reads THIS stream, not a projection of it: the design
// requires that an answerer sees what an attached observer sees, and the moment it is a
// different stream there are two orders to reconcile and a supervised run that reads
// differently depending on who is looking.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, id string) {
	// Wherever it runs, not wherever this process's runner is: `viff task attach` on work sent
	// to a per-spawn runner answered 404, and so — per the note above, since an answerer reads
	// this same stream — did every attempt to supervise it.
	h := s.attach(id)
	if h == nil {
		noSuchTask(w, r, id)
		return
	}
	sse, err := codec.NewSSE(w, r)
	if err != nil {
		codec.HTTPError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	ch, unsub := subscribeAt(h, r.URL.Query().Get("since"))
	defer unsub()
	sse.Flush()
	// THE DOCKET'S SPELLING of every question a frame names, with the run the task's record stands
	// at (mirror.QualifyID), so a client answering from the stream — `viff task attach` echoes the
	// frame's id — answers the record, and an answer read off one run's prompt never lands on
	// another's. Read when the stream opens; a record that does not say its run yet is read again
	// when a question frame comes, and the frame waits for it rather than go out bare.
	store := s.scopedStore(r)
	runOf := func() int64 {
		if e, ok, err := store.Get(mirror.Ref(id)); err == nil && ok {
			return mirror.OccurrenceOf(e.Payload)
		}
		return 0
	}
	run := runOf()
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return
			}
			switch ev.Kind {
			case task.EventPending, task.EventWithdrawn, task.EventDecision:
				for run == 0 {
					if run = runOf(); run != 0 {
						break
					}
					select {
					case <-time.After(250 * time.Millisecond):
					case <-r.Context().Done():
						return
					}
				}
				ev.ID = mirror.QualifyID(ev.ID, run)
			}
			_ = sse.Send(ev)
		case <-r.Context().Done():
			return
		}
	}
}

// sinceSubscriber is a handle that can resume from a cursor. It is optional on task.Handle
// rather than part of it, the way gate resolution is: a handle wraps somebody else's runtime,
// and one that cannot replay should say so by not implementing this rather than by pretending.
type sinceSubscriber interface {
	SubscribeSince(since int64) (<-chan task.Event, func())
}

// subscribeAt opens the read plane at the cursor the client asked for, so `?since=` means the
// same thing on this route as it does on a runner's own: the frames AFTER that cursor,
// then live, with an EventGap first if the cursor is below what is still retained.
//
// It read nothing before, so a remote task replayed from the beginning however
// far along the client already was. A resumable client would then see events it had already
// acted on — which is not a cosmetic difference for a reader that acts on what it sees.
//
// An absent `since` is a live attach, and a handle that cannot resume falls back to one. That
// fallback delivers MORE than was asked for rather than less, which a cursor-carrying reader
// can discard; the opposite — silently delivering less — is what EventGap exists to prevent.
func subscribeAt(h task.Handle, since string) (<-chan task.Event, func()) {
	if since == "" {
		return h.Subscribe()
	}
	sub, ok := h.(sinceSubscriber)
	if !ok {
		return h.Subscribe()
	}
	n, err := strconv.ParseInt(since, 10, 64)
	if err != nil {
		return h.Subscribe()
	}
	return sub.SubscribeSince(n)
}

// taskControl routes cancel/say to the handle of the runner hosting the task, so the same command
// works wherever a task runs. Pause and resume are the operator's hold
// (holdTask), taken and lifted as `flow suspend|resume --task` take them.
//
// CONTROL IS HELD, not assumed: the task's owner holds it by owning the task, and the runner
// working it by the grant its claim made. Asked of the store before anything is relayed, the
// way an answer is, since what a control call does happens elsewhere and leaves no record here
// to refuse.
func (s *Server) taskControl(w http.ResponseWriter, r *http.Request, op string) {
	id := r.PathValue("id")
	if op == "pause" || op == "resume" {
		if _, ok := s.holdTask(w, r, id, op == "pause"); ok {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	// THE SCOPE'S OWN, first: the runtime below hosts baseline's tasks and every scope's, and
	// found by id, a task is reached whatever scope asked. A scope owns what it creates
	// (owns.go), so a control write addressed from the wrong scope is refused naming the right
	// one, before anything is relayed and before whether the asker may control it is asked.
	if _, ok := s.controlledTask(w, r, id); !ok {
		return
	}
	// CANCEL, SAY AND AUTONOMY GO THROUGH THE HANDLE WHEREVER THE TASK RUNS: each records who
	// did it, and that is whoever the request is made as (actor).
	// WHEREVER IT RUNS. s.attach reads the task's own record for the runner hosting it, with no
	// fallback: a task on a named runner is reached there, by name, or not at all. Before this
	// read existed, control asked a single default runner, so every task a charter spawns onto a
	// named pool had no reachable control: `viff ps cancel <id>` answered 404 while the runner
	// holding it cancelled the same task happily when asked directly.
	//
	// The events route learned this already — "wherever it runs, not wherever this process's
	// runner is" is its comment, added when attach 404'd on per-spawn runners — and control was left
	// behind. Reading a stream and stopping the thing that produces it are the same question
	// about where a task lives.
	h := s.attach(id)
	if h == nil {
		noSuchTask(w, r, id)
		return
	}
	switch op {
	case "cancel":
		var body api.Cancel
		if err := codec.Read(r, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		by, ok := actor(w, s.scopedStore(r), body.By)
		if !ok {
			return
		}
		if err := h.Cancel(body.Reason, by); err != nil && !errors.Is(err, task.ErrEnded) {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	case "say":
		var body api.Say
		if err := codec.Read(r, &body); err != nil || body.Instruction == "" {
			http.Error(w, "instruction required", http.StatusBadRequest)
			return
		}
		by, ok := actor(w, s.scopedStore(r), body.By)
		if !ok {
			return
		}
		ask, err := s.sayTo(r, id, h, body.Instruction, by)
		if refused(w, err) {
			return
		} else if errors.Is(err, task.ErrEnded) || errors.Is(err, task.ErrUnsteerable) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		} else if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeOut(w, r, http.StatusOK, api.Asked{ID: ask})
		return
	case "autonomy":
		// replace the autonomy of a running task: {autonomy, by} is relayed to the runner via the
		// handle, `by` attributing the operator who set it. Read strictly: a row's misspelled
		// key dropped would make it another row, the last of them a default that allows.
		var body api.SetAutonomy
		if err := codec.ReadStrict(r, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := body.Autonomy.Check(); err != nil {
			http.Error(w, "autonomy"+err.Error(), http.StatusBadRequest)
			return
		}
		// No rows is the default, every call asking, as at a launch: said as that row, so the
		// runner, viff's part and the record all hold the one autonomy the task runs under.
		body.Autonomy = body.Autonomy.OrDefault()
		// $principal is whom the task acts for, which its record says (`actsFor:`).
		e, _, err := s.scopedStore(r).Get(mirror.Ref(id))
		if unreadable(w, r, err) {
			return
		}
		if body.Autonomy.NamesPrincipal() {
			if err := mirror.CheckPrincipal(body.Autonomy, entity.Str(e.Payload, "actsFor")); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		scope, _ := s.hostedScope(id)
		if err := s.engineOf(scope).CheckAutonomyAnswerers(body.Autonomy); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		by, ok := actor(w, s.scopedStore(r), body.By)
		if !ok {
			return
		}
		// Who set it is handed to the projection HERE, where it was checked, and not read back
		// off the worker's echo, which says whatever the worker wrote (mirror.Meta.SlidBy).
		// Keyed by the task's id, which is what both ends have, and matched by the autonomy's
		// summary, which is what the runner's event says.
		mu, _ := s.replacing.LoadOrStore(id, &sync.Mutex{})
		mu.(*sync.Mutex).Lock()
		defer mu.(*sync.Mutex).Unlock()
		prevSlide, hadSlide := s.slides.Load(id)
		s.slides.Store(id, [2]string{by, body.Autonomy.Summary()})
		// And viff's part of the new autonomy, which the runner never reads (what silence
		// settles on, the labels): kept where the task's questions are posed from, before the
		// runner can raise one under it. A change the runner refuses never happened, so both
		// go back to what they were.
		prev := s.hostedOf(id).autonomy
		s.repolicy(id, body.Autonomy)
		if err := h.SetAutonomy(body.Autonomy, by); err != nil {
			s.repolicy(id, prev)
			if hadSlide {
				s.slides.Store(id, prevSlide)
			} else {
				s.slides.Delete(id)
			}
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// flowTree renders a subject's work as a SHAPE — the trigger that acted on it, the task
// that ran, and the completion hooks branching off it, including the ones that have not run
// yet. A read, so the address rides the query string rather than a body (steering is POST).
//
// It is derived per request from the charter, the mirror and the live registry (see
// trigger.FlowTreesAcross), over every engine the scope may see. Nothing about the tree is stored: a materialized one would be the
// flows[subject] index that a flow-as-a-query deliberately replaced.
func (s *Server) flowTree(w http.ResponseWriter, r *http.Request) {
	engines := s.flowEngines(r.URL.Query().Get("scope"))
	addr := r.URL.Query().Get("subject")
	if addr == "" {
		http.Error(w, "subject required (an entity address, e.g. demo.pr.1 or demo.pr.*)", http.StatusBadRequest)
		return
	}
	m, err := match.ParseExpr(addr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var active *bool
	switch r.URL.Query().Get("active") {
	case "":
	case "true", "false":
		a := r.URL.Query().Get("active") == "true"
		active = &a
	default:
		http.Error(w, "active is true, false, or absent for every tree", http.StatusBadRequest)
		return
	}
	writeOut(w, r, http.StatusOK, trigger.FlowTreesAcross(engines, m, active))
}

// eventWire is gone: an Event is written as itself. It used to be rebuilt field by field
// into a map — ref stringified, to/from/gap copied conditionally — which is exactly what the
// type's own tony tags already say (omitzero on to, from and gap), and entity.Ref renders as
// its address through MarshalText. The rebuild could only ever agree with the type by
// coincidence.

// writeOut renders a response in the format the request asked for. It takes the request
// because that is where the answer lives — ?format=, then Accept, then the task default.
func writeOut(w http.ResponseWriter, r *http.Request, code int, v any) {
	codec.Write(w, r, code, v)
}
