//go:build proof

package obligation

import (
	"sort"
	"testing"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/trigger/design/kind"
)

// What the engine's own scenarios do, as its markers report it, is a walk of the model: each
// step the code marks, from its Begin to its End, is that step of the model where the run
// stood, and leaves what the code said it left. The scenarios are of rules of several shapes;
// the model is of any.
//
// What the engine does not do is not marked by it: a task taken in hand, an end, a vote. The
// engine says what it found of those each time it reads a record (view.found), and what changed
// between two reads must be something the model supposes others do.
func TestTheScenariosAreWalksOfTheModel(t *testing.T) {
	var events []lp.Event
	stop := lp.Tap(func(e lp.Event) { events = append(events, e) })
	for name, scenario := range map[string]func(*testing.T){
		"TheWorkedExample":                      TestTheWorkedExample,
		"AMatchWhileHeld":                       TestAMatchWhileHeldIsTakenWhenTheHoldIsGivenUp,
		"ADenialRunsOnDenied":                   TestADenialRunsOnDenied,
		"ASubjectThatStopsMatchingAtTheGate":    TestASubjectThatStopsMatchingAtTheGate,
		"ASuspensionAtTheGate":                  TestASuspensionAtTheGate,
		"ASuspensionHoldsAWrite":                TestASuspensionHoldsAWrite,
		"ASuspensionAsksATaskInHandToHold":      TestASuspensionAsksATaskInHandToHold,
		"ATaskNoRunnerOffers":                   TestATaskNoRunnerOffers,
		"ARefusedTaskLeavesItsRecord":           TestARefusedTaskLeavesItsRecordWhereTheRuleHasNoOnFailed,
		"ATaskWhoseRunnerIsLost":                TestATaskWhoseRunnerIsLost,
		"AWriteTheStoreRefuses":                 TestAWriteTheStoreRefuses,
		"ACancelBeforeAPositionsWrite":          TestACancelBeforeAPositionsWrite,
		"ACancelATaskIgnores":                   TestACancelATaskIgnores,
		"ATaskCancelledByItsID":                 TestATaskCancelledByItsID,
		"APatchThatCannotBeWorkedOut":           TestAPatchThatCannotBeWorkedOut,
		"TheGateWaitsForEveryAsk":               TestTheGateWaitsForEveryAsk,
		"APositionIsStartedOnlyAfterItsDerives": TestAPositionIsStartedOnlyAfterItsDerives,
		"APatchIsMadeOnce":                      TestAPatchIsMadeOnce,
		"NothingLandsAfterACancel":              TestNothingLandsAfterACancel,
	} {
		t.Run(name, scenario)
	}
	stop()
	m := kind.Model()
	marked := []lp.AnyFact[kind.Firing]{kind.Rec, kind.At, kind.InHook, kind.Outside, kind.Runner, kind.Holding,
		kind.Pending, kind.Acked, kind.Skipped, kind.DNow, kind.Canc, kind.RNew, kind.ROpen, kind.RHeld, kind.ROK,
		kind.RBad, kind.RCanc}
	c := lp.Explore(m).Compare(m, marked, lp.Sort(events), func(lp.Run) bool { return true })
	t.Logf("%d events; %d runs, %d followed, %d arranged; %d steps, %d lost", len(events), c.Runs, c.Followed, c.Arranged, c.Steps, c.Lost)
	var open []string
	for f := range c.Open {
		open = append(open, f)
	}
	sort.Strings(open)
	for _, f := range open {
		t.Errorf("%s (in %v)", f, c.Open[f])
	}
	if c.Followed != c.Runs || c.Lost > 0 || c.Arranged > 0 {
		t.Errorf("%d of %d runs followed, %d steps lost, %d runs arranged", c.Followed, c.Runs, c.Lost, c.Arranged)
	}
	for s, n := range c.Unmarked {
		t.Logf("unmarked: the model's %s explains %d changes the code made outside a step", s, n)
	}
	for _, w := range c.Wrong {
		t.Errorf("wrong: %s", w)
	}
}
