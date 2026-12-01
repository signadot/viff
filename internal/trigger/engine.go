package trigger

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.viff.dev/viff/internal/trigger/apply"
	"go.viff.dev/viff/internal/trigger/asking"
	"go.viff.dev/viff/internal/trigger/causal"
	"go.viff.dev/viff/internal/trigger/claims"
	"go.viff.dev/viff/internal/trigger/edge"
	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/flowtree"
	"go.viff.dev/viff/internal/trigger/hook"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/parking"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/internal/trigger/trouble"
	"go.viff.dev/viff/internal/trigger/writes"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/task"
)

// Spawner turns a (bound) launch.Spec into a running, hosted task and returns
// it. It owns the full lifecycle — resolve the spec's references (driver, runner,
// resolver, scope, environment), build, mirror into the viff instance, and run/host — so
// the engine stays agnostic to how tasks are hosted (a runnerd runtime here,
// an RPC to a remote runtime when distributed).
//
// A spec with a Refusal is a launch the engine refused: the Spawner starts nothing, records
// the task as failed with that reason as it records a launch it refuses itself, and returns a
// failed handle.
type Spawner func(id string, spec launch.Spec) task.Handle

// Engine runs the ECA loop over an entity-viff.
//
// ONE BASELINE ENGINE PER STORE. Everything the engine knows about what it has already done is
// per-engine and in memory — the commits each trigger was evaluated at (seen), the in-flight firings (inflight),
// the live task registry, the fire budget — and every one of them reads a write this engine
// did not make as somebody else's business. That is right for a scope and wrong for a peer:
//
//   - A SCOPED engine composes, structurally. Store.Scope's contract is that writes land in the
//     overlay while reads see the baseline layered with the scope, so the causal edge runs one
//     way only: baseline writes are visible to the scope, scope writes are invisible to the
//     baseline. There is nothing for the two to disagree about.
//   - TWO BASELINE engines on one store do not compose. Each governs its own firings and neither
//     can see the other's, so A's write is external to B and B's to A: an A→B→A loop is bounded
//     by neither budget, and a trigger installed on both is evaluated — and fired — twice per
//     commit, once in each engine.
//
// Nothing in the tree runs two peers on one baseline today. This is the constraint that breaks
// if something starts to, and the causal-depth throttle designed in
// docs/cycle-throttle.md inherits it exactly: a chain that runs between two peer engines
// is throttled by neither, because each sees only its own half of it.
type Engine struct {
	store    entity.Store
	resolver task.Resolver // answers trigger ASK gates
	// elsewhere answers whether a rule name is installed in another engine of this viff.
	spawn      Spawner                     // optional: how actions spawn tasks
	offerCheck func(l runner.Launch) error // optional: whether some runner offers what the spawn asks
	triggers   []rules.Trigger
	// logger carries both the running dispatch commentary (Debug) and anything an
	// operator has to act on (Warn). One channel with levels, rather than a verbose
	// io.Writer that defaulted to io.Discard and that nothing ever wired up — which meant
	// a charter that could not do what it said reported itself into a void. slog.Default
	// puts Warn on stderr, alongside the logd/docd records already landing there.
	logger *slog.Logger
	clock  func() time.Time // the system clock (injectable for tests); nil = time.Now

	mu    sync.Mutex
	fired int // entities acted on, for the trace and for tests; see countFire
	// troubles is what went wrong at each rule's firings, the latest of each kind (trouble.go).
	troubles trouble.Log

	// edge is the condition's half of a firing: the subjects a rule names at a commit (edge.go).
	edge *edge.Evaluator

	// causes places the commits this engine wrote in their causal chains: revision → how far
	// it stands from the external write that started it, and what wrote it. A commit that is
	// not here was caused by somebody else, which is the answer for a person, a task, a
	// mirror, a peer, and a restart alike. Written by a firing's store (see causal.go), read
	// per commit on the dispatch path — so it is guarded on its own rather than behind the
	// loop, which firings do not run on.
	// confine is the subtree this engine's charter may write in — zero for a baseline engine,
	// which may write anywhere. See confine.go.
	confine match.Subtree
	// reads is what this engine's charter declares it READS outside its confinement. Empty on
	// a package means it reads only inside its own address; meaningless on baseline, which is
	// unconfined. See reads.go.
	reads []match.Subtree
	// readsMu guards reads: a host sets it while the charter's follower is vetting against it.
	readsMu sync.Mutex
	// causal is the chain of causes behind each write, and the throttle that reads it (causal.go).
	causal causal.Tracker
	// tripPace is D: how long a tripped firing waits before proceeding. 0 refuses it outright.
	// Set once at startup (SetTripPace) and read on the firing path.
	tripPace time.Duration

	// inflight holds the (trigger, subject) firings currently under way. A firing takes time
	// — a gate is answered by a person, a spawn runs — and every commit meanwhile re-evaluates
	// the trigger, which selects the same subject because the write that would take it out of
	// the selection is exactly what has not happened yet. Without this, a firing waiting on a
	// gate is joined by another at every commit that touches its subtree.
	//
	// It is the same identity as everything else a firing owns — its spawn id, its gate
	// question, its motion channel are all functions of (trigger, subject) — which is what
	// makes "a second firing about a subject already firing" the SAME firing rather than a new
	// one to be deduplicated afterwards.
	//
	// Each carries what the firing is asking (flight), so a suspension can withdraw a question
	// from in front of people while the firing keeps its place and waits to ask it again.
	inflight firing.Flights

	// pay pays what a rule's firing owes on a task's end (settle.go, flows.go).
	pay *hook.Payer
	// tasks registers live tasks and takes their ends (flows.go).
	tasks *flow.Tracker

	// opened is closed once the engine is open: its charter is restored, the tasks the last
	// viff left it are in, and its claims are settled (open). Until then no rule arms and no
	// task's end is taken. nil for an engine nobody started, which is open. tasksIn is closed
	// when the host has handed over the tasks it resumed, nil where it hands none (AwaitTasks).
	opened      chan struct{}
	tasksIn     chan struct{}
	tasksInOnce sync.Once
	// started is closed once the engine has its context (Start, ObserveScoped): what a task
	// handed over ahead of the start waits on before it reads that context (awaitOpen).
	started     chan struct{}
	startedOnce sync.Once

	// lot holds the launches a suspension stopped (parked.go).
	lot *parking.Lot
	// tree is what this engine answers about its tasks for a flow tree (flowtree.go).
	tree *flowtree.View

	// gates puts a rule's gates to their answerers (asking.go).
	gates *asking.Asker

	// Control plane — steering, serviced with strict priority over observation
	// (see docs/deployment-and-steering.md). Closures run on the loop goroutine, so
	// they serialize with dispatch and never race it; `paused`/`cursor` are
	// loop-goroutine-only.
	control chan func()
	stopped chan struct{} // closed when the loop goroutine exits (so do() can't hang)
	paused  bool
	cursor  int64 // highest processed store revision (the catch-up cursor)

	// flow is the live tasks and the account of the engine's own work (flows.go).
	flow *flow.Registry
	// claims is the claims this engine takes in the store (claims.go).
	claims *claims.Book
	// writer is the writes a rule's firing makes (writer.go).
	writer *writes.Writer

	// the charter (e.triggers, declared above). Guarded because triggers can be
	// added/removed at runtime (over the wire) while the loop dispatches.
	trigMu sync.Mutex

	// strata is the declared level ordering — few, changing rarely, where rules are many and
	// change often. Guarded by trigMu with the charter it orders, because every level check
	// reads both and a check split across two locks would be answering about two different
	// charters. See stratum.go.
	strata []strata.Stratum

	// Per-trigger (subtree) observation mode. A scoped engine opens NO root watch; instead each trigger added gets a watch on exactly
	// the (system,kind) subtree it matches. bgctx bounds those watchers.
	subtree bool
	bgctx   context.Context
	// scope is the scope this engine acts in — "" for baseline. It is written onto
	// every rule this engine persists, and read back to tell the scope's OWN charter from
	// baseline's, which a scoped store reads through and cannot otherwise distinguish. See
	// SetScope.
	scope string
	// watches holds, per armed rule, the handles of its watches and the cancel that stops
	// the goroutines firing on them (watches.go). In subtree mode a rule's observation is its
	// own, so the charter alone no longer says what fires: removing a rule has to stop them,
	// or a removed rule keeps firing off a watch nobody can see. Guarded by trigMu, with the
	// charter it mirrors.
	watches map[string]*ruleWatches
	// pending is every rule of the charter that is not armed, with why (reconcile.go). Guarded
	// by trigMu.
	pending []held
	// placed counts the rules ever placed among the pending ones; each carries its number (held.gen).
	placed uint64
	// kicks asks the reconciler for a pass; reconciling says one is running to ask; every is
	// the backstop between passes (reconcileEvery; short in tests).
	kicks       chan struct{}
	reconciling atomic.Bool
	every       time.Duration

	// susp is the scope's suspension table (suspend.go), asked wherever work would make
	// progress; nil suspends nothing. Set once, before anything is installed.
	susp *suspend.Table

	// apply applies a rule's action (trigger.go, seq.go).
	apply *apply.Applier

	// following is the engine's watch over its own records, from which the charter is derived
	// (follow.go); nil before the engine starts. badRecords is the revision each record that
	// could not be placed was last said at, guarded by trigMu.
	followMu   sync.Mutex
	following  *follower
	badRecords map[string]int64
	// followWait bounds a caller's wait for the follow to show its write, and followRetry is
	// how long a refused follow waits before it is asked for again; the package's unless set.
	followWait, followRetry time.Duration
}

