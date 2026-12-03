package trigger

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/condition"
	"go.viff.dev/viff/internal/trigger/gate"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/task"

	"go.viff.dev/viff/pkg/codec"
)

// A `when` over task:instance SWEEPS its subject: the firing acts on every entity the
// subject selects, not on the one the completed task happened to name.
//
// That `flow` redirect is gone. It read one field of the changed payload and let it decide
// whether a firing was about one entity or a whole set — a charter could not say which it
// wanted, and a reader of one could not tell. What it did well, advancing exactly the subject
// a finished task was about, is what completion HOOKS do exactly: the engine scopes a hook
// to that spawn's task, a correlation the store cannot fake because the engine spawned it.
// See TestOnDoneAdvancesOnlyItsOwnSubject, and docs/trigger-model.md §Bindings.
func TestCompletionWhenSweepsItsSubject(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, task.AutoResolver{})

	one := entity.RefAt("demo", "pr", "1")
	two := entity.RefAt("demo", "pr", "2")
	entitytest.Set(t, store, one, entity.Obj{"stage": "reviewing"}.Payload())
	entitytest.Set(t, store, two, entity.Obj{"stage": "reviewing"}.Payload())

	if err := eng.AddTrigger(rules.Trigger{
		Name: "reviewed",
		Condition: condition.Condition{
			When:    match.MatchWhen(match.Match{"path": pathOf("mirror", "task", "instance", "*"), "value": map[string]any{"status": "done"}}),
			Subject: mm("demo.pr.*"),
		},
		Action: action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)

	// One completed task, carrying pr:1 as its flow — exactly what mirror.Reflect writes.
	entitytest.Set(t, store, mirror.Ref("rev-1"), entity.Obj{"status": "done", "flow": one.String()}.Payload())

	// BOTH advance. The `flow` field names pr:1 and no longer narrows anything.
	waitStage(t, store, one, "reviewed")
	waitStage(t, store, two, "reviewed")

	// The task entity itself is still not advanced — the firing is about the subject the
	// charter named, which is what the Subject/When split has always been for.
	if e, _, _ := store.Get(mirror.Ref("rev-1")); entity.ToObj(e.Payload)["stage"] != nil {
		t.Fatalf("the action was applied to the matched entity, not the subject: %#v", e.Payload)
	}
}

// subject is the RESOLVED subject, so a spawn's task template names what the work is about
// rather than whatever entity happened to fire the trigger.
func TestSubjectBindingIsTheResolvedSubject(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, task.AutoResolver{})

	specs := make(chan launch.Spec, 4)
	eng.SetSpawner(func(id string, spec launch.Spec) task.Handle {
		specs <- spec
		return nil
	})

	// Seeded, because the subject SELECTS from the store: with the `flow` redirect gone, a
	// pattern subject acts on what is really there.
	pr := entity.RefAt("demo", "pr", "7")
	entitytest.Set(t, store, pr, entity.Obj{"stage": "reviewing"}.Payload())

	if err := eng.AddTrigger(rules.Trigger{
		Name: "on-complete",
		Condition: condition.Condition{
			When: match.MatchWhen(match.Match{"path": pathOf("mirror", "task", "instance", "*"), "value": map[string]any{"status": "done"}}),
			// A predicate the action advances past, so the rule has an end state.
			Subject: match.Match{"path": pathOf("demo", "pr", "*"), "value": map[string]any{"stage": "reviewing"}},
		},
		Action: action.Action{
			Spawn:  &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "follow up on $[subject.ref]"},
			OnDone: &action.Action{Patch: entity.Obj{"stage": "followed"}.Payload()},
		},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)

	entitytest.Set(t, store, mirror.Ref("p1"), entity.Obj{"status": "done", "flow": pr.String()}.Payload())

	spec := <-specs
	if spec.Prompt != "follow up on "+pr.String() {
		t.Fatalf("$[subject.ref] did not bind to the resolved subject: %q", spec.Prompt)
	}
	// And the spawned task is tagged with that subject, so its flow is the PR's.
	if spec.Subject != pr.String() {
		t.Fatalf("spawn.Subject = %q, want the resolved subject %q", spec.Subject, pr.String())
	}
}

// `subject` is reserved and must win over a same-named payload field. This is what let a
// goal:done fact (which carries `subject`) silently redirect the subject before the binding
// order was fixed; goal latches now also publish `flow` for a trigger to read.
func TestSubjectBindingNotShadowedByPayloadField(t *testing.T) {
	ev := entity.Event{
		Ref: entity.RefAt("goal", "done", "ship"),
		Op:  entity.Set,
		To:  entity.Obj{"subject": `change.pr."42"`, "flow": `change.pr."42"`}.Payload(),
	}
	b := refs.BindingFor(ev.To, ev.Ref, ev.To)
	got := bound(t, launch.Spec{Prompt: "$[subject.ref] $[flow]"}, b).Prompt
	if want := ev.Ref.String() + ` change.pr."42"`; got != want {
		t.Fatalf("prompt = %q, want %q: a payload field named \"subject\" must not shadow the "+
			"reserved binding", got, want)
	}
}

