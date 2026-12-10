package stock

import (
	"slices"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/viff"
)

// getenvOf is a getenv over vars.
func getenvOf(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

// THE VIFF AGENT IS OFFERED ONLY WHERE A LAUNCH NAMING NO PROVIDER HAS ONE TO RUN ON. A runner
// holding keys for several providers and naming no default, or naming a default it holds no key
// for, or holding keys only for providers its configuration does not take, closes the agent and
// says why, and how to name a default. Otherwise it says nothing, and offers the providers it
// can call and no other, the one it would pick as the default.
func TestTheViffAgentIsClosedWithoutAProviderToRunOn(t *testing.T) {
	two := map[string]string{viff.EnvAnthropicKey: "a", viff.EnvOpenAIKey: "o"}
	for name, tc := range map[string]struct {
		c    Config
		env  map[string]string
		want []string
	}{
		"two keys, no default":      {viffAgent(nil, nil), two, []string{"anthropic and openai", viff.EnvProvider, "llm.provider"}},
		"a default with no key":     {viffAgent(nil, map[string]Setting{viff.SettingProvider: {Default: "bedrock"}}), two, []string{viff.EnvBedrockKey, "bedrock"}},
		"VIFF_LLM_PROVIDER, no key": {viffAgent(nil, nil), map[string]string{viff.EnvAnthropicKey: "a", viff.EnvProvider: "openai"}, []string{viff.EnvOpenAIKey}},
		"a key outside the values":  {viffAgent(nil, map[string]Setting{viff.SettingProvider: {Values: []string{"openai"}}}), map[string]string{viff.EnvAnthropicKey: "a"}, []string{"anthropic", "values"}},
		"no key":                    {viffAgent(nil, nil), nil, []string{viff.EnvAnthropicKey}},
	} {
		got, said := tc.c.Held(getenvOf(tc.env))
		if _, open := got.Agents[AgentName]; open || len(said) != 1 || !strings.Contains(said[0], "closed") {
			t.Errorf("%s: open %v, said %q, want the agent closed and one reason", name, open, said)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(said[0], w) {
				t.Errorf("%s: said %q, want it to say %q", name, said[0], w)
			}
		}
		if _, still := tc.c.Agents[AgentName]; !still {
			t.Errorf("%s: Held changed the configuration it was given", name)
		}
	}
	for name, tc := range map[string]struct {
		c      Config
		env    map[string]string
		def    string
		values []string
	}{
		"one key":              {viffAgent(nil, nil), map[string]string{viff.EnvBedrockKey: "b"}, "bedrock", []string{"bedrock"}},
		"a configured default": {viffAgent(nil, map[string]Setting{viff.SettingProvider: {Default: "openai"}}), two, "openai", []string{"anthropic", "openai"}},
		"VIFF_LLM_PROVIDER":    {viffAgent(nil, nil), map[string]string{viff.EnvAnthropicKey: "a", viff.EnvOpenAIKey: "o", viff.EnvProvider: "openai"}, "openai", []string{"anthropic", "openai"}},
		// The one provider the configuration takes is the one a launch naming none runs on, though
		// a second key is held (another agent's, say): never the key outside the values.
		"values pick among the keys": {viffAgent(nil, map[string]Setting{viff.SettingProvider: {Values: []string{"openai"}}}), two, "openai", []string{"openai"}},
	} {
		got, said := tc.c.Held(getenvOf(tc.env))
		p := got.Agents[AgentName].Settings[viff.SettingProvider]
		if len(said) != 0 || p.Default != tc.def || !slices.Equal(p.Values, tc.values) {
			t.Errorf("%s: said %q, provider %+v, want default %s among %v", name, said, p, tc.def, tc.values)
		}
		offered := got.Describe(nil).Offers[0].Agent.Settings[viff.SettingProvider]
		if !offered.Default || !slices.Equal(offered.Values, tc.values) {
			t.Errorf("%s: the offer's provider is %+v, want it defaulted, among %v", name, offered, tc.values)
		}
	}
}

// THE DEPLOYMENT'S PROVIDER AND MODEL (VIFF_LLM_PROVIDER, VIFF_LLM_MODEL), the ones viffd reads,
// are the viff agent's defaults where the runner's configuration names neither setting. THEY ARE
// A PAIR: where the configuration names either, both are the configuration's, and the
// environment's are said and not taken, never its model beside the configuration's provider. A
// provider that is none is said, and neither is taken.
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
	// The model alone is taken too: it is then the one keyed provider's (modelsProvider).
	got, said = viffAgent(nil, nil).Held(getenvOf(map[string]string{viff.EnvBedrockKey: "b", viff.EnvModel: "m"}))
	if s := got.Agents[AgentName].Settings; len(said) != 0 || s[runner.SettingModel].Default != "m" || s[viff.SettingProvider].Default != "bedrock" {
		t.Errorf("the model alone: settings %+v, said %q", s, said)
	}

	keys := map[string]string{viff.EnvBedrockKey: "b", viff.EnvOpenAIKey: "o", viff.EnvProvider: "bedrock", viff.EnvModel: "anthropic.claude-sonnet-5"}
	for name, tc := range map[string]struct {
		settings map[string]Setting
		provider string // the default a launch naming none gets: the configuration's, or the one it takes
	}{
		"both named":            {map[string]Setting{viff.SettingProvider: {Default: "openai"}, runner.SettingModel: {Default: "m"}}, "openai"},
		"the provider named":    {map[string]Setting{viff.SettingProvider: {Default: "openai"}}, "openai"},
		"the model named":       {map[string]Setting{viff.SettingProvider: {Values: []string{"openai"}}, runner.SettingModel: {Default: "m"}}, "openai"},
		"values and no default": {map[string]Setting{viff.SettingProvider: {Values: []string{"openai"}}}, "openai"},
	} {
		got, said := viffAgent(nil, tc.settings).Held(getenvOf(keys))
		s := got.Agents[AgentName].Settings
		if s[viff.SettingProvider].Default != tc.provider || s[runner.SettingModel].Default != tc.settings[runner.SettingModel].Default {
			t.Errorf("%s: settings %+v, want the configuration's model and provider %s, never the environment's", name, s, tc.provider)
		}
		if len(said) != 1 || !strings.Contains(said[0], viff.EnvProvider) || !strings.Contains(said[0], viff.EnvModel) || !strings.Contains(said[0], "not taken") {
			t.Errorf("%s: said %q, want the environment's said and not taken", name, said)
		}
	}

	// Where the environment's agree with the configuration's, as `viff up`'s local runner's do,
	// there is nothing to say.
	same := viffAgent(nil, map[string]Setting{viff.SettingProvider: {Default: "bedrock"}, runner.SettingModel: {Default: "anthropic.claude-sonnet-5"}})
	if _, said := same.Held(getenvOf(env)); len(said) != 0 {
		t.Errorf("the environment's agree with the configuration's: said %q", said)
	}

	got, said = viffAgent(nil, nil).Held(getenvOf(map[string]string{viff.EnvBedrockKey: "b", viff.EnvProvider: "gemini", viff.EnvModel: "m"}))
	if s := got.Agents[AgentName].Settings; s[runner.SettingModel].Default != "" || s[viff.SettingProvider].Default != "bedrock" || len(said) != 1 || !strings.Contains(said[0], `"gemini" is not one`) {
		t.Errorf("a provider that is none: settings %+v, said %q, want neither taken", s, said)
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
	// One provider among the configured values, and a second key held: the model is that
	// provider's, as the runner holds the configuration (Held).
	narrowed, _ := viffAgent(nil, map[string]Setting{viff.SettingProvider: {Values: []string{"openai"}}, runner.SettingModel: {Default: "gpt-6"}}).
		Held(getenvOf(map[string]string{viff.EnvAnthropicKey: "a", viff.EnvOpenAIKey: "o"}))
	for _, named := range []string{"", "openai"} {
		if got := model(narrowed, named, "anthropic", "openai"); got != "gpt-6" {
			t.Errorf("one provider among the values, a launch naming %q: model %q, want the configured one", named, got)
		}
	}
	if got := model(c, "", "anthropic", "openai"); got != "gpt-6" {
		t.Errorf("a launch naming no provider: model %q, want the configured one (the launch then fails on the provider)", got)
	}
}

// A BASE URL THAT CARRIES A CREDENTIAL IS NOT A SHELL'S: a provider's base URL may be named in a
// shellEnv, being no secret, but not one whose value holds a user or a password. The runner then
// does not start, and says which.
func TestABaseURLWithACredentialIsNoShells(t *testing.T) {
	found := func(string) (string, error) { return "/bin/true", nil }
	c := Config{Script: &Script{ShellEnv: []string{"PATH", viff.EnvOpenAIBaseURL}}}
	for value, refused := range map[string]bool{
		"":                              false,
		"https://gateway.example/v1":    false,
		"https://user:tok@gateway/v1":   true,
		"https://tok@gateway.example/v": true,
	} {
		_, err := c.CheckStart(getenvOf(map[string]string{viff.EnvOpenAIBaseURL: value}), found)
		if (err != nil) != refused {
			t.Errorf("%q: %v, want refused %v", value, err, refused)
		} else if err != nil && (!strings.Contains(err.Error(), "script.shellEnv: "+viff.EnvOpenAIBaseURL) || strings.Contains(err.Error(), "tok")) {
			t.Errorf("%q: the refusal is %v, want it to name the variable and not the credential", value, err)
		}
	}
	// One no shell is given is the runner's alone, whatever it holds.
	alone := Config{Script: &Script{ShellEnv: []string{"PATH"}}}
	if _, err := alone.CheckStart(getenvOf(map[string]string{viff.EnvOpenAIBaseURL: "https://user:tok@gateway/v1"}), found); err != nil {
		t.Errorf("a base URL no shell is given: %v", err)
	}
}
