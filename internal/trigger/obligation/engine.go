package obligation

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/trigger/design/kind"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// Rules is what the reconciler asks of a rule revision's content. Every answer is worked out
// when it is asked for; none is kept.
type Rules interface {
	// Shape is the revision's shape.
	Shape(rev queue.Rev) (*Shape, error)
	// Matched is the subjects the revision matches at a commit: nobody unless the commit
	// changed something the rule reads; then every subject it matches in the state at the
	// commit, changed by the commit or not. The commit that made the revision stand is a
	// change to everything it reads.
	Matched(rev queue.Rev, commit int64) ([]entity.Ref, error)
	// Standing is every subject the revision matches as things stand: what a rule looks at
	// once where history no longer reaches the cursor.
	Standing(rev queue.Rev) ([]entity.Ref, error)
	// Matches reports whether the subject matches the revision as things stand.
	Matches(rev queue.Rev, subject entity.Ref) (bool, error)
	// Work is the writes of the record's position, worked out now: from the state at the
	// firing for the rule's own action and its elements, and from the subject as it stands and
	// the task that ended for a hook.
	Work(r Record) (Work, error)
}

// Work is a position's writes, worked out.
type Work struct {
	Patch entity.Payload // what is merged at the subject; nil writes the mark alone
	// When is what the patch was worked out from, as conditions of the write: the subject as it
	// was read, where the patch is a function of it. A write they refuse is worked out again.
	When    []entity.Require
	Removes bool      // the patch removes the subject
	Derives []Derived // what it derives, each an address that is a function of the rule and the subject
	Trouble string    // why the patch could not be worked out: it is skipped
}

// Derived is one entity a position derives.
type Derived struct {
	At    entity.Ref
	Value entity.Payload
}

// Out is where an outside record is: a task, or an ask.
type Out uint8

const (
	Owed           Out = iota // the firing's record names it; its own record does not stand
	Created                   // a task: created, given to a runner or not. An ask: to be put
	InHand                    // a runner has the task; the ask is put
	Held                      // an ask a suspension withdrew, to be put again at the lift
	EndedDone                 // a task done; an ask settled on proceed
	EndedFailed               // a task failed; an ask settled otherwise
	EndedCancelled            // a task cancelled; an ask withdrawn for good
)

func (o Out) open() bool { return o == Created || o == InHand }

// live is open, or an ask a suspension withdrew to be put again: what the commit that removes
// its record, or a cancel, withdraws for good.
func (o Out) live() bool  { return o.open() || o == Held }
func (o Out) ended() bool { return o >= EndedDone }

// State is an outside record as it was read.
type State struct {
	Out    Out
	Runner bool           // a task's record names its runner
	AsRead entity.Require // the condition that an ask is as it was read: its answer, or none
	run    mirror.Run
}

// Tasks is what the reconciler asks about the tasks firings start, beyond their records, which
// it reads and writes itself (pkg/mirror).
type Tasks interface {
	// Spec is what the record's position starts: what its task's record is opened with. refused
	// says why it cannot be started at all: no runner offers it, or it is outside its limits.
	Spec(r Record) (m mirror.Meta, refused string, err error)
	// Runner is the runner the task is given to, or why it cannot be started at all, as Spec
	// says it.
	Runner(r Record, id string) (addr, name, subject, refused string, err error)
	// Work asks the runner the task's record names to work it. It is repeatable: a runner
	// that has the task is attached to.
	Work(r Record, id string) error
	// Refuse leaves the record of a task that cannot be started at all: by the id the task
	// would have had, ended failed with the reason, as a task that failed is. It is repeatable,
	// and a record that already stands at the id is left as it is.
	Refuse(r Record, id, why string) error
	// Hold, Resume and Cancel ask the task's runner for that. Each is repeatable.
	Hold(id string) error
	Resume(id string) error
	Cancel(id string) error
	// Lost reports that nothing can work the task any more; Overdue, that it was asked to
	// cancel and has not ended within the cancel's time limit.
	Lost(id string) (bool, error)
	Overdue(id string) (bool, error)
}

// Asks is the asks of a rule's gates: their records are theirs, and the reconciler reads how
// each stands and asks for it to be created, put, withdrawn and put again.
type Asks interface {
	// Name is the full id of the ask a firing poses at a gate: an ask of the rule, the gate
	// and the subject still open is joined, and once that has settled the next is a new one.
	Name(r Record, gate string) (string, error)
	State(id string) (State, error)
	// Create makes the ask's record, by its id, where it is absent.
	Create(as entity.Store, r Record, gate, id string) (bool, error)
	// Put puts the ask to whoever answers it. It is repeatable.
	Put(r Record, id string) error
	// Withdraw is the write that withdraws an open ask, which the system makes as part of a
	// commit of its own: marked as a suspension's, to be put again, or for good.
	Withdraw(id string, suspension bool) (at entity.Path, value any)
	// Repose makes an ask a suspension withdrew one to be put again, under the same id.
	Repose(as entity.Store, r Record, id string) (bool, error)
}

// Chains is the throttle on rules that keep firing each other through the store
// (docs/cycle-throttle.md). All of it is memory: an engine that has just started knows no
// chain, and a firing then runs without waiting.
type Chains interface {
	// Taken is asked once of a firing just taken, whose subject still matches, before its
	// first step: whether its chain has run past the bound. Then it waits that long before
	// the step; or, where refuse is said, it is not to run at all.
	Taken(r Record) (wait time.Duration, refuse bool)
	// Wrote says that a write the rule made for the record's position landed at a commit.
	// timed says a task of the firing's had ended before it: real time has passed in the
	// firing, and its chain does not go on through the write.
	Wrote(r Record, commit int64, timed bool)
}

// pacing is what the engine remembers of a firing for Chains: until when it waits, whether it
// is refused, and whether a task of its own has ended.
type pacing struct {
	asked  bool
	until  time.Time // zero: it does not wait
	refuse bool
	timed  bool
}

// Engine is the reconciler. It keeps nothing that decides anything: derived is which
// positions' derives it has made since it started, which only saves making them again, and
// paced is the throttle's (Chains).
type Engine struct {
	System entity.Store
	Rules  Rules
	Tasks  Tasks
	Asks   Asks
	// As is the store a rule revision's principal writes through; entity.As of System if nil.
	As func(principal string) entity.Store
	// Chains throttles chains of firings; nil throttles nothing.
	Chains Chains
	// Troubled, where given, is told what went wrong at a firing's position that leaves no
	// task to say it: a patch that could not be worked out, a write the store refuses the
	// rule, a spawn that cannot be started. It is for whoever reads the rules' troubles;
	// nothing is decided by it.
	Troubled func(r Record, why string)
	// Now is the clock a throttled firing waits by; time.Now if nil.
	Now func() time.Time

	mu      sync.Mutex
	derived map[string]bool    // by firing and position; one no longer standing there is dropped each round
	paced   map[string]*pacing // by firing; a firing no longer standing is dropped each round
	fired   int                // firings that left the gate for their action since the engine started
	looked  int64              // the last commit looked at with nothing to take there; losing it only means looking again
	pace    queue.Pace         // as of the end of the last round that did not fail
	stale   bool               // a write of the last round was refused: what it was worked out from had changed
}

// Fired is how many firings have left the gate for their action since this engine started.
func (e *Engine) Fired() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.fired
}

func (e *Engine) troubled(r Record, why string) {
	if e.Troubled != nil {
		e.Troubled(r, why)
	}
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// pacingOf is what is remembered of a firing, made where there is nothing yet. Called with
// e.mu held.
func (e *Engine) pacingOf(id string) *pacing {
	if e.paced == nil {
		e.paced = map[string]*pacing{}
	}
	p := e.paced[id]
	if p == nil {
		p = &pacing{}
		e.paced[id] = p
	}
	return p
}

// throttled asks the throttle about a firing just taken, once, and reports what it said:
// wait, while the time it was told to wait has not passed; refuse, that it is not to run.
func (e *Engine) throttled(r Record) (wait, refuse bool) {
	if e.Chains == nil {
		return false, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pacingOf(r.ID())
	if !p.asked {
		p.asked = true
		d, no := e.Chains.Taken(r)
		if p.refuse = no; !no {
			p.until = e.now().Add(d)
		}
	}
	if p.refuse {
		return false, true
	}
	if p.until.IsZero() {
		return false, false
	}
	if e.now().Before(p.until) {
		return true, false
	}
	p.until = time.Time{}
	return false, false
}

// wrote tells the throttle of a write the rule made for the record.
func (e *Engine) wrote(r Record, commit int64) {
	if e.Chains == nil || commit == 0 {
		return
	}
	e.mu.Lock()
	timed := e.pacingOf(r.ID()).timed
	e.mu.Unlock()
	e.Chains.Wrote(r, commit, timed)
}

// Due is when the first firing the throttle has waiting may go; ok is false where none waits.
// It is pacing: a round made then takes its step.
func (e *Engine) Due() (at time.Time, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range e.paced {
		if !p.until.IsZero() && (!ok || p.until.Before(at)) {
			at, ok = p.until, true
		}
	}
	return at, ok
}

// forget drops what is remembered of firings that no longer stand.
func (e *Engine) forget(standing []Record) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.paced) == 0 && len(e.derived) == 0 {
		return
	}
	is := make(map[string]bool, len(standing))
	at := make(map[string]bool, len(standing))
	for _, r := range standing {
		is[r.ID()] = true
		at[e.derivedKey(r)] = true
	}
	// A firing's derives are remembered for the position it is at, and no longer.
	for k := range e.derived {
		if !at[k] {
			delete(e.derived, k)
		}
	}
	for id := range e.paced {
		if !is[id] {
			delete(e.paced, id)
		}
	}
}

func (e *Engine) as(rev queue.Rev) entity.Store {
	if e.As != nil {
		return e.As(rev.Principal())
	}
	return entity.As(e.System, rev.Principal())
}

