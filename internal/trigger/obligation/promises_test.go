package obligation

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// quiesce runs rounds, the world doing what is waited on, until nothing is left to do.
func (w *world) quiesce(e *Engine) {
	w.t.Helper()
	for range 2000 {
		did, err := e.Once(0)
		w.must(err)
		if did == 0 && !w.help() {
			return
		}
	}
	w.t.Fatal("the engine did not come to rest")
}

func (r *run) gone() bool { _, ok := r.primary(); return !ok }

func (r *run) step(f func(*Engine, string) (bool, error)) bool {
	r.w.t.Helper()
	did, err := f(r.e, r.rec().ID())
	r.w.must(err)
	return did
}

func (r *run) hold() hold {
	h, err := readHold(r.w.system, holdRef(r.rev, r.subject))
	r.w.must(err)
	return h
}

func (r *run) askStatus(i int) string {
	return entity.Str(r.w.subjectPayload(askRef(r.rec().Outside[i])), "status")
}

func (w *world) subjectPayload(ref entity.Ref) entity.Payload {
	e, _, err := w.system.Get(ref)
	w.must(err)
	return e.Payload
}

// THE CODE REFUSES EACH WRONG THING. The model has nine ways the design was once written
// wrong (design/firing, Wrong); each is a thing the code is asked to do here, and does not.

func TestACancelIsNotHeldByASuspension(t *testing.T) { // SuspensionBeforeCancel
	w := newWorld(t)
	r := w.run(modelShape()).along(toInHand...).along("Suspend", "Cancel")
	w.quiesce(r.e)
	if !r.gone() {
		t.Fatalf("a suspended record under a cancelled revision still stands: %+v", r.rec())
	}
	if n := r.wrote("[0].onCancelled"); n != 1 {
		t.Errorf("onCancelled's patch was made %d times under the suspension, want once", n)
	}
	if h := r.hold(); h.stands {
		t.Errorf("the hold was left: %+v", h)
	}
}

func TestNoActionBeginsForASubjectThatStoppedMatching(t *testing.T) { // NoRecheckAtGate
	w := newWorld(t)
	r := w.run(modelShape()).along(toAnswered...).along("Unmatch", "Step")
	if !r.gone() || r.wrote("[0]") != 0 || r.hold().stands {
		t.Errorf("every ask allowed, the subject no longer matching: gone=%v wrote=%d hold=%v", r.gone(), r.wrote("[0]"), r.hold().stands)
	}
}

func TestWhatAHoldTurnedAwayOutlivesTheHold(t *testing.T) { // OwedDiesWithHold
	w := newWorld(t)
	r := w.run(modelShape()).along("Match", "Take", "Match")
	second := r.matched
	r.along("Take", "Unmatch", "Step")
	if h := r.hold(); !h.stands || h.Firing != "" || h.Owed != second {
		t.Fatalf("the hold given up: %+v, want nobody's and owing %d", h, second)
	}
	r.along("TakeOwed")
	if rec := r.rec(); rec.Matched != second || rec.At != Gate || !rec.Holding || r.hold().Owed != 0 {
		t.Errorf("the firing turned away was taken as %+v, hold %+v", rec, r.hold())
	}
}

func TestNothingLandsAfterACancel(t *testing.T) { // CancelReadNotRequired
	w := newWorld(t)
	for _, c := range []struct {
		name string
		path []string
		step func(*Engine, string) (bool, error)
	}{
		{"step", toAnswered, (*Engine).Step}, {"write", toMoved, (*Engine).Write}, {"derive", toWritten, (*Engine).Derive},
		{"start", toDerived, (*Engine).Start}, {"create", toStarted, func(e *Engine, id string) (bool, error) { return e.Create(id, 0) }},
		{"place", toCreated, (*Engine).Place}, {"ask", toPlaced, func(e *Engine, id string) (bool, error) { return e.Ask(id, 0) }},
	} {
		r := w.run(modelShape()).along(c.path...).along("Cancel")
		head := w.rev()
		if r.step(c.step) || w.rev() != head {
			t.Errorf("%s landed under a cancelled revision", c.name)
		}
	}
}

