package obligation

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.viff.dev/viff/internal/trigger/design/firing"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// The paths of the model's rule to each place a step is taken from.
var (
	toGate     = []string{"Match", "Take", "Step", "Create", "Create2", "Ask", "Ask2"}
	toAnswered = append(slices.Clone(toGate), "EndsOK", "EndsOK2")
	toMoved    = append(slices.Clone(toAnswered), "Step")
	toWritten  = append(slices.Clone(toMoved), "Write")
	toDerived  = append(slices.Clone(toWritten), "Derive")
	toStarted  = append(slices.Clone(toDerived), "Start")
	toCreated  = append(slices.Clone(toStarted), "Create")
	toPlaced   = append(slices.Clone(toCreated), "Place")
	toInHand   = append(slices.Clone(toPlaced), "Ask")
	toEnded    = append(slices.Clone(toInHand), "EndsOK")
)

var runs atomic.Int64

func (w *world) run(shape *Shape) *run { return newRunOf(w, int(runs.Add(1)), shape) }

// along takes the steps named, each of which must happen.
func (r *run) along(steps ...string) *run {
	r.w.t.Helper()
	for i, s := range steps {
		if !r.take(s, firing.Firing{}) {
			r.w.t.Fatalf("%s (step %d of %v) did not happen", s, i, steps)
		}
	}
	return r
}

func (r *run) rec() Record {
	r.w.t.Helper()
	rec, ok := r.primary()
	if !ok {
		r.w.t.Fatal("no firing obligation record stands")
	}
	return rec
}

func (r *run) wrote(p Pos) int64 { return num(r.w.subject(r.subject)[written(p)]) }

// racing is a store that runs f once, just before the first write through it or its fellows:
// what the world does between a step's reads and its commit.
type racing struct {
	entity.Store
	once *sync.Once
	f    func()
}

func (s *racing) Rev() int64 { return s.Store.(interface{ Rev() int64 }).Rev() }
func (s *racing) Write(wr entity.Write) (bool, int64, error) {
	s.once.Do(s.f)
	return s.Store.Write(wr)
}

// between is an engine for which f happens between its next step's reads and its commit.
func (w *world) between(f func()) *Engine {
	e, once := w.engine(), &sync.Once{}
	as := e.As
	e.System = &racing{Store: w.system, once: once, f: f}
	e.As = func(principal string) entity.Store { return &racing{Store: as(principal), once: once, f: f} }
	return e
}

func (r *run) cancel() {
	if _, err := queue.Cancel(r.w.system, r.rev, ben); err != nil {
		r.w.t.Fatal(err)
	}
}

// touchRecord changes the record under a step: any change at all.
func (r *run) touchRecord() {
	entitytest.Set(r.w.t, r.w.system, r.rec().Ref(), entity.Obj{"why": "changed meanwhile"}.Payload())
}

func (r *run) notCarrying() {
	_, _, err := r.w.system.Write(entity.Write{At: r.rec().Ref().At(), Value: entity.Obj{"pending": false}.Payload()})
	r.w.must(err)
}

func (r *run) unmark() {
	rec := r.rec()
	_, _, err := r.w.system.Write(entity.Write{At: rec.markAt()})
	r.w.must(err)
}

func (r *run) removeSubject() {
	_, _, err := r.w.system.Write(entity.Write{At: r.subject.At()})
	r.w.must(err)
}

