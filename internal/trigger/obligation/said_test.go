package obligation

import (
	"slices"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/entity"
)

// told collects what an engine says went wrong, as "<position>: <why>".
func told(e *Engine) *[]string {
	var out []string
	e.Troubled = func(r Record, why string) { out = append(out, string(r.At)+": "+why) }
	return &out
}

// What goes wrong at a firing's position and leaves no task to say it is told, once each: a
// patch that cannot be worked out, when its skip is written; a write the store refuses the
// rule, when the record first says so and not again each round it waits; a spawn that cannot
// be started, when the firing moves on from it. A firing with nothing wrong tells nothing.
func TestWhatGoesWrongAtAFiringIsToldOnce(t *testing.T) {
	// A firing with nothing wrong, through positions that start a task and one that only writes.
	w := newWorld(t)
	plain := modelShape()
	plain.Action.OnDone = &Action{Writes: true}
	r := w.run(plain)
	said := told(r.e)
	r.along(toGate...).along("EndsOK", "EndsOK2")
	w.quiesce(r.e)
	if !r.gone() || len(*said) != 0 {
		t.Fatalf("a firing with nothing wrong: gone=%v, told %q", r.gone(), *said)
	}

	// A patch that cannot be worked out.
	w = newWorld(t)
	r = w.run(modelShape())
	said = told(r.e)
	r.along(toMoved...).along("Skip")
	if len(*said) != 1 || !strings.HasPrefix((*said)[0], "[0]: ") || len((*said)[0]) == len("[0]: ") {
		t.Fatalf("a skip: told %q, want once, at [0], with why", *said)
	}
	mark, _, err := r.e.marked(r.rec())
	w.must(err)
	if want := "[0]: " + entity.Str(mark, "trouble"); (*said)[0] != want {
		t.Errorf("a skip: told %q, want what the mark says, %q", (*said)[0], want)
	}

	// A write the store refuses, round after round.
	w = newWorld(t)
	r = w.run(modelShape())
	said = told(r.e)
	r.along(toMoved...).along("Refuse")
	for range 5 {
		if _, err := r.e.Once(0); err != nil {
			t.Fatal(err)
		}
	}
	if rec := r.rec(); len(*said) != 1 || (*said)[0] != "[0]: "+rec.Why || rec.Why == "" {
		t.Fatalf("a refused write, five rounds: told %q, and the record says %q", *said, rec.Why)
	}

	// A spawn that cannot be started.
	w = newWorld(t)
	shape := modelShape()
	shape.Action.Seq[1].OnFailed = &Action{Writes: true}
	r = w.run(shape)
	said = told(r.e)
	r.along(toEnded...).along("Step", "Write", "Derive", "StartRefused")
	if !slices.Equal(*said, []string{"[1]: no runner offers it"}) {
		t.Fatalf("a refused spawn: told %q", *said)
	}
}

// Fired counts the firings that left the gate for their action: not one whose subject stopped
// matching there, and not one that was denied.
func TestFiredCountsFiringsThatLeftTheGateForTheirAction(t *testing.T) {
	w := newWorld(t)
	e := w.engine()
	a := w.run(modelShape())
	a.e = e
	a.along(toGate...).along("EndsOK", "EndsOK2")
	if e.Fired() != 0 {
		t.Fatalf("answered and not yet moved: fired %d", e.Fired())
	}
	a.along("Step")
	if e.Fired() != 1 {
		t.Fatalf("left the gate for the action: fired %d, want 1", e.Fired())
	}
	w.quiesce(e)
	if e.Fired() != 1 {
		t.Fatalf("walked to its end: fired %d, want 1 still", e.Fired())
	}
	b := w.run(modelShape())
	b.e = e
	b.along(toGate...).along("Unmatch", "Step")
	shape := modelShape()
	shape.OnDenied = &Action{Writes: true}
	c := w.run(shape)
	c.e = e
	c.along(toGate...).along("EndsBad", "EndsOK2", "Step")
	w.quiesce(e)
	if e.Fired() != 1 {
		t.Errorf("after one that stopped matching and one denied: fired %d, want 1", e.Fired())
	}
}