// Init makes the engine's places stand: the firing obligation records', held out to every rule
// revision to read, since a rule's write is conditional on its record; the suspensions', held
// out the same way; and the cursor, at the head where the engine has never run here.
func Init(system entity.Store) error {
	every := entity.Via(entity.ViffRef("trigger", "request", entity.Everyone))
	for _, ref := range []entity.Ref{entity.RefAt(firingsAt...), suspendedAt} {
		grant := entity.Grant{At: ref.Segs(), To: map[entity.Level][]string{entity.Read: {every}}}
		_, _, err := system.Write(entity.Write{At: ref.At(), Value: entity.Obj{}.Payload(), When: []entity.Require{entity.Created()}, Grants: []entity.Grant{grant}})
		if errors.Is(err, entity.ErrStands) {
			// ErrStands is also a perms record standing for a place that does not itself stand
			// (the server seeds one for the suspensions). The place is made to stand all the
			// same: every step reads it, and the store answers a read of what is absent from
			// the nearest thing above it that stands.
			if err = entity.AddGrant(system, ref, grant); err == nil {
				_, _, err = system.Write(entity.Write{At: ref.At(), Value: entity.Obj{}.Payload(), When: []entity.Require{entity.Created()}})
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", ref, err)
		}
	}
	head := system.(interface{ Rev() int64 }).Rev()
	if _, _, err := system.Write(entity.Write{At: cursorRef.At(), Value: entity.Obj{"at": head}.Payload(), When: []entity.Require{entity.Created()}}); err != nil {
		return fmt.Errorf("the cursor: %w", err)
	}
	return nil
}

// view is a record with what a step decides on, all read now.
type view struct {
	r         Record
	k         kind.Key // the firing, as the model names it
	shape     *Shape
	cancelled bool        // its revision is cancelled
	sus       suspensions //
	covered   bool        // a suspension covers it
	out       []State     // its outside records, in order
	m         made        // the mark of its position's writes, where a step has read it (Engine.made)
}

// made is what the subject says of the writes of the record's position, and what this engine
// has made of their derives.
type made struct {
	mark    entity.Payload
	stands  bool // the mark stands
	removed bool // no mark stands and none will: the patch removed the subject (Start reads it)
	trouble bool // the mark carries a trouble: the patch could not be worked out, and was skipped
	derives bool // the mark carries derives
	now     bool // this engine has made them
}

// made reads the mark of the record's position into the view.
func (e *Engine) made(v *view) error {
	mark, marked, err := e.marked(v.r)
	if err != nil {
		return err
	}
	m := made{mark: mark, stands: marked}
	if marked {
		m.trouble = entity.Str(mark, "trouble") != ""
		ds := ir.Uncomment(entity.Get(mark, "derives"))
		m.derives = ds != nil && len(ds.Values) > 0
	}
	e.mu.Lock()
	m.now = e.derived[e.derivedKey(v.r)]
	e.mu.Unlock()
	v.m = m
	return nil
}

// What a step reads of the mark, after Engine.made. bare says nothing where no mark stands:
// the derives are the mark's.
func (v *view) acked() bool      { return kind.Acked.Saw(v.k, v.m.stands || v.m.removed) }
func (v *view) skipped() bool    { return kind.Skipped.Saw(v.k, v.m.trouble) }
func (v *view) bare() bool       { return kind.Bare.Saw(v.k, !v.m.derives) }
func (v *view) derivedNow() bool { return kind.DNow.Saw(v.k, v.m.now) }

// held: a suspension holds it. A record at an onCancelled, under a cancelled revision, is not
// held by one.
func (v *view) held() bool { return v.covered && !(v.cancelled && v.r.At.Cancelling()) }

// stopped: its revision is cancelled, and it is not at an onCancelled.
func (v *view) stopped() bool { return v.cancelled && !v.r.At.Cancelling() }

// WHAT A STEP READS OF A RECORD, SAID AS THE MODEL'S FACTS. A step asks its view through
// these, so each read is said once, here, and a step's guard says nothing of its own.

func (v *view) stands(ok bool) bool { return kind.Rec.Saw(v.key(), ok) }
func (v *view) isCancelled() bool   { return kind.Cancelled.Saw(v.k, v.cancelled) }
func (v *view) isCovered() bool     { return kind.Susp.Saw(v.k, v.covered) }
func (v *view) atGate() bool {
	return lp.SawAs(kind.At, v.k, kind.AtGate, v.r.At == Gate)
}
func (v *view) created() bool {
	return lp.SawAs(kind.Outside, v.k, kind.IsCreated, len(v.out) > 0 && v.out[0].Out == Created)
}

func (v *view) pending() bool { return kind.Pending.Saw(v.k, v.r.Pending) }
func (v *view) inHook() bool  { return kind.InHook.Saw(v.k, v.r.At.Hook()) }
func (v *view) atCanc() bool  { return kind.Canc.Saw(v.k, v.r.At.Cancelling()) }

// started: the record names an outside record. The rest are how that one ended.
func (v *view) started() bool {
	return !lp.SawAs(kind.Outside, v.k, kind.IsNone, len(v.out) == 0)
}
func (v *view) endedOK() bool {
	return lp.SawAs(kind.Outside, v.k, kind.IsEndedOK, len(v.out) > 0 && v.out[0].Out == EndedDone)
}
func (v *view) endedBad() bool {
	return lp.SawAs(kind.Outside, v.k, kind.IsEndedBad, len(v.out) > 0 && v.out[0].Out == EndedFailed)
}
func (v *view) endedCancelled() bool {
	return lp.SawAs(kind.Outside, v.k, kind.IsEndedCancelled, len(v.out) > 0 && v.out[0].Out == EndedCancelled)
}

// toCreate: the record names a first outside record, and that one's own record does not stand.
func (v *view) toCreate() bool {
	return lp.SawAs(kind.Outside, v.k, kind.IsToCreate, len(v.out) > 0 && v.out[0].Out == Owed)
}

// restNewAt: the i'th outside record, one after the first, is named and its own record does
// not stand. It says more than that some other is so: a step taken on it is taken where one is.
func (v *view) restNewAt(i int) bool {
	return kind.RNew.Saw(v.k, i > 0 && i < len(v.out) && v.out[i].Out == Owed)
}

// ended: what the record waits on first has ended.
func (v *view) ended() bool {
	return lp.SawAs(kind.Outside, v.k, kind.HasEnded, len(v.out) > 0 && v.out[0].Out.ended())
}

// The gate's other asks, as the model keeps them: whether some one of them is in each state.
// restEnded: every one has ended. restOK: every one was allowed. restBad: one was refused.
func (v *view) restEnded() bool {
	return !kind.RNew.Saw(v.k, v.rest(func(o Out) bool { return o == Owed })) &&
		!kind.ROpen.Saw(v.k, v.rest(Out.open)) &&
		!kind.RHeld.Saw(v.k, v.rest(func(o Out) bool { return o == Held }))
}
func (v *view) restBad() bool {
	return kind.RBad.Saw(v.k, v.rest(func(o Out) bool { return o == EndedFailed }))
}
func (v *view) restOK() bool {
	return !v.restBad() && !kind.RCanc.Saw(v.k, v.rest(func(o Out) bool { return o == EndedCancelled }))
}

// open: the first outside record stands and has not ended. heldBySuspension: it is an ask a
// suspension withdrew. restOpen, restHeld: so of some other of the gate's asks.
func (v *view) open() bool {
	return lp.SawAs(kind.Outside, v.k, kind.IsOpen, len(v.out) > 0 && v.out[0].Out.open())
}
func (v *view) heldBySuspension() bool {
	return lp.SawAs(kind.Outside, v.k, kind.IsHeld, len(v.out) > 0 && v.out[0].Out == Held)
}
func (v *view) restOpen() bool { return kind.ROpen.Saw(v.k, v.rest(Out.open)) }

// restOpenAt: the i'th outside record, one after the first, is open. It says more than that
// some other is: a step taken on it is taken where one is.
func (v *view) restOpenAt(i int) bool {
	return kind.ROpen.Saw(v.k, i > 0 && i < len(v.out) && v.out[i].Out.open())
}
func (v *view) restAllowed() bool {
	return kind.ROK.Saw(v.k, v.rest(func(o Out) bool { return o == EndedDone }))
}
func (v *view) restHeld() bool {
	return kind.RHeld.Saw(v.k, v.rest(func(o Out) bool { return o == Held }))
}

// firstRest: the first outside record after the first that is so, and whether it is the only
// one.
func (v *view) firstRest(is func(Out) bool) (i int, last bool) {
	n := 0
	for j := len(v.out) - 1; j >= 1; j-- {
		if is(v.out[j].Out) {
			i = j
			n++
		}
	}
	return i, n == 1
}

// rest: some outside record after the first is so.
func (v *view) rest(is func(Out) bool) bool {
	for i := 1; i < len(v.out); i++ {
		if is(v.out[i].Out) {
			return true
		}
	}
	return false
}

func (v *view) runnerNamed() bool { return kind.Runner.Saw(v.k, v.out[0].Runner) }

// key is the firing's key; the zero key where no record stands.
func (v *view) key() kind.Key {
	if v == nil {
		return kind.Key{}
	}
	return v.k
}

func (e *Engine) view(id string) (*view, bool, error) {
	lp.Look()
	r, ok, err := Get(e.System, id)
	if err != nil {
		return nil, false, err
	}
	var k kind.Key
	if lp.On && ok {
		k = keyOf(r)
	}
	if !ok {
		return nil, false, nil
	}
	v := &view{r: r, k: k}
	if v.shape, err = e.Rules.Shape(r.Rev); err != nil {
		return nil, false, err
	}
	cancelled, err := queue.Cancelled(e.System, r.Rev)
	if err != nil {
		return nil, false, err
	}
	v.cancelled = cancelled
	if v.sus, err = readSuspensions(e.System); err != nil {
		return nil, false, err
	}
	v.covered = v.sus.cover(r)
	if v.out, err = e.outside(r); err != nil {
		return nil, false, err
	}
	if lp.On {
		v.found()
	}
	return v, true, nil
}

// firing is the record as the model has it: every fact of the model's that a read of the record
// and its outside records settles. It is the one place that says what the store means in the
// model's words; what a step reads through the accessors above must agree with it
// (TestWhatAViewSaysAtEveryStateOfTheModel).
func (v *view) firing() kind.Firing {
	s := kind.Firing{Rec: true, At: kind.Action, Susp: v.covered, Cancelled: v.cancelled,
		InHook: v.r.At.Hook(), Canc: v.r.At.Cancelling(), Pending: v.r.Pending}
	if v.r.At == Gate {
		s.At = kind.Gate
	}
	if len(v.out) > 0 {
		s.Out, s.Runner = outOf(v.out[0].Out), v.r.At != Gate && v.out[0].Runner
	}
	for _, o := range v.out[min(1, len(v.out)):] {
		switch o.Out {
		case Owed:
			s.RNew = true
		case Created, InHand:
			s.ROpen = true
		case Held:
			s.RHeld = true
		case EndedDone:
			s.ROK = true
		case EndedFailed:
			s.RBad = true
		default:
			s.RCanc = true
		}
	}
	return s
}

// found says what the record and its outside records were read to be. Of the record that is
// what the engine's own steps said they left, said again from the store; of the outside
// records the engine makes some of what happens and the runners, the ask system and whoever
// votes make the rest, unseen until read. A run set beside the model has those changes from
// here, and a step that said it left what the store does not hold is found at the next read.
func (v *view) found() {
	s := v.firing()
	kind.Rec.Found(v.k, s.Rec)
	kind.At.Found(v.k, s.At)
	kind.InHook.Found(v.k, s.InHook)
	kind.Canc.Found(v.k, s.Canc)
	kind.Pending.Found(v.k, s.Pending)
	kind.Outside.Found(v.k, s.Out)
	kind.Runner.Found(v.k, s.Runner)
	kind.RNew.Found(v.k, s.RNew)
	kind.ROpen.Found(v.k, s.ROpen)
	kind.RHeld.Found(v.k, s.RHeld)
	kind.ROK.Found(v.k, s.ROK)
	kind.RBad.Found(v.k, s.RBad)
	kind.RCanc.Found(v.k, s.RCanc)
}

// outOf is an outside record's state as the model names it.
func outOf(o Out) kind.Out {
	switch o {
	case Owed:
		return kind.ToCreate
	case Created:
		return kind.Created
	case InHand:
		return kind.InHand
	case Held:
		return kind.Held
	case EndedDone:
		return kind.EndedOK
	case EndedFailed:
		return kind.EndedBad
	}
	return kind.EndedCancelled
}

// outside reads the outside records a record names, in order.
func (e *Engine) outside(r Record) ([]State, error) {
	var outs []State
	for _, out := range r.Outside {
		var st State
		var err error
		if r.At == Gate {
			st, err = e.Asks.State(out)
		} else {
			st, err = taskState(e.System, out)
		}
		if err != nil {
			return nil, err
		}
		if lp.On {
			// Where an outside record stands is said by the firing's record, not made from its key.
			at := mirror.Ref(out).Segs()
			if r.At == Gate {
				at = st.AsRead.At.Ref.Segs()
			}
			lp.StandsAt(kind.Outside, at)
		}
		outs = append(outs, st)
	}
	return outs, nil
}

// taskState reads a task's record.
func taskState(s entity.Store, id string) (State, error) {
	e, ok, err := s.Get(mirror.Ref(id))
	if err != nil || !ok {
		return State{Out: Owed}, err
	}
	st := State{Runner: entity.Str(e.Payload, "runner") != "", run: mirror.RunOf(e.Payload)}
	switch status := task.Status(entity.Str(e.Payload, "status")); status {
	case task.Created:
		st.Out = Created
	case task.Done:
		st.Out = EndedDone
	case task.Failed:
		st.Out = EndedFailed
	case task.Cancelled:
		st.Out = EndedCancelled
	default:
		st.Out = InHand
	}
	return st, nil
}

// asRecord is a commit of the system's about a record: conditional on the record as read, and,
// unless its revision is cancelled, on the revision not being cancelled and the suspensions as
// read.
func (v *view) asRecord() *tx {
	t := &tx{}
	t.require(entity.Require{At: v.r.Ref().At(), Pattern: entity.Exactly(v.r.read)})
	if !v.cancelled {
		t.require(v.r.Rev.NotCancelled(), v.sus.asRead())
	}
	return t
}

// carrying is the conditions of a write the rule makes for the record's position: the record
// carrying this position's writes, and, unless it is an onCancelled's under a cancelled
// revision, the revision not cancelled and the suspensions as read.
func (v *view) carrying() []entity.Require {
	when := []entity.Require{{At: v.r.Ref().At(), Pattern: entity.Obj{"at": string(v.r.At), "pending": true}.Payload()}}
	if !v.cancelled {
		when = append(when, v.r.Rev.NotCancelled(), v.sus.asRead())
	}
	return when
}

// move puts the record at its next position, with that position's writes owed.
func (t *tx) move(r Record, next Pos, ended string, how Ended, why string) {
	r.At, r.Pending, r.Outside, r.Ended, r.How, r.Why = next, true, nil, ended, how, why
	t.put(r.Ref().At(), entity.Raw(r.payload()))
}

// remove adds to a commit the removal of the record, and with it the giving up of the hold
// where it has it.
func (e *Engine) remove(t *tx, r Record) error {
	t.put(r.Ref().At(), entity.Removed())
	if err := e.dropTaskHolds(t, r); err != nil {
		return err
	}
	if r.Holding {
		return e.giveUp(t, r)
	}
	return nil
}

// dropTaskHolds adds to a commit in which a record leaves its position the removal of an
// operator's hold on the position's task, where one stands: the hold is on the task, and goes
// with the firing's wait on it.
func (e *Engine) dropTaskHolds(t *tx, r Record) error {
	if r.At == Gate {
		return nil
	}
	for _, id := range r.Outside {
		if _, held, err := TaskHeld(e.System, id); err != nil {
			return err
		} else if held {
			t.put(taskHoldRef(id).At(), entity.Removed())
		}
	}
	return nil
}

// giveUp adds to a commit the giving up of the hold, conditional on the hold as read: what it
// turned away stays on it, owed, and a hold that owes nothing is removed.
func (e *Engine) giveUp(t *tx, r Record) error {
	ref := holdRef(r.Rev, r.Subject)
	h, err := readHold(e.System, ref)
	if err != nil {
		return err
	}
	t.require(h.asRead(ref))
	if h.Firing == r.ID() {
		h.Firing = ""
		e.forgetTaken(&h)
		t.put(ref.At(), h.value())
	}
	return nil
}

// forgetTaken drops what a hold says is taken once the cursor is at or past it: no commit at
// or before the cursor is looked at again, so it has nothing left to say. The cursor only
// moves on, so a cursor read a moment ago is good enough.
func (e *Engine) forgetTaken(h *hold) {
	if h.Taken == 0 {
		return
	}
	if cursor, err := Cursor(e.System); err == nil && h.Taken <= cursor {
		h.Taken = 0
	}
}

// takeChunk is how many subjects one commit of a take holds. The store reads a record by
// decoding every entry that wrote it, whole, so an entry of some hundreds of records is paid
// for at every later read of any of them.
var takeChunk = 16

// taken is one subject a revision matched at a commit.
type taken struct {
	rev     queue.Rev
	subject entity.Ref
}

// Take looks at one commit after the cursor, and covers every rule standing at that commit.
// For each subject a rule matched there: a record at the gate, holding, and the hold, where
// nobody has it; `owed` on the hold where somebody does; and on the hold, that the commit is
// taken for that rule and subject.
//
// It is made in commits of at most takeChunk subjects. Each is conditional on each hold as
// read, which says the commit is not taken already, and for each rule on its revision not
// being cancelled, and on the cursor as read, behind the commit. It does not move the cursor: Pass
// does, once the commit is taken. So a take that stops part way is made again, and takes only
// what was not taken. Which rules stand is read at the commit looked at, not at the head.
//
// took says a record or an `owed` was written.
func (e *Engine) Take(commit int64) (took bool, err error) {
	took, _, err = e.take(commit)
	return took, err
}

// take is Take, and says also whether the commit is now taken whole: every subject matched
// there is taken, here or before, or its revision is cancelled. Only then may the cursor pass.
func (e *Engine) take(commit int64) (took, whole bool, err error) {
	cursor, err := Cursor(e.System)
	if err != nil || commit <= cursor {
		return false, err == nil, err
	}
	snap, err := e.System.AsOf(commit, queue.Slices()...)
	if err != nil {
		return false, false, err
	}
	stood, err := queue.Standing(snap)
	if err != nil {
		return false, false, err
	}
	var all []taken
	for _, rev := range stood {
		subjects, err := e.Rules.Matched(rev, commit)
		if err != nil {
			return false, false, err
		}
		for _, subject := range subjects {
			all = append(all, taken{rev, subject})
		}
	}
	for len(all) > 0 {
		n := min(takeChunk, len(all))
		t := &tx{}
		// Cancelled since: nothing is taken under it, and a mark is for good. Read once for all
		// of a commit, not once for each: a read for each rule at each commit was most of what
		// looking at a commit cost.
		gone, err := queue.AllCancelled(e.System)
		if err != nil {
			return took, false, err
		}
		wrote := false
		for _, p := range all[:n] {
			if gone[p.rev] {
				continue
			}
			w, err := e.takeInto(t, p.rev, p.subject, commit)
			if err != nil {
				return took, false, err
			}
			if w {
				t.require(p.rev.NotCancelled())
				wrote = true
			}
		}
		if wrote {
			// The cursor as read, behind this commit. It is not written here, and with one
			// engine nothing moves it meanwhile. With two, the other may have taken this
			// commit, passed it, and seen a firing give up its hold with what it said was
			// taken: the hold then reads as never taken, and only the cursor says otherwise.
			t.require(entity.Require{At: cursorRef.At(), Pattern: entity.Obj{"at": cursor}.Payload()})
			committed, err := e.commitTakes(t)
			if err != nil || !committed {
				// A hold or a cancel mark changed under it: the commit is looked at again.
				return took, false, err
			}
			took = true
		}
		all = all[n:]
	}
	return took, true, nil
}

// Pass moves the cursor to a commit at which, and before which, nothing is left to take. It is
// made now and then: losing it only means looking again at commits that did not match.
func (e *Engine) Pass(commit int64) (bool, error) {
	cursor, err := Cursor(e.System)
	if err != nil || commit <= cursor {
		return false, err
	}
	committed, _, err := e.System.Write(entity.Write{At: cursorRef.At(), Value: entity.Obj{"at": commit}.Payload(),
		When: []entity.Require{{Pattern: entity.Obj{"at": cursor}.Payload()}}})
	return committed, err
}

// TakeOwed takes the firing a hold turned away, once the hold is given up: at the commit
// recorded, under the revision that stood there, in one commit that clears `owed`. It does not
// look at the subject afresh. Under a cancelled revision nothing is taken, and `owed` is
// cleared all the same.
func (e *Engine) TakeOwed(rule queue.Rev, subject entity.Ref) (bool, error) {
	ref := holdRef(rule, subject)
	h, err := readHold(e.System, ref)
	if err != nil || !h.stands || h.Firing != "" || h.Owed == 0 {
		return false, err
	}
	rev := queue.Rev{At: h.Rev.At, Rule: h.Rev.Rule, N: h.OwedN}
	gone, err := queue.Cancelled(e.System, rev)
	if err != nil {
		return false, err
	}
	t := &tx{}
	t.require(h.asRead(ref))
	r := Record{Rev: rev, Subject: h.Subject, Matched: h.Owed, At: Gate, Holding: true}
	h.Owed, h.OwedN = 0, 0
	if gone {
		t.require(entity.Require{At: revMark(rev), Pattern: entity.Present()})
	} else {
		t.require(rev.NotCancelled())
		t.put(r.Ref().At(), entity.Raw(r.payload()))
		h.Firing = r.ID()
	}
	t.put(ref.At(), h.value())
	committed, _, err := t.commit(e.System)
	if committed && err == nil && !gone && lp.On {
		kind.Rec.Set(keyOf(r), true)
		kind.Holding.Set(keyOf(r), true)
	}
	return committed && err == nil, err
}

// revMark is where a revision's cancel mark stands.
func revMark(rev queue.Rev) entity.Path { return rev.NotCancelled().At }

// OwedHolds is the holds given up with a match owed: each is a firing to take (TakeOwed).
func OwedHolds(r entity.Reader) ([]queue.Rev, []entity.Ref, error) {
	es, err := entity.ListAtErr(r, holdsAt, len(holdsAt)+2, nil)
	if err != nil {
		return nil, nil, err
	}
	var rules []queue.Rev
	var subjects []entity.Ref
	for _, en := range es {
		h, err := holdOf(en.Payload)
		if err != nil {
			return nil, nil, err
		}
		if h.Firing == "" && h.Owed != 0 {
			rules, subjects = append(rules, h.Rev), append(subjects, h.Subject)
		}
	}
	return rules, subjects, nil
}

// verdict is what the gates have come to: decided when every ask has settled or been withdrawn
// for good; yes if every one settled on proceed; denied if one settled otherwise. One refusal
// does not decide it while another ask is open, and an ask a suspension withdrew decides
// nothing.
func (v *view) verdict() (yes, denied, decided bool) {
	yes, decided = true, true
	for _, st := range v.out {
		decided = decided && st.Out.ended()
		yes = yes && st.Out == EndedDone
		denied = denied || st.Out == EndedFailed
	}
	return yes && decided, denied && decided, decided
}

// Step is the move, and the remove: the record is due, no suspension covers it and its
// revision is not cancelled. One system commit puts it at its next position, with that
// position's writes owed, or removes it. It is conditional on the record as read, the revision
// not cancelled and the suspensions as read; and where it leaves the gate, on each ask as
// read.
//
// At the gate it is also what names the asks the firing poses, and it leaves the gate for the
// action only if every ask was allowed and the subject still matches, whatever was answered:
// a record whose subject no longer matches is removed, and the same commit withdraws the asks
// still open.
func (e *Engine) Step(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil || !ok || v.r.Pending || v.covered || v.cancelled || v.r.At.Cancelling() {
		return false, err
	}
	if v.r.At != Gate {
		return e.leave(v)
	}
	return e.gate(v)
}

// gate is Step for a record at its gate. Just taken, it names the asks the rule's gate poses,
// or goes on where the gate poses none. With its asks decided it goes on to the action, to the
// rule's onDenied, or is removed; and a record whose subject no longer matches is removed
// whatever was answered, the same commit withdrawing the asks still open.
func (e *Engine) gate(v *view) (bool, error) {
	if !v.stands(true) || !v.atGate() || v.pending() || v.isCovered() || v.isCancelled() || v.atCanc() {
		return false, nil
	}
	r := v.r
	matches, err := e.Rules.Matches(r.Rev, r.Subject)
	if err != nil {
		return false, err
	}
	matches = kind.Matches.Saw(v.k, matches)
	asked := v.started()
	t := v.asRecord()
	if !matches {
		sp := kind.Step.Begin(v.k)
		for i, st := range v.out {
			t.require(st.AsRead)
			if st.Out.live() {
				t.put(e.Asks.Withdraw(r.Outside[i], false))
			}
		}
		if err := e.remove(t, r); err != nil {
			sp.Cancel()
			return false, err
		}
		did, err := e.commit(t)
		if !did || err != nil {
			sp.Cancel()
			return false, err
		}
		kind.Rec.Set(v.k, false)
		kind.Holding.Set(v.k, false)
		kind.Outside.Set(v.k, kind.None)
		kind.RNew.Set(v.k, false)
		kind.ROpen.Set(v.k, false)
		kind.RHeld.Set(v.k, false)
		kind.ROK.Set(v.k, false)
		kind.RBad.Set(v.k, false)
		kind.RCanc.Set(v.k, false)
		sp.End()
		return true, nil
	}
	how := Done
	if !asked {
		// Just taken. Where its chain has run past the bound it waits here, or is removed
		// as one whose subject no longer matches is (Chains). The model does not have the
		// bound, and that removal is not said to it.
		if wait, refuse := e.throttled(r); wait {
			return false, nil
		} else if refuse {
			if err := e.remove(t, r); err != nil {
				return false, err
			}
			return e.commit(t)
		}
		if asks := kind.Asks.Saw(v.k, gatesOf(len(v.shape.Gates))); asks != kind.NoAsk {
			// The asks it poses, by their full ids.
			sp := kind.Step.Begin(v.k)
			for _, gate := range v.shape.Gates {
				name, err := e.Asks.Name(r, gate)
				if err != nil {
					sp.Cancel()
					return false, err
				}
				r.Outside = append(r.Outside, name)
			}
			t.put(r.Ref().At(), entity.Raw(r.payload()))
			did, err := e.commit(t)
			if !did || err != nil {
				sp.Cancel()
				return false, err
			}
			kind.Outside.Set(v.k, kind.ToCreate)
			if asks == kind.ManyAsks {
				kind.RNew.Set(v.k, true)
			}
			sp.End()
			return true, nil
		}
	} else {
		if !v.ended() || !v.restEnded() {
			return false, nil
		}
		for _, st := range v.out {
			t.require(st.AsRead)
		}
		switch {
		case v.endedOK() && v.restOK():
			how = Done
		case v.endedBad() || v.restBad():
			how = Failed
		default:
			how = Cancelled // withdrawn for good: not a yes, and not a refusal either
		}
	}
	next, more, err := v.shape.Next(r.At, how)
	if err != nil {
		return false, err
	}
	switch {
	case how == Failed:
		more = kind.HasDenied.Saw(v.k, more) // a refusal runs the rule's onDenied, where it has one
	case how == Cancelled:
		more = false // nothing follows a gate whose asks were withdrawn
	case !more:
		return false, fmt.Errorf("the rule %s has no action to go on to", r.Rev.Rule)
	}
	sp := kind.Step.Begin(v.k)
	if !more {
		if err := e.unmark(t, r); err != nil {
			sp.Cancel()
			return false, err
		}
		if err := e.remove(t, r); err != nil {
			sp.Cancel()
			return false, err
		}
		did, err := e.commit(t)
		if !did || err != nil {
			sp.Cancel()
			return false, err
		}
		kind.Rec.Set(v.k, false)
		kind.Holding.Set(v.k, false)
		kind.Outside.Set(v.k, kind.None)
		kind.RNew.Set(v.k, false)
		kind.ROpen.Set(v.k, false)
		kind.RHeld.Set(v.k, false)
		kind.ROK.Set(v.k, false)
		kind.RBad.Set(v.k, false)
		kind.RCanc.Set(v.k, false)
		sp.End()
		return true, nil
	}
	t.move(r, next, "", how, "")
	did, err := e.commit(t)
	if !did || err != nil {
		sp.Cancel()
		return false, err
	}
	kind.At.Set(v.k, kind.Action)
	kind.InHook.Set(v.k, how == Failed)
	kind.Outside.Set(v.k, kind.None)
	kind.RNew.Set(v.k, false)
	kind.ROpen.Set(v.k, false)
	kind.RHeld.Set(v.k, false)
	kind.ROK.Set(v.k, false)
	kind.RBad.Set(v.k, false)
	kind.RCanc.Set(v.k, false)
	kind.Pending.Set(v.k, true)
	sp.End()
	if how == Done {
		e.mu.Lock()
		e.fired++
		e.mu.Unlock()
	}
	return true, nil
}

// gatesOf is what the model knows of how many asks a gate poses.
func gatesOf(n int) kind.Gates {
	switch n {
	case 0:
		return kind.NoAsk
	case 1:
		return kind.OneAsk
	}
	return kind.ManyAsks
}

// leave is Step for a record at an action: it has ended, or started nothing. What follows is
// the rule's shape, read in one place.
func (e *Engine) leave(v *view) (bool, error) {
	if !v.stands(true) || v.atGate() || v.pending() || v.isCovered() || v.isCancelled() || v.atCanc() {
		return false, nil
	}
	r := v.r
	var how Ended
	switch {
	case !v.started(), v.endedOK():
		how = Done
	case v.endedBad():
		how = Failed
	case v.endedCancelled():
		how = Cancelled
	default:
		return false, nil
	}
	next, more, err := v.shape.Next(r.At, how)
	if err != nil {
		return false, err
	}
	hook := false
	if how == Cancelled {
		more = kind.HasCanc.Saw(v.k, more)
	} else {
		nk := kind.Next.Saw(v.k, nextKind(next, more))
		more, hook = nk != kind.NoNext, nk == kind.NextHook
	}
	t := v.asRecord()
	if !more {
		sp := kind.Step.Begin(v.k)
		if err := e.unmark(t, r); err != nil {
			sp.Cancel()
			return false, err
		}
		if err := e.remove(t, r); err != nil {
			sp.Cancel()
			return false, err
		}
		did, err := e.commit(t)
		if !did || err != nil {
			sp.Cancel()
			return false, err
		}
		kind.Rec.Set(v.k, false)
		kind.Holding.Set(v.k, false)
		kind.At.Set(v.k, kind.Gate)
		kind.InHook.Set(v.k, false)
		kind.Outside.Set(v.k, kind.None)
		kind.Runner.Set(v.k, false)
		kind.Pending.Set(v.k, false)
		kind.Canc.Set(v.k, false)
		sp.End()
		return true, nil
	}
	sp := kind.Step.Begin(v.k)
	ended := ""
	if len(r.Outside) > 0 {
		ended = r.Outside[0]
	}
	if err := e.dropTaskHolds(t, r); err != nil {
		sp.Cancel()
		return false, err
	}
	if ended != "" && e.Chains != nil {
		// A task of the firing's has ended: its chain goes no further (Chains).
		e.mu.Lock()
		e.pacingOf(r.ID()).timed = true
		e.mu.Unlock()
	}
	t.move(r, next, ended, how, "")
	did, err := e.commit(t)
	if !did || err != nil {
		sp.Cancel()
		return false, err
	}
	if how == Cancelled {
		kind.Canc.Set(v.k, true)
		kind.InHook.Set(v.k, true) // an onCancelled is a hook
	} else {
		kind.InHook.Set(v.k, hook)
	}
	kind.Outside.Set(v.k, kind.None)
	kind.Runner.Set(v.k, false)
	kind.Pending.Set(v.k, true)
	sp.End()
	return true, nil
}

// nextKind is what the model knows of a next position.
func nextKind(next Pos, more bool) kind.Nxt {
	switch {
	case !more:
		return kind.NoNext
	case next.Hook():
		return kind.NextHook
	}
	return kind.NextElem
}

func (e *Engine) commit(t *tx) (bool, error) {
	committed, _, err := t.commit(e.System)
	return committed && err == nil, err
}

// unmark adds to a commit that removes a record the removal of the marks its firing made on
// the subject, where the subject stands; the commit is then conditional on that.
func (e *Engine) unmark(t *tx, r Record) error {
	// A store that does not answer is not marks that are absent: read as that, the record
	// went and its marks stayed on the subject for good.
	node, ok, err := e.System.ReadAt(append(r.Subject.Segs(), r.marks()...))
	if err != nil || !ok || node == nil {
		return err
	}
	at := r.Subject.At(r.marks()...)
	t.require(entity.Require{At: at, Pattern: entity.Present()})
	t.put(at, entity.Removed())
	return nil
}

// marked reads the mark of the record's position: whether it stands, and what it carries.
func (e *Engine) marked(r Record) (mark entity.Payload, ok bool, err error) {
	at := r.markAt()
	return e.System.ReadAt(at.Ref.Segs())
}

// say records why a step that was tried did not happen, on the record, while that is so.
func (e *Engine) say(r Record, why string) {
	if r.Why == why {
		return
	}
	e.troubled(r, why)
	_, _, _ = e.System.Write(entity.Write{At: r.Ref().At(), Value: entity.Obj{"why": why}.Payload(),
		When: []entity.Require{{Pattern: entity.Exactly(r.read)}}})
}

// Write is the rule's write of a position: the patch worked out, and the mark that it was made,
// which carries the derives, as one write to the subject. Where the patch cannot be worked out
// it is the skip: the mark and the trouble, and no patch. It is conditional on the mark being
// absent, on the record carrying this position's writes, on the revision not being cancelled
// and on the suspensions as read; an onCancelled's under a cancelled revision, on the first
// two. Made a second time, by anybody, it writes nothing.
//
// A skip also says its trouble at `@sys.charter.<rule>.trouble` on the subject, where it stands
// after the firing is over, until a later write of the rule's about the subject is made
// (TroubleOn).
//
// A patch that removes the subject carries no mark, and is written only where the subject
// stands.
func (e *Engine) Write(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || !v.pending() {
		return false, nil
	}
	covered, cancelled, atCanc := v.isCovered(), v.isCancelled(), v.atCanc()
	if (covered && !(cancelled && atCanc)) || (cancelled && !atCanc) {
		return false, nil
	}
	r := v.r
	if err := e.made(v); err != nil {
		return false, err
	}
	if v.acked() {
		return false, nil
	}
	// Whether the rule's last trouble about the subject stands, read before the writes are
	// worked out: the write below takes it away, or is made on the condition that none stands.
	troubleAt := r.Subject.At("@sys", "charter", ruleToken(r.Rev), "trouble")
	_, stands, err := e.System.ReadAt(troubleAt.Segs())
	if err != nil {
		return false, err
	}
	work, err := e.Rules.Work(r)
	if err != nil {
		return false, err
	}
	when := v.carrying()
	w := entity.Write{At: r.Subject.At()}
	if work.Removes && work.Trouble == "" {
		w.When = append(when, entity.Require{Pattern: entity.Present()})
	} else {
		mark := entity.Obj{}
		if work.Trouble != "" {
			mark["trouble"], work.Patch = work.Trouble, nil
		} else if len(work.Derives) > 0 {
			ds := make([]any, len(work.Derives))
			for i, d := range work.Derives {
				ds[i] = entity.Obj{"at": d.At.String(), "value": entity.AsData(d.Value)}
			}
			mark["derives"] = ds
		}
		var holder any = mark
		path := append(r.marks(), posKey(r.At))
		for i := len(path) - 1; i >= 0; i-- {
			holder = entity.Obj{path[i]: holder}
		}
		w.Value = withFields(work.Patch, holder.(entity.Obj).Payload())
		// The trouble is also said where it outlasts the firing: the rule's last trouble about
		// the subject, until a write of the rule's about it is made.
		//
		// A write that is made takes the rule's last trouble away where one stands, and says
		// nothing of trouble where none does: on the condition that none does, so that one
		// placed since is not left standing. Taken away whether it stood or not, every mark
		// was a write under the rule's `trouble` too, which is a change to every other rule
		// that reads the subject, and each read the store twice to learn that nothing changed.
		w.When = append(when, entity.Require{At: r.markAt(), Absent: true})
		switch {
		case work.Trouble != "":
			last := entity.Obj{"at": posKey(r.At), "why": work.Trouble, "firing": r.ID()}
			w.Value = withFields(w.Value, entity.Obj{"@sys": entity.Obj{"charter": entity.Obj{ruleToken(r.Rev): entity.Obj{"trouble": last}}}}.Payload())
		case stands:
			w.Value = withFields(w.Value, entity.Obj{"@sys": entity.Obj{"charter": entity.Obj{ruleToken(r.Rev): entity.Obj{"trouble": entity.Removed()}}}}.Payload())
		default:
			w.When = append(w.When, entity.Require{At: troubleAt, Absent: true})
		}
	}
	w.When = append(w.When, work.When...)
	// A patch is the rule's write, made as the rule. Where the position patches nothing, what
	// is written on the subject is the mark alone, which is the engine's: made as the system,
	// so a rule that only derives or starts a task fires about a subject its owner may read
	// and not write.
	by := e.as(r.Rev)
	if work.Patch == nil && !work.Removes {
		by = e.System
	}
	if work.Patch != nil {
		// A subject the patch makes is the system's where the rule is (entity.OwnedForSystem).
		if _, stands, err := e.System.Get(r.Subject); err != nil {
			return false, err
		} else if !stands {
			if err := entity.OwnedForSystem(e.System, r.Subject, r.Rev.Principal()); err != nil {
				return false, err
			}
		}
	}
	// A patch that could not be worked out is the model's Skip: the mark and the trouble, and
	// no patch. Any other is its Write.
	var committed bool
	var at int64
	if work.Trouble != "" {
		sp := kind.Skip.Begin(v.k)
		committed, at, err = by.Write(w)
		// Whether the store takes the rule's writes is learned from the commit's own answer.
		if !kind.Refused.Saw(v.k, errors.Is(err, entity.ErrForbidden)) && committed && err == nil {
			kind.Acked.Set(v.k, true)
			kind.Skipped.Set(v.k, true)
			sp.End()
		} else {
			sp.Cancel()
		}
	} else {
		sp := kind.Write.Begin(v.k)
		committed, at, err = by.Write(w)
		if !kind.Refused.Saw(v.k, errors.Is(err, entity.ErrForbidden)) && committed && err == nil {
			kind.Acked.Set(v.k, true)
			sp.End()
		} else {
			sp.Cancel()
		}
	}
	if committed && err == nil {
		e.wrote(r, at)
		if work.Trouble != "" {
			e.troubled(r, work.Trouble)
		}
	}
	if errors.Is(err, entity.ErrForbidden) {
		// The store refuses the rule the write. It is not a failure of the action: the record
		// waits, saying why, until the permissions change or its revision is cancelled.
		e.say(r, err.Error())
		return false, nil
	}
	if err == nil && !committed {
		// Something it was conditional on changed since it was read. Nothing is lost: the
		// record still owes the writes, and they are worked out again.
		e.mu.Lock()
		e.stale = true
		e.mu.Unlock()
	}
	return committed && err == nil, err
}

// Stale reports whether a write of the last round was refused because what it was worked out
// from had changed. It is pacing: a round made at once works the write out again.
func (e *Engine) Stale() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stale
}