func TestAPatchIsMadeOnce(t *testing.T) { // NoAcknowledgement
	w := newWorld(t)
	r := w.run(modelShape()).along(toMoved...)
	// An old, slow engine tries the write after it has landed.
	slow := w.between(func() { r.along("Write") })
	if did, err := slow.Write(r.rec().ID()); err != nil || did {
		t.Fatalf("the second write: did=%v err=%v", did, err)
	}
	if did := r.step((*Engine).Write); did || r.wrote("[0]") != 1 {
		t.Errorf("the patch was made %d times", r.wrote("[0]"))
	}
}

func TestWhatTheMarkDoesNotProtectAgainst(t *testing.T) { // AckCanBeRemoved: not the design's mistake
	w := newWorld(t)
	r := w.run(modelShape()).along(toWritten...)
	// Somebody who may write the subject removes the mark: the patch is made a second time.
	if _, _, err := entity.As(w.system, ana).Write(entity.Write{At: r.rec().markAt()}); err != nil {
		t.Fatal(err)
	}
	r.along("Write")
	if n := r.wrote("[0]"); n != 2 {
		t.Errorf("the patch was made %d times after its mark was removed; the design says twice", n)
	}
	// The record itself is the system's and cannot be touched.
	_, _, err := entity.As(w.system, ana).Write(entity.Write{At: r.rec().Ref().At(), Value: entity.Obj{"pending": false}.Payload()})
	if !errors.Is(err, entity.ErrForbidden) {
		t.Errorf("the rule's owner writing the firing obligation record: %v, want forbidden", err)
	}
}

func TestTheGateWaitsForEveryAsk(t *testing.T) { // GateLeavesOnFirst
	w := newWorld(t)
	r := w.run(modelShape()).along(toGate...).along("EndsBad")
	if r.step((*Engine).Step) {
		t.Fatal("the record left its gate on one refusal while another ask was open")
	}
	r.along("EndsOK2", "Step")
	if !r.gone() || r.wrote("[0]") != 0 {
		t.Errorf("one ask refused, the rule with no onDenied: gone=%v wrote=%d", r.gone(), r.wrote("[0]"))
	}
}

func TestAPositionIsStartedOnlyAfterItsDerives(t *testing.T) { // StartWithoutDerives
	w := newWorld(t)
	r := w.run(modelShape()).along(toWritten...)
	if r.step((*Engine).Start) {
		t.Fatal("started on the mark alone")
	}
	r.along("Derive", "Crash(engine)", "New(engine)")
	if r.step((*Engine).Start) {
		t.Fatal("a new engine started without making the derives again")
	}
	r.along("Derive", "Start")
	if r.wrote("[0]") != 1 {
		t.Errorf("the patch was made %d times", r.wrote("[0]"))
	}
}

func TestARunnerIsAskedOnlyOnceItsNameIsOnTheRecord(t *testing.T) { // NoRunnerOnRecord
	w := newWorld(t)
	r := w.run(modelShape()).along(toCreated...)
	id := r.rec().Outside[0]
	if did, err := r.e.Ask(r.rec().ID(), 0); err != nil || did || w.asked[id] != 0 {
		t.Fatalf("a runner was asked for a task whose record names none: did=%v asked=%d err=%v", did, w.asked[id], err)
	}
	r.along("Place", "Crash(engine)", "New(engine)", "Ask", "Ask")
	if w.asked[id] != 2 || entity.Str(w.subjectPayload(mirror.Ref(id)), "runner") != theRunner {
		t.Errorf("asked %d times, the record naming %q", w.asked[id], entity.Str(w.subjectPayload(mirror.Ref(id)), "runner"))
	}
}

// THE WORKED EXAMPLE of the design, and each row of "what else can happen" that is not a crash
// (TestACrashAnywhere...) or one condition of one commit (TestEachConditionOfEachCommit).

// counted is an engine whose commits are counted, the system's and the rule's.
func (w *world) counted() (e *Engine, system, rule *int) {
	e = w.engine()
	system, rule = new(int), new(int)
	as := e.As
	e.System = &counting{Store: w.system, n: system}
	e.As = func(p string) entity.Store { return &counting{Store: as(p), n: rule} }
	return e, system, rule
}