// EACH COMMIT IS CONDITIONAL ON WHAT ITS ROW SAYS (docs/platform/engine.md, "The reconciler", "What each
// commit is conditional on"). For each condition: the world makes it alone fail between the
// step's reads and its commit, and no commit lands; and with nothing in between, the same step
// lands.
func TestEachConditionOfEachCommit(t *testing.T) {
	w := newWorld(t)
	onID := func(f func(*Engine, string) (bool, error)) func(*Engine, *run) (bool, error) {
		return func(e *Engine, r *run) (bool, error) { return f(e, r.rec().ID()) }
	}
	record := func(r *run) { r.touchRecord() }
	cancel := func(r *run) { r.cancel() }
	suspend := func(r *run) { w.suspend(r.rev, true) }
	other := func(step string) func(*run) { // another engine takes the step first
		return func(r *run) { r.along(step) }
	}
	type cond struct {
		name string
		fail func(*run)
	}
	removing := func(p Pos) func(*run) {
		return func(*run) {
			w.mu.Lock()
			w.removes[p] = true
			w.mu.Unlock()
		}
	}
	for _, c := range []struct {
		commit string
		path   []string
		setup  func(*run)
		step   func(*Engine, *run) (bool, error)
		conds  []cond
	}{
		{"take", []string{"Match"}, nil,
			func(e *Engine, r *run) (bool, error) { return e.Take(r.matched) },
			[]cond{
				{"the cursor behind this commit, as read", func(r *run) {
					if ok, err := w.engine().Pass(r.matched); err != nil || !ok {
						t.Fatalf("pass: %v %v", ok, err)
					}
				}},
				{"each hold as read", func(r *run) {
					entitytest.Set(t, w.system, holdRef(r.rev, r.subject), entity.Obj{"firing": "another", "subject": r.subject.String(), "rule": entity.Obj{"at": r.rev.At, "name": r.rev.Rule}}.Payload())
				}},
				{"its revision not cancelled", cancel},
			}},
		{"take what a hold owes", []string{"Match", "Take", "Match", "Take", "Unmatch", "Step"}, nil,
			func(e *Engine, r *run) (bool, error) { return e.TakeOwed(r.rev, r.subject) },
			[]cond{
				{"the hold as read", func(r *run) {
					entitytest.Set(t, w.system, holdRef(r.rev, r.subject), entity.Obj{"owed": int64(1)}.Payload())
				}},
				{"its revision not cancelled", cancel},
			}},
		{"the move that names the gate's asks", []string{"Match", "Take"}, nil, onID((*Engine).Step),
			[]cond{{"the record as read", record}, {"the revision not cancelled", cancel}, {"the suspensions as read", suspend}}},
		{"the move that leaves the gate", toAnswered, nil, onID((*Engine).Step),
			[]cond{{"the record as read", record}, {"the revision not cancelled", cancel}, {"the suspensions as read", suspend},
				{"each ask as read", func(r *run) { w.settle(r.rec().Outside[1], "deny") }}}},
		{"the remove at the gate, which withdraws the asks still open", append(slices.Clone(toGate), "Unmatch"), nil, onID((*Engine).Step),
			[]cond{{"the record as read", record}, {"the revision not cancelled", cancel}, {"the suspensions as read", suspend},
				{"each ask as read: its answer, or none", func(r *run) { w.settle(r.rec().Outside[0], "proceed") }}}},
		{"move", toEnded, nil, onID((*Engine).Step),
			[]cond{{"the record as read", record}, {"the revision not cancelled", cancel}, {"the suspensions as read", suspend}}},
		{"write", toMoved, nil, onID((*Engine).Write),
			[]cond{{"no mark", other("Write")}, {"the record carrying this position's writes", func(r *run) { r.notCarrying() }},
				{"the revision not cancelled", cancel}, {"the suspensions as read", suspend}}},
		{"write, of a patch that removes the subject", toMoved, removing("[0]"), onID((*Engine).Write),
			[]cond{{"the subject standing", func(r *run) { r.removeSubject() }}, {"the record carrying this position's writes", func(r *run) { r.notCarrying() }},
				{"the revision not cancelled", cancel}, {"the suspensions as read", suspend}}},
		{"skip", toMoved, func(r *run) {
			w.mu.Lock()
			w.trouble["[0]"] = "it reads a path the subject does not have"
			w.mu.Unlock()
		}, onID((*Engine).Write),
			[]cond{{"no mark", func(r *run) {
				w.mu.Lock()
				delete(w.trouble, "[0]")
				w.mu.Unlock()
				r.along("Write")
			}}, {"the record carrying this position's writes", func(r *run) { r.notCarrying() }},
				{"the revision not cancelled", cancel}, {"the suspensions as read", suspend}}},
		{"a derive", toWritten, nil, onID((*Engine).Derive),
			[]cond{{"the record carrying this position's writes", func(r *run) { r.notCarrying() }},
				{"the revision not cancelled", cancel}, {"the suspensions as read", suspend}}},
		{"start", toDerived, nil, func(e *Engine, r *run) (bool, error) {
			// This engine made the derives, or it would make them again first.
			e.derived = map[string]bool{e.derivedKey(r.rec()): true}
			return e.Start(r.rec().ID())
		},
			[]cond{{"the record as read", record}, {"the revision not cancelled", cancel}, {"the suspensions as read", suspend},
				{"the mark on the subject", func(r *run) { r.unmark() }}}},
		{"start, where the patch removed the subject", toMoved, func(r *run) { removing("[0]")(r); r.along("Write") }, onID((*Engine).Start),
			[]cond{{"the record as read", record}, {"the revision not cancelled", cancel}, {"the suspensions as read", suspend},
				{"the subject absent", func(r *run) { w.touch(r.subject, true) }}}},
		{"create", toStarted, nil, func(e *Engine, r *run) (bool, error) { return e.Create(r.rec().ID(), 0) },
			[]cond{{"a task: its record absent", other("Create")}}},
		{"create, of an ask", []string{"Match", "Take", "Step"}, nil, func(e *Engine, r *run) (bool, error) { return e.Create(r.rec().ID(), 0) },
			[]cond{{"an ask: its record absent", other("Create")}}},
		{"place", toCreated, nil, onID((*Engine).Place),
			[]cond{{"the task's record naming no runner", other("Place")},
				{"the task's record having no end", func(r *run) { w.endTask(r.rec().Outside[0], task.Cancelled) }}}},
		{"under a cancelled revision: move", append(slices.Clone(toInHand), "Cancel", "EndCancelled"), nil, onID((*Engine).FinishCancel),
			[]cond{{"the record as read", record}}},
		{"under a cancelled revision: remove", append(slices.Clone(toGate), "Cancel", "EndCancelled"), nil, onID((*Engine).FinishCancel),
			[]cond{{"the record as read", record}}},
		{"under a cancelled revision: onCancelled's write", append(slices.Clone(toInHand), "Cancel", "EndCancelled", "FinishCancel"), nil, onID((*Engine).Write),
			[]cond{{"no mark", other("Write")}, {"the record carrying it", func(r *run) { r.notCarrying() }}}},
		{"end it: failed and orphaned", toInHand, func(r *run) {
			w.mu.Lock()
			w.lost[r.rec().Outside[0]] = true
			w.mu.Unlock()
		}, onID((*Engine).Orphan),
			[]cond{{"the outside record having no end", func(r *run) { w.endTask(r.rec().Outside[0], task.Done) }}}},
		{"end it: cancelled", append(slices.Clone(toInHand), "Cancel"), nil, onID((*Engine).EndCancelled),
			[]cond{{"the outside record having no end", func(r *run) { w.endTask(r.rec().Outside[0], task.Done) }}}},
	} {
		try := func(name string, fail func(*run), lands bool) {
			t.Run(c.commit+"/"+name, func(t *testing.T) {
				defer func() {
					w.mu.Lock()
					clear(w.removes)
					clear(w.trouble)
					w.mu.Unlock()
				}()
				r := w.run(modelShape()).along(c.path...)
				if c.setup != nil {
					c.setup(r)
				}
				head, ran := int64(0), false
				e := w.between(func() {
					ran = true
					if fail != nil {
						fail(r)
					}
					head = w.rev()
				})
				did, err := c.step(e, r)
				if err != nil {
					t.Fatal(err)
				}
				if !ran {
					t.Fatal("the step tried no commit")
				}
				if did != lands || (w.rev() != head) != lands {
					t.Errorf("landed=%v (commits since: %d), want %v", did, w.rev()-head, lands)
				}
			})
		}
		try("with nothing in between it lands", nil, true)
		for _, cd := range c.conds {
			try("not: "+cd.name, cd.fail, false)
		}
	}
}

