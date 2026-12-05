package obligation

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/trigger/design/firing"
	"go.viff.dev/viff/internal/trigger/design/kind"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/task"
)

// THE CODE DOES WHAT THE MODEL DOES. The model of docs/platform/engine.md (design/firing) is
// searched whole, and its states are reached here against the real store: each step is taken
// by the engine's own function for it where the step is the engine's, and brought about by the
// test where it is the world's, and after each the store is read back and must say what the
// model's state says.
//
// The rule is the model's: two gates that ask, a sequence of two elements, each with an
// onCancelled that writes, and an onDone; each of the three writes, derives and spawns.

func modelShape() *Shape {
	el := func() *Action {
		return &Action{Writes: true, Spawns: true, OnCancelled: &Action{Writes: true}}
	}
	return &Shape{Gates: []string{"a", "b"}, Action: &Action{Seq: []*Action{el(), el()}, OnDone: &Action{Writes: true, Spawns: true}}}
}

// run is one rule and one subject driven along one path of the model.
type run struct {
	w       *world
	e       *Engine // nil while the engine is down
	rev     queue.Rev
	subject entity.Ref
	matched int64  // a commit the rule matched at that the cursor is behind; 0 is none
	other   string // the id of another firing's record, which has the hold
}

func newRun(w *world, i int) *run { return newRunOf(w, i, modelShape()) }

func newRunOf(w *world, i int, shape *Shape) *run {
	at := fmt.Sprintf("m%d", i)
	r := &run{w: w, subject: entity.RefAt(chartersSubjects(at), "s")}
	r.rev = w.install(ana, at, "review", shape)
	r.e = w.engine()
	return r
}

// primary is the firing obligation record the model follows: the one that is not the other
// firing's.
func (r *run) primary() (Record, bool) {
	recs, err := Records(r.w.system)
	r.w.must(err)
	for _, rec := range recs {
		if rec.Subject == r.subject && rec.ID() != r.other {
			return rec, true
		}
	}
	return Record{}, false
}

func (r *run) ids() map[string]bool {
	recs, err := Records(r.w.system)
	r.w.must(err)
	out := map[string]bool{}
	for _, rec := range recs {
		if rec.Subject == r.subject {
			out[rec.ID()] = true
		}
	}
	return out
}

// take brings a step of the model about, to the state the model says it leads to, and reports
// whether it happened.
func (r *run) take(step string, to firing.Firing) bool {
	w := r.w
	t := w.t
	rec, has := r.primary()
	id := rec.ID()
	engine := func(f func(*Engine) (bool, error)) bool {
		if r.e == nil {
			return false
		}
		did, err := f(r.e)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return did
	}
	on := func(f func(*Engine, string) (bool, error)) bool {
		return has && engine(func(e *Engine) (bool, error) {
			did, err := f(e, id)
			if did && lp.On {
				// A step not marked from Begin to End is said here: which step the call was.
				lp.Judge(step, keyOf(rec))
			}
			return did, err
		})
	}
	// The world ends what the record waits on: its i'th outside record.
	ends := func(i int, ask string, status task.Status) bool {
		if !has || i >= len(rec.Outside) {
			return false
		}
		if rec.At == Gate {
			w.settle(rec.Outside[i], ask)
		} else {
			w.endTask(rec.Outside[i], status)
		}
		return true
	}
	before := r.ids()
	// A take that the model says left another firing with the hold made that firing's record.
	other := func(did bool) bool {
		if did && to.HoldOther && r.other == "" {
			for id := range r.ids() {
				if !before[id] {
					r.other = id
				}
			}
		}
		return did
	}
	switch step {
	case "Match":
		r.matched = w.touch(r.subject, true)
		return true
	case "Unmatch":
		w.touch(r.subject, false)
		return true
	case "Take":
		commit := r.matched
		r.matched = 0
		return other(engine(func(e *Engine) (bool, error) {
			_, err := e.Look(commit)
			return true, err
		}))
	case "TakeOwed":
		return other(engine(func(e *Engine) (bool, error) { return e.TakeOwed(r.rev, r.subject) }))
	case "Step":
		return on((*Engine).Step)
	case "Write", "Skip":
		w.mu.Lock()
		if step == "Skip" {
			w.trouble[rec.At] = "it reads a path the subject does not have"
		}
		w.mu.Unlock()
		did := on((*Engine).Write)
		w.mu.Lock()
		delete(w.trouble, rec.At)
		w.mu.Unlock()
		return did
	case "Derive":
		return on((*Engine).Derive)
	case "Start", "StartRefused":
		w.mu.Lock()
		if step == "StartRefused" {
			w.refused = "no runner offers it"
		}
		w.mu.Unlock()
		did := on((*Engine).Start)
		w.mu.Lock()
		w.refused = ""
		w.mu.Unlock()
		return did
	case "Create":
		return on(func(e *Engine, id string) (bool, error) { return e.Create(id, 0) })
	case "Create2":
		return on(func(e *Engine, id string) (bool, error) { return e.Create(id, 1) })
	case "Place":
		return on((*Engine).Place)
	case "Ask":
		return on(func(e *Engine, id string) (bool, error) { return e.Ask(id, 0) })
	case "Ask2":
		return on(func(e *Engine, id string) (bool, error) { return e.Ask(id, 1) })
	case "Hold":
		return on((*Engine).Hold)
	case "Repose":
		return on((*Engine).Repose)
	case "EndCancelled":
		return on((*Engine).EndCancelled)
	case "FinishCancel":
		return on((*Engine).FinishCancel)
	case "EndsOK":
		return ends(0, "proceed", task.Done)
	case "EndsBad":
		return ends(0, "deny", task.Failed)
	case "EndsCancel":
		return ends(0, "withdrawn", task.Cancelled)
	case "EndsOK2":
		return ends(1, "proceed", task.Done)
	case "EndsBad2":
		return ends(1, "deny", task.Failed)
	case "EndsCancel2":
		return ends(1, "withdrawn", task.Cancelled)
	case "OtherGivesUp":
		// The other firing's hook has written: it gives the hold up, and here it is over.
		o, ok := w.record(r.other)
		if !ok {
			return false
		}
		tx := &tx{}
		w.must(r.engineless().remove(tx, o))
		if _, err := r.engineless().commit(tx); err != nil {
			t.Fatal(err)
		}
		r.other = ""
		return true
	case "Suspend":
		w.suspend(r.rev, true)
		return true
	case "Lift":
		w.suspend(r.rev, false)
		return true
	case "Cancel":
		landed, err := queue.Cancel(w.system, r.rev, ben)
		w.must(err)
		return landed
	case "Refuse", "Allow":
		w.mu.Lock()
		w.denies[r.rev.Principal()] = step == "Refuse"
		w.mu.Unlock()
		return true
	case "Crash(engine)":
		r.e = nil
		if rec, ok := r.primary(); ok {
			kind.Engine.Gone(keyOf(rec)) // to whoever follows the run beside the model
		}
		return true
	case "New(engine)":
		r.e = w.engine()
		if rec, ok := r.primary(); ok {
			kind.Engine.New(keyOf(rec))
		}
		return true
	}
	t.Fatalf("the model has a step %q that the test does not know how to bring about", step)
	return false
}

