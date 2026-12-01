package trigger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"
	"github.com/signadot/tony-format/go-tony/parse"
	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/advise"
	"go.viff.dev/viff/internal/trigger/condition"
	"go.viff.dev/viff/internal/trigger/gate"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/task"
)

// A NO IS A DECISION, AND A DECISION HAS A CONSEQUENCE.
//
// Before onDenied a denied firing wrote nothing at all, so the subject was left in the exact
// state that asked the question. Any later commit that touched it re-selected it, the rule
// fired again, and the gate was re-posed under its deterministic id — to somebody who had
// already answered. No rule shape could author its way out of it: the latch a well-formed rule
// carries lives in the ACTION, and on a deny the action never runs.
func TestOnDeniedLatchesTheSubject(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, denyResolver{})
	pr := entity.RefAt("demo", "pr", "1")
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "guard",
		Condition: condition.Condition{Subject: match.Match{"path": pathOf("demo", "pr", "*"), "value": map[string]any{"stage": "open"}}},
		Gating: &gate.Gating{Gates: []gate.Gate{{
			Name: "approval", Mode: "ask",
		}}},
		Action:   action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
		OnDenied: &action.Action{Patch: entity.Obj{"stage": "rejected"}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)

	entitytest.Set(t, store, pr, entity.Obj{"stage": "open"}.Payload())
	waitStage(t, store, pr, "rejected")

	// And it is a latch, not just a write: the subject no longer matches, so nothing touching
	// it asks again. This is the whole point — the question stays answered.
	entitytest.Set(t, store, pr, entity.Obj{"stage": "rejected", "note": "ping"}.Payload())
	time.Sleep(200 * time.Millisecond)
	if got := stageOf(t, store, pr); got != "rejected" {
		t.Fatalf("stage = %q after a later commit, want it to stay rejected", got)
	}
}

