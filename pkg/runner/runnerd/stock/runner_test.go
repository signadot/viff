package stock

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd"
	"go.viff.dev/viff/pkg/runner/runnerd/viff"
	"go.viff.dev/viff/pkg/runner/runnerd/viff/modeltest"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// viffAgent is a runner configuration offering the viff agent alone, with the annotations
// and settings given.
func viffAgent(anns map[string]Annotation, settings map[string]Setting) Config {
	return Config{Agents: map[string]Agent{AgentName: {Annotations: anns, Settings: settings}}}
}

func TestCheckRefusesAnnotationsItDoesNotKnow(t *testing.T) {
	for _, tc := range []struct {
		c    Config
		want string
	}{
		{viffAgent(map[string]Annotation{"x": {Type: "string"}}, nil), "takes no annotation"},
		{viffAgent(map[string]Annotation{"viff.portkey/virtual-key": {Type: "number"}}, nil), "takes a string"},
		{Config{Agents: map[string]Agent{"codex": {Annotations: map[string]Annotation{"x": {Type: "string"}}}}}, "codex takes no annotation"},
		{viffAgent(nil, map[string]Setting{viff.SettingProvider: {Default: "portkey"}}), "outside the values taken"},
	} {
		if err := tc.c.Check(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: got %v, want %q", tc.c, err, tc.want)
		}
	}
}

// A PORTKEY VIRTUAL KEY IS ACCEPTED AND IGNORED, in the configuration and in a launch: Portkey is
// gone, and what names one still runs, on the runner's own key.
func TestAPortkeyVirtualKeyIsIgnored(t *testing.T) {
	c := viffAgent(map[string]Annotation{"viff.portkey/virtual-key": {Type: "string"}}, nil)
	if err := c.Check(); err != nil {
		t.Fatalf("a configuration naming it: %v", err)
	}
	model := modeltest.New(t, func(modeltest.Request) modeltest.Reply { return modeltest.Say("done") })
	d := New(opened(c), Secrets{AnthropicKey: "k", AnthropicBaseURL: model.URL}, t.TempDir(), io.Discard)
	p := d.Build(runner.Launch{ID: "t1", Prompt: "go", Autonomy: allowing("commands"),
		Agent: &runner.Agent{Name: AgentName, Annotations: map[string]string{"viff.portkey/virtual-key": "vk-old"}}}, task.NewRegistry())
	if _, err := p.Run(context.Background()); err != nil || p.Result() != "done" {
		t.Fatalf("a launch naming it: %q, %v", p.Result(), err)
	}
	if seen := model.Seen(); len(seen) != 1 || seen[0].Key != "k" {
		t.Errorf("called with %+v, want the runner's key", seen)
	}
}

// THE VIFF AGENT'S OFFER HOLDS THE PORTKEY VIRTUAL KEY whatever the configuration lists, so a viff
// instance older than the runner, still setting it, is not refused: neither ships first.
func TestTheOfferTakesARetiredAnnotation(t *testing.T) {
	for _, c := range []Config{viffAgent(nil, nil), viffAgent(map[string]Annotation{"viff.portkey/virtual-key": {Type: "string"}}, nil)} {
		d := c.Describe(nil)
		if len(d.Offers) != 1 || d.Offers[0].Agent == nil || d.Offers[0].Agent.Annotations["viff.portkey/virtual-key"] != "string" {
			t.Errorf("offers %+v, want the viff agent taking viff.portkey/virtual-key", d.Offers)
		}
	}
	if d := (Config{Agents: map[string]Agent{"claude": {}}}).Describe(nil); d.Offers[0].Agent.Annotations != nil {
		t.Errorf("claude's offer takes annotations: %v", d.Offers[0].Agent.Annotations)
	}
}

