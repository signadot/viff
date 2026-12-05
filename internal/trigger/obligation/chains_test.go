package obligation

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
)

// fakeChains is a throttle that says what it is told to, and keeps what it was asked and told.
type fakeChains struct {
	mu     sync.Mutex
	waits  map[string]time.Duration // by charter address, where it is not wait
	wait   time.Duration
	refuse bool
	asked  []string // the firings asked about, in order
	wrote  []string // "<position> <timed>" of each write it was told of
	at     []int64  // and the commit of each
}

func (f *fakeChains) Taken(r Record) (time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, r.ID())
	if d, ok := f.waits[r.Rev.At]; ok {
		return d, false
	}
	return f.wait, f.refuse
}

func (f *fakeChains) Wrote(r Record, commit int64, timed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wrote = append(f.wrote, fmt.Sprintf("%s %v", r.At, timed))
	f.at = append(f.at, commit)
}

// rounds runs rounds until one does nothing, the world helping, and reports how many did
// something.
func (w *world) rounds(e *Engine) (n int) {
	w.t.Helper()
	for range 2000 {
		did, err := e.Once(0)
		w.must(err)
		if did == 0 && !w.help() {
			return n
		}
		n++
	}
	w.t.Fatal("the engine did not come to rest")
	return 0
}

// A firing the throttle trips waits at the gate for as long as it was told, by the engine's
// clock, with nothing written; then it runs as any firing does. The throttle is asked of it
// once, however many rounds pass.
func TestAFiringTheThrottleTripsWaitsAndThenRuns(t *testing.T) {
	w := newWorld(t)
	w.noDerives = true
	r := w.run(&Shape{Action: &Action{Writes: true, Spawns: true}})
	chains := &fakeChains{wait: time.Second}
	now := time.Unix(1000, 0)
	r.e.Chains, r.e.Now = chains, func() time.Time { return now }
	if _, ok := r.e.Due(); ok {
		t.Fatal("a firing is due before any was taken")
	}
	r.matched = w.touch(r.subject, true)
	w.rounds(r.e)
	rec := r.rec()
	if rec.At != Gate || rec.Pending || r.wrote("") != 0 {
		t.Fatalf("while it waits: %+v, wrote %d; want at the gate with nothing written", rec, r.wrote(""))
	}
	if due, ok := r.e.Due(); !ok || !due.Equal(now.Add(time.Second)) {
		t.Fatalf("due %v %v, want %v", due, ok, now.Add(time.Second))
	}
	head := w.rev()
	now = now.Add(time.Second - time.Nanosecond)
	if n := w.rounds(r.e); n != 0 || w.rev() != head {
		t.Fatalf("a nanosecond before its time: %d rounds did something, %d commits", n, w.rev()-head)
	}
	now = now.Add(time.Nanosecond)
	// It goes, as far as its task, which nobody ends yet: it stands, and is not due.
	for {
		did, err := r.e.Once(0)
		w.must(err)
		if did == 0 {
			break
		}
	}
	if rec := r.rec(); rec.At == Gate || len(rec.Outside) != 1 || r.wrote("") != 1 {
		t.Fatalf("after its time, before its task ends: %+v, wrote %d", rec, r.wrote(""))
	}
	if due, ok := r.e.Due(); ok {
		t.Fatalf("a firing that has gone on is still due, at %v", due)
	}
	w.rounds(r.e)
	if !r.gone() || r.wrote("") != 1 || r.hold().stands {
		t.Fatalf("after its time: gone=%v wrote=%d hold=%v", r.gone(), r.wrote(""), r.hold().stands)
	}
	if _, ok := r.e.Due(); ok {
		t.Error("a firing is due after the only one ran")
	}
	if !slices.Equal(chains.asked, []string{rec.ID()}) {
		t.Errorf("the throttle was asked of %v, want %s once", chains.asked, rec.ID())
	}
	// It was told of the one write, at the commit that changed the subject.
	if !slices.Equal(chains.wrote, []string{" false"}) {
		t.Fatalf("the throttle was told of %q, want the action's write, not timed", chains.wrote)
	}
	commits, err := w.system.Since(chains.at[0] - 1)
	w.must(err)
	if len(commits) == 0 || commits[0].Rev != chains.at[0] || !commits[0].Changed(r.subject) {
		t.Errorf("the commit it was told of, %d, is not one that changed the subject", chains.at[0])
	}
}

