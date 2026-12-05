package obligation

import "testing"

// Section 6's table, row by row, on the worked example's rule and on the shapes beside it.
func TestTheNextPosition(t *testing.T) {
	write := func() *Action { return &Action{Writes: true} }
	task := func() *Action { return &Action{Writes: true, Spawns: true} }
	// The worked example: a gate, a sequence of two and an onDone; each element has an
	// onFailed and an onCancelled.
	el := func() *Action { return &Action{Writes: true, Spawns: true, OnFailed: task(), OnCancelled: write()} }
	review := &Shape{Gates: []string{"approve"}, OnDenied: write(),
		Action: &Action{Seq: []*Action{el(), el()}, OnDone: &Action{Writes: true, Spawns: true, OnDone: write()}}}
	// One action that carries itself, with every hook; its onDone carries a sequence.
	single := &Shape{Action: &Action{Writes: true, Spawns: true, OnFailed: write(), OnCancelled: write(),
		OnDone: &Action{Seq: []*Action{write(), task()}, OnDone: write()}}}
	bare := &Shape{Gates: []string{"g"}, Action: write()}
	for _, s := range []*Shape{review, single, bare} {
		if err := s.Check(); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		row   string
		shape *Shape
		at    Pos
		how   Ended
		want  Pos // "" is none: the firing obligation is over
	}{
		{"the gate, allowed: the rule's action", review, Gate, Done, "[0]"},
		{"the gate, allowed, an action with no sequence", single, Gate, Done, ""},
		{"the gate, denied: onDenied", review, Gate, Failed, ".onDenied"},
		{"the gate, denied, no onDenied: none", bare, Gate, Failed, "-"},
		{"the gate, withdrawn for good: none", review, Gate, Cancelled, "-"},
		{"done, more elements follow: the next element", review, "[0]", Done, "[1]"},
		{"done, the last: the onDone of what carries it", review, "[1]", Done, ".onDone"},
		{"an action with no sequence carries itself: its onDone", single, "", Done, ".onDone[0]"},
		{"any other way: its own hook for that", review, "[0]", Failed, "[0].onFailed"},
		{"any other way: its own hook for that", review, "[1]", Cancelled, "[1].onCancelled"},
		{"any other way: its own hook for that", single, "", Failed, ".onFailed"},
		{"any other way: its own hook for that", single, "", Cancelled, ".onCancelled"},
		{"a hook is an action: done, and it has an onDone", review, ".onDone", Done, ".onDone.onDone"},
		{"a hook is an action: its elements", single, ".onDone[0]", Done, ".onDone[1]"},
		{"a hook is an action: after its last, its onDone", single, ".onDone[1]", Done, ".onDone.onDone"},
		{"otherwise none: a hook with nothing after it", review, ".onDone.onDone", Done, "-"},
		{"otherwise none: failed, and no onFailed", review, ".onDone", Failed, "-"},
		{"otherwise none: cancelled, and no onCancelled", review, ".onDone", Cancelled, "-"},
		{"otherwise none: after an onCancelled", review, "[0].onCancelled", Done, "-"},
		{"otherwise none: after onDenied", review, ".onDenied", Done, "-"},
		{"otherwise none: a rule that only writes", bare, "", Done, "-"},
	} {
		got, ok, err := c.shape.Next(c.at, c.how)
		if err != nil {
			t.Errorf("%s: at %q: %v", c.row, c.at, err)
			continue
		}
		want, over := c.want, c.want == "-"
		if over {
			want = ""
		}
		if got != want || ok == over {
			t.Errorf("%s: after %q ended %d the next is %q (there is one: %v), want %q", c.row, c.at, c.how, got, ok, c.want)
		}
	}
	for _, p := range []Pos{"[2]", "[x]", ".onFailed", "nonsense", "", "[0][0]"} {
		if _, _, err := review.Next(p, Done); err == nil {
			t.Errorf("review has no position %q, and the walk went on from it", p)
		}
	}
	if !Pos("[1].onCancelled").Cancelling() || Pos("[1]").Cancelling() || !Pos(".onDone[0]").Hook() || Pos("[1]").Hook() || Gate.Hook() {
		t.Error("what a position is, is misread")
	}
}

// A shape the table has no row for is refused when the rule is read, not met on the walk.
func TestShapesTheWalkHasNoRowFor(t *testing.T) {
	a := func() *Action { return &Action{Writes: true} }
	for what, s := range map[string]*Shape{
		"no action":                         {},
		"a sequence that also writes":       {Action: &Action{Writes: true, Seq: []*Action{a()}}},
		"a sequence inside a sequence":      {Action: &Action{Seq: []*Action{{Seq: []*Action{a()}}}}},
		"an element with an onDone":         {Action: &Action{Seq: []*Action{{Writes: true, OnDone: a()}}}},
		"an onCancelled that spawns":        {Action: &Action{Spawns: true, OnCancelled: &Action{Spawns: true}}},
		"an onCancelled with a hook":        {Action: &Action{Spawns: true, OnCancelled: &Action{Writes: true, OnDone: a()}}},
		"an onCancelled with a sequence":    {Action: &Action{Spawns: true, OnCancelled: &Action{Seq: []*Action{a()}}}},
		"a bad hook, deep":                  {Action: &Action{Spawns: true, OnDone: &Action{Seq: []*Action{{Seq: []*Action{a()}}}}}},
		"a bad onDenied":                    {Action: a(), OnDenied: &Action{Writes: true, Seq: []*Action{a()}}},
		"an element's onCancelled spawning": {Action: &Action{Seq: []*Action{{Spawns: true, OnCancelled: &Action{Spawns: true}}}}},
	} {
		if err := s.Check(); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
}