// The agent is offered where `agents:` names it, and scripts where `script:` is: presence is the
// switch.
func TestDescribeOffersWhatTheConfigNames(t *testing.T) {
	if d := (Config{Script: &Script{}}).Describe(nil); len(d.Offers) != 1 || !d.Offers[0].Script {
		t.Fatalf("scripts alone: %+v", d)
	}
	c := viffAgent(nil, nil)
	d := c.Describe(nil)
	if len(d.Offers) != 1 || d.Offers[0].Agent == nil || d.Offers[0].Agent.Name != AgentName {
		t.Fatalf("the viff agent alone: %+v", d)
	}
	agent := d.Offers[0]
	// The systems it stops inside a run are held, closed until a ceiling says what of them.
	_, files := agent.Systems["files"]
	_, commands := agent.Systems["commands"]
	_, sub := agent.Systems["agent"]
	model, takesModel := agent.Agent.Settings[runner.SettingModel]
	provider, takesProvider := agent.Agent.Settings[viff.SettingProvider]
	if !takesModel || len(model.Values) != 0 || model.Default || !files || !commands || !sub ||
		len(agent.Systems["commands"].Ceiling) != 0 {
		t.Fatalf("agent offer: %+v", agent)
	}
	if !takesProvider || !provider.Default || !slices.Equal(provider.Values, viff.Providers) {
		t.Fatalf("the provider setting: %+v", provider)
	}
	c.Script = &Script{}
	if d := c.Describe(nil); len(d.Offers) != 2 || d.Offers[1].Agent != nil {
		t.Fatalf("the agent and scripts: %+v", d)
	}
}

// THE PROVIDER A LAUNCH NAMES IS THE ONE CALLED, on its own wire and with its own key; where it
// names none, the runner's configured default is; and with neither, the one provider the runner
// holds a key for. Two held and none named is refused, not guessed.
func TestTheProviderSetting(t *testing.T) {
	model := modeltest.New(t, func(modeltest.Request) modeltest.Reply { return modeltest.Say("ok") })
	both := Secrets{AnthropicKey: "ak", AnthropicBaseURL: model.URL, OpenAIKey: "ok", OpenAIBaseURL: model.URL}
	run := func(cfg Config, s Secrets, named string) error {
		l := runner.Launch{ID: "t" + named, Prompt: "go", Autonomy: task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}},
			Agent: &runner.Agent{Name: AgentName}, Environment: envOf(netOpen, nil, nil)}
		if named != "" {
			l.Agent.Settings = map[string]string{viff.SettingProvider: named}
		}
		_, err := New(cfg, s, t.TempDir(), io.Discard).Build(l, task.NewRegistry()).Run(context.Background())
		return err
	}
	defaulted := viffAgent(nil, map[string]Setting{viff.SettingProvider: {Default: viff.ProviderOpenAI}})
	for _, tc := range []struct {
		cfg   Config
		s     Secrets
		named string
		want  string // the provider, then the key it was called with
	}{
		{opened(viffAgent(nil, nil)), both, viff.ProviderAnthropic, "anthropic ak"},
		{opened(viffAgent(nil, nil)), both, viff.ProviderOpenAI, "openai ok"},
		{opened(defaulted), both, "", "openai ok"},
		{opened(defaulted), both, viff.ProviderAnthropic, "anthropic ak"},
		{opened(viffAgent(nil, nil)), Secrets{AnthropicKey: "ak", AnthropicBaseURL: model.URL}, "", "anthropic ak"},
		{opened(viffAgent(nil, nil)), Secrets{OpenAIKey: "ok", OpenAIBaseURL: model.URL}, "", "openai ok"},
	} {
		before := len(model.Seen())
		if err := run(tc.cfg, tc.s, tc.named); err != nil {
			t.Fatalf("%q: %v", tc.want, err)
		}
		seen := model.Seen()
		if len(seen) != before+1 {
			t.Fatalf("%q: %d calls", tc.want, len(seen)-before)
		}
		if got := seen[before].Provider + " " + seen[before].Key; got != tc.want {
			t.Errorf("called %q, want %q", got, tc.want)
		}
	}
	if err := run(opened(viffAgent(nil, nil)), both, ""); err == nil || !strings.Contains(err.Error(), "names no provider") {
		t.Errorf("two keys and no provider named: %v", err)
	}
	if err := run(opened(viffAgent(nil, nil)), Secrets{OpenAIKey: "ok", OpenAIBaseURL: model.URL}, viff.ProviderAnthropic); err == nil ||
		!strings.Contains(err.Error(), viff.EnvAnthropicKey) {
		t.Errorf("a provider with no key: %v", err)
	}
}

// Without a model key an agent launch that reaches the runner fails its own task (a runner
// configured with the viff agent and no key runs without it: Held).
func TestWithNoKeyThereIsNoAgent(t *testing.T) {
	_, err := New(opened(Config{}), Secrets{}, t.TempDir(), io.Discard).Build(runner.Launch{ID: "t1",
		Agent: &runner.Agent{Name: AgentName}, Prompt: "go"}, task.NewRegistry()).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no model key") {
		t.Errorf("got %v", err)
	}
}