type counting struct {
	entity.Store
	n *int
}

func (c *counting) Rev() int64 { return c.Store.(interface{ Rev() int64 }).Rev() }
func (c *counting) Write(wr entity.Write) (bool, int64, error) {
	ok, rev, err := c.Store.Write(wr)
	if ok && err == nil {
		*c.n++
	}
	return ok, rev, err
}

func TestTheWorkedExample(t *testing.T) {
	for _, c := range []struct {
		name         string
		shape        *Shape
		system, rule int
		left         []string
	}{
		{"a gate, a sequence of two and an onDone, each writing and spawning",
			&Shape{Gates: []string{"q"}, Action: &Action{
				Seq:    []*Action{{Writes: true, Spawns: true}, {Writes: true, Spawns: true}},
				OnDone: &Action{Writes: true, Spawns: true}}},
			// The system: take, the gate's ask named, three moves, three starts, remove.
			// The rule: the ask created; then write, create and place, three times, where a
			// task's creation is two commits, its record and its run's (pkg/mirror).
			10, 13, []string{"subject.wrote[0]=1", "subject.wrote[1]=1", "subject.wrote.onDone=1", "task done: 3", "ask proceed: 1"}},
		{"a rule that only writes", &Shape{Action: &Action{Writes: true}},
			4, 1, []string{"subject.wrote.=1"}}, // take, pass, move, write, remove
	} {
		w := newWorld(t)
		w.noDerives = true
		r := w.run(c.shape)
		var system, rule *int
		r.e, system, rule = w.counted()
		r.matched = w.touch(r.subject, true)
		w.quiesce(r.e)
		got := w.outcome(r)
		for _, l := range c.left {
			if !strings.Contains(got, l) {
				t.Errorf("%s: it did not leave %q:\n%s", c.name, l, got)
			}
		}
		if strings.Contains(got, "record ") || strings.Contains(got, "hold ") {
			t.Errorf("%s: a record or a hold is left:\n%s", c.name, got)
		}
		if *system != c.system || *rule != c.rule {
			t.Errorf("%s: %d commits by the system and %d by the rule, want %d and %d", c.name, *system, *rule, c.system, c.rule)
		}
	}
}

func TestAMatchWhileHeldIsTakenWhenTheHoldIsGivenUp(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toMoved...).along("Match")
	second := r.matched
	r.along("Take")
	if h := r.hold(); h.Owed != second || len(r.ids()) != 1 {
		t.Fatalf("a match while held: hold %+v, %d records; want owed and no new record", h, len(r.ids()))
	}
	w.quiesce(r.e)
	if r.wrote("[0]") != 2 || r.wrote(".onDone") != 2 || !r.gone() || r.hold().stands {
		t.Errorf("after both walks: wrote[0]=%d onDone=%d gone=%v hold=%v", r.wrote("[0]"), r.wrote(".onDone"), r.gone(), r.hold().stands)
	}
}

func TestADenialRunsOnDenied(t *testing.T) {
	w := newWorld(t)
	shape := modelShape()
	shape.OnDenied = &Action{Writes: true}
	r := w.run(shape).along(toGate...).along("EndsBad", "EndsOK2", "Step")
	if rec := r.rec(); rec.At != ".onDenied" || !rec.Pending {
		t.Fatalf("after a denial: %+v", rec)
	}
	w.quiesce(r.e)
	if r.wrote(".onDenied") != 1 || r.wrote("[0]") != 0 || !r.gone() || r.hold().stands {
		t.Errorf("onDenied wrote %d, the action %d, gone=%v", r.wrote(".onDenied"), r.wrote("[0]"), r.gone())
	}
}

func TestASubjectThatStopsMatchingAtTheGate(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toGate...).along("Unmatch")
	asks := r.rec().Outside
	head := w.rev()
	r.along("Step")
	if w.rev() != head+1 || !r.gone() || r.hold().stands {
		t.Errorf("%d commits, gone=%v", w.rev()-head, r.gone())
	}
	for _, a := range asks {
		if s := entity.Str(w.subjectPayload(askRef(a)), "status"); s != "withdrawn" {
			t.Errorf("the ask %s is %q, want withdrawn", a, s)
		}
	}
}