// help is the world doing what a waiting record waits on: asks put are allowed, and tasks in
// hand end done. It reports whether it did anything.
func (w *world) help() bool {
	recs, err := Records(w.system)
	w.must(err)
	helped := false
	for _, r := range recs {
		for _, out := range r.Outside {
			if r.At == Gate {
				if st, err := (*fakeAsks)(w).State(out); err == nil && st.Out == InHand {
					w.settle(out, "proceed")
					helped = true
				}
			} else if st, err := taskState(w.system, out); err == nil && st.Out == InHand {
				w.endTask(out, task.Done)
				helped = true
			}
		}
	}
	return helped
}

// outcome is what a walk left behind, without what names a commit: what the subject says, what
// was derived, the tasks and how each ended, and the records, holds and asks left.
func (w *world) outcome(r *run) string {
	var out []string
	sub := w.subject(r.subject)
	delete(sub, "touched")
	keys := make([]string, 0, len(sub))
	for k := range sub {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, fmt.Sprintf("subject.%s=%v", k, sub[k]))
	}
	count := func(what string, at []string, depth int, key func(entity.Entity) string) {
		es, err := entity.ListAtErr(w.system, at, depth, nil)
		w.must(err)
		by := map[string]int{}
		for _, e := range es {
			by[key(e)]++
		}
		ks := make([]string, 0, len(by))
		for k := range by {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			out = append(out, fmt.Sprintf("%s %s: %d", what, k, by[k]))
		}
	}
	status := func(e entity.Entity) string { return entity.Str(e.Payload, "status") }
	count("task", []string{entity.ViffRoot, mirror.System, mirror.InstanceKind}, 4, status)
	count("ask", []string{"asks"}, 2, status)
	count("derived", []string{"derived"}, 4, func(entity.Entity) string { return "" })
	count("record", firingsAt, len(firingsAt)+1, func(e entity.Entity) string { return entity.Str(e.Payload, "at") })
	count("hold", holdsAt, len(holdsAt)+2, func(entity.Entity) string { return "" })
	return strings.Join(out, "\n")
}