// withFields is a patch with the fields of extra in it: where both have an object at a field,
// the two are joined the same way, and anywhere else extra's stands.
func withFields(patch, extra entity.Payload) entity.Payload {
	p, x := ir.Uncomment(patch), ir.Uncomment(extra)
	if p == nil {
		return extra
	}
	plain := func(n *ir.Node) bool { return n != nil && n.Type == ir.ObjectType && n.Tag == "" }
	if !plain(p) || !plain(x) {
		return extra
	}
	out := *p
	out.Fields, out.Values = slices.Clone(p.Fields), slices.Clone(p.Values)
	for i, k := range x.Fields {
		at := slices.IndexFunc(out.Fields, func(f *ir.Node) bool { return f != nil && k != nil && f.String == k.String })
		if at < 0 {
			out.Fields, out.Values = append(out.Fields, k), append(out.Values, x.Values[i])
			continue
		}
		out.Values[at] = withFields(out.Values[at], x.Values[i])
	}
	return &out
}

func (e *Engine) derivedKey(r Record) string { return r.ID() + "\x00" + string(r.At) }

// Derive makes the derives the mark of the record's position carries, as the rule, each
// conditional on the record carrying this position's writes, the revision not cancelled and
// the suspensions as read. They may be made again: each rewrites one address with one value.
func (e *Engine) Derive(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || !v.pending() {
		return false, nil
	}
	covered, cancelled, atCanc := v.isCovered(), v.isCancelled(), v.atCanc()
	if (covered && !(cancelled && atCanc)) || (cancelled && !atCanc) {
		return false, nil
	}
	r := v.r
	if err := e.made(v); err != nil {
		return false, err
	}
	if !v.acked() || v.skipped() {
		return false, nil
	}
	if v.derivedNow() {
		return false, nil
	}
	ds := ir.Uncomment(entity.Get(v.m.mark, "derives"))
	if v.bare() {
		// Nothing to derive: nothing is done, and the walk goes on to the start in the same
		// look. A step that did nothing is no step.
		return false, nil
	}
	// The derives are several commits, and one step of the model's: made again from the
	// first where they are cut short.
	sp := kind.Derive.Begin(v.k)
	as := e.as(r.Rev)
	refused := ""
	if ds != nil {
		for _, d := range ds.Values {
			at, err := entity.ParseAddr(entity.Str(d, "at"))
			if err != nil {
				sp.Cancel()
				return false, err
			}
			// What a rule of the system's makes in a place of the system's is the system's,
			// by a record of its own (entity.OwnedForSystem), said before the node is made
			// so that it never stands without it.
			if err := entity.OwnedForSystem(e.System, at, r.Rev.Principal()); err != nil {
				sp.Cancel()
				return false, err
			}
			// Merged at its address, as data: what else stands there stays, and an operator
			// in the content is content.
			committed, rev, err := as.Write(entity.Write{At: at.At(), Value: entity.AsData(entity.Get(d, "value")), When: v.carrying()})
			if committed && err == nil {
				e.wrote(r, rev)
			}
			if errors.Is(err, entity.ErrForbidden) {
				refused = err.Error()
				break
			}
			if err != nil || !committed {
				sp.Cancel()
				return false, err
			}
		}
	}
	// Whether the store takes the rule's writes is learned from the commits' own answers.
	if kind.Refused.Saw(v.k, refused != "") {
		sp.Cancel()
		e.say(r, refused)
		return false, nil
	}
	e.mu.Lock()
	if e.derived == nil {
		e.derived = map[string]bool{}
	}
	e.derived[e.derivedKey(r)] = true
	e.mu.Unlock()
	kind.DNow.Set(v.k, true)
	sp.End()
	return true, nil
}

