package delivery

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// prWritesForge is a GitHub holding acme/app's pull requests: 71 open from feature at head71,
// whose one commit is a person's; 72 from a fork; 73 merged; 74 closed; 75 open from tasked at
// head75, whose commit carries a task's trailers; 76 open with more commits than are listed; and
// issue 5. The repository allows merge
// commits and squashes, not rebases. It records each write it is sent, and the tokens the reads
// were made with. A request for a review from `author` is refused as GitHub refuses one from a
// pull request's author; a merge whose sha is not the head is refused as a moved head is.
type prWritesForge struct {
	*httptest.Server
	reads  []string
	writes []sentReview
}

func newPRWritesForge(t *testing.T) *prWritesForge {
	f := &prWritesForge{}
	repo := `{"full_name": "acme/app", "default_branch": "main"}`
	pr := func(n, state, ref, sha, headRepo string, merged bool) string {
		m := "false"
		if merged {
			m = "true"
		}
		return `{"number": ` + n + `, "state": "` + state + `", "merged": ` + m + `, "html_url": "https://github.com/acme/app/pull/` + n + `", "head": {"ref": "` + ref + `", "sha": "` + sha + `", "repo": ` + headRepo + `}, "base": {"ref": "main", "sha": "base", "repo": ` + repo + `}}`
	}
	heads := map[string]string{"71": "head71", "75": "head75"}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.writes = append(f.writes, sentReview{Auth: r.Header.Get("Authorization"), Path: r.URL.Path, In: in})
			switch {
			case strings.HasSuffix(r.URL.Path, "/requested_reviewers"):
				if who, _ := in["reviewers"].([]any); len(who) == 1 && who[0] == "author" {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"message": "Review cannot be requested from pull request author."}`))
					return
				}
				who, _ := in["reviewers"].([]any)
				login, _ := who[0].(string)
				_ = json.NewEncoder(w).Encode(map[string]any{"html_url": "https://github.com/acme/app/pull/71",
					"requested_reviewers": []map[string]string{{"login": login}}})
			case strings.HasSuffix(r.URL.Path, "/merge"):
				n := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/app/pulls/"), "/merge")
				switch {
				case in["sha"] != heads[n]:
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"message": "Head branch was modified. Review and try the merge again."}`))
				case in["merge_method"] == "rebase":
					w.WriteHeader(http.StatusMethodNotAllowed)
					_, _ = w.Write([]byte(`{"message": "Rebase merges are not allowed on this repository."}`))
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"sha": "merge" + n, "merged": true, "message": "Pull Request successfully merged"})
				}
			}
			return
		}
		f.reads = append(f.reads, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/repos/acme/app":
			_, _ = w.Write([]byte(`{"full_name": "acme/app", "allow_merge_commit": true, "allow_squash_merge": true, "allow_rebase_merge": false}`))
		case "/repos/acme/app/pulls/71":
			_, _ = w.Write([]byte(pr("71", "open", "feature", "head71", repo, false)))
		case "/repos/acme/app/pulls/72":
			_, _ = w.Write([]byte(pr("72", "open", "feature", "head72", `{"full_name": "zed/app"}`, false)))
		case "/repos/acme/app/pulls/73":
			_, _ = w.Write([]byte(pr("73", "closed", "done", "head73", repo, true)))
		case "/repos/acme/app/pulls/74":
			_, _ = w.Write([]byte(pr("74", "closed", "dropped", "head74", repo, false)))
		case "/repos/acme/app/pulls/75":
			_, _ = w.Write([]byte(pr("75", "open", "tasked", "head75", repo, false)))
		case "/repos/acme/app/pulls/76":
			_, _ = w.Write([]byte(strings.Replace(pr("76", "open", "long", "head76", repo, false), `{`, `{"commits": 300, `, 1)))
		case "/repos/acme/app/pulls/76/commits":
			_, _ = w.Write([]byte(`[{"commit": {"message": "a person's work"}}]`))
		case "/repos/acme/app/pulls/71/commits":
			_, _ = w.Write([]byte(`[{"commit": {"message": "a person's work\n\nSigned-off-by: Ana <ana@example.com>"}}]`))
		case "/repos/acme/app/pulls/75/commits":
			_, _ = w.Write([]byte(`[{"commit": {"message": "a person's work"}}, {"commit": {"message": "work\n\nViff-Task: t9\nViff-Principal: user:ana@example.com\n"}}]`))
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

// prWritesTask is a task on a checkout of acme/app at GitHub whose launch is l, and a runner
// whose GitHub is f.
func prWritesTask(f *prWritesForge, l *runner.Launch) (*Server, Task) {
	s := &Server{Log: io.Discard, Services: Services{GitHubAPI: f.URL, GitHubReview: Holds("review-tok")}, Ceilings: performs("github")}
	tk := Task{ID: "t1", Workspace: githubTree("acme/app", "https://github.com/acme/app.git"), Launch: l,
		Credential: func(workspace.Repo) (string, error) { return "tok", nil }, landed: map[string]string{}}
	return s, tk
}

// A TASK ASKS A PERSON TO REVIEW a pull request through the runner, with its own credential, one
// login a call. The step carries the reviewer, so a row decides on whom a request notifies. A
// team, a list, an issue's number, a pull request that is closed or merged, and a reviewer GitHub
// will not ask are refused, the last with GitHub's reason.
func TestATaskRequestsAReviewThroughTheRunner(t *testing.T) {
	f := newPRWritesForge(t)
	s, tk := prWritesTask(f, within([]string{"acme/app"}, "github"))
	request := func(tk Task, pr, reviewer string) Reply {
		return s.answer(tk, frame(t, Request{Op: OpGitHubRequestReview, Fields: map[string]string{"repo": "app", "pr": pr, "reviewer": reviewer}}))
	}

	if rep := request(tk, "71", "@Ana"); !rep.OK || rep.Out != "asked ana to review pull request #71 at acme/app: https://github.com/acme/app/pull/71" {
		t.Fatalf("a request: %+v", rep)
	}
	if len(f.writes) != 1 || f.writes[0].Auth != "Bearer tok" || f.writes[0].Path != "/repos/acme/app/pulls/71/requested_reviewers" {
		t.Fatalf("the forge was sent %v", f.writes)
	}
	if who, _ := f.writes[0].In["reviewers"].([]any); len(who) != 1 || who[0] != "ana" {
		t.Errorf("the reviewers sent: %v", f.writes[0].In)
	}

	f.writes = nil
	for _, c := range []struct{ pr, reviewer, refused string }{
		{"71", "acme/devs", `"acme/devs" is a team: request-review asks a person, by their GitHub login`},
		{"71", "ana, bo", `"ana, bo" is not one GitHub login: request-review asks one reviewer a call`},
		{"71", " ", "a request for a review names its reviewer, a GitHub login"},
		{"5", "ana", "#5 is an issue: a review is requested on a pull request"},
		{"73", "ana", "pull request #73 is merged: a review is requested on an open pull request"},
		{"74", "ana", "pull request #74 is closed: a review is requested on an open pull request"},
	} {
		if rep := request(tk, c.pr, c.reviewer); rep.Refused != c.refused {
			t.Errorf("#%s %q: %+v, want refused %q", c.pr, c.reviewer, rep, c.refused)
		}
	}
	if len(f.writes) != 0 {
		t.Errorf("requests that were refused were sent: %v", f.writes)
	}
	if rep := request(tk, "71", "author"); !strings.HasPrefix(rep.Refused, "GitHub would not ask author to review pull request #71: ") || !strings.Contains(rep.Refused, "author") {
		t.Errorf("a request GitHub will not take: %+v", rep)
	}

	// A row on the reviewer: one person is asked, another is denied before anything is read.
	l := within([]string{"acme/app"}, "github")
	l.Autonomy = task.Autonomy{
		{Name: "not-the-cto", Match: &task.Match{System: "github", Verb: "request-review", Params: map[string]*ir.Node{"reviewer": ir.FromString("cto")}}, Then: task.Then{Mode: task.ThenDeny}},
		{Then: task.Then{Mode: task.ThenAllow}},
	}
	held := Task{ID: "t2", Workspace: tk.Workspace, Launch: l, Credential: tk.Credential}
	f.reads = nil
	if rep := request(held, "71", "CTO"); !strings.Contains(rep.Refused, "not-the-cto") || len(f.reads) != 0 {
		t.Errorf("a request the autonomy denies: %+v, read %v", rep, f.reads)
	}
	if rep := request(held, "71", "ana"); !rep.OK {
		t.Errorf("a request the autonomy allows: %+v", rep)
	}
}

// A TASK MERGES THE COMMIT THE RUNNER GAVE IT: the merge names as its sha the commit the runner
// last put at the checkout's mirror/<head>, or a push of the task's put at the forge since, and
// the step carries the pull request's base as GitHub has it, so a row decides on where a merge
// goes. A head with no such commit, one moved past it, a fork's, a merged or closed pull
// request, a method that is none and a squash of a task's commits are refused before anybody is
// asked; a moved head GitHub finds, and a method the repository does not allow, are refused
// with why.
func TestATaskMergesTheCommitTheRunnerGaveIt(t *testing.T) {
	f := newPRWritesForge(t)
	s, tk := prWritesTask(f, within([]string{"acme/app"}, "github"))
	merge := func(tk Task, pr, method string) Reply {
		return s.answer(tk, frame(t, Request{Op: OpGitHubMergePR, Fields: map[string]string{"repo": "app", "pr": pr, "method": method}}))
	}

	if rep := merge(tk, "71", "merge"); rep.Refused != "the checkout has no commit of feature: a merge is of a commit the runner gave the task, so fetch it with git-fetch and read it first" {
		t.Errorf("a merge with no commit of the head: %+v", rep)
	}
	tk.landed["app refs/heads/feature"] = "old71"
	if rep := merge(tk, "71", "merge"); rep.Refused != "pull request #71's head is head71, and the checkout's is old71: a merge is of the head the task read, so fetch it with git-fetch and read what changed first" {
		t.Errorf("a merge of a head moved on: %+v", rep)
	}
	tk.landed["app refs/heads/feature"] = "head71"
	tk.landed["app refs/heads/tasked"] = "head75"
	tk.landed["app refs/heads/long"] = "head76"
	for _, c := range []struct{ pr, method, refused string }{
		{"71", "fast-forward", `"fast-forward" is no merge method: merge, squash, rebase`},
		{"72", "merge", "pull request #72's head is in the fork zed/app, not in this checkout: a merge is of a commit the runner gave the task, and it gave it none of this"},
		{"73", "merge", "pull request #73 is merged already"},
		{"74", "merge", "pull request #74 is closed: a merge is of an open pull request"},
		{"5", "merge", "#5 is an issue: a merge is of a pull request"},
		{"76", "squash", "pull request #76 has 300 commits and GitHub lists 1 of them, so whether the rest carry a Viff-Task trailer, which a squash may lose, is not known: merge it with `merge`, which keeps the commits"},
		{"75", "squash", "1 commit(s) of pull request #75 carry a Viff-Task trailer, and a squash makes one new commit that may lose them, so what merged might no longer be tied to the task that made it: merge it with `merge`, which keeps the commits"},
	} {
		if rep := merge(tk, c.pr, c.method); rep.Refused != c.refused {
			t.Errorf("#%s %s: %+v, want refused %q", c.pr, c.method, rep, c.refused)
		}
	}
	if len(f.writes) != 0 {
		t.Fatalf("merges that were refused were sent: %v", f.writes)
	}

	if rep := merge(tk, "71", "merge"); !rep.OK || rep.Out != "merged pull request #71 at acme/app into main, by merge of head71: merge71 is GitHub's commit" {
		t.Fatalf("a merge: %+v", rep)
	}
	if len(f.writes) != 1 || f.writes[0].Auth != "Bearer tok" || f.writes[0].Path != "/repos/acme/app/pulls/71/merge" ||
		f.writes[0].In["sha"] != "head71" || f.writes[0].In["merge_method"] != "merge" {
		t.Errorf("the forge was sent %v", f.writes)
	}
	// A squash of a person's commits is the row's to decide, and a merge of a task's commits
	// keeps them.
	if rep := merge(tk, "71", "squash"); !rep.OK {
		t.Errorf("a squash of a person's commits: %+v", rep)
	}
	if rep := merge(tk, "75", "merge"); !rep.OK {
		t.Errorf("a merge of a task's commits: %+v", rep)
	}
	if rep := merge(tk, "71", "rebase"); rep.Refused != "acme/app does not allow a rebase merge; it allows merge, squash" {
		t.Errorf("a method the repository does not allow: %+v", rep)
	}
	if _, refused, err := MergeGitHubPR(context.Background(), http.DefaultClient, "tok", f.URL, "acme", "app", 71, "main", "merge", "x71"); err != nil ||
		!strings.HasPrefix(refused, "pull request #71's head has moved past x71, the commit the checkout has: fetch it with git-fetch and read what changed, then merge (") {
		t.Errorf("a head GitHub finds moved: %q %v", refused, err)
	}

	// A row on the base: merges into main are denied, and the base is GitHub's word.
	l := within([]string{"acme/app"}, "github")
	l.Autonomy = task.Autonomy{
		{Name: "not-into-main", Match: &task.Match{System: "github", Verb: "merge-pr", Params: map[string]*ir.Node{"base": ir.FromString("main")}}, Then: task.Then{Mode: task.ThenDeny}},
		{Then: task.Then{Mode: task.ThenAllow}},
	}
	held := tk
	held.Launch = l
	f.writes = nil
	if rep := merge(held, "71", "merge"); !strings.Contains(rep.Refused, "not-into-main") || len(f.writes) != 0 {
		t.Errorf("a merge into main the autonomy denies: %+v, sent %v", rep, f.writes)
	}

	// A block that names no verb gives no merge, and nothing is read at GitHub for one.
	empty := &runner.Launch{ID: "t1", Prompt: "p", Autonomy: task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}},
		Environment: systems.Environment{Systems: systems.Systems{"github": {{Attributes: map[string]string{"repo": "acme/app"}}}}}}
	held.Launch = empty
	f.reads = nil
	if rep := merge(held, "71", "merge"); !strings.HasPrefix(rep.Refused, "refused: outside the environment: ") || len(f.reads) != 0 {
		t.Errorf("a merge under an empty block: %+v, read %v", rep, f.reads)
	}
	if rep := s.answer(held, frame(t, Request{Op: OpGitHubClosePR, Fields: map[string]string{"repo": "app", "pr": "73"}})); strings.Contains(rep.Refused, "outside the environment") {
		t.Errorf("a close under an empty block: %+v", rep)
	}
}