func (r *run) engineless() *Engine { return &Engine{System: r.w.system} }

// read is the model's state as the store says it: every fact that is not a ghost.
func (r *run) read() firing.Firing {
	w := r.w
	var s firing.Firing
	s.Up = r.e != nil
	cursor, err := Cursor(w.system)
	w.must(err)
	s.Behind = r.matched > cursor
	if sub := w.subject(r.subject); sub != nil {
		s.Matches, _ = sub["match"].(bool)
	}
	h, err := readHold(w.system, holdRef(r.rev, r.subject))
	w.must(err)
	s.Owed = h.Owed != 0
	s.HoldOther = r.other != "" && h.Firing == r.other
	sus, err := readSuspensions(w.system)
	w.must(err)
	s.Susp = sus.cover(Record{Rev: r.rev, Subject: r.subject})
	s.Cancelled, err = queue.Cancelled(w.system, r.rev)
	w.must(err)
	w.mu.Lock()
	s.Refused = w.denies[r.rev.Principal()]
	w.mu.Unlock()

	rec, ok := r.primary()
	if !ok {
		return s
	}
	s.Rec, s.Holding, s.Pending = true, rec.Holding, rec.Pending
	if rec.Holding != (h.Firing == rec.ID()) {
		w.t.Errorf("the record says holding=%v and the hold names %q", rec.Holding, h.Firing)
	}
	switch rec.At {
	case Gate:
		s.At = firing.Gate
	case "[0]":
		s.At = firing.First
	case "[1]":
		s.At = firing.Last
	case ".onDone":
		s.At = firing.Hook
	case "[0].onCancelled":
		s.At, s.Canc = firing.First, true
	case "[1].onCancelled":
		s.At, s.Canc = firing.Last, true
	default:
		w.t.Fatalf("the record is at %q, which the model's rule has no position for", rec.At)
	}
	out := func(i int) firing.Out {
		if i >= len(rec.Outside) {
			return firing.None
		}
		var st State
		var err error
		if rec.At == Gate {
			st, err = (*fakeAsks)(w).State(rec.Outside[i])
		} else {
			st, err = taskState(w.system, rec.Outside[i])
			s.Runner = st.Runner
		}
		w.must(err)
		return map[Out]firing.Out{Owed: firing.ToCreate, Created: firing.Created, InHand: firing.InHand, Held: firing.Held,
			EndedDone: firing.EndedOK, EndedFailed: firing.EndedBad, EndedCancelled: firing.EndedCancelled}[st.Out]
	}
	s.Out, s.Out2 = out(0), out(1)
	if rec.Pending {
		mark, marked, err := r.engineless().marked(rec)
		w.must(err)
		s.Acked = marked
		s.Skipped = marked && entity.Str(mark, "trouble") != ""
		if r.e != nil {
			r.e.mu.Lock()
			s.DNow = r.e.derived[r.e.derivedKey(rec)]
			r.e.mu.Unlock()
		}
	}
	return s
}