// Start is the system's commit once a position's patch is marked made and its derives are
// made: the record owes the writes no longer, and names the task it is owed. It is conditional
// on the record as read, the revision not cancelled, the suspensions as read, and the mark on
// the subject; or, where the position's patch removes the subject, on the subject being absent.
//
// Where the position starts nothing it is the next move; where what it would start is refused,
// the task's record is left ended failed with the reason (Tasks.Refuse), and then the move as
// if the position had ended failed, with the reason. After a hook's writes the
// hold is given up; after an onCancelled's the record is removed.
func (e *Engine) Start(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || !v.pending() {
		return false, nil
	}
	// Held by a suspension, unless it is an onCancelled's under a cancelled revision; stopped
	// by a cancelled revision, unless it is at an onCancelled.
	covered, cancelled, atCanc := v.isCovered(), v.isCancelled(), v.atCanc()
	if (covered && !(cancelled && atCanc)) || (cancelled && !atCanc) {
		return false, nil
	}
	r := v.r
	t := v.asRecord()
	// The writes are marked made: by the mark, or, where the patch removed the subject, by
	// the subject's absence. Their derives are made: this engine made them, or there are none.
	if err := e.made(v); err != nil {
		return false, err
	}
	if v.m.stands {
		t.require(entity.Require{At: r.markAt(), Pattern: entity.Present()})
	} else {
		_, stands, err := e.System.Get(r.Subject)
		if err != nil {
			return false, err
		}
		if !stands {
			work, err := e.Rules.Work(r)
			if err != nil {
				return false, err
			}
			v.m.removed = work.Removes
		}
		t.require(entity.Require{At: r.Subject.At(), Absent: true})
	}
	if !v.acked() {
		return false, nil
	}
	if !v.bare() && !v.derivedNow() && !v.skipped() {
		return false, nil
	}
	if atCanc {
		// After an onCancelled's writes the record is removed.
		sp := kind.Start.Begin(v.k)
		if err := e.unmark(t, r); err != nil {
			sp.Cancel()
			return false, err
		}
		if err := e.remove(t, r); err != nil {
			sp.Cancel()
			return false, err
		}
		did, err := e.commit(t)
		if !did || err != nil {
			sp.Cancel()
			return false, err
		}
		v.started0()
		v.removed()
		sp.End()
		return true, nil
	}
	act, err := v.shape.At(r.At)
	if err != nil {
		return false, err
	}
	// The hold is given up by the commit that finds the first hook's patch marked made.
	hook := v.inHook()
	if r.Holding && hook {
		if err := e.giveUp(t, r); err != nil {
			return false, err
		}
		r.Holding = false
	}
	how, why, ended := Done, "", "" // ended: the refused task's record, which a hook reads as it reads any task that ended
	if kind.Spawns.Saw(v.k, act.Spawns) {
		_, refused, err := e.Tasks.Spec(r)
		if err != nil {
			return false, err
		}
		if refused == "" {
			sp := kind.Start.Begin(v.k)
			r.Pending, r.Outside, r.Why = false, []string{r.TaskID()}, ""
			t.put(r.Ref().At(), entity.Raw(r.payload()))
			did, err := e.commit(t)
			if !did || err != nil {
				sp.Cancel()
				return false, err
			}
			v.started0()
			if hook {
				kind.Holding.Set(v.k, false)
			}
			kind.Outside.Set(v.k, kind.ToCreate)
			sp.End()
			return true, nil
		}
		// Refused: the task's record is left first, ended failed with the reason, so that
		// the refusal is on record whether or not the rule has an onFailed to read it; then
		// the move, as if the position had ended failed.
		if err := e.Tasks.Refuse(r, r.TaskID(), refused); err != nil {
			return false, err
		}
		how, why, ended = Failed, refused, r.TaskID()
	}
	// Nothing is started here: the same commit is the move to what follows, or the removal.
	next, more, err := v.shape.Next(r.At, how)
	if err != nil {
		return false, err
	}
	nk := kind.Next.Saw(v.k, nextKind(next, more))
	// A refused start and a start of nothing are each a step of the model's.
	if how == Failed {
		sp := kind.StartRefused.Begin(v.k)
		did, err := e.follow(t, r, next, nk, ended, how, why)
		if !did || err != nil {
			sp.Cancel()
			return false, err
		}
		v.followed(nk, hook)
		sp.End()
	} else {
		sp := kind.Start.Begin(v.k)
		did, err := e.follow(t, r, next, nk, ended, how, why)
		if !did || err != nil {
			sp.Cancel()
			return false, err
		}
		v.followed(nk, hook)
		sp.End()
	}
	if why != "" {
		e.troubled(r, why)
	}
	return true, nil
}

