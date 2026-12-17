package stock

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/delivery"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// A MERGE'S STEP IS THE RUNNER'S: the tool asks the runner for the pull request's base and
// whether its head is this task's before its own decision (delivery.OpMergeState), so the step
// it decides is the one the runner decides, `base` as GitHub has it. The checkout is acme/svc's,
// read as at GitHub, whose pull request 7 is from main, at the commit the runner gave the
// checkout, into release; 8 is merged. A merge the runner would refuse has no fields, and the
// tool says the runner's refusal. Nothing is merged: the runner hears no answer to the question.
func TestAMergesStepIsTheRunners(t *testing.T) {
	forge := t.TempDir()
	seed(t, forge, "acme/svc")
	env := systems.Environment{Systems: systems.Systems{
		"git":    {{Attributes: map[string]string{"repo": "acme/svc"}, Verbs: everyVerb("git")}},
		"github": {{Attributes: map[string]string{"repo": "acme/svc"}, Verbs: everyVerb("github")}},
	}}
	l := &runner.Launch{ID: "t1", Prompt: "p", Environment: env, Autonomy: task.Autonomy{{Name: "every", Then: task.Then{Mode: task.ThenAsk}}}}
	repos, err := workspace.FromLaunch(l.Repos(), forge)
	if err != nil {
		t.Fatal(err)
	}
	mirrors := workspace.NewMirrors(t.TempDir(), workspace.TokenAuth(""))
	ws, err := mirrors.Open(t.Context(), "t1", repos, t.TempDir(), workspace.Author{})
	if err != nil {
		t.Fatal(err)
	}
	tree := ws.Trees[0]
	head, ok := tree.Recorded("main")
	if !ok {
		t.Fatal("the runner gave the checkout no main")
	}
	// Read as at GitHub from here on: nothing below fetches or pushes.
	tree.Repo.Remote = "https://github.com/acme/svc.git"

	var writes []string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method+" "+r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		repo := `{"full_name": "acme/svc"}`
		switch r.URL.Path {
		case "/repos/acme/svc/pulls/7":
			_, _ = w.Write([]byte(`{"number": 7, "state": "open", "head": {"ref": "main", "sha": "` + head + `", "repo": ` + repo + `}, "base": {"ref": "release", "sha": "b", "repo": ` + repo + `}}`))
		case "/repos/acme/svc/pulls/8":
			_, _ = w.Write([]byte(`{"number": 8, "state": "closed", "merged": true, "head": {"ref": "main", "sha": "` + head + `", "repo": ` + repo + `}, "base": {"ref": "release", "repo": ` + repo + `}}`))
		case "/repos/acme/svc/pulls/9":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gh.Close()

	s := &delivery.Server{Mirrors: mirrors, Log: io.Discard, Ceilings: map[string]systems.Ceiling{"git": systems.Open(), "github": systems.Open()},
		Services: delivery.Services{GitHubAPI: gh.URL}}
	var mu sync.Mutex
	var decided []task.Step
	near, far, err := delivery.SocketPair()
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		s.Serve(delivery.Task{ID: "t1", Workspace: ws, Root: ws.Root, Launch: l,
			Credential: func(workspace.Repo) (string, error) { return "the-runners-own", nil },
			Answered: func(st task.Step, _ string) (string, []string, bool) {
				mu.Lock()
				defer mu.Unlock()
				decided = append(decided, st)
				return "", nil, false
			}}, near)
	}()
	conn, err := net.FileConn(far)
	far.Close()
	if err != nil {
		t.Fatal(err)
	}
	cl := delivery.NewClient(conn)
	defer func() { cl.Close(); <-served }()

	merge := mergePRToolFor(cl, ws, []string{"svc"})
	in := map[string]any{"repo": "svc", "pr": float64(7), "method": "merge"}
	st, ok := toolStep(merge, in)
	if !ok {
		t.Fatalf("%v reads to no step", in)
	}
	if want := task.NewStep(task.StepGitHubMergePR, map[string]string{"repo": "github.com/acme/svc", "pr": "7", "base": "release", "commit": head, "method": "merge", "own": "false"}); !st.Same(want) {
		t.Errorf("the tool's step is %s, want %s", st, want)
	}
	out, blocked, err := merge.Do(t.Context(), task.ToolUse{Name: merge.Name, Input: in, Decision: "t1~d1"})
	mu.Lock()
	got := decided
	mu.Unlock()
	switch {
	case err != nil:
		t.Fatal(err)
	case len(got) != 1:
		t.Fatalf("the runner decided %d step(s), want the one: %q", len(got), out)
	case !got[0].Same(st):
		t.Errorf("the tool's step is\n\t%s\nand the runner's\n\t%s\nwhich differ in %s", st, got[0], strings.Join(st.Differs(got[0]), ", "))
	case !blocked:
		t.Errorf("a merge nobody answered: %q", out)
	}

	merged := map[string]any{"repo": "svc", "pr": float64(8), "method": "merge"}
	if _, ok := toolStep(merge, merged); ok {
		t.Error("a merged pull request's merge has fields")
	}
	if out, blocked, err := merge.Do(t.Context(), task.ToolUse{Name: merge.Name, Input: merged}); err != nil || !blocked || !strings.Contains(out, "pull request #8 is merged already") {
		t.Errorf("a merged pull request's merge: %q %v %v", out, blocked, err)
	}
	// GitHub does not answer: the merge is a step still, without what the runner could not say,
	// so its gates decide it.
	unsaid := task.NewStep(task.StepGitHubMergePR, map[string]string{"repo": "github.com/acme/svc", "pr": "9", "method": "merge"})
	if st, ok := toolStep(merge, map[string]any{"repo": "svc", "pr": float64(9), "method": "merge"}); !ok || !st.Same(unsaid) {
		t.Errorf("a merge GitHub says nothing of is %s %v, want %s", st, ok, unsaid)
	}
	if len(writes) != 0 {
		t.Errorf("GitHub was written: %v", writes)
	}
}