// New builds an engine over store, using resolver for trigger gates.
func New(store entity.Store, resolver task.Resolver) *Engine {
	e := &Engine{
		store: store, resolver: resolver, logger: slog.Default(),
		troubles: trouble.Log{Logger: slog.Default()},
		causal:   causal.Tracker{Logger: slog.Default()},
		control:  make(chan func(), 64),
		stopped:  make(chan struct{}),
		flow:     flow.NewRegistry(),
		tripPace: causal.DefaultTripPace,
		watches:  map[string]*ruleWatches{},
		kicks:    make(chan struct{}, 1),
		every:    reconcileEvery,

		badRecords:  map[string]int64{},
		followWait:  followWait,
		followRetry: followRetry,
	}
	e.causal.Trace = e.tracef
	e.writer = &writes.Writer{Store: store, Causal: &e.causal,
		Confine: func() match.Subtree { return e.confine },
		Holding: e.holding, OwnerOf: e.OwnerOf,
		Ctx:    func() context.Context { return e.bgctx },
		Logger: e.logger, Trace: e.tracef}
	e.claims = &claims.Book{Store: store, Owner: e.idOwner, Ctx: func() context.Context { return e.bgctx },
		Logger: e.logger, Trace: e.tracef}
	e.edge = &edge.Evaluator{Store: store, Troubles: &e.troubles, Trace: e.tracef, Reader: e.reader, HoldingRule: e.holdingRule}
	e.gates = &asking.Asker{Store: store, Resolver: resolver, Troubles: &e.troubles, Logger: e.logger, Trace: e.tracef,
		Owner: e.idOwner, Scope: func() string { return e.scope }, At: e.At,
		Selects: e.edge.StillSelects, Settled: e.settled, CheckAnswerers: e.checkGateAnswerers}
	e.apply = &apply.Applier{Shapes: map[string]string{}, Store: store, Writer: e.writer, Claims: e.claims, Flow: e.flow, Troubles: &e.troubles,
		Logger: e.logger, Trace: e.tracef,
		Owner: e.idOwner, Rule: e.rule, Reader: e.reader, Settled: e.settled, Park: func(l apply.Parked) { e.lot.Park(l) },
		Spawn:       func(id string, spec launch.Spec) task.Handle { return e.spawn(id, spec) },
		StartHooked: e.startHooked}
	e.lot = &parking.Lot{Store: store, Flow: e.flow, Apply: e.apply, Claims: e.claims, Logger: e.logger, Trace: e.tracef,
		Owner: e.idOwner, Rule: e.rule, Settled: e.settled, IsOpen: e.isOpen}
	e.pay = &hook.Payer{Store: store, Writer: e.writer, Claims: e.claims, Flow: e.flow, Apply: e.apply,
		Logger: e.logger, Trace: e.tracef,
		Owner: e.idOwner, Rule: e.rule, Reader: e.reader, Reconsider: e.reconsider,
		ParkedAt: func(c string, s entity.Ref) bool { return e.lot.At(c, s) },
		ParkedIn: func(c string, s entity.Ref) bool { return e.lot.In(c, s) }}
	e.tasks = &flow.Tracker{Flow: e.flow, Store: store, Pay: e.pay.Pay, Settled: e.settled, RecordHold: e.recordHold,
		IsOpen: e.isOpen, AwaitOpen: e.awaitOpen, Ctx: func() context.Context { return e.bgctx }}
	e.tree = &flowtree.View{Store: store, Logger: func() *slog.Logger { return e.logger },
		At: e.At, Owner: e.idOwner, MatchFlow: e.tasks.MatchFlow,
		Live:   func(id string) bool { _, ok := e.flow.Live(id); return ok },
		HeldBy: e.flow.HeldBy, Holding: e.holding, Covering: e.Covering, RuleNamed: e.triggerNamed}
	e.causal.Cap = e.chainCap
	return e
}

