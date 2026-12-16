package delivery

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/task"
)

// reviewForge is a GitHub holding pull request 71 open, from the branch feature of acme/app at
// head71; 72 from a fork; 73 merged; and issue 5. It records each review it is sent, with the
// token it was sent with, and the tokens the reads were made with. A review whose body says
// "unprocessable" is refused as GitHub refuses a review it will not take.
type reviewForge struct {
	*httptest.Server
	reads   []string
	reviews []sentReview
}

type sentReview struct {
	Auth, Path string
	In         map[string]any
}

func newReviewForge(t *testing.T) *reviewForge {
	f := &reviewForge{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.reviews = append(f.reviews, sentReview{Auth: r.Header.Get("Authorization"), Path: r.URL.Path, In: in})
			if body, _ := in["body"].(string); strings.Contains(body, "unprocessable") {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message": "Unprocessable Entity", "errors": ["Can not approve your own pull request"]}`))
				return
			}
			commit, _ := in["commit_id"].(string)
			if commit == "" {
				commit = "head71"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9, "html_url": "https://github.com/acme/app/pull/71#pullrequestreview-9",
				"commit_id": commit, "user": map[string]string{"login": "acme-review[bot]"}})
			return
		}
		f.reads = append(f.reads, r.Header.Get("Authorization"))
		repo := `{"full_name": "acme/app"}`
		switch r.URL.Path {
		case "/repos/acme/app/pulls/71":
			_, _ = w.Write([]byte(`{"number": 71, "state": "open", "head": {"ref": "feature", "sha": "head71", "repo": ` + repo + `}, "base": {"ref": "main", "sha": "base71", "repo": ` + repo + `}}`))
		case "/repos/acme/app/pulls/72":
			_, _ = w.Write([]byte(`{"number": 72, "state": "open", "head": {"ref": "feature", "sha": "head72", "repo": {"full_name": "zed/app"}}, "base": {"ref": "main", "repo": ` + repo + `}}`))
		case "/repos/acme/app/pulls/73":
			_, _ = w.Write([]byte(`{"number": 73, "state": "closed", "merged": true, "head": {"ref": "done", "sha": "head73", "repo": ` + repo + `}, "base": {"ref": "main", "repo": ` + repo + `}}`))
		case "/repos/acme/app/issues/5":
			_, _ = w.Write([]byte(`{"number": 5}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message": "Not Found"}`))
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// A TASK REVIEWS A PULL REQUEST through the runner: the pull request is read with the task's
// credential, and the review made with the runner's reviewing one, its body ending with a line
// naming the task and whose it is. The step carries the event, so a row denies an approval and
// lets a comment through. Without a commit of the head in the checkout an approval is refused,
// and so is a review that is not an approval with nothing to say, an event that is none, an
// issue's number, and a review GitHub will not take, with GitHub's reason.
func TestATaskReviewsAPullRequestThroughTheRunner(t *testing.T) {
	f := newReviewForge(t)
	ws := githubTree("acme/app", "https://github.com/acme/app.git")
	s := &Server{Log: io.Discard, Services: Services{GitHubAPI: f.URL, GitHubReview: Holds("review-tok")}, Ceilings: performs("github")}
	l := within([]string{"acme/app"}, "github")
	l.Provenance = runner.Provenance{Principal: "user:ana@example.com"}
	tk := Task{ID: "r1", Workspace: ws, Launch: l, Credential: func(workspace.Repo) (string, error) { return "tok", nil }}
	review := func(tk Task, pr, event, body string) Reply {
		return s.answer(tk, frame(t, Request{Op: OpGitHubReviewPR, Body: body, Fields: map[string]string{"repo": "app", "pr": pr, "event": event}}))
	}

	rep := review(tk, "71", "comment", `{"body": "the loop reads twice\n", "comments": [{"path": "main.go", "line": 12, "body": "here"}]}`)
	if !rep.OK || rep.Out != "commented in a review on pull request #71 at acme/app at head71 as acme-review[bot], with 1 comment(s) on lines: https://github.com/acme/app/pull/71#pullrequestreview-9" {
		t.Fatalf("a comment: %+v", rep)
	}
	if len(f.reviews) != 1 {
		t.Fatalf("the forge was sent %d reviews", len(f.reviews))
	}
	got := f.reviews[0]
	if got.Auth != "Bearer review-tok" || got.Path != "/repos/acme/app/pulls/71/reviews" || got.In["event"] != "COMMENT" {
		t.Errorf("the review went %s to %s as %v", got.Auth, got.Path, got.In["event"])
	}
	if got.In["body"] != "the loop reads twice\n\n— viff task `r1`, for user:ana@example.com" {
		t.Errorf("the body: %q", got.In["body"])
	}
	if _, has := got.In["commit_id"]; has {
		t.Errorf("a review with no commit of the head in the checkout named one: %v", got.In["commit_id"])
	}
	if c, _ := got.In["comments"].([]any); len(c) != 1 || c[0].(map[string]any)["path"] != "main.go" || c[0].(map[string]any)["line"] != float64(12) {
		t.Errorf("the comments: %v", got.In["comments"])
	}
	for _, auth := range f.reads {
		if auth != "Bearer tok" {
			t.Errorf("the pull request was read with %q, not the task's credential", auth)
		}
	}

	f.reviews = nil
	for _, c := range []struct{ pr, event, body, refused string }{
		{"71", "approve", "", "the checkout has no commit of feature: an approval is of a commit the runner gave the task, so fetch it with git-fetch and read it first"},
		{"71", "request-changes", `{"comments": [{"path": "main.go", "line": 3, "body": "x"}]}`, "a request for changes needs a body that says what to change"},
		{"71", "comment", "", "a review that is not an approval needs a body or a comment on a line"},
		{"71", "comment", `{"comments": [{"path": "main.go", "line": 3, "start_line": 5, "body": "x"}]}`, "comment 1 on main.go starts at line 5, which is not before its line 3"},
		{"71", "lgtm", `{"body": "x"}`, `"lgtm" is no review event: approve, request-changes, comment`},
		{"5", "comment", `{"body": "x"}`, "#5 is an issue: a review is of a pull request"},
		{"9", "comment", `{"body": "x"}`, "there is no pull request #9 at acme/app"},
		{"73", "request-changes", `{"body": "x"}`, "pull request #73 is merged: what it merged is not approved or changed by a review; comment on it instead"},
	} {
		if rep := review(tk, c.pr, c.event, c.body); rep.Refused != c.refused {
			t.Errorf("#%s %s %s: %+v, want refused %q", c.pr, c.event, c.body, rep, c.refused)
		}
	}
	if len(f.reviews) != 0 {
		t.Errorf("reviews that were refused were sent: %v", f.reviews)
	}
	if rep := review(tk, "71", "comment", `{"body": "unprocessable"}`); !strings.HasPrefix(rep.Refused, "GitHub would not take the review of pull request #71: ") || !strings.Contains(rep.Refused, "422") {
		t.Errorf("a review GitHub will not take: %+v", rep)
	}

	// A row on the event: comments go, approvals are denied before anything is read.
	deny := within([]string{"acme/app"}, "github")
	deny.Autonomy = task.Autonomy{
		{Name: "no-approvals", Match: &task.Match{System: "github", Verb: "review-pr", Params: map[string]*ir.Node{"event": ir.FromString("approve")}}, Then: task.Then{Mode: task.ThenDeny}},
		{Then: task.Then{Mode: task.ThenAllow}},
	}
	held := Task{ID: "r2", Workspace: ws, Launch: deny, Credential: tk.Credential}
	f.reviews, f.reads = nil, nil
	if rep := review(held, "71", "approve", ""); !strings.Contains(rep.Refused, "no-approvals") || len(f.reads) != 0 {
		t.Errorf("an approval the autonomy denies: %+v, read %v", rep, f.reads)
	}
	if rep := review(held, "71", "comment", `{"body": "fine"}`); !rep.OK {
		t.Errorf("a comment the autonomy allows: %+v", rep)
	}

	// With no reviewing credential, the review is the task's credential's.
	plain := &Server{Log: io.Discard, Services: Services{GitHubAPI: f.URL}, Ceilings: performs("github")}
	f.reviews = nil
	if rep := plain.answer(tk, frame(t, Request{Op: OpGitHubReviewPR, Body: `{"body": "x"}`, Fields: map[string]string{"repo": "app", "pr": "71", "event": "comment"}})); !rep.OK || len(f.reviews) != 1 || f.reviews[0].Auth != "Bearer tok" {
		t.Errorf("a review with no reviewing credential: %+v, %v", rep, f.reviews)
	}
}

// AN APPROVAL IS OF THE HEAD THE CHECKOUT HAS: the review names the commit the runner put at the
// checkout's mirror/<head>, which GitHub records it against, and an approval is made only where
// that is the pull request's head. Where the head has moved past it, the approval is refused,
// since an approval of an older commit can count for the newer one; a comment is made on the
// checkout's commit, and the answer says the head moved. A head in a fork is in no checkout here.
func TestAnApprovalIsOfTheHeadTheCheckoutHas(t *testing.T) {
	f := newReviewForge(t)
	at := func(id string) func(string) (string, bool) {
		return func(branch string) (string, bool) { return id, branch == "feature" }
	}
	review := func(pr int, event string, recorded func(string) (string, bool)) (string, string) {
		out, refused, err := ReviewGitHubPR(t.Context(), http.DefaultClient, "tok", "review-tok", f.URL, "acme", "app", pr, event, Review{Body: "— viff task `r1`"}, recorded)
		if err != nil {
			t.Fatalf("#%d %s: %v", pr, event, err)
		}
		return out, refused
	}

	if out, refused := review(71, "approve", at("head71")); refused != "" || out != "approved pull request #71 at acme/app at head71 as acme-review[bot]: https://github.com/acme/app/pull/71#pullrequestreview-9" {
		t.Errorf("an approval of the head: %q %q", out, refused)
	}
	if len(f.reviews) != 1 || f.reviews[0].In["commit_id"] != "head71" || f.reviews[0].In["event"] != "APPROVE" {
		t.Errorf("the forge was sent %v", f.reviews)
	}
	f.reviews = nil
	if _, refused := review(71, "approve", at("old71")); refused != "pull request #71's head is head71, and the checkout's is old71: an approval is of the head the task read, so fetch it with git-fetch and read what changed first" {
		t.Errorf("an approval of a head moved on: %q", refused)
	}
	if _, refused := review(72, "approve", at("head72")); refused != "pull request #72's head is in the fork zed/app, not in this checkout: an approval is of a commit the runner gave the task, and it gave it none of this" {
		t.Errorf("a fork's approval: %q", refused)
	}
	if len(f.reviews) != 0 {
		t.Errorf("refused approvals were sent: %v", f.reviews)
	}
	if out, refused := review(71, "comment", at("old71")); refused != "" || out != "commented in a review on pull request #71 at acme/app at old71 (the checkout's head; the pull request's is now head71) as acme-review[bot]: https://github.com/acme/app/pull/71#pullrequestreview-9" {
		t.Errorf("a comment on a head moved on: %q %q", out, refused)
	}
	if len(f.reviews) != 1 || f.reviews[0].In["commit_id"] != "old71" {
		t.Errorf("the forge was sent %v", f.reviews)
	}
}
