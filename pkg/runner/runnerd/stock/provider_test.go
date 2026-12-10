package stock

import (
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/viff"
)

// getenvOf is a getenv over vars.
func getenvOf(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

// A RUNNER HOLDING KEYS FOR SEVERAL PROVIDERS AND NAMING NO DEFAULT SAYS SO WHEN IT STARTS, and
// how to name one: a launch naming none would fail. With one key, or a default named, it says
// nothing.
func TestSeveralKeysAndNoDefaultProviderIsSaid(t *testing.T) {
	two := map[string]string{viff.EnvAnthropicKey: "a", viff.EnvOpenAIKey: "o"}
	_, said := viffAgent(nil, nil).Held(getenvOf(two))
	if len(said) != 1 || !strings.Contains(said[0], "anthropic and openai") || !strings.Contains(said[0], viff.EnvProvider) || !strings.Contains(said[0], "llm.provider") {
		t.Errorf("two keys, no default: said %q, want it to name the keys and %s", said, viff.EnvProvider)
	}
	for name, tc := range map[string]struct {
		c   Config
		env map[string]string
	}{
		"one key":              {viffAgent(nil, nil), map[string]string{viff.EnvBedrockKey: "b"}},
		"a configured default": {viffAgent(nil, map[string]Setting{viff.SettingProvider: {Default: "openai"}}), two},
		"VIFF_LLM_PROVIDER":    {viffAgent(nil, nil), map[string]string{viff.EnvAnthropicKey: "a", viff.EnvOpenAIKey: "o", viff.EnvProvider: "openai"}},
	} {
		if _, said := tc.c.Held(getenvOf(tc.env)); len(said) != 0 {
			t.Errorf("%s: said %q", name, said)
		}
	}
}

// THE DEPLOYMENT'S PROVIDER AND MODEL (VIFF_LLM_PROVIDER, VIFF_LLM_MODEL), the ones viffd reads,
// are the viff agent's defaults where the runner's configuration names neither setting. One the
// configuration names is the configuration's, and a provider that is none is said and not taken.
func TestTheEnvironmentNamesTheDefaults(t *testing.T) {
	env := map[string]string{viff.EnvBedrockKey: "b", viff.EnvProvider: "bedrock", viff.EnvModel: "anthropic.claude-sonnet-5"}
	got, said := viffAgent(nil, nil).Held(getenvOf(env))
	s := got.Agents[AgentName].Settings
	if len(said) != 0 || s[viff.SettingProvider].Default != "bedrock" || s[runner.SettingModel].Default != "anthropic.claude-sonnet-5" {
		t.Errorf("settings %+v, said %q: want the environment's provider and model", s, said)
	}
	if d := got.Describe(nil); !d.Offers[0].Agent.Settings[viff.SettingProvider].Default {
		t.Errorf("the offer's provider is %+v, want it defaulted", d.Offers[0].Agent.Settings[viff.SettingProvider])
	}

	configured := viffAgent(nil, map[string]Setting{viff.SettingProvider: {Values: []string{"bedrock", "openai"}}, runner.SettingModel: {Default: "m"}})
	got, _ = configured.Held(getenvOf(env))
	if s := got.Agents[AgentName].Settings; s[viff.SettingProvider].Default != "" || s[runner.SettingModel].Default != "m" {
		t.Errorf("settings %+v: want the configuration's, the environment's left", s)
	}
	if configured.Agents[AgentName].Settings[viff.SettingProvider].Default != "" {
		t.Error("Held changed the configuration it was given")
	}

	got, said = viffAgent(nil, nil).Held(getenvOf(map[string]string{viff.EnvBedrockKey: "b", viff.EnvProvider: "gemini"}))
	if _, set := got.Agents[AgentName].Settings[viff.SettingProvider]; set || len(said) != 1 || !strings.Contains(said[0], `"gemini" is not one`) {
		t.Errorf("a provider that is none: settings %+v, said %q", got.Agents[AgentName].Settings, said)
	}
}

// THE CONFIGURED MODEL IS ONE PROVIDER'S: the configured provider's, or with none configured the
// one provider keyed. A launch naming another provider, or naming one where neither says whose
// the model is, gets that provider's own default model, not one it may not serve; a launch naming
// none, or the model's own provider, gets the configured model.
func TestTheConfiguredModelIsOneProviders(t *testing.T) {
	model := func(c Config, named string, held ...string) string {
		l := runner.Launch{Agent: &runner.Agent{Name: AgentName}}
		if named != "" {
			l.Agent.Settings = map[string]string{viff.SettingProvider: named}
		}
		l = c.withDefaults(l, AgentName, held)
		return l.AgentSettings().Model()
	}
	both := []string{"anthropic", "openai", "bedrock"}
	c := viffAgent(nil, map[string]Setting{viff.SettingProvider: {Default: "anthropic"}, runner.SettingModel: {Default: "claude-sonnet-5"}})
	for named, want := range map[string]string{"": "claude-sonnet-5", "anthropic": "claude-sonnet-5", "bedrock": "", "openai": ""} {
		if got := model(c, named, both...); got != want {
			t.Errorf("provider anthropic configured, a launch naming %q: model %q, want %q", named, got, want)
		}
	}
	c = viffAgent(nil, map[string]Setting{runner.SettingModel: {Default: "gpt-6"}})
	if got := model(c, "openai", "openai"); got != "gpt-6" {
		t.Errorf("no provider configured, one key: model %q, want the configured one", got)
	}
	if got := model(c, "openai", "anthropic", "openai"); got != "" {
		t.Errorf("no provider configured, two keys, a launch naming openai: model %q, want openai's own", got)
	}
	if got := model(c, "", "anthropic", "openai"); got != "gpt-6" {
		t.Errorf("a launch naming no provider: model %q, want the configured one (the launch then fails on the provider)", got)
	}
}
