package trigger

import (
	"strings"
	"testing"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/condition"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// What a spawn says about its repositories is checked when the charter is installed, with its
// author present: a repository that is not `owner/name` is refused there, and a well-formed list
// installs and is carried as written.
func TestASpawnsReposAreCheckedAtInstall(t *testing.T) {
	rule := func(repos ...runner.Repo) rules.Trigger {
		var git []systems.Block
		for _, r := range repos {
			attrs := map[string]string{"repo": r.Repo}
			if r.From != "" {
				attrs["from"] = r.From
			}
			git = append(git, systems.Block{Attributes: attrs, Verbs: map[string][]systems.Shape{"fetch": {{}}}})
		}
		return rules.Trigger{
			Name: "fix", Condition: condition.Condition{Subject: prSubject("open")},
			Action: action.Action{Patch: entity.Obj{"stage": "fixing"}.Payload(),
				Spawn: &launch.Spec{Prompt: "p", Agent: &runner.Agent{Name: "viff"},
					Environment: systems.Environment{Systems: systems.Systems{"git": git}}}},
		}
	}
	eng := New(entitytest.Store(t), task.AutoResolver{})
	err := eng.AddTrigger(rule(runner.Repo{Repo: "not a repo"}))
	if err == nil || !strings.Contains(err.Error(), "spawn.environment.systems.git") {
		t.Fatalf("a malformed repository installed: %v", err)
	}
	eng = New(entitytest.Store(t), task.AutoResolver{})
	if err := eng.AddTrigger(rule(
		runner.Repo{Repo: "$[subject.value.repo]", From: "$[subject.value.head]"},
		runner.Repo{Repo: "acme/docs"},
	)); err != nil {
		t.Fatalf("a well-formed repos list is refused: %v", err)
	}
}
