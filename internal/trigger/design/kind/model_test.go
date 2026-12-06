package kind

import (
	"os"
	"slices"
	"strings"
	"testing"

	"go.viff.dev/viff/internal/lp"
)

func TestTheDesign(t *testing.T) {
	if got := search(t); len(got) > 0 {
		t.Errorf("the design is broken: %v", got)
	}
}

// Each way the design was once written wrong breaks what it should, and
// nothing else: so the search looks where it is meant to.
func TestTheSearchLooks(t *testing.T) {
	if lp.On {
		t.Skip("built for a proof, the design has nothing wrong to set")
	}
	for _, c := range []struct {
		name string
		w    Wrong
		want []string
	}{
		{"suspension before cancel", Wrong{SuspensionBeforeCancel: true}, []string{"a cancelled revision's record does not end"}},
		{"no recheck at the gate", Wrong{NoRecheckAtGate: true}, []string{"an action is come to through the gate", "no action is begun for a subject that stopped matching", "onCancelled writes at most where the walk had got", "stuck"}},
		{"owed dies with the hold", Wrong{OwedDiesWithHold: true}, []string{"a match turned away stays owed until it is taken"}},
		{"cancel read, not required", Wrong{CancelReadNotRequired: true}, []string{"nothing is written or started after a cancel but onCancelled's writes", "a cancelled revision's record does not end"}},
		{"no acknowledgement", Wrong{NoAcknowledgement: true}, []string{"each position's writes at most once", "a task is created after its position's writes", "a cancelled revision's record does not end"}},
		{"the gate leaves on the first answer", Wrong{GateLeavesOnFirst: true}, []string{"the action begins only if every ask was allowed, and none is left open", "an action is come to through the gate", "onCancelled writes at most where the walk had got"}},
		{"start without derives", Wrong{StartWithoutDerives: true}, []string{"a position is started only after its derives"}},
		{"no runner on the record", Wrong{NoRunnerOnRecord: true}, []string{"a task is started on one runner"}},
		{"a held ask outlives its record", Wrong{HeldAskOutlivesRecord: true}, []string{"the action begins only if every ask was allowed, and none is left open"}},
		{"the mark removed by a subject writer", Wrong{AckCanBeRemoved: true}, []string{"each position's writes at most once", "a task is created after its position's writes"}},
	} {
		// One wrong design by name, for a question about it: LP_WRONG="held ask".
		if only := os.Getenv("LP_WRONG"); only != "" && !strings.Contains(c.name, only) {
			continue
		}
		wrong = c.w
		got := search(t)
		wrong = Wrong{}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: broke %v, want %v", c.name, got, c.want)
		}
	}
}

// search explores the model and gives the names of what does not hold.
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
				t.Logf("   %-14s -> %+v", h.Step, h.To)
			}
		}
	}
	// Asking changes nothing, so the search does not count it as a step taken:
	// whether it can be is asked of the step itself.
	asks := func(s Firing) bool { return s.Ask() || s.AskRest() }
	canAsk, canAskRest := false, false
	for _, s := range r.Reached() {
		canAsk, canAskRest = canAsk || s.Ask(), canAskRest || s.AskRest()
	}
	dead := slices.DeleteFunc(r.Dead, func(n string) bool {
		return (n == "Unack" && !wrongs().AckCanBeRemoved) || (n == "AskAgain" && !wrongs().NoRunnerOnRecord) ||
			(n == "Ask" && canAsk) || (n == "AskRest" && canAskRest) ||
			// The design that leaves a held ask standing has no step that ends one.
			(strings.HasPrefix(n, "EndCancelledRestHeld") && wrongs().HeldAskOutlivesRecord)
	})
	if len(dead) > 0 {
		broken = append(broken, "steps never possible")
		t.Logf("never possible: %v", dead)
	}
	can := func(s Firing, names []string) (Firing, bool) {
		for _, mv := range r.Moves(m, s) {
			if slices.Contains(names, mv.Step) {
				return mv.To, true
			}
		}
		return s, false
	}
	whole := false
	stuck, unended := 0, 0
	for _, s := range r.Reached() {
		whole = whole || (!s.Rec && s.Through)
		if !s.Up {
			continue
		}
		// Never stuck: something is owed, so the engine has a step, or what
		// it waits on has a name.
		if !s.Quiet() {
			// a lift, the store taking the rule's writes, a task's or an
			// ask's end, or another firing giving up the hold
			named := s.held() || s.Refused || s.Out == InHand || s.ROpen || (s.Owed && s.HoldOther)
			if _, ok := can(s, EngineSteps); !ok && !named && !asks(s) {
				if stuck == 0 {
					broken = append(broken, "stuck")
					t.Logf("stuck: %+v", s)
				}
				stuck++
			}
		}
		// A cancelled revision ends: by the engine alone, in at most five steps.
		if s.Rec && s.Cancelled && !s.Refused {
			u, n := s, 0
			for ; u.Rec && n < 7; n++ {
				v, ok := can(u, CancelledSteps)
				if !ok {
					break
				}
				u = v
			}
			if u.Rec || n > 5 {
				if unended == 0 {
					broken = append(broken, "a cancelled revision's record does not end")
					t.Logf("does not end: %+v (after %d steps %+v)", s, n, u)
				}
				unended++
			}
		}
	}
	if !whole {
		broken = append(broken, "no run carries a firing through its hook")
	}
	// From everywhere, quiet can be reached again.
	back := map[Firing][]Firing{}
	for _, s := range r.Reached() {
		for _, mv := range r.Moves(m, s) {
			back[mv.To] = append(back[mv.To], s)
		}
	}
	ok := map[Firing]bool{}
	var q []Firing
	for _, s := range r.Reached() {
		if s.Quiet() {
			ok[s] = true
			q = append(q, s)
		}
	}
	for len(q) > 0 {
		s := q[0]
		q = q[1:]
		for _, p := range back[s] {
			if !ok[p] {
				ok[p] = true
				q = append(q, p)
			}
		}
	}
	lost := 0
	for _, s := range r.Reached() {
		if !ok[s] {
			if lost == 0 {
				broken = append(broken, "quiet cannot be reached")
				t.Logf("quiet cannot be reached from: %+v", s)
			}
			lost++
		}
	}
	t.Logf("stuck %d, unended %d, cannot reach quiet %d", stuck, unended, lost)
	return broken
}