func TestASuspensionAtTheGate(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toGate...)
	asks := slices.Clone(r.rec().Outside)
	r.along("Suspend", "Hold", "Hold")
	if r.askStatus(0) != "held" || r.askStatus(1) != "held" {
		t.Fatalf("under a suspension the asks are %q and %q", r.askStatus(0), r.askStatus(1))
	}
	if step, err := r.e.Reconcile(r.rec().ID()); err != nil || step != "" {
		t.Fatalf("a suspended record took the step %q (%v)", step, err)
	}
	r.along("Lift", "Repose", "Repose", "Ask", "Ask2")
	if !slices.Equal(r.rec().Outside, asks) || r.askStatus(0) != "put" || r.askStatus(1) != "put" {
		t.Errorf("after the lift: %v (%q, %q), want %v put again", r.rec().Outside, r.askStatus(0), r.askStatus(1), asks)
	}
}

func TestASuspensionHoldsAWrite(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toEnded...).along("Step", "Suspend")
	if step, err := r.e.Reconcile(r.rec().ID()); err != nil || step != "" || r.wrote("[1]") != 0 {
		t.Fatalf("suspended: step %q, wrote %d (%v)", step, r.wrote("[1]"), err)
	}
	r.along("Lift")
	if step, err := r.e.Reconcile(r.rec().ID()); err != nil || step != "write" || r.wrote("[1]") != 1 {
		t.Errorf("at the lift: step %q, wrote %d (%v)", step, r.wrote("[1]"), err)
	}
}

func TestASuspensionAsksATaskInHandToHold(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toInHand...).along("Suspend")
	id := r.rec().Outside[0]
	if _, err := r.e.Reconcile(r.rec().ID()); err != nil || !slices.Contains(w.told, "hold "+id) {
		t.Fatalf("told %v (%v), want a hold", w.told, err)
	}
	r.along("Lift")
	if _, err := r.e.Reconcile(r.rec().ID()); err != nil || !slices.Contains(w.told, "resume "+id) {
		t.Errorf("told %v (%v), want a resume", w.told, err)
	}
}

func TestATaskNoRunnerOffers(t *testing.T) {
	w := newWorld(t)
	shape := modelShape()
	shape.Action.Seq[1].OnFailed = &Action{Writes: true}
	r := w.run(shape).along(toEnded...).along("Step", "Write", "Derive", "StartRefused")
	if rec := r.rec(); rec.At != "[1].onFailed" || rec.Why != "no runner offers it" || rec.How != Failed || r.wrote("[1]") != 1 {
		t.Errorf("refused at the start: %+v, wrote[1]=%d", rec, r.wrote("[1]"))
	}
	refusedRecord(t, w, "a rule with an onFailed")
}

// refusedRecord checks that one task's record stands ended failed with the reason it was
// refused for, and that no other task's record says so.
func refusedRecord(t *testing.T, w *world, what string) {
	t.Helper()
	n := 0
	for _, e := range entity.Below(w.system, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System) {
		if entity.Str(e.Payload, "err") == "no runner offers it" && entity.Str(e.Payload, "status") == string(task.Failed) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%s: %d task records say they were refused, want one", what, n)
	}
}

// A refusal is on record whether or not the rule reads it: with no onFailed the firing's
// record goes, and the record of the task that could not be started stands, failed, with why.
func TestARefusedTaskLeavesItsRecordWhereTheRuleHasNoOnFailed(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toEnded...).along("Step", "Write", "Derive", "StartRefused")
	if !r.gone() {
		t.Errorf("refused at the start with no onFailed: the firing's record stands: %+v", r.rec())
	}
	refusedRecord(t, w, "a rule with no onFailed")
}