// follow commits the move to what follows the record's position, or its removal where
// nothing does.
func (e *Engine) follow(t *tx, r Record, next Pos, nk kind.Nxt, ended string, how Ended, why string) (bool, error) {
	if nk == kind.NoNext {
		if err := e.unmark(t, r); err != nil {
			return false, err
		}
		if err := e.remove(t, r); err != nil {
			return false, err
		}
	} else {
		t.move(r, next, ended, how, why)
	}
	return e.commit(t)
}

// followed says what a start that is also the move leaves.
func (v *view) followed(nk kind.Nxt, hook bool) {
	v.started0()
	if hook {
		kind.Holding.Set(v.k, false)
	}
	if nk == kind.NoNext {
		v.removed()
		return
	}
	kind.InHook.Set(v.k, nk == kind.NextHook)
	kind.Pending.Set(v.k, true)
}

// started0 says what every start leaves: the record owes the position's writes no longer.
func (v *view) started0() {
	kind.Pending.Set(v.k, false)
	kind.Acked.Set(v.k, false)
	kind.Skipped.Set(v.k, false)
	kind.DNow.Set(v.k, false)
}

// noRest says that a record removed has no other asks: nothing is so of any of them.
func (v *view) noRest() {
	kind.RNew.Set(v.k, false)
	kind.ROpen.Set(v.k, false)
	kind.RHeld.Set(v.k, false)
	kind.ROK.Set(v.k, false)
	kind.RBad.Set(v.k, false)
	kind.RCanc.Set(v.k, false)
}