// A MERGE'S FACTS ARE THE RUNNER'S, and the task's process asks for them before its own decision
// (merge-state), so a row naming `base` or `own` is decided there on what the runner decides it
// on. What no merge could be made of is refused as the merge would be, and a task given no merge
// is told so with nothing read.
func TestAMergesFactsAreTheRunners(t *testing.T) {
	f := newPRWritesForge(t)
	s, tk := prWritesTask(f, within([]string{"acme/app"}, "github"))
	state := func(tk Task, pr, method string) Reply {
		return s.answer(tk, frame(t, Request{Op: OpMergeState, Fields: map[string]string{"repo": "app", "pr": pr, "method": method}}))
	}
	tk.landed["app refs/heads/feature"] = "head71"
	if rep := state(tk, "71", "merge"); !rep.OK || rep.Base != "main" || rep.Commit != "head71" || rep.Own {
		t.Errorf("a merge's facts: %+v", rep)
	}
	if rep := state(tk, "73", "merge"); rep.Refused != "pull request #73 is merged already" {
		t.Errorf("a merged pull request's facts: %+v", rep)
	}
	tk.Launch = &runner.Launch{ID: "t1", Prompt: "p", Environment: systems.Environment{Systems: systems.Systems{"github": {{Attributes: map[string]string{"repo": "acme/app"}}}}}}
	f.reads = nil
	if rep := state(tk, "71", "merge"); !strings.HasPrefix(rep.Refused, "refused: outside the environment: ") || len(f.reads) != 0 {
		t.Errorf("a merge's facts under an empty block: %+v, read %v", rep, f.reads)
	}
	if len(f.writes) != 0 {
		t.Errorf("a merge's facts wrote: %v", f.writes)
	}
}