func TestATaskWhoseRunnerIsLost(t *testing.T) {
	w := newWorld(t)
	shape := modelShape()
	shape.Action.Seq[0].OnFailed = &Action{Writes: true}
	r := w.run(shape).along(toInHand...)
	id := r.rec().Outside[0]
	w.mu.Lock()
	w.lost[id] = true
	w.mu.Unlock()
	if step, err := r.e.Reconcile(r.rec().ID()); err != nil || step != "orphan" {
		t.Fatalf("step %q (%v), want orphan", step, err)
	}
	p := w.subjectPayload(mirror.Ref(id))
	if entity.Str(p, "status") != string(task.Failed) || entity.ToObj(p)[mirror.OrphanedField] != true {
		t.Errorf("the task's record: status %q err %q", entity.Str(p, "status"), entity.Str(p, "err"))
	}
	r.along("Step")
	if rec := r.rec(); rec.At != "[0].onFailed" || rec.Ended != id {
		t.Errorf("after the orphaned end: %+v", rec)
	}
}

func TestAWriteTheStoreRefuses(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toMoved...).along("Refuse")
	if r.step((*Engine).Write) || r.wrote("[0]") != 0 {
		t.Fatal("a refused write landed")
	}
	if rec := r.rec(); rec.At != "[0]" || !rec.Pending || !strings.Contains(rec.Why, "may not write") {
		t.Fatalf("the record does not wait saying why: %+v", rec)
	}
	if step, err := r.e.Reconcile(r.rec().ID()); err != nil || step != "" {
		t.Errorf("waiting on the permissions, it took the step %q (%v)", step, err)
	}
	r.along("Allow", "Write")
	if r.wrote("[0]") != 1 {
		t.Errorf("once allowed, wrote %d", r.wrote("[0]"))
	}
}

func TestACancelBeforeAPositionsWrite(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toEnded...).along("Step", "Cancel")
	w.quiesce(r.e)
	if r.wrote("[1]") != 0 || r.wrote("[1].onCancelled") != 1 || !r.gone() || r.hold().stands {
		t.Errorf("wrote[1]=%d onCancelled=%d gone=%v", r.wrote("[1]"), r.wrote("[1].onCancelled"), r.gone())
	}
}

func TestACancelATaskIgnores(t *testing.T) {
	w := newWorld(t)
	w.overdue = false
	r := w.run(modelShape()).along(toInHand...).along("Cancel")
	id := r.rec().Outside[0]
	for range 3 {
		if _, err := r.e.Once(0); err != nil {
			t.Fatal(err)
		}
	}
	if s := entity.Str(w.subjectPayload(mirror.Ref(id)), "status"); s != string(task.Running) || !slices.Contains(w.told, "cancel "+id) {
		t.Fatalf("within the time limit the task is %q, told %v", s, w.told)
	}
	w.mu.Lock()
	w.overdue = true
	w.mu.Unlock()
	w.quiesce(r.e)
	if s := entity.Str(w.subjectPayload(mirror.Ref(id)), "status"); s != string(task.Cancelled) {
		t.Errorf("past the time limit the task is %q", s)
	}
	if r.wrote("[0].onCancelled") != 1 || !r.gone() {
		t.Errorf("onCancelled wrote %d, gone=%v", r.wrote("[0].onCancelled"), r.gone())
	}
}

func TestATaskCancelledByItsID(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toInHand...).along("EndsCancel", "Step")
	if rec := r.rec(); rec.At != "[0].onCancelled" || !rec.Pending {
		t.Fatalf("after the task alone was cancelled: %+v", rec)
	}
	w.quiesce(r.e)
	if r.wrote("[0].onCancelled") != 1 || r.wrote("[1]") != 0 || !r.gone() || r.hold().stands {
		t.Errorf("onCancelled wrote %d, [1] wrote %d, gone=%v", r.wrote("[0].onCancelled"), r.wrote("[1]"), r.gone())
	}
}

func TestAPatchThatCannotBeWorkedOut(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toMoved...).along("Skip")
	mark, marked, err := r.e.marked(r.rec())
	if err != nil || !marked || entity.Str(mark, "trouble") == "" || r.wrote("[0]") != 0 {
		t.Fatalf("a skip: marked=%v trouble=%q wrote=%d (%v)", marked, entity.Str(mark, "trouble"), r.wrote("[0]"), err)
	}
	r.along("Start")
	if rec := r.rec(); rec.Pending || len(rec.Outside) != 1 {
		t.Errorf("the walk did not go on: %+v", rec)
	}
}