// removed says what the removal of the record leaves.
func (v *view) removed() {
	kind.Rec.Set(v.k, false)
	kind.At.Set(v.k, kind.Gate)
	kind.InHook.Set(v.k, false)
	kind.Canc.Set(v.k, false)
	kind.Holding.Set(v.k, false)
	kind.Outside.Set(v.k, kind.None)
	kind.Runner.Set(v.k, false)
	kind.Pending.Set(v.k, false)
}

// Create makes the i'th outside record the firing's record names, by its id, where it does not
// stand: a task `created` and naming no runner, or a gate's ask. It is the rule's commit.
func (e *Engine) Create(id string, i int) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || v.isCovered() || v.isCancelled() {
		return false, nil
	}
	if i > 0 {
		// Another of a gate's asks: one of the rest (CreateRest, or CreateRestLast where no
		// other of them is left to make).
		if !v.restNewAt(i) {
			return false, nil
		}
		if _, last := v.firstRest(func(o Out) bool { return o == Owed }); last {
			sp := kind.CreateRestLast.Begin(v.k)
			made, err := e.create(v, i)
			if err != nil || !made {
				sp.Cancel()
				return made, err
			}
			kind.RNew.Set(v.k, false)
			kind.ROpen.Set(v.k, true)
			sp.End()
			return true, nil
		}
		sp := kind.CreateRest.Begin(v.k)
		made, err := e.create(v, i)
		if err != nil || !made {
			sp.Cancel()
			return made, err
		}
		kind.ROpen.Set(v.k, true)
		sp.End()
		return true, nil
	}
	if !v.toCreate() {
		return false, nil
	}
	if v.atGate() {
		sp := kind.Create.Begin(v.k)
		made, err := e.create(v, 0)
		if err != nil || !made {
			sp.Cancel()
			return made, err
		}
		kind.Outside.Set(v.k, kind.Created)
		sp.End()
		return true, nil
	}
	r := v.r
	m, refused, err := e.Tasks.Spec(r)
	if err != nil {
		return false, err
	}
	if refused != "" {
		// It could be started when the record came to name it (Start), and cannot be now.
		// One rule for a task that cannot be started, wherever that is found: its record is
		// left ended failed with the reason, and the firing goes on from a task that failed
		// (CreateRefused).
		sp := kind.CreateRefused.Begin(v.k)
		if err := e.Tasks.Refuse(r, r.Outside[0], refused); err != nil {
			sp.Cancel()
			return true, err
		}
		kind.Outside.Set(v.k, kind.EndedBad)
		sp.End()
		return true, nil
	}
	if m.Occurrence == 0 {
		m.Occurrence = r.Matched // the commit that woke the firing
	}
	sp := kind.Create.Begin(v.k)
	made, err := mirror.Create(TaskAs(e.as, r.Rev, m.ActsFor), r.Outside[0], m)
	if err != nil || !made {
		sp.Cancel()
		return made, err
	}
	kind.Outside.Set(v.k, kind.Created)
	sp.End()
	return true, nil
}

