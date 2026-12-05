package entity

import (
	"sort"
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony"
	"github.com/signadot/tony-format/go-tony/ir/kpath"
)

// The change walk over a commit's delta: what a pattern reaches, before the commit and after it.
// The delta is what the store received, so the operations a patch is spelled with — a removal, a
// comment stating a node's comments — are read the way the store executes them and never as
// levels of the namespace.

// changesOf applies a delta to a document and answers the changes a pattern reaches, keyed by
// address — so a test says what it expects to be reported and what it expects not to be.
func changesOf(t *testing.T, before, delta, pattern string) map[Ref]Event {
	t.Helper()
	b := doc(t, before)
	d := doc(t, delta)
	a, err := tony.Patch(b, d)
	if err != nil {
		t.Fatalf("patching %s with %s: %v", before, delta, err)
	}
	kp, err := kpath.Parse(pattern)
	if err != nil {
		t.Fatalf("pattern %q: %v", pattern, err)
	}
	out := map[Ref]Event{}
	for _, ev := range changesAt([]*kpath.KPath{kp}, b, a, d, 7) {
		out[ev.Ref] = ev
	}
	return out
}

// A REMOVAL IS AN OPERATION, NOT A STRING. A tag composes, and what a patch executes is the
// first registered label in the chain — so a delete carrying anything alongside it is still a
// delete, and the walk has to ask the same question the patch asks (opIn).
func TestAComposedDeleteIsStillARemoval(t *testing.T) {
	changes := changesOf(t, `demo: pr: "1": {stage: open}`,
		`demo: pr: "1": !delete.logd-patch-root null`, `demo.pr.*`)
	ev, ok := changes[RefAt("demo", "pr", "1")]
	if !ok {
		t.Fatalf("the removal was not reported at all; got %v", changes)
	}
	if ev.Op != Delete {
		t.Errorf("reported as %s of %+v, want a removal — `!delete` wearing a second label "+
			"is the operation the store executed", ev.Op, ev.To)
	}
}

// A REMOVAL TAKES WHAT STOOD BENEATH IT: `viff data --rm a b` commits `a: b: !delete null`, and
// a pattern reaching the nodes under `a.b` reports each of them gone. The pattern decides where
// a change is reported, so the same commit is one removal at `a.b` and two beneath it.
func TestARemovalIsReportedWhereverThePatternReaches(t *testing.T) {
	const before = `a: b: {x: 1, y: 2}`
	if changes := changesOf(t, before, `a: b: !delete null`, `a.b`); len(changes) != 1 ||
		changes[RefAt("a", "b")].Op != Delete {
		t.Fatalf("at a.b: %v, want a.b removed", changes)
	}
	changes := changesOf(t, before, `a: b: !delete null`, `a.b.*`)
	if len(changes) != 2 {
		t.Fatalf("at a.b.*: %v, want both nodes beneath it removed", changes)
	}
	for _, ref := range []Ref{RefAt("a", "b", "x"), RefAt("a", "b", "y")} {
		if changes[ref].Op != Delete {
			t.Errorf("%s = %+v, want a removal", ref, changes[ref])
		}
	}
	// A null is a VALUE being written, not a removal, and it is reported as what now stands.
	if changes := changesOf(t, before, `a: b: null`, `a.b`); changes[RefAt("a", "b")].Op != Set {
		t.Fatalf("a null wrote %v, want a set of null", changes)
	}
}

// A `!comment` ABOVE A NODE IS NOT A LEVEL OF THE NAMESPACE. It is an ordinary tagged object
// whose fields name the parts of a statement — head, line, value — so a walk that descends it
// reads those parts as addresses and reports nodes that do not exist.
func TestACommentOnAContainerReportsNothingBeneathIt(t *testing.T) {
	changes := changesOf(t, `demo: pr: {}`, `demo: pr: !comment {head: ["# the prs"]}`, `demo.pr.*`)
	if len(changes) != 0 {
		t.Fatalf("reported %v, want nothing — head: is not an address", changes)
	}
}

// The same node WITH a value states both at once: what the comments are, and what the value is.
// What is under the value is what changed.
func TestACommentCarryingAValueReportsWhatIsUnderIt(t *testing.T) {
	changes := changesOf(t, `demo: pr: {}`,
		`demo: pr: !comment {head: ["# the prs"], value: {"1": {stage: "open"}}}`, `demo.pr.*`)
	ev, ok := changes[RefAt("demo", "pr", "1")]
	if !ok {
		t.Fatalf("the node under value: was not reported; got %v", changes)
	}
	if got := Str(ev.To, "stage"); got != "open" {
		t.Errorf("to = %+v (stage %q), want the value the operand states", ev.To, got)
	}
	if len(changes) != 1 {
		t.Errorf("reported %d changes, want the one node — head: is not an address", len(changes))
	}
}

