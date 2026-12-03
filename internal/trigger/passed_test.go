package trigger

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/condition"
	"go.viff.dev/viff/internal/trigger/gate"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/systems"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/task"
)

// settling answers every question the same way: as By says, which is a person's ballot, the
// clock, or nobody in particular.
type settling struct{ res task.Resolution }

func (s settling) Resolve(_ context.Context, q task.GateQuestion, _ task.ToolUse) (task.Resolution, error) {
	res := s.res
	res.Question = q
	return res, nil
}

// A rule's own spawn carries the gates its firing passed, in the rule's order, as the engine heard
// them settle: a gate that asks with its question and whether a ballot or the clock settled it,
// and a gate written `auto` as that. A completion hook's spawn, which starts after the answer was
// given, carries none.
func TestASpawnCarriesTheGatesItsFiringPassed(t *testing.T) {
	const ana = "user:ana@example.com"
	for _, c := range []struct {
		name string
		res  task.Resolution
		want launch.Passed
	}{
		{"a ballot", task.Resolution{Choice: task.Proceed, Proceed: true, By: ana, Authenticated: "corp"},
			launch.Passed{How: launch.PassedBallots, Choice: task.Proceed, By: ana, Authenticated: "corp"}},
		{"a ballot through a resolver", task.Resolution{Choice: task.Proceed, Proceed: true, By: ana, Via: "via:mirror.resolvers.helper"},
			launch.Passed{How: launch.PassedBallots, Choice: task.Proceed, By: ana, Via: "via:mirror.resolvers.helper"}},
		{"the clock", task.Resolution{Choice: task.Proceed, Proceed: true, By: task.ByDeadline},
			launch.Passed{How: launch.PassedDeadline, Choice: task.Proceed}},
		{"nobody in particular", task.Resolution{Choice: task.Proceed, Proceed: true, By: task.ByAuto},
			launch.Passed{Choice: task.Proceed}},
	} {
		t.Run(c.name, func(t *testing.T) {
			store := entitytest.Store(t)
			eng := New(store, settling{c.res})
			specs := make(chan launch.Spec, 4)
			eng.SetSpawner(func(id string, spec launch.Spec) task.Handle {
				specs <- spec
				sup := task.NewSupervisor(systems.Environment{}, task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}, task.AutoResolver{})
				p := task.NewTask(id, sup, answering{r: "done"}, noExec{})
				mirror.Reflect(store, id, p, mirror.Meta{Subject: spec.Subject, Chain: spec.Chain, Occurrence: spec.Occurrence})
				go p.Run(context.Background())
				return p
			})
			eng.ObserveScoped(t.Context())
			if err := eng.AddTrigger(rules.Trigger{
				Name:      "deploy",
				Condition: condition.Condition{Subject: prSubject("open")},
				Gates:     []gate.Gate{{Name: "free", Mode: "auto"}, {Name: "ok", Mode: "ask"}},
				Action: action.Action{
					Patch:  entity.Obj{"stage": "deploying"}.Payload(),
					Spawn:  &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "deploy $[subject.ref]"},
					OnDone: &action.Action{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "after $[subject.ref]"}},
				},
			}); err != nil {
				t.Fatalf("AddTrigger: %v", err)
			}
			entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())

			next := func(what string) launch.Spec {
				t.Helper()
				select {
				case spec := <-specs:
					return spec
				case <-time.After(10 * time.Second):
					t.Fatalf("%s never spawned", what)
					return launch.Spec{}
				}
			}
			own := next("the rule's own spawn")
			want := c.want
			want.Gate, want.Question = "ok", ids.GateID("", "deploy", "ok", []entity.Ref{prRef("1")})
			free := launch.Passed{Gate: "free", How: launch.PassedAuto}
			if len(own.Passed) != 2 || own.Passed[0] != free || own.Passed[1] != want {
				t.Fatalf("the rule's own spawn passed %+v, want %+v then %+v", own.Passed, free, want)
			}
			if hook := next("the hook's spawn"); hook.Chain != "deploy.onDone" || len(hook.Passed) != 0 {
				t.Errorf("the hook's spawn (%s) passed %+v, want none", hook.Chain, hook.Passed)
			}
		})
	}
}