// create makes the i'th of a gate's asks.
func (e *Engine) create(v *view, i int) (bool, error) {
	return e.Asks.Create(e.as(v.r.Rev), v.r, v.shape.Gates[i], v.r.Outside[i])
}

// TaskAs is the store a firing's task record is written through: as the rule revision, or,
// where the task acts for somebody (a spawn `as: subject`), as the pair of them and the
// revision, so that the record is theirs.
func TaskAs(as func(queue.Rev) entity.Store, rev queue.Rev, actsFor string) entity.Store {
	s := as(rev)
	if actsFor == "" || entity.IsSystem(actsFor) {
		return s
	}
	return entity.As(s, entity.Pair(actsFor, rev.Principal()))
}

// taskActsFor is whom the task's record says it acts for, "" where nobody or no record.
func (e *Engine) taskActsFor(id string) (string, error) {
	ent, ok, err := e.System.Get(mirror.Ref(id))
	if err != nil || !ok {
		return "", err
	}
	return entity.Str(ent.Payload, "actsFor"), nil
}

// Place writes on the task's record the runner it is given to, before that runner is asked. It
// is the rule's commit, conditional on the record being this task's, `created`, and naming no
// runner.
func (e *Engine) Place(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || v.atGate() || !v.created() || v.runnerNamed() || v.isCovered() || v.isCancelled() {
		return false, nil
	}
	addr, name, subject, refused, err := e.Tasks.Runner(v.r, v.r.Outside[0])
	if err != nil {
		return false, err
	}
	if refused != "" {
		// As at Create: a task `created` that no runner takes is ended failed with the
		// reason (PlaceRefused). Left `created` it had no step, and no runner an operator
		// could cancel it on.
		sp := kind.PlaceRefused.Begin(v.k)
		if err := e.Tasks.Refuse(v.r, v.r.Outside[0], refused); err != nil {
			sp.Cancel()
			return true, err
		}
		kind.Outside.Set(v.k, kind.EndedBad)
		sp.End()
		return true, nil
	}
	actsFor, err := e.taskActsFor(v.r.Outside[0])
	if err != nil {
		return false, err
	}
	sp := kind.Place.Begin(v.k)
	landed, err := mirror.Place(TaskAs(e.as, v.r.Rev, actsFor), v.r.Outside[0], v.out[0].run, addr, name, subject)
	if err != nil || !landed {
		sp.Cancel()
		return landed, err
	}
	kind.Runner.Set(v.k, true)
	sp.End()
	return true, nil
}

// Ask asks for the i'th outside record to be taken in hand: the runner a task's record names to
// work it, or the ask to be put. It changes no record and is repeatable: a runner that has the
// task is attached to. A task whose record names no runner is not asked for.
//
// The first outside record is the one the model follows (its Ask); any other is one of the
// rest of a gate's asks (AskRest).
func (e *Engine) Ask(id string, i int) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || v.isCovered() || v.isCancelled() {
		return false, nil
	}
	if i > 0 {
		if !v.restOpenAt(i) { // only a gate has another
			return false, nil
		}
		sp := kind.AskRest.Begin(v.k)
		if err := e.Asks.Put(v.r, v.r.Outside[i]); err != nil {
			sp.Cancel()
			return true, err
		}
		sp.End()
		return true, nil
	}
	if !v.open() {
		return false, nil
	}
	if v.atGate() {
		sp := kind.Ask.Begin(v.k)
		if err := e.Asks.Put(v.r, v.r.Outside[0]); err != nil {
			sp.Cancel()
			return true, err
		}
		sp.End()
		return true, nil
	}
	if !v.runnerNamed() {
		return false, nil
	}
	sp := kind.Ask.Begin(v.k)
	if err := e.Tasks.Work(v.r, v.r.Outside[0]); err != nil {
		sp.Cancel()
		return true, err
	}
	sp.End()
	return true, nil
}

// Hold is what a suspension does to a record at its gate: an ask that stands is withdrawn,
// marked as the suspension's, in a commit of the system's conditional on the ask as read. It
// keeps its ballots and what is left of its clock.
//
// The gate's first ask is the ask the model follows (its Hold); any other is one of the rest
// (HoldRest, or HoldRestLast where no other of them is left open).
func (e *Engine) Hold(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || !v.atGate() || !v.isCovered() || v.isCancelled() {
		return false, nil
	}
	if v.open() {
		sp := kind.Hold.Begin(v.k)
		did, err := e.withdrawHeld(v, 0)
		if err != nil || !did {
			sp.Cancel()
			return did, err
		}
		kind.Outside.Set(v.k, kind.Held)
		sp.End()
		return true, nil
	}
	if !v.restOpen() {
		return false, nil
	}
	i, last := v.firstRest(Out.open)
	if last {
		sp := kind.HoldRestLast.Begin(v.k)
		did, err := e.withdrawHeld(v, i)
		if err != nil || !did {
			sp.Cancel()
			return did, err
		}
		kind.ROpen.Set(v.k, false)
		kind.RHeld.Set(v.k, true)
		sp.End()
		return true, nil
	}
	sp := kind.HoldRest.Begin(v.k)
	did, err := e.withdrawHeld(v, i)
	if err != nil || !did {
		sp.Cancel()
		return did, err
	}
	kind.RHeld.Set(v.k, true)
	sp.End()
	return true, nil
}

// withdrawHeld withdraws the record's i'th ask as a suspension's, on condition that the ask is
// as it was read.
func (e *Engine) withdrawHeld(v *view, i int) (bool, error) {
	t := &tx{}
	t.require(v.out[i].AsRead)
	t.put(e.Asks.Withdraw(v.r.Outside[i], true))
	return e.commit(t)
}

// Repose puts again an ask a suspension withdrew, once no suspension covers the record and
// the subject still matches, under the same id.
//
// As in Hold, the first ask is the model's Repose, and any other its ReposeRest, or
// ReposeRestLast where no other of them is left held.
func (e *Engine) Repose(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || !v.atGate() || v.isCovered() || v.isCancelled() {
		return false, nil
	}
	first, rest := v.heldBySuspension(), v.restHeld()
	if !first && !rest {
		return false, nil
	}
	matches, err := e.Rules.Matches(v.r.Rev, v.r.Subject)
	if err != nil {
		return false, err
	}
	if !kind.Matches.Saw(v.k, matches) {
		return false, nil
	}
	if first {
		sp := kind.Repose.Begin(v.k)
		did, err := e.Asks.Repose(e.as(v.r.Rev), v.r, v.r.Outside[0])
		if err != nil || !did {
			sp.Cancel()
			return did, err
		}
		kind.Outside.Set(v.k, kind.Created)
		sp.End()
		return true, nil
	}
	i, last := v.firstRest(func(o Out) bool { return o == Held })
	if last {
		sp := kind.ReposeRestLast.Begin(v.k)
		did, err := e.Asks.Repose(e.as(v.r.Rev), v.r, v.r.Outside[i])
		if err != nil || !did {
			sp.Cancel()
			return did, err
		}
		kind.RHeld.Set(v.k, false)
		kind.ROpen.Set(v.k, true)
		sp.End()
		return true, nil
	}
	sp := kind.ReposeRest.Begin(v.k)
	did, err := e.Asks.Repose(e.as(v.r.Rev), v.r, v.r.Outside[i])
	if err != nil || !did {
		sp.Cancel()
		return did, err
	}
	kind.ROpen.Set(v.k, true)
	sp.End()
	return true, nil
}

