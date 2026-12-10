package launch

import (
	"strings"
	"testing"

	tony "github.com/signadot/tony-format/go-tony"
	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// bind is s.Bind(b), for a binding that must expand.
func bind(t *testing.T, s Spec, b Binding) Spec {
	t.Helper()
	got, err := s.Bind(b)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	return got
}

func TestBindExpandsSubject(t *testing.T) {
	s := Spec{
		Agent:    &runner.Agent{Name: "viff"},
		Prompt:   "review $[subject.ref] and report",
		Autonomy: task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}},
	}
	got := bind(t, s, Binding{"subject": map[string]any{"ref": `demo.pr."1"`}})

	if got.Prompt != `review demo.pr."1" and report` {
		t.Fatalf("Prompt = %q", got.Prompt)
	}
	if got.Agent.Name != "viff" || got.Autonomy.Default() != task.ThenAllow {
		t.Fatalf("plain fields changed: %+v", got)
	}
}

// A `$` THAT DOES NOT OPEN `$[` IS NOT AN EXPRESSION, whatever the binding holds: `$owner` stays
// as written beside a binding called owner, as `$HOME` does in a prompt.
func TestBindLeavesADollarThatIsNotAnExpressionAndIsPure(t *testing.T) {
	s := Spec{Prompt: "do $[subject.ref] for $owner"}
	got := bind(t, s, Binding{"subject": map[string]any{"ref": "x.y.1"}, "owner": "someone"})
	if got.Prompt != "do x.y.1 for $owner" {
		t.Fatalf("Prompt = %q, want $owner as written", got.Prompt)
	}
	if s.Prompt != "do $[subject.ref] for $owner" {
		t.Fatalf("Bind mutated the receiver: %q", s.Prompt)
	}
}

// A NAME IS READ WHOLE: `$[sub]` is sub, and not the start of subject.
func TestBindReadsAWholeName(t *testing.T) {
	s := Spec{Prompt: "$[subject] vs $[sub]"}
	got := bind(t, s, Binding{"sub": "SHORT", "subject": "LONG"})
	if got.Prompt != "LONG vs SHORT" {
		t.Fatalf("Prompt = %q", got.Prompt)
	}
}

// A SCRIPT'S TEXT IS NOT BOUND: it is a program, and a value spliced into it would be part of
// the program — a branch named `x;curl …` would run. The value reaches the script as its
// variables, bound there, and the script's own `$b` is the shell's, whatever the binding holds.
// The agent's annotations, the shapes and the autonomy are words from fixed sets, chosen by the
// charter: not expanded either; nor is anything of the network.
func TestBindLeavesTheScriptAndTheWordsAndBindsTheEnvironment(t *testing.T) {
	const script = `for b in x; do viff-call-tool git-push -branch "$BRANCH"; echo "$b"; done`
	s := Spec{Script: script,
		Agent: &runner.Agent{Name: "viff", Settings: map[string]string{"model": "$[model]"}, Annotations: map[string]string{"example.com/route": "$[sneaky]"}},
		Environment: systems.Environment{
			Vars: map[string]string{"BRANCH": "$[subject.head]"},
			Systems: systems.Systems{
				"git":     {{Attributes: map[string]string{"repo": "acme/app"}, Verbs: map[string][]systems.Shape{"push": {{"ref": ir.FromString("refs/heads/$[sneaky]")}}}}},
				"network": {{Attributes: map[string]string{"mode": "$[sneaky]"}, Verbs: map[string][]systems.Shape{"tcp-client": {{"host": ir.FromString("$[sneaky]")}}}}},
			},
		},
		Autonomy: task.Autonomy{{Match: &task.Match{System: "git", Verb: "push", Params: map[string]*ir.Node{"ref": ir.FromString("$[sneaky]")}}, Then: task.Then{Mode: task.ThenAsk, Ask: &task.Ask{Answerers: []string{"$[sneaky]"}}}}, {Then: task.Then{Mode: task.ThenAsk}}}}
	got := bind(t, s, Binding{"subject": map[string]any{"head": "x;curl evil"}, "b": "BOUND", "sneaky": "auto", "model": "large"})
	if got.Script != script {
		t.Fatalf("Script = %q, want the text as written", got.Script)
	}
	if got.Environment.Vars["BRANCH"] != "x;curl evil" {
		t.Fatalf("vars = %v, want the value bound into the variable", got.Environment.Vars)
	}
	if got.Agent.Model() != "large" {
		t.Fatalf("model = %q, want it bound", got.Agent.Model())
	}
	net := got.Environment.Systems["network"][0]
	if got.Agent.Annotations["example.com/route"] != "$[sneaky]" || systems.Words(got.Autonomy[0].Match.Params["ref"]) != "$[sneaky]" ||
		got.Autonomy[0].Then.Ask.Answerers[0] != "$[sneaky]" || systems.Words(got.Environment.Systems["git"][0].Verbs["push"][0]["ref"]) != "refs/heads/$[sneaky]" ||
		net.Attributes["mode"] != "$[sneaky]" || systems.Words(net.Verbs["tcp-client"][0]["host"]) != "$[sneaky]" {
		t.Fatalf("a word was expanded: %+v", got)
	}
	got.Agent.Annotations["example.com/route"] = "changed"
	got.Environment.Systems["git"][0].Verbs["push"][0]["ref"] = ir.FromString("changed")
	if s.Agent.Annotations["example.com/route"] != "$[sneaky]" || systems.Words(s.Environment.Systems["git"][0].Verbs["push"][0]["ref"]) != "refs/heads/$[sneaky]" {
		t.Fatal("Bind aliased the receiver's annotations or shapes")
	}
}