// HISTORY THAT NO LONGER REACHES THE CURSOR (docs/platform/engine.md, "The cursor and the take"), and pacing.

// forgetful is a store whose history does not reach before a commit.
type forgetful struct {
	entity.Store
	before int64
}

func (f *forgetful) Rev() int64 { return f.Store.(interface{ Rev() int64 }).Rev() }
func (f *forgetful) AsOf(rev int64, within ...[]string) (entity.Snapshot, error) {
	if rev < f.before {
		return nil, entity.ErrReplayTooOld
	}
	return f.Store.AsOf(rev, within...)
}

func TestACursorOlderThanTheHistoryKept(t *testing.T) {
	w := newWorld(t)
	stands, cameAndWent, cancelled := w.run(modelShape()), w.run(modelShape()), w.run(modelShape())
	cursor, err := Cursor(w.system)
	w.must(err)
	// While the engine is down: one subject comes to match and still does, one came and went,
	// and one matches under a rule whose revision is cancelled before any engine looks.
	w.touch(stands.subject, true)
	w.touch(cameAndWent.subject, true)
	w.touch(cameAndWent.subject, false)
	w.touch(cancelled.subject, true)
	e := w.engine()
	e.System = &forgetful{Store: w.system, before: w.rev()}
	if did, err := e.Once(0); err != nil || did != 1 {
		t.Fatalf("the round that finds history gone: did=%d err=%v", did, err)
	}
	g, ok, err := ReadGap(w.system)
	now, _ := Cursor(w.system)
	if err != nil || !ok || g.From != cursor || g.To != now || len(g.Rules) != 3 || now <= cursor {
		t.Fatalf("the gap's record: %+v ok=%v err=%v; the cursor was %d and is %d", g, ok, err, cursor, now)
	}
	if p := e.Pace(); p.Steppable != 3 || p.Looked != now {
		t.Errorf("with a gap's three rules still to look, the engine's pace is %+v, want 3 to step and looked up to %d", p, now)
	}
	cancelled.cancel()
	w.quiesce(e)
	if _, ok, _ := ReadGap(w.system); ok {
		t.Error("the gap's record still stands when every rule has looked")
	}
	if stands.wrote(".onDone") != 1 || cameAndWent.wrote("[0]") != 0 || cancelled.wrote("[0]") != 0 {
		t.Errorf("a standing match wrote %d; one that came and went %d; a cancelled rule's %d",
			stands.wrote(".onDone"), cameAndWent.wrote("[0]"), cancelled.wrote("[0]"))
	}
	if p := e.Pace(); p.Steppable != 0 || p.Looked != w.rev() {
		t.Errorf("at rest the engine's pace is %+v, want nothing to step and looked up to %d", p, w.rev())
	}
}

func TestAnIdleEngineCommitsNothingAndARoundIsBounded(t *testing.T) {
	w := newWorld(t)
	r := w.run(&Shape{Action: &Action{Writes: true}})
	e := r.e
	w.quiesce(e)
	head := w.rev()
	for range 3 {
		if did, err := e.Once(0); err != nil || did != 0 {
			t.Fatalf("an idle round: did=%d err=%v", did, err)
		}
	}
	if w.rev() != head {
		t.Errorf("an idle engine made %d commits", w.rev()-head)
	}
	// Commits that match nothing: the cursor is moved now and then, not for each.
	before, _ := Cursor(w.system)
	for range passEvery + 5 {
		setElsewhere(w, entity.RefAt("elsewhere", "x"))
	}
	w.quiesce(e)
	after, _ := Cursor(w.system)
	if after <= before || w.rev()-after > passEvery+2 {
		t.Errorf("the cursor went from %d to %d, the head at %d", before, after, w.rev())
	}
	// A storm: five subjects match at once, and a round takes at most the steps it is given.
	for i := range 5 {
		w.touch(entity.RefAt(chartersSubjects(r.rev.At), "s"+string(rune('a'+i))), true)
	}
	if did, err := e.Once(2); err != nil || did != 2 {
		t.Fatalf("a round of at most two steps took %d (%v)", did, err)
	}
	// It took two of the five subjects and stepped neither: two firings it could step.
	if p := e.Pace(); p.Steppable != 2 {
		t.Errorf("mid-storm the engine's pace is %+v, want 2 to step", p)
	}
	// The next round looks at the rest and steps what it is given: of five firings it steps
	// two, and three it does not reach.
	roundBegan := w.rev()
	if did, err := e.Once(5); err != nil || did != 5 {
		t.Fatalf("a round of at most five steps took %d (%v)", did, err)
	}
	if p := e.Pace(); p.Steppable != 5 || p.Looked != roundBegan {
		t.Errorf("after three more takes and two steps the engine's pace is %+v, want 5 to step and looked up to %d, the head when the round began", p, roundBegan)
	}
	w.quiesce(e)
	if p := e.Pace(); p.Steppable != 0 || p.Looked != w.rev() {
		t.Errorf("at rest the engine's pace is %+v, want nothing to step and looked up to %d", p, w.rev())
	}
	recs, _ := Records(w.system)
	if len(recs) != 0 {
		t.Errorf("%d records left", len(recs))
	}
}