// EndCancelled is the first thing done for a record under a cancelled revision, suspended or
// not: what it waits on is ended. An open ask is withdrawn for good, by the system. A task is
// asked to cancel, and where it has not ended within the cancel's time limit, or nothing can
// work it any more, the system writes its end.
func (e *Engine) EndCancelled(id string) (bool, error) {
	did := false
	for {
		ended, err := e.endCancelled(id)
		if err != nil || !ended {
			return did, err
		}
		did = true
	}
}

// endCancelled ends one outside record of a record under a cancelled revision, read now: its
// first where that is open (the model's EndCancelled), else another of its gate's asks
// (EndCancelledRest, or EndCancelledRestLast where no other of them is left open).
func (e *Engine) endCancelled(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || !v.isCancelled() {
		return false, nil
	}
	// What is live is ended: what is open, and an ask a suspension withdrew to be put again.
	if v.open() || v.heldBySuspension() {
		sp := kind.EndCancelled.Begin(v.k)
		ended, err := e.endOutside(v, 0)
		if err != nil || !ended {
			sp.Cancel()
			return false, err
		}
		kind.Outside.Set(v.k, kind.EndedCancelled)
		sp.End()
		return true, nil
	}
	if v.restOpen() {
		i, last := v.firstRest(Out.open)
		if last {
			sp := kind.EndCancelledRestLast.Begin(v.k)
			ended, err := e.endOutside(v, i)
			if err != nil || !ended {
				sp.Cancel()
				return false, err
			}
			kind.ROpen.Set(v.k, false)
			kind.RCanc.Set(v.k, true)
			sp.End()
			return true, nil
		}
		sp := kind.EndCancelledRest.Begin(v.k)
		ended, err := e.endOutside(v, i)
		if err != nil || !ended {
			sp.Cancel()
			return false, err
		}
		kind.RCanc.Set(v.k, true)
		sp.End()
		return true, nil
	}
	if !v.restHeld() {
		return false, nil
	}
	i, last := v.firstRest(func(o Out) bool { return o == Held })
	if last {
		sp := kind.EndCancelledRestHeldLast.Begin(v.k)
		ended, err := e.endOutside(v, i)
		if err != nil || !ended {
			sp.Cancel()
			return false, err
		}
		kind.RHeld.Set(v.k, false)
		kind.RCanc.Set(v.k, true)
		sp.End()
		return true, nil
	}
	sp := kind.EndCancelledRestHeld.Begin(v.k)
	ended, err := e.endOutside(v, i)
	if err != nil || !ended {
		sp.Cancel()
		return false, err
	}
	kind.RCanc.Set(v.k, true)
	sp.End()
	return true, nil
}

// endOutside is the system's end of the record's i'th outside record, which is open, under a
// cancelled revision. An ask is withdrawn for good, on condition that it is as it was read. A
// task in hand is asked to cancel, and is the system's to end only once it has not ended
// within the cancel's time limit, or nothing can work it any more; one created and never
// taken is the system's to end at once.
func (e *Engine) endOutside(v *view, i int) (bool, error) {
	st, out := v.out[i], v.r.Outside[i]
	if v.r.At == Gate {
		t := &tx{}
		t.require(st.AsRead)
		t.put(e.Asks.Withdraw(out, false))
		return e.commit(t)
	}
	if st.Out == InHand {
		// A runner that cannot be told to cancel is no reason to wait on it for good:
		// the time limit runs from the first asking, heard or not.
		asked := e.Tasks.Cancel(out)
		overdue, err := e.Tasks.Overdue(out)
		if err != nil || !overdue {
			return false, errors.Join(asked, err)
		}
	}
	_, landed, err := mirror.WriteEnd(e.System, out, st.run, entity.Obj{"status": string(task.Cancelled), "err": "its rule revision was cancelled"}.Payload())
	return landed, err
}

// FinishCancel is the rest of what is done under a cancelled revision, once the record waits
// on nothing still running: one system commit, conditional on the record as read, that drops
// what it carried and moves it to its position's onCancelled, where it has one and nothing
// ended some other way; else removes it.
func (e *Engine) FinishCancel(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil {
		return false, err
	}
	if !v.stands(ok) || !v.isCancelled() || v.atCanc() {
		return false, nil
	}
	// Nothing live is left: none open, and no ask a suspension withdrew to be put again.
	if v.open() || v.restOpen() || v.heldBySuspension() || v.restHeld() {
		return false, nil
	}
	r := v.r
	t := v.asRecord()
	t.require(entity.Require{At: revMark(r.Rev), Pattern: entity.Present()})
	// Something ended some other way than cancelled: the record goes to no onCancelled.
	if !v.atGate() && !v.endedOK() && !v.endedBad() && !v.restAllowed() && !v.restBad() {
		next, more, err := v.shape.Next(r.At, Cancelled)
		if err != nil {
			return false, err
		}
		if kind.HasCanc.Saw(v.k, more) {
			sp := kind.FinishCancel.Begin(v.k)
			ended := ""
			if len(r.Outside) > 0 {
				ended = r.Outside[0]
			}
			if err := e.dropTaskHolds(t, r); err != nil {
				sp.Cancel()
				return false, err
			}
			t.move(r, next, ended, Cancelled, "")
			did, err := e.commit(t)
			if !did || err != nil {
				sp.Cancel()
				return false, err
			}
			// The cancel may have landed while the position's writes were owed or made: what
			// was said of them is of the position left.
			kind.Acked.Set(v.k, false)
			kind.Skipped.Set(v.k, false)
			kind.DNow.Set(v.k, false)
			kind.Canc.Set(v.k, true)
			kind.InHook.Set(v.k, true) // an onCancelled is a hook
			kind.Outside.Set(v.k, kind.None)
			kind.Runner.Set(v.k, false)
			kind.Pending.Set(v.k, true)
			sp.End()
			return true, nil
		}
	}
	sp := kind.FinishCancel.Begin(v.k)
	if err := e.unmark(t, r); err != nil {
		sp.Cancel()
		return false, err
	}
	if err := e.remove(t, r); err != nil {
		sp.Cancel()
		return false, err
	}
	did, err := e.commit(t)
	if !did || err != nil {
		sp.Cancel()
		return false, err
	}
	kind.Acked.Set(v.k, false)
	kind.Skipped.Set(v.k, false)
	kind.DNow.Set(v.k, false)
	v.noRest()
	v.removed()
	sp.End()
	return true, nil
}

// Orphan ends a task nothing can work any more: failed and orphaned, by the system, conditional
// on its record having no end.
func (e *Engine) Orphan(id string) (bool, error) {
	v, ok, err := e.view(id)
	if err != nil || !ok || v.r.At == Gate || len(v.out) == 0 || !v.out[0].Out.open() {
		return false, err
	}
	lost, err := e.Tasks.Lost(v.r.Outside[0])
	if err != nil || !lost {
		return false, err
	}
	_, landed, err := mirror.WriteEnd(e.System, v.r.Outside[0], v.out[0].run, mirror.Orphaned(mirror.OrphanedWithViff).Payload())
	return landed, err
}

// Reconcile takes the next step for a record, in the order of docs/platform/engine.md, "The reconciler":
// what a cancelled revision asks first, then what a suspension asks, then the steps. It reports
// which step it took, "" where the record waits. Run when nothing has changed, it does nothing.
func (e *Engine) Reconcile(id string) (string, error) {
	v, ok, err := e.view(id)
	if err != nil || !ok {
		return "", err
	}
	type step struct {
		name string
		do   func() (bool, error)
	}
	one := func(f func(string) (bool, error)) func() (bool, error) {
		return func() (bool, error) { return f(id) }
	}
	each := func(name string, f func(string, int) (bool, error)) []step {
		var out []step
		for i := range v.r.Outside {
			out = append(out, step{name, func() (bool, error) { return f(id, i) }})
		}
		return out
	}
	var steps []step
	switch {
	case v.cancelled:
		steps = []step{{"write", one(e.Write)}, {"derive", one(e.Derive)}, {"start", one(e.Start)},
			{"end cancelled", one(e.EndCancelled)}, {"finish cancel", one(e.FinishCancel)}}
	case v.covered:
		steps = []step{{"hold", one(e.Hold)}, {"hold", func() (bool, error) {
			for i, st := range v.out {
				if v.r.At != Gate && st.Out == InHand {
					return false, e.Tasks.Hold(v.r.Outside[i])
				}
			}
			return false, nil
		}}}
	default:
		steps = []step{{"step", one(e.Step)}, {"write", one(e.Write)}, {"derive", one(e.Derive)}, {"start", one(e.Start)}}
		steps = append(steps, each("create", e.Create)...)
		steps = append(steps, step{"place", one(e.Place)}, step{"repose", one(e.Repose)}, step{"orphan", one(e.Orphan)})
		steps = append(steps, each("ask", e.askOnce)...)
	}
	for _, s := range steps {
		did, err := s.do()
		if err != nil || did {
			return s.name, err
		}
	}
	return "", nil
}

// askOnce is Ask for the reconciler's loop: asking changes no record, so it is not a step that
// was taken, and is not said to be. A task in hand is also asked to resume, which a runner
// that does not hold it for a suspension ignores; or, where an operator's hold stands on it,
// asked to hold.
func (e *Engine) askOnce(id string, i int) (bool, error) {
	if _, err := e.Ask(id, i); err != nil {
		return false, err
	}
	if r, ok, err := Get(e.System, id); err != nil || !ok || r.At == Gate || i >= len(r.Outside) {
		return false, err
	} else if st, err := taskState(e.System, r.Outside[i]); err != nil || st.Out != InHand {
		return false, err
	} else if _, held, err := TaskHeld(e.System, r.Outside[i]); err != nil {
		return false, err
	} else if held {
		// An operator's hold on this one task: held on its runner, and not resumed.
		return false, e.Tasks.Hold(r.Outside[i])
	} else {
		return false, e.Tasks.Resume(r.Outside[i])
	}
}

// Look takes at a commit after the cursor, and where there was nothing to take there moves the
// cursor to it.
func (e *Engine) Look(commit int64) (took bool, err error) {
	took, whole, err := e.take(commit)
	if err != nil || !whole {
		return took, err
	}
	_, err = e.Pass(commit)
	return took, err
}