func (e *Engine) SetSpawner(s Spawner) { e.spawn = s }

// SetDeadlineMover installs what moves a standing question's deadline, which is viffd's: the
// instant is stamped on the question's record and a timer settles it, and both are kept where
// the record is. A gate reading its date from the subject calls it when the date is edited.
func (e *Engine) SetDeadlineMover(m func(scope, id string, at time.Time) error) {
	e.gates.MoveDeadline = m
}

// SetOfferCheck sets what an install checks a spawn against: whether some runner offers its doer
// and holds its environment, as the runners described themselves. The launch is the spawn as
// written, with its templated values standing in. Optional: with none set, the firing says.
func (e *Engine) SetOfferCheck(f func(l runner.Launch) error) { e.offerCheck = f }

// SetScope names the scope this engine acts in — a named scope, or "" for
// baseline. Set before anything is installed, because it is stamped on what this engine
// persists.
//
// It exists because a scoped store READS BASELINE THROUGH: listing `trigger:rule:*` in a
// scope returns baseline's rules and the scope's own, with nothing on the record to tell
// them apart, so a restore either resurrects nothing or installs the whole baseline charter
// into one scope. Neither is what `viff c -a --scope me` promised. The
// scope's name on the record answers it exactly, at the one moment the answer is known: the
// install itself.
//
// A record carrying `scope: me` also answers the same question for a reader — `viff data
// get trigger:rule:x --scope me` says which scope the rule belongs to rather than
// leaving it to be inferred from which listing it turned up in.
func (e *Engine) SetScope(name string) { e.scope = name }

