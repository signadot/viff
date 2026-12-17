package stock

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/delivery"
	"go.viff.dev/viff/pkg/runner/runnerd/viff"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// AN UPDATE KEEPS THE BASE IT DOES NOT NAME: a proposal opens into the branch the checkout started
// from, but an update that says nothing about the base leaves the pull request's where it is, and
// a policy sees a base only when the update moves it.
func TestAnUpdateKeepsTheBaseItDoesNotName(t *testing.T) {
	ws := &workspace.Workspace{Branch: "viff/auto/t1",
		Trees: []*workspace.Tree{{Repo: workspace.Repo{Repo: runner.Repo{Repo: "acme/app", From: "main"}}}}}
	names := []string{ws.Trees[0].Repo.Name()}
	create, update := prTool(nil, ws, names, createPRTool), prTool(nil, ws, names, updatePRTool)
	if f, _ := create.Fields(map[string]any{}); f["base"] != "main" {
		t.Errorf("create-pr with no base names %q, want the checkout's start, main", f["base"])
	}
	if f, _ := update.Fields(map[string]any{"title": "x"}); f["base"] != "" {
		t.Errorf("update-pr with no base names %q, want none: the pull request keeps its base", f["base"])
	}
	if f, _ := update.Fields(map[string]any{"base": "release"}); f["base"] != "release" {
		t.Errorf("update-pr moving the base names %q, want release", f["base"])
	}
}

// A PROPOSAL'S BASE IS A BRANCH'S NAME however the spawn wrote where the checkout starts: a row
// on `base: main` decides a proposal from a checkout of `refs/heads/main`.
func TestAProposalsBaseIsABranchsName(t *testing.T) {
	ws := &workspace.Workspace{Branch: "viff/auto/t1",
		Trees: []*workspace.Tree{{Repo: workspace.Repo{Repo: runner.Repo{Repo: "acme/app", From: "refs/heads/main"}}}}}
	create := prTool(nil, ws, []string{ws.Trees[0].Repo.Name()}, createPRTool)
	if f, _ := create.Fields(map[string]any{}); f["base"] != "main" {
		t.Errorf("create-pr from refs/heads/main names the base %q, want main", f["base"])
	}
}

// A FETCH IS A STEP, named by its repository, so a row on git.fetch decides it as written.
func TestAFetchIsAStep(t *testing.T) {
	ws := &workspace.Workspace{Trees: []*workspace.Tree{{Repo: workspace.Repo{Repo: runner.Repo{Repo: "acme/app"}}}}}
	fetch := fetchToolFor(nil, ws, []string{"app"})
	if fetch.Step != task.StepGitFetch {
		t.Fatalf("git-fetch is the step %q, want %s", fetch.Step, task.StepGitFetch)
	}
	if f, ok := fetch.Fields(map[string]any{"repo": "app"}); !ok || f["repo"] != "github.com/acme/app" {
		t.Errorf("git-fetch names %v, want the repository", f)
	}
}

// THE PULL REQUEST READS ARE OFFERED WHERE THE FORGE IS A GITHUB, as the writes are, and only
// where the environment gives them: an environment giving create-pr alone leaves a task with no
// read. Each is the step its verb is, on the fields the runner fills — the repository, and the
// number as one spelling however the model wrote it, so an ask row's answer meets the act.
func TestThePullRequestReadsAreOfferedAsTheirSteps(t *testing.T) {
	ws := &workspace.Workspace{Branch: "viff/auto/t1",
		Trees: []*workspace.Tree{{Repo: workspace.Repo{Repo: runner.Repo{Repo: "acme/app", From: "main"}}}}}
	names := func(tools []viff.Tool) (out []string) {
		for _, t := range tools {
			out = append(out, t.Name)
		}
		return out
	}
	all := names(repoTools(nil, ws, true))
	for _, want := range []string{listPRsTool, readPRTool} {
		if !slices.Contains(all, want) {
			t.Errorf("a GitHub forge offers %v, want %s among them", all, want)
		}
	}
	if forgeless := names(repoTools(nil, ws, false)); slices.Contains(forgeless, listPRsTool) || slices.Contains(forgeless, readPRTool) {
		t.Errorf("a forge that is not a GitHub offers %v", forgeless)
	}
	writesOnly := systems.Environment{Systems: systems.Systems{"github": {{
		Attributes: map[string]string{"repo": "github.com/acme/app"},
		Verbs:      map[string][]systems.Shape{"create-pr": {{}}}}}}}
	if left := names(offered(repoTools(nil, ws, true), writesOnly)); slices.Contains(left, listPRsTool) || slices.Contains(left, readPRTool) || !slices.Contains(left, createPRTool) {
		t.Errorf("an environment giving create-pr alone leaves %v", left)
	}

	read := readPRToolFor(nil, ws, []string{"app"})
	if read.Step != task.StepGitHubReadPR {
		t.Fatalf("github-read-pr is the step %q", read.Step)
	}
	for _, pr := range []any{7, 7.0, "#7", " 7"} {
		if f, ok := read.Fields(map[string]any{"pr": pr}); !ok || f["repo"] != "github.com/acme/app" || f["pr"] != "7" {
			t.Errorf("pr %#v: fields %v, %v; want the repository and pr 7", pr, f, ok)
		}
	}
	if _, ok := read.Fields(map[string]any{"pr": "seven"}); ok {
		t.Error("a pr that is not a number has fields")
	}
	list := listPRsToolFor(nil, ws, []string{"app"})
	if f, ok := list.Fields(map[string]any{}); list.Step != task.StepGitHubListPRs || !ok || len(f) != 1 || f["repo"] != "github.com/acme/app" {
		t.Errorf("github-list-prs is the step %q with %v", list.Step, f)
	}
}