// AN AGENT LAUNCH RUNS THE VIFF AGENT AS IT SAYS: under the model `with.model` names, with the
// launch's prompt, its `with.env` set in the agent's shell, and a policy that allows its
// command to run unasked.
func TestAnAgentLaunchRunsTheViffAgent(t *testing.T) {
	for _, provider := range viff.Providers {
		t.Run(provider, func(t *testing.T) { anAgentLaunchRunsTheViffAgent(t, provider) })
	}
}

// anAgentLaunchRunsTheViffAgent is the launch, its model on provider's wire.
func anAgentLaunchRunsTheViffAgent(t *testing.T, provider string) {
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		if res := r.Results(); len(res) > 0 {
			out := strings.Split(strings.TrimSpace(res[0]), "\n") // run_bash's result ends with stdout
			return modeltest.Say("the branch is " + out[len(out)-1])
		}
		return modeltest.Use("run_bash", map[string]any{"command": "echo $BRANCH"})
	})
	secrets := Secrets{}.WithModel(viff.KeyFrom(func(name string) string {
		switch name {
		case viff.KeyEnv(provider):
			return "k"
		case viff.EnvAnthropicBaseURL, viff.EnvOpenAIBaseURL, viff.EnvBedrockBaseURL:
			return model.URL
		case viff.EnvBedrockProject:
			return "proj_t"
		}
		return ""
	}))
	d := New(opened(viffAgent(nil, map[string]Setting{runner.SettingModel: {Default: "the-default"}})), secrets, t.TempDir(), io.Discard)
	l := runner.Launch{ID: "t1", Prompt: "which branch?", Autonomy: allowing("commands"),
		Agent: &runner.Agent{Name: AgentName, Settings: map[string]string{runner.SettingModel: "m-2"}}, Environment: giving(withVars(envOf(netOpen, nil, nil), map[string]string{"BRANCH": "main"}), "commands")}
	p := d.Build(l, task.NewRegistry())
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := p.Result(); got != "the branch is main" {
		t.Errorf("result = %q, want the branch the launch's env set", got)
	}
	seen := model.Seen()
	if len(seen) != 2 || seen[0].Provider != provider || seen[0].Model != "m-2" || seen[0].Prompt() != "which branch?" {
		t.Fatalf("the model was asked %+v, want model m-2 and the launch's prompt", seen)
	}
	if seen[0].Key != "k" {
		t.Errorf("the model was called with key %q, want the runner's", seen[0].Key)
	}
	// The runner's Bedrock project is bedrock's: its calls run in it, and no other provider's do.
	if want := map[bool]string{true: "proj_t"}[provider == viff.ProviderBedrock]; seen[0].Project != want {
		t.Errorf("the model was called in project %q, want %q", seen[0].Project, want)
	}
	// What it ran with is the record's to say: the launch's model, and the configured one where
	// the launch named none.
	if name, settings := p.Agent(); name != AgentName || settings[runner.SettingModel] != "m-2" || settings[viff.SettingProvider] != provider {
		t.Errorf("the task says it ran as %q with model %q, want viff with m-2", name, settings[runner.SettingModel])
	}
	l.ID, l.Agent = "t2", &runner.Agent{Name: AgentName}
	if name, settings := d.Build(l, task.NewRegistry()).Agent(); name != AgentName || settings[runner.SettingModel] != "the-default" {
		t.Errorf("a launch naming no model: the task says %q with %q, want viff with the configured default", name, settings[runner.SettingModel])
	}
}

// A command a launch's gate names asks first, and the question says the step and its fields. A
// denial is the agent's to read, not the task's end.
func TestAnAgentsGatedCommandAsks(t *testing.T) {
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		if res := r.Results(); len(res) > 0 {
			return modeltest.Say("told: " + res[0])
		}
		return modeltest.Use("run_bash", map[string]any{"command": "git push origin main"})
	})
	d := New(opened(Config{}), Secrets{OpenAIKey: "k", OpenAIBaseURL: model.URL}, t.TempDir(), io.Discard)
	reg := task.NewRegistry()
	p := d.Build(runner.Launch{ID: "t1", Prompt: "push it", Agent: &runner.Agent{Name: AgentName}, Environment: giving(envOf(netOpen, nil, nil), "commands"),
		Autonomy: task.Autonomy{{Name: "push", Match: &task.Match{System: "commands", Verb: "run", Params: map[string]*ir.Node{"command": systems.Regexp("^git push")}}, Then: task.Then{Mode: task.ThenAsk}}, {Then: task.Then{Mode: task.ThenAllow}}}}, reg)
	done := make(chan error, 1)
	go func() { _, err := p.Run(context.Background()); done <- err }()
	var pend []task.Pending
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && len(pend) == 0; time.Sleep(10 * time.Millisecond) {
		pend = reg.Pending()
	}
	if len(pend) != 1 {
		t.Fatal("the gated command didn't ask")
	}
	q := pend[0].Question
	if q.Gate != "push" || q.Step.Name != task.StepCommandsRun || systems.FieldText(q.Step.Fields, "command") != "git push origin main" {
		t.Fatalf("asked %+v", q)
	}
	reg.Answer(q.ID, task.Choose(task.Deny, "user:ana"))
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := p.Result(); !strings.Contains(got, "denied by user:ana") {
		t.Errorf("the agent was told %q, want the denial", got)
	}
}