func setElsewhere(w *world, ref entity.Ref) {
	_, _, err := w.system.Write(entity.Write{At: ref.At(), Value: entity.Obj{"n": w.rev()}.Payload()})
	w.must(err)
}

// One rule for a task that cannot be started, wherever that is found: its record is left ended
// failed with the reason, and the firing goes on from a task that failed. Found after the
// firing's record came to name the task, before its record is made or before it is placed, it
// is not left `created` with no step and no runner to cancel it on.
func TestATaskThatCanNoLongerBeStartedIsLeftFailed(t *testing.T) {
	for _, k := range []struct {
		what  string
		along []string
		step  string
	}{
		{"before its record is made", toStarted, "create"},
		{"before it is placed", toCreated, "place"},
	} {
		w := newWorld(t)
		shape := modelShape()
		shape.Action.Seq[0].OnFailed = &Action{Writes: true}
		r := w.run(shape).along(k.along...)
		id := r.rec().Outside[0]
		w.mu.Lock()
		w.refused = "no runner offers it"
		w.mu.Unlock()
		if step, err := r.e.Reconcile(r.rec().ID()); err != nil || step != k.step {
			t.Fatalf("%s: step %q (%v), want %s", k.what, step, err, k.step)
		}
		p := w.subjectPayload(mirror.Ref(id))
		if entity.Str(p, "status") != string(task.Failed) || !strings.Contains(entity.Str(p, "err"), "no runner offers it") {
			t.Fatalf("%s: the task's record: status %q err %q, want failed with the reason", k.what, entity.Str(p, "status"), entity.Str(p, "err"))
		}
		if step, err := r.e.Reconcile(r.rec().ID()); err != nil || step != "step" {
			t.Fatalf("%s: after the record is left: step %q (%v), want step", k.what, step, err)
		}
		if rec := r.rec(); rec.At != "[0].onFailed" || rec.Ended != id {
			t.Errorf("%s: after the refused task: %+v", k.what, rec)
		}
	}
}

// failingFor is the runners, with one subject's tasks failing to be asked about at all.
type failingFor struct {
	Tasks
	subject entity.Ref
}

func (f failingFor) Spec(r Record) (mirror.Meta, string, error) {
	if r.Subject.String() == f.subject.String() {
		return mirror.Meta{}, "", errors.New("the runners did not answer")
	}
	return f.Tasks.Spec(r)
}