// A Subject that cannot resolve makes the firing a no-op — and, because it is resolved before
// any gate, it never poses one either.
func TestUnresolvableSubjectDoesNotFire(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, denyIfAsked{t})
	if err := eng.AddTrigger(rules.Trigger{
		Name: "needs-flow",
		Condition: condition.Condition{
			When:    match.MatchWhen(mm("mirror.task.instance.*")),
			Subject: mm("demo.pr.*"),
		},
		Gates:  []gate.Gate{{Mode: "ask"}},
		Action: action.Action{Patch: entity.Obj{"stage": "x"}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)

	// Nothing in the store matches demo.pr.*, so the subject selects nothing and nothing fires
	// — and, because the subject resolves before any gate, no gate is posed either.
	entitytest.Set(t, store, mirror.Ref("p1"), entity.Obj{"status": "done"}.Payload())
	time.Sleep(200 * time.Millisecond)
	if f := eng.Fired(); f != 0 {
		t.Fatalf("fired %d times with an unresolvable subject", f)
	}
}

// denyIfAsked fails the test if a gate is ever posed — proving a firing with no subject does
// not trouble an approver.
type denyIfAsked struct{ t *testing.T }

func (d denyIfAsked) Resolve(context.Context, task.GateQuestion, task.ToolUse) (task.Resolution, error) {
	d.t.Error("a gate was posed for a firing whose subject could not resolve")
	return task.Resolution{Proceed: false}, nil
}

// A charter that cannot mean what it says must fail at INSTALL, not silently match nothing.
func TestAddTriggerRejectsBadCondition(t *testing.T) {
	cases := map[string]struct {
		cond condition.Condition
		want string
	}{
		// The required half. A trigger with no subject says what happened and never what it is
		// about, and nothing else in it can answer that: the action has no target of its own.
		"missing subject": {
			condition.Condition{}, "condition.subject required",
		},
		"empty subject": {
			condition.Condition{Subject: match.Match{}}, "condition.subject required",
		},
		"bad when match": {
			condition.Condition{Subject: mm("demo.pr.*"), When: match.MatchWhen(match.Match{"sytem": "demo"})}, "condition.when",
		},
		// A subject that has to SELECT — one whose firing is some other entity's change — must
		// start at a place, because a selection is read out of the store under it. The same
		// subject with no `when` beside it is fine (TestSubjectOnlyNeedsNoKind): nothing selects
		// then.
		"selecting subject opening on a wildcard": {
			condition.Condition{When: match.MatchWhen(mm("ci.*.*")), Subject: mm("*.pr.*")},
			"must be a path beginning with a literal",
		},
		"bad subject key": {
			condition.Condition{When: match.MatchWhen(mm("ci.*.*")), Subject: match.Match{"sytem": "demo"}},
			"condition.subject",
		},
		// The positional keys are refused by name, not read as a path.
		"a positional key": {
			condition.Condition{Subject: match.Match{"system": "demo", "kind": "pr"}},
			"is not a key",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			eng := New(entitytest.Store(t), task.AutoResolver{})
			err := eng.AddTrigger(rules.Trigger{Name: "t", Condition: c.cond})
			if err == nil {
				t.Fatalf("installed an invalid condition (%+v)", c.cond)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not explain the problem (want mention of %q)", err, c.want)
			}
		})
	}
}

// A subject with no `when` is the whole condition: it dispatches on changes to what it names,
// so it is never asked to select a set out of the store. This is the case the "must be an
// address" rule must NOT catch — the ordinary rule that reacts to everything under a place.
func TestSubjectOnlyNeedsNoKind(t *testing.T) {
	eng := New(entitytest.Store(t), task.AutoResolver{})
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "any-demo-change",
		Condition: condition.Condition{Subject: mm("demo.*.*")},
		Action:    action.Action{Patch: entity.Obj{"seen": true}.Payload()},
	}); err != nil {
		t.Fatalf("a subject-only condition over a whole place must install: %v", err)
	}
}

// A subject is a SELECTION, always: the trigger acts on every entity its pattern names at the
// commit, not only on the one that changed. That is the reconciler reading — a rule is a
// statement about the world, so "which entities is it about" cannot depend on who happened to
// be written last.
//
// This test asserted the opposite for as long as the subject was also the cause. The
// difference it was drawing — "when a PR opens, review it" versus "review all of them" — is
// real but is not a difference in dispatch: both settle in the same place, because the action
// advances each PR out of the selection. What changed is how many firings it takes to get
// there, not where it ends up.
func TestSubjectIsASelectionNotTheChangedEntity(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, task.AutoResolver{})

	one := entity.RefAt("demo", "pr", "1")
	two := entity.RefAt("demo", "pr", "2")
	entitytest.Set(t, store, two, entity.Obj{"stage": "open"}.Payload())

	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action:    action.Action{Patch: entity.Obj{"stage": "reviewing"}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)

	// Writing pr:1 is the commit that gets the trigger evaluated; the firing is about every
	// open PR at that commit, which is both of them.
	entitytest.Set(t, store, one, entity.Obj{"stage": "open"}.Payload())
	waitStage(t, store, one, "reviewing")
	waitStage(t, store, two, "reviewing")
}