// The runner's log says what the agent did and how much, never the task's content: not a
// command's arguments or output, and not the model's words. Any of them can hold what the task
// was given to keep, such as its credential; the read plane carries them.
func TestTheLogKeepsACommandsOutputOut(t *testing.T) {
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		if len(r.Results()) > 0 {
			return modeltest.Say("it said the-secret-word")
		}
		return modeltest.Use("run_bash", map[string]any{"command": "echo the-secret-$((40+2)) # the-secret-arg"})
	})
	var log strings.Builder
	r := New(opened(Config{}), Secrets{OpenAIKey: "k", OpenAIBaseURL: model.URL}, t.TempDir(), &log)
	p := r.Build(runner.Launch{ID: "t1", Prompt: "go", Autonomy: allowing("commands"), Agent: &runner.Agent{Name: AgentName}, Environment: giving(envOf(netOpen, nil, nil), "commands")}, task.NewRegistry())
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "the-secret") || !strings.Contains(log.String(), "stdout 14 bytes") {
		t.Fatalf("the log:\n%s", log.String())
	}
}

// An agent's command asks under a row that names `commands` and asks, with no other gate written,
// and nothing asks before it starts. With no environment the agent has no shell: a command it
// proposes anyway is refused, and nobody is asked.
func TestUnderAskAnAgentsCommandAsks(t *testing.T) {
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		if res := r.Results(); len(res) > 0 {
			return modeltest.Say(res[0])
		}
		return modeltest.Use("run_bash", map[string]any{"command": "ls"})
	})
	r := New(opened(Config{}), Secrets{OpenAIKey: "k", OpenAIBaseURL: model.URL}, t.TempDir(), io.Discard)
	reg := task.NewRegistry()
	p := r.Build(runner.Launch{ID: "t1", Prompt: "look", Agent: &runner.Agent{Name: AgentName},
		Autonomy: task.Autonomy{{Match: &task.Match{System: "commands"}, Then: task.Then{Mode: task.ThenAsk}}, {Then: task.Then{Mode: task.ThenDeny}}}, Environment: giving(systems.Environment{}, "commands")}, reg)
	done := make(chan error, 1)
	go func() { _, err := p.Run(context.Background()); done <- err }()
	var pend []task.Pending
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && len(pend) == 0; time.Sleep(10 * time.Millisecond) {
		pend = reg.Pending()
	}
	if len(pend) != 1 || pend[0].Question.Step.Name != task.StepCommandsRun || pend[0].Question.Gate != "autonomy[0]" {
		t.Fatalf("pending %+v, want %s asked under the row on commands", pend, task.StepCommandsRun)
	}
	reg.Answer(pend[0].Question.ID, task.Choose(task.Proceed, "user:ana"))
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}

	reg = task.NewRegistry()
	var posted int
	reg.OnPost(func(task.Pending) { posted++ })
	p = r.Build(runner.Launch{ID: "t2", Prompt: "look", Agent: &runner.Agent{Name: AgentName}}, reg)
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if posted != 0 || !strings.Contains(p.Result(), "outside the environment") {
		t.Fatalf("with no environment: %d question(s), result %q; want the command refused and nobody asked", posted, p.Result())
	}
}

// A model base URL that names no host is refused as the runner starts: no network could let the
// agent reach it, and the launch would otherwise be accepted and fail only once the agent called.
func TestAHostlessModelURLIsAConfigError(t *testing.T) {
	_, err := Standalone(opened(Config{}), Secrets{OpenAIKey: "k", OpenAIBaseURL: "/v1"}, Tokens{},
		runnerd.Unconfined{}, []string{"true"}, t.TempDir(), t.TempDir(), nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "openai base url") {
		t.Fatalf("Standalone with a hostless base url = %v, want it refused naming the provider's", err)
	}
}