// Touches walks the SAME delta to answer whether a commit changed anything a path reaches, and
// it reads a statement's parts as a statement there too.
func TestTouchesDoesNotReadACommentOperandAsAddresses(t *testing.T) {
	c := Commit{}.WithDelta(doc(t, `demo: pr: !comment {head: ["# the prs"]}`))
	if !c.Touches(at(t, "demo.pr")) {
		t.Error("the kind's own comments changed and Touches(demo.pr) said no")
	}
	if c.Touches(at(t, `demo.pr."1".stage`)) {
		t.Error("head: was walked as an address: Touches said a node under the kind changed")
	}
	c = Commit{}.WithDelta(doc(t,
		`demo: pr: !comment {head: ["# the prs"], value: {"1": {stage: "open"}}}`))
	if !c.Touches(at(t, `demo.pr."1"`)) {
		t.Error("the value the comment states was not walked: Touches said the entity did not change")
	}
}

// Touches is the question "can what this path reads have changed", so it says yes to a write
// beneath the path and to one that replaced or removed a place above it, and no to a commit
// somewhere else — which is what lets a rule skip a commit it cannot be woken by.
func TestTouchesAnswersAboveBeneathAndElsewhere(t *testing.T) {
	for _, c := range []struct {
		delta, path string
		want        bool
	}{
		{`demo: pr: "1": stage: merged`, `demo.pr.*`, true},         // beneath
		{`demo: pr: "1": stage: merged`, `demo.pr."1".stage`, true}, // at
		{`demo: !delete null`, `demo.pr.*`, true},                   // removed above
		{`demo: 5`, `demo.pr.*`, true},                              // replaced above
		{`demo: issue: "1": {}`, `demo.pr.*`, false},                // a sibling
		{`other: pr: "1": {}`, `demo.pr.*`, false},                  // somewhere else
		{`viff: task: instance: x: {}`, `task.instance.*`, false},   // the other half
	} {
		got := Commit{}.WithDelta(doc(t, c.delta)).Touches(at(t, c.path))
		if got != c.want {
			t.Errorf("delta %s, path %s: Touches = %v, want %v", c.delta, c.path, got, c.want)
		}
	}
}

// A node whose value the commit did not change is not a change, however the patch was spelled:
// the walk compares what stands before with what stands after.
func TestAWriteOfTheSameValueIsNoChange(t *testing.T) {
	if changes := changesOf(t, `demo: pr: "1": {stage: open}`,
		`demo: pr: "1": stage: open`, `demo.pr.*`); len(changes) != 0 {
		t.Fatalf("reported %v, want nothing — the node holds what it held", changes)
	}
}

// A REPLACEMENT ABOVE WHAT A READER MAY SEE still touches what it put beneath that they may: the
// first record under a place a reader holds only parts of is written as the whole place. A
// reader who may see nothing it put there is not touched, and neither is one for whom the
// replacement put a scalar.
func TestAReplacementAboveIsTouchedWhereTheReaderSeesBeneathIt(t *testing.T) {
	kp, err := kpath.Parse(`asks.*`)
	if err != nil {
		t.Fatal(err)
	}
	place, err := kpath.Parse(`asks`)
	if err != nil {
		t.Fatal(err)
	}
	mine := func(ref Ref) bool { return ref == RefAt("asks", "mine") }
	nothing := func(Ref) bool { return false }
	for _, c := range []struct {
		what, delta string
		keep        func(Ref) bool
		want        bool
	}{
		{"the place replaced, holding one the reader sees", `asks: !replace {mine: {q: 1}, theirs: {q: 2}}`, mine, true},
		{"the place replaced, holding none the reader sees", `asks: !replace {theirs: {q: 2}}`, mine, false},
		{"the place replaced, and the reader sees nothing", `asks: !replace {mine: {q: 1}}`, nothing, false},
		{"the place replaced by a scalar", `asks: 3`, mine, false},
		{"the place removed", `asks: !delete null`, mine, false},
		{"a merge, holding one the reader sees", `asks: {mine: {q: 1}}`, mine, true},
		{"a merge, holding none the reader sees", `asks: {theirs: {q: 1}}`, mine, false},
	} {
		commit := Commit{Rev: 7, delta: doc(t, c.delta)}.Only(c.keep)
		if got := commit.Touches(kp); got != c.want {
			t.Errorf("%s: touches = %v, want %v", c.what, got, c.want)
		}
		// And for a pattern that ends at the place, reaching everything beneath it.
		if got := commit.Touches(place); got != c.want {
			t.Errorf("%s, asked of the place: touches = %v, want %v", c.what, got, c.want)
		}
	}
}