// Scope is the scope this engine acts in, "" for baseline.
func (e *Engine) Scope() string { return e.scope }

// SetLogger redirects engine logging. Debug carries dispatch detail (off by default),
// Warn carries misconfiguration an operator must act on.
func (e *Engine) SetLogger(l *slog.Logger) {
	e.logger = l
	e.troubles.Logger = l
	e.causal.Logger = l
	e.claims.Logger = l
	e.writer.Logger = l
	e.apply.Logger = l
	e.gates.Logger = l
	e.pay.Logger = l
	e.lot.Logger = l
}

// Troubles is what went wrong at each rule's firings, the latest of each kind.
func (e *Engine) Troubles() []trouble.Record { return e.troubles.List() }

// TroubleCounts is how many firings failed and how many commits went unread.
func (e *Engine) TroubleCounts() (failed, unread int) { return e.troubles.Counts() }
func (e *Engine) Store() entity.Store                 { return e.store }

// Fired reports how many entities triggers have acted on — the trace counter. It only ever
// rises: countFire increments per firing that proceeds and nothing decrements or persists it,
// so this is cumulative for the life of THIS engine, and a test reading 0 is asserting that
// nothing has fired at all rather than that nothing is in flight. What is in flight is Flows.
func (e *Engine) Fired() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.fired
}