// The same for a gate that takes more than one voice. The tally is the answerer's; what
// reaches the engine is one refusal, and the charter says what that means.
func TestOnDeniedOnAThresholdGate(t *testing.T) {
	store := entitytest.Store(t)
	reg := task.NewRegistry()
	eng := New(store, reg)
	merged := entity.RefAt("result", "merged", "f")
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "merge",
		Condition: condition.Condition{Subject: mm(merged.String()), When: match.MatchWhen(mm("change.*.*"))},
		Gating: &gate.Gating{Gates: []gate.Gate{{
			Name: "approvals", Need: 2,
		}}},
		Action:   action.Action{Patch: entity.Obj{"outcome": "merged"}.Payload()},
		OnDenied: &action.Action{Patch: entity.Obj{"outcome": "rejected"}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)

	entitytest.Set(t, store, entity.RefAt("change", "pr", "f"), entity.Obj{}.Payload())
	id := waitQuestionID(t, reg)
	if !reg.Answer(id, task.Choose("deny", "human:alice")) {
		t.Fatalf("Answer(%q) found nothing", id)
	}

	for range 100 {
		if e, ok, _ := store.Get(merged); ok {
			if got := entity.Str(e.Payload, "outcome"); got != "" {
				if got != "rejected" {
					t.Fatalf("outcome = %q, want rejected — the action fired past a deny", got)
				}
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("a refused threshold gate wrote nothing: onDenied never ran")
}

// A monitor that ENDS is not an answer. Only a committed refusal carries a consequence — a
// resolver that errored, or a run that was cancelled, said nothing at all, and writing a
// rejection on its behalf would put a decision in the store that nobody made.
func TestNoDecisionWritesNothing(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, errResolver{})
	pr := entity.RefAt("demo", "pr", "2")
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "guard",
		Condition: condition.Condition{Subject: match.Match{"path": pathOf("demo", "pr", "*"), "value": map[string]any{"stage": "open"}}},
		Gating: &gate.Gating{Gates: []gate.Gate{{
			Name: "approval", Mode: "ask",
		}}},
		Action:   action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
		OnDenied: &action.Action{Patch: entity.Obj{"stage": "rejected"}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)

	entitytest.Set(t, store, pr, entity.Obj{"stage": "open"}.Payload())
	time.Sleep(250 * time.Millisecond)
	if got := stageOf(t, store, pr); got != "open" {
		t.Fatalf("stage = %q, want open — a resolver ERROR is not a refusal", got)
	}
}

// The note an author gets for the half of the rule they did not write. A warning rather than a
// refusal because re-asking is a legitimate policy: "ask again next time somebody touches it"
// is a real thing to want, and a rule that means it is indistinguishable from one that forgot.
func TestAdviseNamesAnUnlatchedDeny(t *testing.T) {
	gated := func(g gate.Gate, denied ...entity.Obj) rules.Trigger {
		r := rules.Trigger{
			Name:      "guard",
			Condition: condition.Condition{Subject: match.Match{"path": pathOf("demo", "pr", "*"), "value": map[string]any{"stage": "open"}}},
			Gating:    &gate.Gating{Gates: []gate.Gate{g}},
			Action:    action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
		}
		for _, d := range denied {
			r.OnDenied = &action.Action{Patch: d.Payload()}
		}
		return r
	}
	notes := advise.On(gated(gate.Gate{Name: "approval", Mode: "ask"}))
	if len(notes) != 1 || !strings.Contains(notes[0], "onDenied") {
		t.Fatalf("a gate with no onDenied earned no usable note: %v", notes)
	}
	if !strings.Contains(notes[0], "stage") {
		t.Fatalf("the note does not name the field to advance: %v", notes[0])
	}
	// Latched: silent.
	if notes := advise.On(gated(gate.Gate{Name: "approval", Mode: "ask"},
		entity.Obj{"stage": "rejected"})); len(notes) != 0 {
		t.Fatalf("a latched deny still earned a note: %v", notes)
	}
	// An onDenied that writes the WRONG field does not latch, and is named.
	if notes := advise.On(gated(gate.Gate{Name: "approval", Mode: "ask"},
		entity.Obj{"seen": true})); len(notes) != 1 {
		t.Fatalf("an onDenied writing an unread field passed as a latch: %v", notes)
	}
	// auto asks nobody, so it refuses nobody.
	if notes := advise.On(gated(gate.Gate{Name: "approval", Mode: "auto"})); len(notes) != 0 {
		t.Fatalf("an auto gate earned a deny note: %v", notes)
	}
	// An onDenied that writes the same value back does NOT latch, and the note says so — the
	// key intersection called this one latched, and re-posed the question forever.
	if notes := advise.On(gated(gate.Gate{Name: "approval", Mode: "ask"},
		entity.Obj{"stage": "open"})); len(notes) != 1 {
		t.Fatalf("an onDenied writing the subject's own state back passed as a latch: %v", notes)
	}
}

// A COMPOUND subject predicate earned advice it had not earned: `predicateKeys` reported a root
// operator's tag name as the field it read, so no onDenied could ever intersect it and every
// gated rule with one was told to write a field called `and`. It is a warning rather than a
// refusal, so nothing broke — which made it worse, since what it said was simply wrong.
func TestAdviseReadsACompoundPredicate(t *testing.T) {
	compound := ir.FromSlice([]*ir.Node{
		entity.Obj{"stage": "open"}.Payload(),
		entity.Obj{"urgent": true}.Payload(),
	}).WithTag("!and")
	gated := func(denied entity.Payload) rules.Trigger {
		return rules.Trigger{
			Name:      "guard",
			Condition: condition.Condition{Subject: match.Match{"path": pathOf("demo", "pr", "*"), "value": compound}},
			Gating:    &gate.Gating{Gates: []gate.Gate{{Name: "approval", Mode: "ask"}}},
			Action:    action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
			OnDenied:  &action.Action{Patch: denied},
		}
	}
	if notes := advise.On(gated(entity.Obj{"stage": "rejected"}.Payload())); len(notes) != 0 {
		t.Fatalf("a deny that advances one operand of an `!and` was still advised: %v", notes)
	}
	notes := advise.On(gated(entity.Obj{"seen": true}.Payload()))
	if len(notes) != 1 || !strings.Contains(notes[0], "stage") || !strings.Contains(notes[0], "urgent") {
		t.Fatalf("the note does not name what a compound predicate reads: %v", notes)
	}
	t.Log(notes[0])
}

// THE RULE HAS ONE, AND IT RUNS ONCE. Two gates that both refuse are one no: the consequence is
// the rule's, applied once, and told of the first refusal by the gates' order in the rule and
// not by which answer arrived first. Its expressions read which gate, on what option, by whom.
func TestOnDeniedRunsOnceAndReadsWhoRefused(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, denyResolver{})
	pr := entity.RefAt("demo", "pr", "1")
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "guard",
		Condition: condition.Condition{Subject: match.Match{"path": pathOf("demo", "pr", "*"), "value": map[string]any{"stage": "open"}}},
		Gates:     []gate.Gate{{Name: "security", Mode: "ask"}, {Name: "release", Mode: "ask"}},
		Action:    action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
		OnDenied: &action.Action{Patch: entity.Obj{
			"stage": "rejected", "at": ".[denied.gate]", "option": ".[denied.option]", "by": ".[denied.by]",
			"runs": ".[(subject.value.runs ?? 0) + 1]",
		}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)

	entitytest.Set(t, store, pr, entity.Obj{"stage": "open"}.Payload())
	waitStage(t, store, pr, "rejected")
	time.Sleep(100 * time.Millisecond) // a second run would have landed by now
	e, _, _ := store.Get(pr)
	for field, want := range map[string]string{"at": "security", "option": "deny", "by": "deny"} {
		if got := entity.Str(e.Payload, field); got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}
	if got := refs.AnyOf(ir.Get(e.Payload, "runs")); fmt.Sprint(got) != "1" {
		t.Errorf("runs = %v, want 1: two refusals of one firing are one no", got)
	}
	if got, _ := eng.Troubles(), 0; len(got) != 0 {
		t.Errorf("the refusal left trouble on the rule: %+v", got)
	}
}

// A GATE'S OWN onDenied IS THE OLDER SPELLING, read where it says what the rule's does: one
// action, for a rule whose only asking gate carries it. A charter written that way acts as it
// did, under the rule's chain.
func TestAGatesOnDeniedReadsAsTheRules(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, denyResolver{})
	pr := entity.RefAt("demo", "pr", "1")
	rule := rules.Trigger{
		Name:      "guard",
		Condition: condition.Condition{Subject: match.Match{"path": pathOf("demo", "pr", "*"), "value": map[string]any{"stage": "open"}}},
		Gates: []gate.Gate{{Name: "noted", Mode: "auto"}, {Name: "approval", Mode: "ask",
			OnDenied: &action.Action{Patch: entity.Obj{"stage": "rejected"}.Payload()}}},
		Action: action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
	}
	if err := eng.AddTrigger(rule); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	if act, ok := rules.Navigate(rule, "guard.onDenied"); !ok || act != rule.Gates[1].OnDenied {
		t.Fatalf("guard.onDenied does not address the gate's action: %v %v", act, ok)
	}
	if notes := advise.On(rule); len(notes) != 0 {
		t.Fatalf("a latched deny in the older spelling earned a note: %v", notes)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)
	entitytest.Set(t, store, pr, entity.Obj{"stage": "open"}.Payload())
	waitStage(t, store, pr, "rejected")
}