// A commit with part of what it wrote left out touches what the rest touches: a mark placed
// beside other writes is told from those writes, and a place written whole is not divided.
func TestACommitWithoutSomeOfWhatItWroteTouchesTheRest(t *testing.T) {
	marks := func(segs []string) bool { return len(segs) > 1 && segs[len(segs)-1] == "made" }
	pr, err := kpath.Parse(`demo.pr.*`)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, delta string
		want        bool // whether the rest touches demo.pr.*
	}{
		{"a mark alone", `demo: {pr: {"1": {made: {a: {}}}}}`, false},
		{"a mark removed", `demo: {pr: {"1": {made: !delete null}}}`, false},
		{"a mark beside a record elsewhere", `{demo: {pr: {"1": {made: {a: {}}}}}, firing: {x: {at: 3}}}`, false},
		{"a mark beside a field of the same subject", `demo: {pr: {"1": {made: {a: {}}, stage: seen}}}`, true},
		{"a mark on one subject and a field on another", `demo: {pr: {"1": {made: {a: {}}}, "2": {stage: seen}}}`, true},
		{"the subject written whole, marks and all", `demo: {pr: {"1": !replace {made: {a: {}}, stage: new}}}`, true},
		{"the place above removed", `demo: !delete null`, true},
		{"no mark at all", `demo: {pr: {"1": {stage: seen}}}`, true},
	} {
		commit := Commit{Rev: 7, delta: doc(t, c.delta)}
		rest, ok := commit.Without(marks)
		if !ok {
			t.Fatalf("%s: a commit with a delta was not divided", c.what)
		}
		if got := rest.Touches(pr); got != c.want {
			t.Errorf("%s: the rest touches demo.pr.* = %v, want %v", c.what, got, c.want)
		}
		if !commit.Touches(pr) && c.want {
			t.Errorf("%s: the commit whole does not touch demo.pr.*", c.what)
		}
	}
	if _, ok := (Commit{Rev: 7}).Without(marks); ok {
		t.Error("a commit with no delta was divided")
	}
}

// ChangedAt names the nodes at a depth that a commit changed, under where a pattern is
// anchored, and says where it cannot: a place replaced or removed above that depth.
func TestTheNodesACommitChangedAtADepth(t *testing.T) {
	names := func(refs []Ref) string {
		var out []string
		for _, r := range refs {
			out = append(out, r.String())
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		delta string
		want  string
		ok    bool
	}{
		// a field of one node, a node whole, and a place the pattern is not anchored at
		{`{demo: {pr: {"1": {stage: new}, "2": !replace {stage: done}}, flag: {go: {up: true}}}, other: {pr: {"9": {a: 1}}}}`, `demo.pr."1" demo.pr."2"`, true},
		// a node removed is a node changed
		{`demo: pr: {"3": !delete null}`, `demo.pr."3"`, true},
		// beneath the depth: the node above it changed
		{`demo: pr: {"1": {"@sys": {charter: {x: {made: {y: 1}}}}}}`, `demo.pr."1"`, true},
		// nothing under the place
		{`other: thing: {"1": {a: 1}}`, ``, true},
		// the place replaced, or removed, or what holds it: every node changed and none named
		{`demo: pr: !replace {"1": {stage: new}}`, ``, false},
		{`demo: !delete null`, ``, false},
		{`demo: 3`, ``, false},
	} {
		got, ok := Commit{}.WithDelta(doc(t, c.delta)).ChangedAt(3, []string{"demo", "pr"})
		if ok != c.ok || names(got) != c.want {
			t.Errorf("%s: %q ok=%v, want %q ok=%v", c.delta, names(got), ok, c.want, c.ok)
		}
	}
	// What the reader may not see is left out; a commit with no delta cannot say.
	seen := Commit{}.WithDelta(doc(t, `demo: pr: {"1": {a: 1}, "2": {a: 1}}`)).Only(func(r Ref) bool { return r.String() != `demo.pr."2"` })
	if got, ok := seen.ChangedAt(3, []string{"demo", "pr"}); !ok || names(got) != `demo.pr."1"` {
		t.Errorf("with one hidden: %q ok=%v", names(got), ok)
	}
	if _, ok := (Commit{}).ChangedAt(3, []string{"demo", "pr"}); ok {
		t.Error("a commit with no delta says which nodes it changed")
	}
}