// Start subscribes to the viff instance (synchronously, before returning) and runs the
// dispatch loop in the background until ctx is cancelled. Subscribing before Start
// returns means changes produced right after Start are never missed.
//
// The loop services the control plane with strict priority over observation
// (steering outranks observation): all pending control is drained before any change
// is dispatched, and while paused no change is dispatched at all — so control can
// never queue behind an observation backlog. See docs/deployment-and-steering.md.
func (e *Engine) Start(ctx context.Context) {
	e.bgctx = ctx // bounds what the engine starts in the background — cancelled on stop
	e.sayStarted()
	e.cursor = e.store.Rev() // start live from now; Observe() delivers rev>cursor
	// NO PATTERNS: this loop asks each commit whether it touched what a rule reads
	// (Trigger.touches), which the commit answers from its own delta. The task records it acts
	// on per entity are watched where they stand, below.
	ch, unsub := e.store.Observe()
	go e.loop(ctx, ch, unsub)
	e.watchTaskRecords(ctx)
	e.startReconciler(ctx)
	// The charter, from its records: what stands is placed, and what is written from here is
	// followed (follow.go).
	e.follow(ctx)
}

// startReconciler runs the reconciler under ctx, once, and asks for a pass: the caller has just
// placed rules for it, whether or not it was running already.
func (e *Engine) startReconciler(ctx context.Context) {
	if !e.reconciling.Swap(true) {
		go e.reconcile(ctx)
	}
	e.kick()
}

// ObserveScoped puts the engine in per-trigger (subtree) observation mode: it opens
// NO root watch. Each trigger added afterward gets its own watch on exactly the
// (system,kind) subtree it matches — the docd-aligned model (watch what you match,
// not the whole viff instance). Used for a scoped engine; ctx
// bounds every subtree watcher, so cancelling it stops them all. Baseline engines use
// Start instead. Actions still run on this engine's (scoped) store and spawner.
func (e *Engine) ObserveScoped(ctx context.Context) {
	e.bgctx = ctx
	e.sayStarted()
	e.subtree = true
	// Any trigger added before we entered subtree mode (e.g. the baseline charter seeded at
	// startup) has no watch: it goes back to pending, for the reconciler to arm, so entering
	// subtree mode is independent of whether triggers were added before or after this call.
	e.trigMu.Lock()
	for _, t := range e.triggers {
		e.hold(t, cause{causePass, ""})
	}
	e.triggers = nil
	e.trigMu.Unlock()
	if e.opened == nil {
		e.opened = make(chan struct{})
	}
	e.startReconciler(ctx)
	e.follow(ctx)
	go e.open(ctx)
	// Watch the task:instance mirror subtree directly, independent of any charter trigger:
	// this drives reaping and completion-hook (onX) application in scoped mode, where no root
	// dispatch loop runs.
	// Where the records are, and at their own length: a run's record is `mirror.Ref(id)`, so the
	// watch is on the place above it and reports each record whole.
	e.watchTaskRecords(ctx)
}