// And refused where it says something the rule's field cannot, with what to write: read as the
// rule's, it would run on a refusal its author gave no consequence.
func TestAnOnDeniedTheRuleCannotSayIsRefused(t *testing.T) {
	act := func(stage string) *action.Action { return &action.Action{Patch: entity.Obj{"stage": stage}.Payload()} }
	for _, tc := range []struct {
		name   string
		gates  []gate.Gate
		denied *action.Action
		want   string
	}{
		{"two gates with one each",
			[]gate.Gate{{Name: "a", Mode: "ask", OnDenied: act("x")}, {Name: "b", Mode: "ask", OnDenied: act("y")}}, nil,
			"denied.gate"},
		{"one gate's, beside a gate that asks without",
			[]gate.Gate{{Name: "a", Mode: "ask", OnDenied: act("x")}, {Name: "b", Need: 2}}, nil,
			"denied.gate"},
		{"the rule's and a gate's",
			[]gate.Gate{{Name: "a", Mode: "ask", OnDenied: act("x")}}, act("y"),
			"written twice"},
	} {
		eng := New(entitytest.Store(t), denyResolver{})
		err := eng.AddTrigger(rules.Trigger{
			Name:      "guard",
			Condition: condition.Condition{Subject: match.Match{"path": pathOf("demo", "pr", "*"), "value": map[string]any{"stage": "open"}}},
			Gates:     tc.gates,
			Action:    action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
			OnDenied:  tc.denied,
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one naming %q", tc.name, err, tc.want)
		}
	}
}

// The rule's field is a field of the rule's document: written, read back, and checked for a
// misspelling inside it as an action anywhere is.
func TestOnDeniedIsAFieldOfTheRule(t *testing.T) {
	const doc = `
name: guard
condition: {subject: {path: "demo.pr.*", value: {stage: open}}}
gates: [{name: approval, mode: ask}]
action: {patch: {stage: reviewed}}
onDenied: {patch: {stage: rejected, at: ".[denied.gate]"}}
`
	node, err := parse.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if err := rules.CheckFields(node); err != nil {
		t.Fatalf("CheckFields: %v", err)
	}
	var rule rules.Trigger
	if err := rule.FromTonyIR(node); err != nil {
		t.Fatal(err)
	}
	if rule.OnDenied == nil || rule.OnDenied.Patch == nil {
		t.Fatalf("the rule's onDenied was not read: %+v", rule)
	}
	back, err := rule.ToTonyIR()
	if err != nil || ir.Get(back, "onDenied") == nil {
		t.Fatalf("the rule's onDenied was not written back: %v %v", back, err)
	}
	bad, _ := parse.Parse([]byte(strings.Replace(doc, "onDenied: {patch:", "onDenied: {pach:", 1)))
	if err := rules.CheckFields(bad); err == nil || !strings.Contains(err.Error(), "pach") {
		t.Fatalf("a misspelt field under onDenied passed: %v", err)
	}
}

// errResolver stands for every way an answer fails to arrive that is not a refusal.
type errResolver struct{}

func (errResolver) Resolve(context.Context, task.GateQuestion, task.ToolUse) (task.Resolution, error) {
	return task.Resolution{}, errors.New("the resolver could not be reached")
}

func stageOf(t *testing.T, s entity.Store, ref entity.Ref) string {
	t.Helper()
	e, ok, err := s.Get(ref)
	if err != nil || !ok {
		return ""
	}
	return entity.Str(e.Payload, "stage")
}