// A DRAFT IS A FIELD OF THE PROPOSAL, so an environment can give drafts only: a shape naming
// `draft: true` allows a create-pr asking for a draft, however the model spelled it, and refuses
// one opening ready. An update says nothing about it.
func TestAnEnvironmentCanGiveDraftsOnly(t *testing.T) {
	ws := &workspace.Workspace{Branch: "viff/auto/t1",
		Trees: []*workspace.Tree{{Repo: workspace.Repo{Repo: runner.Repo{Repo: "acme/app", From: "main"}}}}}
	names := []string{ws.Trees[0].Repo.Name()}
	create, update := prTool(nil, ws, names, createPRTool), prTool(nil, ws, names, updatePRTool)
	draftsOnly := systems.Environment{Systems: systems.Systems{"github": {{
		Attributes: map[string]string{"repo": "github.com/acme/app"},
		Verbs:      map[string][]systems.Shape{"create-pr": {{"draft": ir.FromBool(true)}}}}}}}
	for _, d := range []any{true, "true"} {
		f, _ := create.Fields(map[string]any{"draft": d})
		if f["draft"] != "true" || !draftsOnly.Allows(task.StepGitHubCreatePR, systems.FieldsDoc(task.StepGitHubCreatePR, f)) {
			t.Errorf("draft %#v: fields %v, want a draft the environment allows", d, f)
		}
	}
	for _, in := range []map[string]any{{}, {"draft": false}} {
		f, _ := create.Fields(in)
		if f["draft"] != "false" || draftsOnly.Allows(task.StepGitHubCreatePR, systems.FieldsDoc(task.StepGitHubCreatePR, f)) {
			t.Errorf("%v: fields %v, want a ready pull request the environment refuses", in, f)
		}
	}
	if f, _ := update.Fields(map[string]any{"draft": true}); f["draft"] != "" {
		t.Errorf("update-pr names draft %q, want nothing", f["draft"])
	}
}

