package trigger

import (
	"context"
	"testing"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/condition"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/systems"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/task"
)

// answering is a driver that completes immediately with a final answer.
type answering struct{ r string }

func (answering) Next(context.Context, task.StepResult) (task.ToolUse, bool, error) {
	return task.ToolUse{}, false, nil
}
func (d answering) Result() string { return d.r }

func hookResultEngine(t *testing.T, answer string) (*Engine, entity.Store) {
	t.Helper()
	store := entitytest.Store(t)
	eng := New(store, task.AutoResolver{})
	eng.SetSpawner(func(id string, spec launch.Spec) task.Handle {
		sup := task.NewSupervisor(systems.Environment{}, task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}, task.AutoResolver{})
		p := task.NewTask(id, sup, answering{r: answer}, noExec{})
		mirror.Reflect(store, id, p, mirror.Meta{
			Subject: spec.Subject, Runner: "local", Chain: spec.Chain, Prompt: spec.Prompt, Occurrence: spec.Occurrence,
		})
		go p.Run(context.Background())
		return p
	})
	eng.ObserveScoped(t.Context())
	return eng, store
}

// A completion hook binds the TERMINAL payload: the status the task ended with and what it
// said, which are the facts a completion hook exists to read.
func TestHookBindsTerminalStatusAndResult(t *testing.T) {
	eng, store := hookResultEngine(t, "SHIPIT")

	var hookPrompt string
	done := make(chan struct{})
	eng.SetSpawner(func(id string, spec launch.Spec) task.Handle {
		if spec.Chain == "review.onDone" {
			hookPrompt = spec.Prompt
			close(done)
		}
		sup := task.NewSupervisor(systems.Environment{}, task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}, task.AutoResolver{})
		p := task.NewTask(id, sup, answering{r: "SHIPIT"}, noExec{})
		mirror.Reflect(store, id, p, mirror.Meta{
			Subject: spec.Subject, Runner: "local", Chain: spec.Chain, Prompt: spec.Prompt, Occurrence: spec.Occurrence,
		})
		go p.Run(context.Background())
		return p
	})

	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{
			Patch: entity.Obj{"stage": "reviewing"}.Payload(),
			Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "review $[subject.ref]"},
			OnDone: &action.Action{
				Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "s=$[status] r=$[result] f=$[flow]"},
			},
		},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}

	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())
	select {
	case <-done:
	case <-t.Context().Done():
		t.Fatal("hook never spawned")
	}
	if want := `s=done r=SHIPIT f=demo.pr."1"`; hookPrompt != want {
		t.Errorf("hook task = %q, want %q", hookPrompt, want)
	}
}

// The loop closes: a task's own output is written onto the subject by the hook's patch,
// where it becomes an ordinary fact — and a second trigger fires on it. Before patch
// expansion a result could only reach the next PROMPT, never the next `when`.
func TestHookResultPatchesSubjectAndDrivesNextTrigger(t *testing.T) {
	eng, store := hookResultEngine(t, "high")

	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{
			Patch: entity.Obj{"stage": "reviewing"}.Payload(),
			Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "review $[subject.ref]"},
			OnDone: &action.Action{
				// the task's finding becomes a field on the subject
				Patch: entity.Obj{"stage": "reviewed", "severity": ".[result]"}.Payload(),
			},
		},
	}); err != nil {
		t.Fatalf("AddTrigger review: %v", err)
	}
	// an ordinary trigger matching that finding — no knowledge of tasks at all
	if err := eng.AddTrigger(rules.Trigger{
		Name: "escalate",
		Condition: condition.Condition{Subject: match.Match{
			"path":  pathOf("demo", "pr", "*"),
			"value": map[string]any{"stage": "reviewed", "severity": "high"},
		}},
		Action: action.Action{Patch: entity.Obj{"escalated": true}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger escalate: %v", err)
	}

	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())
	waitField(t, store, prRef("1"), "severity", "high")
	waitBool(t, store, prRef("1"), "escalated", true)
}

// A patch naming something the payload does not carry fails the firing rather than writing a
// partial state: an absent key and a null one are different facts in the store, so dropping
// the reference would launder "the task never said" into "the task said nothing".
func TestHookUnresolvedReferenceFailsTheFiring(t *testing.T) {
	eng, store := hookResultEngine(t, "SHIPIT")

	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{
			Patch: entity.Obj{"stage": "reviewing"}.Payload(),
			Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "review $[subject.ref]"},
			OnDone: &action.Action{
				Patch: entity.Obj{"stage": "reviewed", "sev": ".[nosuchfield]"}.Payload(),
			},
		},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}

	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())
	// the spawn happened, so the subject reached "reviewing"; the hook's patch must not land
	waitField(t, store, prRef("1"), "stage", "reviewing")
	e, _, _ := store.Get(prRef("1"))
	if entity.Get(e.Payload, "sev") != nil {
		t.Errorf("an unresolved reference was written: %v", entity.ToObj(e.Payload))
	}
	if s := entity.Str(e.Payload, "stage"); s != "reviewing" {
		t.Errorf("stage = %q: the failed hook patch must not partially apply", s)
	}
}

func waitBool(t *testing.T, store entity.Store, ref entity.Ref, key string, want bool) {
	t.Helper()
	for {
		if e, ok, _ := store.Get(ref); ok {
			if b := entity.Get(e.Payload, key); b != nil && b.Bool == want {
				return
			}
		}
		select {
		case <-t.Context().Done():
			e, _, _ := store.Get(ref)
			t.Fatalf("%s.%s never became %v; payload=%v", ref, key, want, entity.ToObj(e.Payload))
		default:
		}
	}
}