// facts is a model state without its ghosts.
func facts(s firing.Firing) firing.Firing {
	return firing.Firing{Up: s.Up, Behind: s.Behind, Matches: s.Matches, Rec: s.Rec, At: s.At, Out: s.Out, Out2: s.Out2,
		Runner: s.Runner, Holding: s.Holding, Pending: s.Pending, Acked: s.Acked, Skipped: s.Skipped, DNow: s.DNow, Canc: s.Canc,
		HoldOther: s.HoldOther, Owed: s.Owed, Susp: s.Susp, Cancelled: s.Cancelled, Refused: s.Refused}
}

type hop struct {
	step string
	to   firing.Firing
}

func names(path []hop) []string {
	var out []string
	for _, h := range path {
		out = append(out, h.step)
	}
	return out
}

func TestTheCodeDoesWhatTheModelDoes(t *testing.T) {
	m := firing.Model()
	res := lp.Explore(m)
	way := map[firing.Firing][]hop{m.Init: nil}
	order := []firing.Firing{m.Init}
	for i := 0; i < len(order); i++ {
		s := order[i]
		for _, mv := range res.Moves(m, s) {
			if _, seen := way[mv.To]; !seen {
				way[mv.To] = append(append([]hop{}, way[s]...), hop{mv.Step, mv.To})
				order = append(order, mv.To)
			}
		}
	}
	// The runs: the way to every state no earlier run goes through, deepest first.
	visited := map[firing.Firing]bool{m.Init: true}
	var paths [][]hop
	for i := len(order) - 1; i >= 0; i-- {
		if s := order[i]; !visited[s] {
			for _, h := range way[s] {
				visited[h.to] = true
			}
			paths = append(paths, way[s])
		}
	}
	total := len(paths)
	if os.Getenv("VIFF_MODEL_EVERY_RUN") == "" {
		// A few runs: every four-hundredth, the deepest included. That each of the engine's
		// functions is the model's step is proved from its source, for a rule of any shape
		// (internal/lp/static/viffproof), and the scenarios are followed beside the model as
		// they run (TestTheScenariosAreWalksOfTheModel); what is left to these runs is that
		// the store, read back, says what the model says. Every run takes a quarter of an
		// hour, and is asked for by name: VIFF_MODEL_EVERY_RUN=1.
		var some [][]hop
		for i := 0; i < len(paths); i += 400 {
			some = append(some, paths[i])
		}
		paths = some
	}
	began := time.Now()
	const shards = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	steps, failed := 0, false
	for shard := 0; shard < shards; shard++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var w *world
			var tb *quiet
			defer func() { tb.close() }()
			defer func() {
				if p := recover(); p != nil {
					mu.Lock()
					failed = true
					t.Errorf("shard %d: %v", shard, p)
					mu.Unlock()
				}
			}()
			n := 0
			for i := shard; i < len(paths); i += shards {
				mu.Lock()
				stop := failed
				mu.Unlock()
				if stop {
					return
				}
				if n%20 == 0 {
					tb.close()
					tb = newQuiet(t)
					w = newWorld(tb) // a new store now and then: a store's commits slow as it grows
				}
				n++
				path := paths[i]
				r := newRun(w, i)
				for j, h := range path {
					did := r.take(h.step, h.to)
					got, want := r.read(), facts(h.to)
					if !did || got != want {
						mu.Lock()
						if !failed {
							failed = true
							t.Errorf("run %d: %s (step %d of %v), taken=%v; the store says\n  %+v\nand the model\n  %+v", i, h.step, j, names(path), did, got, want)
						}
						mu.Unlock()
						return
					}
				}
				mu.Lock()
				steps += len(path)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	t.Logf("%d states; %d of %d runs, %d steps taken against the store, %s", len(order), len(paths), total, steps, time.Since(began).Round(time.Second))
	if len(order) != res.States {
		t.Errorf("reached %d states and the search found %d", len(order), res.States)
	}
}

// quiet is a testing.TB for one store of a run's own goroutine: Fatal there must not be the
// test's, so it panics with what was said; and what it was asked to clean up is cleaned up
// when the store is done with, not at the end of the test, or the stores pile up.
type quiet struct {
	testing.TB
	ctx      context.Context
	cancel   func()
	cleanups []func()
}

func newQuiet(t testing.TB) *quiet {
	q := &quiet{TB: t}
	q.ctx, q.cancel = context.WithCancel(context.Background())
	return q
}

func (q *quiet) Fatalf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }
func (q *quiet) Fatal(args ...any)                 { panic(fmt.Sprint(args...)) }
func (q *quiet) Cleanup(f func())                  { q.cleanups = append(q.cleanups, f) }
func (q *quiet) Context() context.Context          { return q.ctx }

func (q *quiet) close() {
	if q == nil {
		return
	}
	q.cancel()
	for i := len(q.cleanups) - 1; i >= 0; i-- {
		q.cleanups[i]()
	}
}
