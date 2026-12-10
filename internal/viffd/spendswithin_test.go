package viffd

import (
	"strings"
	"testing"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/runner"
)

// agentOn is a viff agent naming provider, or none.
func agentOn(provider string) *runner.Agent {
	a := &runner.Agent{Name: "viff"}
	if provider != "" {
		a.Settings = map[string]string{settingProvider: provider}
	}
	return a
}

// WHAT FOLLOWS A TASK SPENDS NO OTHER PROVIDER'S KEY THAN THE TASK'S: a spawn that follows a
// task's ask, or that a charter the task installs makes, names the provider the task's own agent
// named, and none where that named none (each then on its runner's default). A script, which
// spends no key, names none.
func TestWhatFollowsATaskNamesNoOtherProvider(t *testing.T) {
	for _, tc := range []struct {
		task, follows string
		held          bool
	}{
		{"", "", true},
		{"bedrock", "bedrock", true},
		{"bedrock", "", false},
		{"", "bedrock", false},
		{"anthropic", "bedrock", false},
		{"anthropic", "$[provider]", false},
	} {
		spec := launch.Spec{Prompt: "go", Agent: agentOn(tc.follows)}
		why := spendsWithin(spec, tc.task)
		if (why == "") != tc.held {
			t.Errorf("a task on %q, followed by a spawn naming %q: %q, want held %v", tc.task, tc.follows, why, tc.held)
		}
		bound := &taskBound{launched: &launched{provider: tc.task}}
		if err := bound.holds(spec); (err == nil) != tc.held {
			t.Errorf("a then's spawn naming %q after a task on %q: %v, want held %v", tc.follows, tc.task, err, tc.held)
		} else if err != nil && !strings.Contains(err.Error(), ".agent.provider") {
			t.Errorf("the refusal does not say the provider: %v", err)
		}
		charter := &taskCharter{task: "t1", provider: tc.task}
		rule := rules.Trigger{Name: "r", Action: action.Action{Spawn: &spec}}
		if err := charter.holds(rule); (err == nil) != tc.held {
			t.Errorf("a charter's spawn naming %q, installed by a task on %q: %v, want held %v", tc.follows, tc.task, err, tc.held)
		}
	}
	if why := spendsWithin(launch.Spec{Script: "true"}, "bedrock"); why != "" {
		t.Errorf("a script: %s", why)
	}
	if why := spendsWithin(launch.Spec{Script: "true", Agent: agentOn("openai")}, "bedrock"); why == "" {
		t.Error("a script naming another provider is held")
	}
	if why := spendsWithin(launch.Spec{Prompt: "go"}, "bedrock"); why == "" {
		t.Error("a spawn naming no agent after a task on bedrock is held: it would run on its runner's default")
	}
	if why := spendsWithin(launch.Spec{Prompt: "go"}, ""); why != "" {
		t.Errorf("a spawn naming no agent after a task that named none: %s", why)
	}
	// The provider a task's agent named is read off its record's agent, as at a restart.
	if got := providerOf(agentOn("openai")); got != "openai" {
		t.Errorf("providerOf = %q", got)
	}
	if got := providerOf(nil); got != "" {
		t.Errorf("providerOf(nil) = %q", got)
	}
}