// WHAT A PUSH LANDED IS THE HEAD A MERGE NAMES until a fetch writes the checkout's record again:
// a task that pushed to its pull request merges what it pushed without fetching it back.
func TestAPushIsTheHeadUntilAFetch(t *testing.T) {
	l := gitLaunch("t1", runner.Repo{Repo: "acme/svc"}, pushing)
	s, tk := opsTask(t, l)
	tree := tk.Workspace.Tree("svc")
	head := commitAs(t, filepath.Join(tk.Workspace.Root, "svc"), "work\n\nViff-Task: t1\n", workspace.RunnerAuthor)
	if rep := s.answer(tk, frame(t, Request{Op: "push", Fields: map[string]string{"repo": "svc", "branch": tk.Workspace.Branch}})); !rep.OK {
		t.Fatalf("a push: %+v", rep)
	}
	key := "svc refs/heads/" + tk.Workspace.Branch
	if tk.landed[key] != head.String() {
		t.Errorf("after a push the runner holds %q of %s, want %s", tk.landed[key], key, head)
	}
	if rep := s.answer(tk, frame(t, Request{Op: "fetch", Fields: map[string]string{"repo": "svc"}})); !rep.OK {
		t.Fatalf("a fetch: %+v", rep)
	}
	if got, ok := tk.landed[key]; ok {
		t.Errorf("after a fetch the runner still holds %s of %s", got, key)
	}
	if got, _ := tree.Recorded(tk.Workspace.Branch); got != head.String() {
		t.Errorf("after a fetch the checkout's record of %s is %q, want %s", tk.Workspace.Branch, got, head)
	}
}

