package prove_test

import (
	"sort"
	"strings"
	"testing"

	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/prove"
	tilllp "go.viff.dev/viff/internal/lp/static/prove/internal/owedfix/libproof"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// TestOwedSummaries reads internal/owedfix, where what each caller owes is
// known in advance (see package shop): the callers are read alone, each
// call into the till taken by the till's summary, and a summary's steps
// are in the order the till takes them.
func TestOwedSummaries(t *testing.T) {
	const fix = "./prove/internal/owedfix/"
	prog, err := load.Load("..", "proof", fix+"libproof/", fix+"till/", fix+"shop/")
	if err != nil {
		t.Fatal(err)
	}
	voc, _ := vocab.Read(prog)
	sys, err := prove.Compile(prog, tilllp.Model())
	if err != nil {
		t.Fatal(err)
	}
	owes, st, err := sys.Owed(voc, []string{"Mine"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range st.Unread {
		t.Errorf("unread: %s", u)
	}
	got := map[string][]string{}
	for _, o := range owes {
		from := o.From[strings.LastIndex(o.From, ".")+1:]
		got[from] = append(got[from], o.What)
	}
	const (
		give = "Give is entered where Holds may not hold"
		take = "Take is entered where HoldsNone may not hold"
		held = "it may return still holding what it took"
	)
	want := map[string][]string{
		"SwapHeld":   nil,
		"SwapUnheld": {give},
		"SwapKept":   {held},
		// Swap did not take: the Give after it holds nothing. Swap took:
		// nothing gives it back. Give-then-Take shows both; Take-then-Give
		// would show neither.
		"SwapTwice": {give, held},
		"TwiceHeld": nil,
		// A summary does not yet say which of its outcomes go with which
		// arguments: Either(true) and Either(false) are each taken as
		// either. So these three report more than is so (a Take entered
		// holding, a Give entered holding nothing), and nothing less.
		"EitherFirst":    {take, held},
		"EitherLast":     {give, held},
		"EitherLastHeld": {give, take},
	}
	for from, w := range want {
		g := got[from]
		sort.Strings(g)
		sort.Strings(w)
		if strings.Join(g, "; ") != strings.Join(w, "; ") {
			t.Errorf("%s: owes %q, want %q", from, g, w)
		}
	}
	// What has no summary, and why.
	whole := strings.Join(st.Whole, "\n")
	for _, w := range []string{"Drain: Give is taken in Give, which a call may come to more than once", "Deep: Give is taken in Give, which a call may come to more than once"} {
		if !strings.Contains(whole, w) {
			t.Errorf("no summary was to be made of %s; gone into whole:\n%s", w, whole)
		}
	}
	for _, f := range []string{"Swap", "Either", "Twice", "Take", "Give"} {
		if strings.Contains(whole, ")."+f+":") {
			t.Errorf("%s was to have a summary; gone into whole:\n%s", f, whole)
		}
	}
	t.Logf("%d ways in, %d entries checked, %d calls taken by summary", len(st.Ways), st.Steps, st.Summed)
	for from, g := range got {
		t.Logf("  %s: %q", from, g)
	}
	for _, w := range st.Whole {
		t.Logf("  whole: %s", w)
	}
}