// An empty `when` matches everything — parity with the old empty pattern list, so the
// ignition-guard/budget behaviour that relied on it is unchanged.
func TestEmptyWhenMatchesEverything(t *testing.T) {
	var f match.Formula
	if err := codec.Unmarshal([]byte(`{}`), &f, codec.JSON); err != nil {
		t.Fatalf("unmarshal {}: %v", err)
	}
	if !f.IsMatchAtom() {
		t.Fatal("{} should parse as a match atom")
	}
	if !f.MatchEvent(entity.Event{Ref: entity.RefAt("anything", "x", "1"), Op: entity.Set}) {
		t.Fatal("{} should match every change")
	}
}

// `op` is no longer a match dimension, and a charter carrying one is refused with an
// explanation rather than an "unknown key". It classified a CHANGE (set/delete); a match is
// now asked only of STATE, at a revision, where nothing has one.
//
// The name is kept in a removed-keys table for exactly this: the charters that used it were
// written when it meant something, and their authors deserve to be told where the meaning
// went — a create is the rising edge of "this exists", which is what `on` says.
func TestOpIsNoLongerAMatchDimension(t *testing.T) {
	const in = `{"path":"demo.file.*","op":"set"}`
	var f match.Formula
	if err := codec.Unmarshal([]byte(in), &f, codec.JSON); err == nil {
		if err := f.Req.Facts.Validate(); err == nil {
			t.Fatalf("a match carrying `op` was accepted: %+v", f)
		} else if !strings.Contains(err.Error(), "on:") {
			t.Errorf("the diagnostic does not say where `op` went: %v", err)
		} else {
			t.Log(err)
		}
	} else if !strings.Contains(err.Error(), "op") {
		t.Fatalf("unmarshal failed for the wrong reason: %v", err)
	} else {
		t.Log(err)
	}
}

// A mixed object is ambiguous and must be rejected outright, never resolved one way in
// silence.
func TestMixedMatchAndTagObjectRejected(t *testing.T) {
	for _, in := range []string{
		`{"path":["demo","*","*"],"quorum":2}`,
		`{"value":{"stage":"open"},"until":[{"quorum":2}]}`,
	} {
		var f match.Formula
		if err := codec.Unmarshal([]byte(in), &f, codec.JSON); err == nil {
			t.Fatalf("accepted the ambiguous object %s (as %+v)", in, f)
		}
	}
}

// An unknown single tag must error rather than be accepted as some requirement kind.
func TestUnknownFormulaTagRejected(t *testing.T) {
	var f match.Formula
	if err := codec.Unmarshal([]byte(`{"whenever":2}`), &f, codec.JSON); err == nil {
		t.Fatalf("accepted an unknown tag as %+v", f)
	}
}

// A `when` round-trips as authored, so `trigger show` reads like the installed charter
// rather than exposing the internal parse node; the subject round-trips as its path.
func TestConditionJSONRoundTrip(t *testing.T) {
	const in = `{"name":"reviewed","condition":{"when":{"path":"task.instance.*",` +
		`"value":{"status":"done"}},"subject":"demo.pr.*"},"action":{"patch":{"stage":"reviewed"}}}`
	var tr rules.Trigger
	if err := codec.Unmarshal([]byte(in), &tr, codec.JSON); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := tr.Condition.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	// The subject parsed to a selector — a path, not a leftover ref.
	if !tr.Condition.Subject.Selects() {
		t.Fatalf("subject did not parse as a selector: %#v", tr.Condition.Subject)
	}
	out, err := codec.Marshal(&tr, codec.Tony)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// `when` must emit the bare match object — no internal parse node ({op: …, req: …}) leaks.
	var got map[string]any
	if err := codec.Unmarshal(out, &got, codec.Tony); err != nil {
		t.Fatalf("re-decode: %v", err)
	}
	cond := got["condition"].(map[string]any)
	if _, leaked := cond["when"].(map[string]any)["op"]; leaked {
		t.Errorf("`when` leaked the internal parse node: %s", out)
	}
	// Re-reading the output yields the same condition.
	var tr2 rules.Trigger
	if err := codec.Unmarshal(out, &tr2, codec.JSON); err != nil {
		t.Fatalf("re-unmarshal: %v", err)
	}
	// Compared as what each says, not node for node: a node knows the document it was read
	// out of, and the two were read out of different ones.
	was, err := codec.Marshal(tr.Condition, codec.Tony)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	is, err := codec.Marshal(tr2.Condition, codec.Tony)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(was) != string(is) {
		t.Fatalf("condition drifted on round-trip:\n in: %s\nout: %s", was, is)
	}
}