// A YES TO A MERGE IS FOR THE COMMIT ITS QUESTION SHOWED. The question is posed at one head, and
// while it waits the task pushes to the pull request, or fetches what somebody pushed, so the head
// is another commit, at GitHub and in the runner's record alike. The merge then differs from the
// call that was answered in its head: it is refused, GitHub is sent nothing, and the answer is
// kept for the call it was about. At the head it showed, the same yes merges.
func TestAYesToAMergeIsForTheCommitItShowed(t *testing.T) {
	f := newPRWritesForge(t)
	l := within([]string{"acme/app"}, "github")
	l.Autonomy = task.Autonomy{{Name: "ask", Then: task.Then{Mode: task.ThenAsk}}}
	s, tk := prWritesTask(f, l)
	c := &Channel{}
	tk.Answered = c.answered
	posed := func(head string) task.Step {
		return task.NewStep(OpGitHubMergePR, map[string]string{"repo": "github.com/acme/app", "pr": "71", "base": "main", "commit": head, "method": "merge", "own": "false"})
	}
	merge := func(decision string) Reply {
		return s.answer(tk, frame(t, Request{Op: OpGitHubMergePR, Decision: decision, Fields: map[string]string{"repo": "app", "pr": "71", "method": "merge"}}))
	}
	// What the task pushed, or fetched, after the question: head71 is the head now.
	tk.landed["app refs/heads/feature"] = "head71"

	c.Answer("t1~d1", posed("old71"), task.Proceed, "user:ana@example.com")
	if rep := merge("t1~d1"); rep.OK || !strings.Contains(rep.Refused, "the answer to t1~d1 is about another call: this one differs in commit") {
		t.Errorf("a merge of a commit the question did not show: %+v", rep)
	}
	// The act that names no decision is matched by the call, and so by its head too.
	if rep := merge(""); rep.OK || rep.Refused == "" {
		t.Errorf("the same, naming no decision: %+v", rep)
	}
	if len(f.writes) != 0 {
		t.Fatalf("GitHub was sent %v", f.writes)
	}
	if c.Answers() != 1 {
		t.Errorf("%d answers kept, want the one nobody used", c.Answers())
	}

	c.Answer("t1~d2", posed("head71"), task.Proceed, "user:ana@example.com")
	if rep := merge("t1~d2"); !rep.OK {
		t.Errorf("a merge of the commit the question showed: %+v", rep)
	}
	if len(f.writes) != 1 || f.writes[0].In["sha"] != "head71" {
		t.Errorf("GitHub was sent %v", f.writes)
	}
}