// A firing the throttle refuses is removed, its hold given up, and nothing is written.
func TestAFiringTheThrottleRefusesIsRemoved(t *testing.T) {
	w := newWorld(t)
	r := w.run(&Shape{Action: &Action{Writes: true, Spawns: true}})
	chains := &fakeChains{refuse: true}
	r.e.Chains = chains
	r.matched = w.touch(r.subject, true)
	head := w.rev()
	w.rounds(r.e)
	if !r.gone() || r.hold().stands || r.wrote("") != 0 {
		t.Fatalf("gone=%v hold=%v wrote=%d; want removed with nothing written", r.gone(), r.hold().stands, r.wrote(""))
	}
	if w.rev() != head+3 { // the take, the cursor's pass, and the remove
		t.Errorf("%d commits, want the take, the pass and the remove", w.rev()-head)
	}
	if len(chains.asked) != 1 || len(chains.wrote) != 0 {
		t.Errorf("asked %d times and told of %d writes, want 1 and 0", len(chains.asked), len(chains.wrote))
	}
}

// A firing that waits for the throttle and whose subject stops matching is removed, as any
// firing at the gate is.
func TestAFiringThatWaitsForTheThrottleIsRemovedWhenItsSubjectStopsMatching(t *testing.T) {
	w := newWorld(t)
	r := w.run(&Shape{Action: &Action{Writes: true}})
	now := time.Unix(1000, 0)
	r.e.Chains, r.e.Now = &fakeChains{wait: time.Hour}, func() time.Time { return now }
	r.matched = w.touch(r.subject, true)
	w.rounds(r.e)
	if r.gone() {
		t.Fatal("it does not wait")
	}
	w.mu.Lock()
	w.matched = map[int64][]entity.Ref{}
	w.mu.Unlock()
	w.touch(r.subject, false)
	w.rounds(r.e)
	if !r.gone() || r.wrote("") != 0 {
		t.Fatalf("gone=%v wrote=%d", r.gone(), r.wrote(""))
	}
	if _, ok := r.e.Due(); ok {
		t.Error("a firing no longer standing is still due")
	}
}

// The throttle is told of every write a rule makes, its patches and its derives, and of each
// whether a task of the firing's had ended before it: at the position the task's end brought
// it to, and at every position after.
func TestTheThrottleIsToldOfEachWriteAndWhetherATaskHadEnded(t *testing.T) {
	w := newWorld(t)
	r := w.run(&Shape{Action: &Action{
		Seq:    []*Action{{Writes: true}, {Writes: true, Spawns: true}, {Writes: true}, {Writes: true}},
		OnDone: &Action{Writes: true}}})
	chains := &fakeChains{}
	r.e.Chains = chains
	r.matched = w.touch(r.subject, true)
	w.rounds(r.e)
	if !r.gone() {
		t.Fatal("the firing did not end")
	}
	want := []string{"[0] false", "[0] false", "[1] false", "[1] false", "[2] true", "[2] true", "[3] true", "[3] true", ".onDone true", ".onDone true"}
	if !slices.Equal(chains.wrote, want) {
		t.Errorf("told of\n %q\nwant\n %q", chains.wrote, want)
	}
	if !slices.IsSorted(chains.at) || len(slices.Compact(slices.Clone(chains.at))) != len(want) {
		t.Errorf("the commits told of, %v, are not %d different ones in order", chains.at, len(want))
	}
}

// An engine with no throttle asks nothing and waits for nothing.
func TestWithNoThrottleNothingIsDue(t *testing.T) {
	w := newWorld(t)
	r := w.run(&Shape{Action: &Action{Writes: true}})
	r.matched = w.touch(r.subject, true)
	w.rounds(r.e)
	if _, ok := r.e.Due(); ok || !r.gone() {
		t.Errorf("due=%v gone=%v", ok, r.gone())
	}
}

// Of two firings that wait, the one that may go first is the one that is due.
func TestTheFirstOfTwoFiringsThatWaitIsTheOneDue(t *testing.T) {
	for _, first := range []int{0, 1} {
		w := newWorld(t)
		a, b := w.run(&Shape{Action: &Action{Writes: true}}), w.run(&Shape{Action: &Action{Writes: true}})
		waits := map[string]time.Duration{a.rev.At: time.Minute, b.rev.At: time.Minute}
		waits[[]*run{a, b}[first].rev.At] = time.Second
		now := time.Unix(1000, 0)
		a.e.Chains, a.e.Now = &fakeChains{waits: waits}, func() time.Time { return now }
		w.touch(a.subject, true)
		w.touch(b.subject, true)
		w.rounds(a.e)
		if due, ok := a.e.Due(); !ok || !due.Equal(now.Add(time.Second)) {
			t.Errorf("due %v %v, want %v", due, ok, now.Add(time.Second))
		}
	}
}