// THE PULL REQUEST COMMENTS ARE OFFERED WHERE THE FORGE IS A GITHUB, each the step its verb is,
// on the pull request and, for a reply, the comment's id, however the model spelled them: a row
// on `pr: 71` meets the act. A call without a number or an id has no fields, and one without a
// body is refused before it reaches the runner.
func TestThePullRequestCommentsAreOfferedAsTheirSteps(t *testing.T) {
	ws := &workspace.Workspace{Branch: "viff/auto/t1",
		Trees: []*workspace.Tree{{Repo: workspace.Repo{Repo: runner.Repo{Repo: "acme/app", From: "main"}}}}}
	var all []string
	for _, tl := range repoTools(nil, ws, true) {
		all = append(all, tl.Name)
	}
	for _, want := range []string{"github-comment-pr", "github-reply-comment", "github-review-pr", "github-request-review", "github-merge-pr"} {
		if !slices.Contains(all, want) {
			t.Errorf("a GitHub forge offers %v, want %s among them", all, want)
		}
	}
	comment := commentPRToolFor(nil, ws, []string{"app"})
	if comment.Step != task.StepGitHubCommentPR {
		t.Fatalf("github-comment-pr is the step %q", comment.Step)
	}
	if f, ok := comment.Fields(map[string]any{"pr": "#71", "body": "x"}); !ok || len(f) != 2 || f["repo"] != "github.com/acme/app" || f["pr"] != "71" {
		t.Errorf("comment-pr fields %v, %v", f, ok)
	}
	review := reviewPRToolFor(nil, ws, []string{"app"})
	if review.Step != task.StepGitHubReviewPR {
		t.Fatalf("github-review-pr is the step %q", review.Step)
	}
	if f, ok := review.Fields(map[string]any{"pr": "#71", "event": "approve", "body": "x"}); !ok || len(f) != 3 || f["pr"] != "71" || f["event"] != "approve" {
		t.Errorf("review-pr fields %v, %v", f, ok)
	}
	if _, ok := review.Fields(map[string]any{"pr": 71, "event": "lgtm"}); ok {
		t.Error("a review with no event a review has has fields")
	}
	request := requestReviewToolFor(nil, ws, []string{"app"})
	if request.Step != task.StepGitHubRequestReview {
		t.Fatalf("github-request-review is the step %q", request.Step)
	}
	if f, ok := request.Fields(map[string]any{"pr": "#71", "reviewer": "@Ana"}); !ok || len(f) != 3 || f["pr"] != "71" || f["reviewer"] != "ana" {
		t.Errorf("request-review fields %v, %v", f, ok)
	}
	for _, who := range []string{"acme/devs", "ana, bo", ""} {
		if _, ok := request.Fields(map[string]any{"pr": 71, "reviewer": who}); ok {
			t.Errorf("a request of %q has fields", who)
		}
	}
	// A merge's base, commit and own are the runner's: with no runner to ask, it has no fields.
	if _, ok := mergePRToolFor(nil, ws, []string{"app"}).Fields(map[string]any{"pr": 71, "method": "merge"}); ok {
		t.Error("a merge with no runner to ask has fields")
	}
	reply := replyCommentToolFor(nil, ws, []string{"app"})
	if reply.Step != task.StepGitHubReplyComment {
		t.Fatalf("github-reply-comment is the step %q", reply.Step)
	}
	if f, ok := reply.Fields(map[string]any{"pr": 71.0, "comment": "2001234567"}); !ok || f["pr"] != "71" || f["comment"] != "2001234567" {
		t.Errorf("reply-comment fields %v, %v", f, ok)
	}
	if _, ok := reply.Fields(map[string]any{"pr": 71}); ok {
		t.Error("a reply naming no comment has fields")
	}
	for _, tl := range []viff.Tool{comment, reply} {
		out, refused, err := tl.Do(context.Background(), task.ToolUse{Input: asTaken(tl.Params, map[string]any{"pr": 71, "comment": 900, "body": "  "})})
		if err != nil || !refused || !strings.Contains(out, "needs a body") {
			t.Errorf("%s with no body: %q %v %v", tl.Name, out, refused, err)
		}
	}
}