// found names the row of the crash table (docs/platform/engine.md, "What a crash is") a starting engine finds a firing in.
func (w *world) found(r *run) string {
	rec, ok := r.primary()
	cursor, err := Cursor(w.system)
	w.must(err)
	switch {
	case !ok && cursor < r.matched:
		return "the cursor behind that commit"
	case !ok:
		return "no record"
	case rec.Pending:
		if _, marked, _ := (&Engine{System: w.system}).marked(rec); marked {
			return "pending, marked"
		}
		return "pending, no mark"
	case len(rec.Outside) == 0:
		return "a record at the gate, due"
	}
	if rec.At == Gate {
		return "at the gate, its asks named"
	}
	st, err := taskState(w.system, rec.Outside[0])
	w.must(err)
	switch {
	case st.Out == Owed:
		return "outside owed, not standing"
	case st.Out == Created && !st.Runner:
		return "the task is created and names no runner"
	case st.Out == Created:
		return "the task is created and names its runner"
	case st.Out == InHand:
		return "outside not ended"
	}
	return "outside ended"
}

// A CRASH CHANGES NO RECORD. The engine is stopped after each of its steps in
// turn, and a new one started; it ends where an uninterrupted run ends, and every row of
// the crash table is among what the new engines found.
func TestACrashAnywhereEndsWhereAnUninterruptedRunEnds(t *testing.T) {
	// A moment is one round of the engine, of at most one step, or the world doing what is
	// waited on once the engine has nothing to do. The crash falls before the moment named.
	walk := func(crashBefore int) (outcome string, moments int, found string) {
		w := newWorld(t)
		r := w.run(modelShape())
		r.matched = w.touch(r.subject, true)
		e, idle := w.engine(), false
		for ; moments < 1000; moments++ {
			if moments == crashBefore {
				found = w.found(r)
				e, idle = w.engine(), false
			}
			if !idle {
				did, err := e.Once(1)
				if err != nil {
					t.Fatal(err)
				}
				idle = did == 0
			} else if idle = false; !w.help() {
				return strings.ReplaceAll(w.outcome(r), r.rev.At, "RULE"), moments, found
			}
		}
		t.Fatal("the walk did not end")
		return
	}
	want, n, _ := walk(-1)
	t.Logf("an uninterrupted run is %d moments and leaves\n%s", n, want)
	for _, must := range []string{"subject.wrote[0]=1", "subject.wrote[1]=1", "subject.wrote.onDone=1", "task done: 3", "ask proceed: 2", "derived : 3"} {
		if !strings.Contains(want, must) {
			t.Errorf("an uninterrupted run did not leave %q", must)
		}
	}
	if strings.Contains(want, "record ") || strings.Contains(want, "hold ") {
		t.Errorf("an uninterrupted run left a record or a hold")
	}
	seen := map[string]bool{}
	for k := 0; k <= n; k++ {
		got, _, found := walk(k)
		seen[found] = true
		if got != want {
			t.Errorf("a crash before moment %d (found: %s) left\n%s\nwant\n%s", k, found, got, want)
		}
	}
	for _, row := range []string{"the cursor behind that commit", "a record at the gate, due", "pending, no mark", "pending, marked",
		"outside owed, not standing", "the task is created and names no runner", "the task is created and names its runner",
		"outside not ended", "outside ended"} {
		if !seen[row] {
			t.Errorf("no engine started to find: %s", row)
		}
	}
}