// watchTaskRecords opens the watch the completion path reads: the task records, at their own
// length, wherever the engine runs (reapLoop).
func (e *Engine) watchTaskRecords(ctx context.Context) {
	at := mirror.Ref("").Segs() // mirror.task.instance.<id>, without the id
	at = at[:len(at)-1]         // …and without the kind: a run record is taskish too
	if ch, unsub, err := e.store.WatchSubtree(len(at)+2, at...); err == nil {
		go e.tasks.ReapLoop(ctx, ch, unsub)
	} else {
		// A task's record reaching its end is what retires the task and runs its hook, and this
		// watch is where the engine sees that.
		e.logger.Error("the task records cannot be watched; tasks this engine tracks will not end", "err", err)
	}
}

func (e *Engine) loop(ctx context.Context, ch <-chan entity.Commit, unsub func()) {
	defer close(e.stopped) // unblock any do() waiting once the loop is gone
	defer unsub()
	for {
		e.drainControl() // steering outranks observation: all pending control first
		if e.paused {
			// Paused: service control only. No observation is consumed and nothing
			// is buffered here — on resume we replay from the cursor (catchUp).
			select {
			case <-ctx.Done():
				return
			case fn := <-e.control:
				fn()
			}
			continue
		}
		// Reconcile the cursor to current (level-triggered): after a pause, a flow
		// parked at a long gate, or dropped live events, replay the gap from the
		// store rather than relying on a held buffer.
		if e.cursor < e.store.Rev() {
			e.catchUp(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case fn := <-e.control:
			fn()
		case c, ok := <-ch:
			if !ok {
				return
			}
			e.consume(ctx, c)
		}
	}
}

// consume treats a live commit as a low-latency doorbell, not the source of truth:
// if it is anywhere ahead of the cursor, reconcile the whole gap from the store via
// catchUp (Since). This keeps the engine correct without trusting live contiguity
// or assuming the backend's revisions are dense — logd commits are monotonic but
// sparse. All the cursor ever asks is "greater than".
func (e *Engine) consume(ctx context.Context, c entity.Commit) {
	if c.Rev > e.cursor {
		e.catchUp(ctx)
	}
}

// catchUp replays commits since the cursor from the store (a revision query), in
// order — the cursor-based catch-up that makes a hold cost a cursor, not a buffer.
//
// ONLY AN EXPIRED CURSOR RESYNCS. Skipping to current is how work gets DROPPED — every commit
// between the cursor and now goes undispatched, so a rule that should have fired never does —
// and it is the right answer for exactly one failure: the history is gone and no amount of
// asking will bring it back. Every other failure (the store unreachable, the replay cut off at
// its budget, a watch ended under it) leaves the cursor where it is, so the next pass asks
// again for the same gap. Reported as one bit, all of them resynced (git-issue
// 3qf2z59dh12ksdazg9n0).
//
// A partial replay is dispatched before either decision: those commits happened, and advancing
// over them is what makes the next attempt smaller.
func (e *Engine) catchUp(ctx context.Context) {
	commits, err := e.store.Since(e.cursor)
	for _, c := range commits {
		if c.Rev <= e.cursor {
			continue // Since is ordered and monotonic; skip anything not ahead
		}
		e.cursor = c.Rev
		e.dispatch(ctx, c)
	}
	switch {
	case err == nil:
	case errors.Is(err, entity.ErrReplayTooOld):
		e.tracef("cursor %d is older than the store retains; resync to current: %v", e.cursor, err)
		e.cursor = e.store.Rev()
	default:
		e.tracef("catch-up from cursor %d did not complete, and the cursor stands: %v", e.cursor, err)
	}
}

// drainControl runs every pending control closure (non-blocking) — the priority
// step that makes steering outrank observation.
func (e *Engine) drainControl() {
	for {
		select {
		case fn := <-e.control:
			fn()
		default:
			return
		}
	}
}

// do enqueues fn on the loop goroutine and waits until it has run — so control is
// serialized with dispatch and applied ahead of observation. Requires a started
// engine (the loop is what drains control).
func (e *Engine) do(fn func()) {
	done := make(chan struct{})
	select {
	case e.control <- func() { fn(); close(done) }:
	case <-e.stopped:
		return // loop has exited (ctx cancelled); nothing will run the closure
	}
	select {
	case <-done:
	case <-e.stopped: // loop exited before running it — don't hang
	}
}

// Pause holds the loop: no further changes dispatch until Resume. Synchronous —
// returns once applied. Steering, out-of-band from the observation stream.
func (e *Engine) Pause() { e.do(func() { e.paused = true; e.tracef("paused (control)") }) }

// Resume lifts a Pause; buffered changes then dispatch.
func (e *Engine) Resume() { e.do(func() { e.paused = false; e.tracef("resumed (control)") }) }

// Do runs fn on the control plane — serialized with dispatch, serviced ahead of
// observation. The generic steering primitive (rebind a trigger, cancel a flow,
// inject a steer) until those get typed methods. Synchronous.
func (e *Engine) Do(fn func()) { e.do(fn) }

// dispatch evaluates one COMMIT against every trigger. Firing is off the observe goroutine so
// a blocking gate (a human) never stalls the loop.
//
// The commit is the unit throughout: a trigger's rule is a question about the store at a
// revision, not about one entity, so every trigger is asked once and the commit's changes are
// only consulted to decide whether asking is worth it (Trigger.touches). Reaping runs off its
// own watch now (watchTaskRecords), so this asks every trigger and nothing else.
func (e *Engine) dispatch(ctx context.Context, c entity.Commit) {
	e.trigMu.Lock()
	trigs := make([]rules.Trigger, len(e.triggers))
	copy(trigs, e.triggers)
	e.trigMu.Unlock()
	e.causal.SubjectsMoved(c) // a paced firing about an entity this commit wrote is stale; let it go
	for i := range trigs {
		// AS THE RULE'S OWNER SEES IT: a change to what the owner may not read is not a
		// change this rule is woken by, and the skip is asked of the narrowed commit so a
		// rule whose only visible change was withheld does not evaluate on it either.
		seen := e.visibleTo(trigs[i], c)
		if !trigs[i].Touches(seen) {
			continue // nothing it reads changed; the verdict cannot have (see touches)
		}
		e.evaluate(ctx, trigs[i], seen)
	}
}

// reader is the store a rule READS through: the engine's store acting as the rule, so that a
// charter reads as its owner and matches only what its owner can read. A store that
// attributes nothing — a test's raw store — is read as it is.
func (e *Engine) reader(name string) entity.Store {
	if entity.PolicyOf(e.store) == nil {
		return e.store
	}
	return entity.As(e.store, e.writer.Principal(name))
}

// visibleTo is a commit as the rule's owner may see it.
func (e *Engine) visibleTo(t rules.Trigger, c entity.Commit) entity.Commit {
	r := e.reader(t.Name)
	if r == e.store {
		return c
	}
	return c.Only(func(ref entity.Ref) bool {
		ok, err := entity.Holds(r, entity.PrincipalOf(r), entity.Read, ref)
		return err == nil && ok
	})
}

// tracef is the engine's running commentary on what it is doing — every dispatch, gate
// and flow decision. It is Debug, so it costs nothing until someone turns it on.
func (e *Engine) tracef(format string, a ...any) {
	if e.logger == nil || !e.logger.Enabled(context.Background(), slog.LevelDebug) {
		return // the Sprintf is the expensive part; skip it when nobody is listening
	}
	e.logger.Debug(fmt.Sprintf(format, a...))
}