// THE READ TOOLS OFFER THE NEW ARGUMENTS, and none of them is a field of the step: github-read-pr
// takes the parts threads, files, commits and checks, `before` and `commit`, and neither the part
// diff nor `path` (the runner never diffs); the issue reads take `before` and no `commit`. The
// step derived with them is the one derived without. What the tool is given reaches the runner's
// read: through the task's channel to a runner reading a fake GitHub, `before` and `commit` read
// what they name, and the part diff is refused as a later change's.
func TestTheReadToolsOfferTheNewArguments(t *testing.T) {
	ws := &workspace.Workspace{Branch: "viff/auto/t1",
		Trees: []*workspace.Tree{{Repo: workspace.Repo{Repo: runner.Repo{Repo: "acme/app", From: "main"}, Remote: "https://github.com/acme/app.git"}}}}
	names := []string{"app"}
	pr := readPRToolFor(nil, ws, names)
	enum, _ := pr.Params["part"].(map[string]any)["enum"].([]string)
	for _, p := range []string{"threads", "files", "commits", "checks"} {
		if !slices.Contains(enum, p) {
			t.Errorf("github-read-pr's parts %v lack %s", enum, p)
		}
	}
	if slices.Contains(enum, "diff") {
		t.Errorf("github-read-pr's parts %v offer diff", enum)
	}
	if _, ok := pr.Params["path"]; ok {
		t.Errorf("github-read-pr takes path")
	}
	for _, name := range []string{"before", "commit"} {
		if _, ok := pr.Params[name]; !ok {
			t.Errorf("github-read-pr takes no %s", name)
		}
		if !strings.Contains(pr.Description, "`"+name+"`") {
			t.Errorf("github-read-pr's description does not say what %s is", name)
		}
	}
	issue := githubIssueVerb(nil, ws, names, githubIssueReadTool, delivery.OpGitHubIssueRead, task.StepGitHubIssueRead)
	lin := linearIssueVerb(nil, linearIssueReadTool, delivery.OpLinearIssueRead, task.StepLinearIssueRead)
	for _, tool := range []viff.Tool{issue, lin} {
		if _, ok := tool.Params["before"]; !ok {
			t.Errorf("%s takes no before", tool.Name)
		}
		for _, name := range []string{"path", "commit"} {
			if _, ok := tool.Params[name]; ok {
				t.Errorf("%s takes %s", tool.Name, name)
			}
		}
	}
	for _, tc := range []struct {
		tool       viff.Tool
		base, with map[string]any
	}{
		{pr, map[string]any{"pr": 7}, map[string]any{"commit": "abc1234", "offset": 4000.0}},
		{pr, map[string]any{"pr": 7}, map[string]any{"commit": "abc1234"}},
		{pr, map[string]any{"pr": 7}, map[string]any{"part": "threads", "before": "PRRT_kw1"}},
		{issue, map[string]any{"issue": 7}, map[string]any{"part": "comments", "before": 3040.0}},
		{lin, map[string]any{"issue": "ENG-7"}, map[string]any{"part": "comments", "before": "5f1c-2a"}},
	} {
		without, ok := tc.tool.Fields(tc.base)
		in := maps.Clone(tc.base)
		maps.Copy(in, tc.with)
		if with, ok2 := tc.tool.Fields(in); !ok || !ok2 || !maps.Equal(with, without) {
			t.Errorf("%s with %v: the step's fields %v, want %v", tc.tool.Name, tc.with, with, without)
		}
	}

	// Through the channel to a runner.
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out any
		switch r.URL.Path {
		case "/repos/acme/app/pulls/7":
			out = map[string]any{"number": 7, "title": "t", "state": "open", "comments": 3, "commits": 1,
				"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/app"}}, "head": map[string]any{"ref": "f", "sha": strings.Repeat("a", 40), "repo": map[string]any{"full_name": "acme/app"}}}
		case "/repos/acme/app/issues/7/comments":
			out = []map[string]any{{"id": 800, "created_at": "t", "body": "first"}, {"id": 801, "created_at": "t", "body": "second"}, {"id": 802, "created_at": "t", "body": "third"}}
			if r.URL.Query().Get("page") != "1" {
				out = []any{}
			}
		case "/repos/acme/app/pulls/7/commits":
			out = []map[string]any{{"sha": "abc1234" + strings.Repeat("0", 33), "commit": map[string]any{"message": "the message", "author": map[string]any{"name": "Ana", "date": "d"}}}}
			if r.URL.Query().Get("page") != "1" {
				out = []any{}
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer forge.Close()
	l := &runner.Launch{ID: "t1", Prompt: "p", Environment: systems.Environment{Systems: systems.Systems{"github": {{
		Attributes: map[string]string{"repo": "github.com/acme/app"}, Verbs: everyVerb("github")}}}},
		Autonomy: task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}}
	s := &delivery.Server{Log: io.Discard, Ceilings: map[string]systems.Ceiling{"github": systems.Open()}, Services: delivery.Services{GitHubAPI: forge.URL}}
	near, far, err := delivery.SocketPair()
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		s.Serve(delivery.Task{ID: l.ID, Launch: l, Workspace: ws, Credential: func(workspace.Repo) (string, error) { return "tok", nil }}, near)
	}()
	conn, err := net.FileConn(far)
	far.Close()
	if err != nil {
		t.Fatal(err)
	}
	cl := delivery.NewClient(conn)
	defer func() { cl.Close(); <-served }()
	read := readPRToolFor(cl, ws, names)
	do := func(in map[string]any) string {
		in["repo"], in["pr"] = "app", 7.0
		out, _, err := read.Do(t.Context(), task.ToolUse{Name: read.Name, Input: in})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := do(map[string]any{"part": "comments", "before": "802"}); !strings.Contains(out, "just before comment 802: 2 here, comment 800 to comment 801") {
		t.Errorf("before: %q", out)
	}
	if out := do(map[string]any{"commit": "abc1234"}); !strings.Contains(out, "commit abc1234"+strings.Repeat("0", 33)+" by Ana, d, its message as its author wrote it:\n    the message") {
		t.Errorf("commit: %q", out)
	}
	if out := do(map[string]any{"part": "diff"}); !strings.Contains(out, "a later change gives the diff on the task's own checkout") {
		t.Errorf("part diff: %q", out)
	}
}