// One firing that cannot be stepped does not stop the others: the round steps them, says its
// pace, and reports the one that went wrong.
func TestAFiringThatGoesWrongDoesNotStopTheOthers(t *testing.T) {
	w := newWorld(t)
	bad := w.run(modelShape()).along(toDerived...)
	good := w.run(modelShape()).along(toDerived...)
	e := w.engine()
	e.Tasks = failingFor{Tasks: e.Tasks, subject: bad.rec().Subject}
	// Each round steps what it can. The one firing goes wrong at its start, every round.
	var wrong error
	for range 8 {
		_, err := e.Once(0)
		if err != nil {
			wrong = err
		}
		if len(good.rec().Outside) > 0 {
			break
		}
	}
	if wrong == nil || !strings.Contains(wrong.Error(), bad.rec().ID()) {
		t.Fatalf("the rounds' error is %v, want one naming %s", wrong, bad.rec().ID())
	}
	if rec := good.rec(); len(rec.Outside) == 0 {
		t.Errorf("the firing beside one that goes wrong was not started: %+v", rec)
	}
	if rec := bad.rec(); !rec.Pending {
		t.Errorf("the firing that goes wrong was started: %+v", rec)
	}
	head := w.rev()
	e.Once(0)
	if p := e.Pace(); p.Looked < head {
		t.Errorf("the pace after a round with a firing that went wrong: %+v, want looked up to %d at least", p, head)
	}
}

// What the engine remembers of derives made is kept for firings standing at that position, and
// dropped with them: a long-lived engine does not grow by a key for every firing there ever was.
func TestDerivesRememberedAreDroppedWithTheirFiring(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toDerived...)
	e := r.e
	e.mu.Lock()
	n := len(e.derived)
	e.mu.Unlock()
	if n != 1 {
		t.Fatalf("after a derive the engine remembers %d, want 1", n)
	}
	w.quiesce(e)
	if !r.gone() {
		t.Fatalf("the firing still stands: %+v", r.rec())
	}
	if _, err := e.Once(0); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	n = len(e.derived)
	e.mu.Unlock()
	if n != 0 {
		t.Errorf("with no firing standing the engine remembers %d derives, want none", n)
	}
}

// askStatus is where the fake's ask stands.
func (w *world) askStatus(id string) string {
	return entity.Str(w.subjectPayload(askRef(id)), "status")
}

// An ask a suspension withdrew, to be put again, is withdrawn for good by whatever removes its
// record: a cancel, or the subject no longer matching. Left to be put again it has nobody to
// put it, and the next firing of the rule about the subject would join it, ballots and all.
func TestAnAskASuspensionWithdrewDoesNotOutliveItsRecord(t *testing.T) {
	for _, k := range []struct {
		what string
		then []string
	}{
		{"its revision is cancelled", []string{"Cancel", "EndCancelled", "FinishCancel"}},
		{"the suspension lifts and the subject no longer matches", []string{"Lift", "Unmatch", "Step"}},
	} {
		w := newWorld(t)
		r := w.run(modelShape()).along(toGate...).along("Suspend", "Hold")
		asks := r.rec().Outside
		held := 0
		for _, id := range asks {
			if w.askStatus(id) == "held" {
				held++
			}
		}
		if held != 1 {
			t.Fatalf("%s: %d asks held after the hold, want one", k.what, held)
		}
		r.along(k.then...)
		if !r.gone() {
			t.Fatalf("%s: the record stands: %+v", k.what, r.rec())
		}
		for _, id := range asks {
			if got := w.askStatus(id); got != "withdrawn" {
				t.Errorf("%s: the ask %s is %q with its record gone, want withdrawn", k.what, id, got)
			}
		}
	}
}

// A runner that cannot be told to cancel does not keep a cancelled revision's task for good:
// past the time limit the system writes the end, heard or not.
func TestACancelTheRunnerDoesNotHearStillEnds(t *testing.T) {
	w := newWorld(t)
	r := w.run(modelShape()).along(toInHand...).along("Cancel")
	id := r.rec().Outside[0]
	w.mu.Lock()
	w.deaf, w.overdue = errors.New("the runner does not answer"), false
	w.mu.Unlock()
	if did, err := r.e.EndCancelled(r.rec().ID()); did || err == nil {
		t.Fatalf("before the time limit: did=%v err=%v, want nothing done and the runner's error", did, err)
	}
	w.mu.Lock()
	w.overdue = true
	w.mu.Unlock()
	if did, err := r.e.EndCancelled(r.rec().ID()); !did || err != nil {
		t.Fatalf("past the time limit: did=%v err=%v, want the end written", did, err)
	}
	if got := entity.Str(w.subjectPayload(mirror.Ref(id)), "status"); got != string(task.Cancelled) {
		t.Errorf("the task's record says %q, want cancelled", got)
	}
}
