package revisions

import (
	"slices"
	"testing"

	"go.viff.dev/viff/internal/lp"
)

func TestTheDesign(t *testing.T) {
	if got := search(t); len(got) > 0 {
		t.Errorf("the design is broken: %v", got)
	}
}

// Each way of writing the design wrong breaks what it should: so the search
// looks where it is meant to.
func TestTheSearchLooks(t *testing.T) {
	for _, c := range []struct {
		name string
		w    Wrong
		want []string
	}{
		{"take ignores the head", Wrong{TakeIgnoresHead: true}, []string{"done stays done", "taken only under what stood at the commit matched, and not cancelled"}},
		{"take ignores a cancel", Wrong{TakeIgnoresCancel: true}, []string{"done stays done", "taken only under what stood at the commit matched, and not cancelled"}},
		{"done ignores the cursor", Wrong{DoneIgnoresCursor: true}, []string{"done stays done"}},
		{"take not guarded", Wrong{TakeNotGuarded: true}, []string{"a commit is taken once"}},
		{"pass ignores taken", Wrong{PassIgnoresTaken: true}, []string{"done stays done"}},
		{"answer not guarded", Wrong{AnswerNotGuarded: true}, []string{"each request is answered once", "the head names an applied rule", "a commit matched under an applied rule", "a record's revision was applied"}},
	} {
		wrong = c.w
		got := search(t)
		wrong = Wrong{}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: broke %v, want %v", c.name, got, c.want)
		}
	}
}

func search(t *testing.T) (broken []string) {
	m := Model()
	r := lp.Explore(m)
	t.Logf("%d states", r.States)
	for _, p := range r.Premises {
		t.Logf("resting on: %s", p)
	}
	for _, v := range r.Verdicts {
		if !v.Holds {
			broken = append(broken, v.Name)
			for _, h := range v.Trace {
				t.Logf("   %-18s -> %+v", h.Step, h.To)
			}
		}
	}
	dead := slices.DeleteFunc(r.Dead, func(n string) bool {
		return (n == "Reanswer" && !wrong.AnswerNotGuarded) ||
			((n == "TakeAny1" || n == "TakeAny2") && !wrong.TakeIgnoresHead) ||
			(n == "TakeLate" && !wrong.PassIgnoresTaken)
	})
	if len(dead) > 0 {
		broken = append(broken, "steps never possible")
		t.Logf("never possible: %v", dead)
	}
	stuck, both := 0, false
	for _, s := range r.Reached() {
		both = both || (s.R1 && s.R2)
		if !s.Up {
			continue
		}
		// A commit matched is taken and passed by the engine alone.
		if s.Matched != 0 {
			took := false
			for _, mv := range r.Moves(m, s) {
				took = took || mv.Step == "Take" || mv.Step == "Pass"
			}
			if !took && stuck == 0 {
				broken = append(broken, "the cursor is stuck")
				stuck++
			}
		}
		if s.Processed == s.Added {
			continue
		}
		// The queue never waits on anything but the engine.
		ok := false
		for _, mv := range r.Moves(m, s) {
			ok = ok || slices.Contains(Processor, mv.Step)
		}
		if !ok {
			if stuck == 0 {
				broken = append(broken, "the queue is stuck")
				t.Logf("stuck: %+v", s)
			}
			stuck++
		}
	}
	if !both {
		broken = append(broken, "no run has a record under each revision at once")
	}
	return broken
}