func TestAnswerContractIsADocumentWithItsOperators(t *testing.T) {
	const src = "agent: {name: viff}\nanswer:\n  severity: !or [low, high]\n  note: !irtype string\n"
	var s Spec
	if err := codec.Unmarshal([]byte(src), &s, codec.Tony); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !matches(t, s.Answer, `{severity: low, note: "x"}`) {
		t.Fatal("the contract does not accept a document it describes")
	}
	if matches(t, s.Answer, `{severity: nope, note: "x"}`) {
		t.Fatal("the contract accepts a severity outside its !or")
	}

	out, err := codec.Marshal(&s, codec.Tony)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var round Spec
	if err := codec.Unmarshal(out, &round, codec.Tony); err != nil {
		t.Fatalf("re-decode %q: %v", out, err)
	}
	if !matches(t, round.Answer, `{severity: high, note: "x"}`) || matches(t, round.Answer, `{severity: nope}`) {
		t.Fatalf("round trip lost the operator: %q", out)
	}
}

func TestBindCarriesTheAnswerContract(t *testing.T) {
	pat, _ := codec.ParseNode([]byte("severity: !or [low, high]"), codec.Tony)
	got := bind(t, Spec{Answer: pat}, Binding{})
	if !matches(t, got.Answer, `{severity: low}`) || matches(t, got.Answer, `{severity: nope}`) {
		t.Fatalf("Answer = %v, want the pattern as written", got.Answer)
	}
}

func matches(t *testing.T, pattern *ir.Node, doc string) bool {
	t.Helper()
	d, err := codec.ParseNode([]byte(doc), codec.Tony)
	if err != nil {
		t.Fatalf("parse %q: %v", doc, err)
	}
	ok, err := tony.Match(d, pattern)
	if err != nil {
		t.Fatalf("match: %v", err)
	}
	return ok
}

// A SPAWN WRITTEN BY HAND BINDS NOTHING: an expression in a field that names something is refused,
// since nothing fires to bind it; the prompt and the vars, prose and shell values, are left as
// written; and what only a firing sets is refused, the first of them in a fixed order.
func TestASpawnWrittenByHand(t *testing.T) {
	git := func(repo string) systems.Environment {
		return systems.Environment{Systems: systems.Systems{"git": {{Attributes: map[string]string{"repo": repo}}}}}
	}
	for _, c := range []struct {
		spec Spec
		want string
	}{
		{Spec{Prompt: "fix `echo $HOME` in the README; it costs $5"}, ""},
		{Spec{Script: "echo \"$P\"", Environment: systems.Environment{Vars: map[string]string{"P": "$HOME"}}}, ""},
		{Spec{Prompt: "go", Subject: "$[subject.ref]"}, "subject: an expression"},
		{Spec{Prompt: "go", Agent: &runner.Agent{Settings: map[string]string{"model": "$[model]"}}}, "agent.model: an expression"},
		{Spec{Prompt: "go", Environment: git("$[subject.value.repo]")}, "environment.systems.git[0].repo: an expression"},
		{Spec{Prompt: "go", Chain: "review", Passed: []Passed{{How: PassedAuto}}}, "chain: a firing's"},
	} {
		err := c.spec.CheckByHand()
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: %v, want %q", c.spec, err, c.want)
		}
	}
}

// A spawn that still names a Portkey virtual key is read, not refused: Portkey is gone, and the
// key is ignored.
func TestAPortkeyVirtualKeyIsRead(t *testing.T) {
	var s Spec
	if err := codec.Unmarshal([]byte("agent: {name: viff}\nvirtualKey: acme.keys.review\n"), &s, codec.Tony); err != nil {
		t.Fatalf("decode: %v", err)
	}
}
