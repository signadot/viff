package main

import (
	"testing"

	"go.viff.dev/viff/internal/config"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd"
	"go.viff.dev/viff/pkg/runner/runnerd/stock"
	viffagent "go.viff.dev/viff/pkg/runner/runnerd/viff"
	"go.viff.dev/viff/pkg/systems"
)

// THE LOCAL RUNNER OFFERS THE VIFF AGENT ON THE CONFIG'S PROVIDER: its default is the config's, a
// launch may name the other where the config holds its key, and the runner's secrets are the
// config's keys and base URLs, which is how they reach its tasks.
func TestTheLocalRunnerOffersTheConfigsProvider(t *testing.T) {
	llm := config.LLMConfig{Provider: viffagent.ProviderOpenAI, Model: "m",
		Anthropic: config.LLMEndpoint{APIKey: "ak"}, OpenAI: config.LLMEndpoint{APIKey: "ok", BaseURL: "https://o.example/v1"}}
	cfg, secrets := localRunnerOffers(llm, nil)
	if err := cfg.Check(); err != nil {
		t.Fatal(err)
	}
	agent := cfg.Agents[stock.AgentName]
	if agent.Settings[viffagent.SettingProvider].Default != viffagent.ProviderOpenAI || agent.Settings[runner.SettingModel].Default != "m" {
		t.Errorf("settings %+v", agent.Settings)
	}
	if m := secrets.Model(); m.Anthropic.APIKey != "ak" || m.OpenAI.APIKey != "ok" || m.OpenAI.BaseURL != "https://o.example/v1" {
		t.Errorf("secrets %+v", m)
	}
	l := runner.Launch{ID: "t1", Prompt: "hi", Agent: &runner.Agent{Name: stock.AgentName,
		Settings: map[string]string{viffagent.SettingProvider: viffagent.ProviderAnthropic}},
		Environment: systems.Environment{Systems: systems.Systems{"network": {{Attributes: map[string]string{"mode": runner.NetworkOpen}}}}}}
	if err := runnerd.CheckOffer(&l, cfg.Describe([]string{runner.NetworkOpen})); err != nil {
		t.Errorf("a launch naming the other provider was refused: %v", err)
	}
	if cfg, _ := localRunnerOffers(config.LLMConfig{}, nil); len(cfg.Agents) != 0 {
		t.Errorf("with no key, it offers %+v", cfg.Agents)
	}
}