// A sequence's steps start as the ones before them finish, which may be long after the gate was
// answered: they carry none of what the firing passed.
func TestASequencesStepsCarryNoGate(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, settling{task.Resolution{Choice: task.Proceed, Proceed: true, By: "user:ana@example.com"}})
	specs := make(chan launch.Spec, 4)
	eng.SetSpawner(func(id string, spec launch.Spec) task.Handle {
		specs <- spec
		sup := task.NewSupervisor(systems.Environment{}, task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}, task.AutoResolver{})
		p := task.NewTask(id, sup, answering{r: "done"}, noExec{})
		mirror.Reflect(store, id, p, mirror.Meta{Subject: spec.Subject, Chain: spec.Chain, Occurrence: spec.Occurrence})
		go p.Run(context.Background())
		return p
	})
	eng.ObserveScoped(t.Context())
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "deploy",
		Condition: condition.Condition{Subject: prSubject("open")},
		Gates:     []gate.Gate{{Name: "ok", Mode: "ask"}},
		Action: action.Action{
			Patch: entity.Obj{"stage": "deploying"}.Payload(),
			Seq:   []action.Action{{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "one $[subject.ref]"}}, {Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "two $[subject.ref]"}}},
		},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())
	for _, step := range []string{"the first step", "the second step"} {
		select {
		case spec := <-specs:
			if len(spec.Passed) != 0 {
				t.Errorf("%s (%s) passed %+v, want none", step, spec.Chain, spec.Passed)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s never spawned", step)
		}
	}
}

// A charter that asks for a credential it could never be given is refused when it is installed:
// one with no audience or a derived one, one on a rule that writes no gate, one on a hook's or a
// sequence step's spawn, and one that writes what the engine alone says. A gate written `auto`
// is a gate written: unattended work that reaches another system says so in its charter.
func TestACredentialNobodyCouldMintIsRefusedAtInstall(t *testing.T) {
	cred := func(aud string) *launch.Credential { return &launch.Credential{Audience: aud} }
	ask := []gate.Gate{{Name: "ok", Mode: "ask"}}
	for _, c := range []struct {
		name string
		t    rules.Trigger
		want string
	}{
		{"no audience", rules.Trigger{Gates: ask, Action: action.Action{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "p", Credential: cred(" ")}}}, "names no audience"},
		{"a derived audience", rules.Trigger{Gates: ask, Action: action.Action{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "p", Credential: cred("$[target]")}}}, "declared and not derived"},
		{"no gate", rules.Trigger{Action: action.Action{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "p", Credential: cred("sts")}}}, "the rule has no gate"},
		{"a hook's spawn", rules.Trigger{Gates: ask, Action: action.Action{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "p"},
			OnDone: &action.Action{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "q", Credential: cred("sts")}}}}, "onDone asks for a credential"},
		{"a sequence step's spawn", rules.Trigger{Gates: ask, Action: action.Action{
			Seq: []action.Action{{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "q", Credential: cred("sts")}}}}}, "seq[0] asks for a credential"},
		{"passed written by the charter", rules.Trigger{Gates: ask, Action: action.Action{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "p",
			Passed: []launch.Passed{{Question: "q", How: launch.PassedBallots}}}}}, "the engine's to set"},
	} {
		eng := New(entitytest.Store(t), task.AutoResolver{})
		c.t.Name, c.t.Condition = "deploy", condition.Condition{Subject: prSubject("open")}
		if c.t.Action.Patch == nil {
			c.t.Action.Patch = entity.Obj{"stage": "deploying"}.Payload()
		}
		err := eng.AddTrigger(c.t)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal saying %q", c.name, err, c.want)
		}
	}
	// And the ones that could be minted install: a gate that asks, and a gate written `auto`.
	for name, gates := range map[string][]gate.Gate{"a gate that asks": ask, "a gate written auto": {{Name: "ok", Mode: "auto"}}} {
		eng := New(entitytest.Store(t), task.AutoResolver{})
		if err := eng.AddTrigger(rules.Trigger{
			Name: "deploy", Condition: condition.Condition{Subject: prSubject("open")}, Gates: gates,
			Action: action.Action{Patch: entity.Obj{"stage": "deploying"}.Payload(), Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "p", Credential: cred("sts.example.com")}},
		}); err != nil {
			t.Errorf("%s, and its rule's own spawn asking for a credential: %v", name, err)
		}
	}
}
