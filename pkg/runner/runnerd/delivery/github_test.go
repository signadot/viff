package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// OpenGitHubPR opens a pull request when none is open from the head, and finds the open one
// rather than opening a second when there is.
func TestOpenGitHubPROpensOnceAndThenFinds(t *testing.T) {
	var open []map[string]any
	var posted map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/repos/example/app/pulls" {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if r.URL.Query().Get("head") != "example:viff/train" || r.URL.Query().Get("state") != "open" {
				t.Errorf("listed with %q — not this head's open pull requests", r.URL.RawQuery)
			}
			json.NewEncoder(w).Encode(open)
		case http.MethodPost:
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				t.Fatal(err)
			}
			open = append(open, map[string]any{"number": 7, "html_url": "https://github.com/example/app" + "/pull/7"})
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(open[0])
		}
	}))
	defer srv.Close()
	spec := GitHubPR{API: srv.URL, Owner: "example", Repo: "app", Head: "viff/train",
		Base: "master", Title: "drift", Body: "the train"}

	out, err := OpenGitHubPR(context.Background(), srv.Client(), "tok", spec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "opened pull request #7") {
		t.Errorf("first push: %q", out)
	}
	if posted["head"] != "viff/train" || posted["base"] != "master" || posted["title"] != "drift" || posted["body"] != "the train" || posted["draft"] != false {
		t.Errorf("opened with %v — not what was asked", posted)
	}
	if auth != "Bearer tok" {
		t.Errorf("authenticated as %q — the credential the push was released", auth)
	}

	posted = nil
	out, err = OpenGitHubPR(context.Background(), srv.Client(), "tok", spec)
	if err != nil {
		t.Fatal(err)
	}
	if posted != nil {
		t.Error("a second pull request was opened from a head that already has one")
	}
	if !strings.Contains(out, "#7") || !strings.Contains(out, "open") {
		t.Errorf("second push: %q", out)
	}
}

// RepoPath reads the owner and name out of a repository url at any forge, and refuses what has
// no forge: a local path has no pull requests and no issues.
func TestRepoPathIsAForgesOrNothing(t *testing.T) {
	for _, url := range []string{"https://github.com/example/app.git", "https://ghe.corp/example/app"} {
		owner, name, err := RepoPath(url)
		if err != nil || owner != "example" || name != "app" {
			t.Fatalf("%s: %s %s %v", url, owner, name, err)
		}
	}
	for _, bad := range []string{".", "/tmp/x.git", "https://github.com/example"} {
		if _, _, err := RepoPath(bad); err == nil {
			t.Errorf("%q resolved to a repository at a forge", bad)
		}
	}
}

// UpdateGitHubPR changes the open pull request from the head, and refuses when there is none: an
// update of nothing is a proposal that was never made.
func TestUpdateGitHubPRChangesTheOpenOneOrRefuses(t *testing.T) {
	var open []map[string]any
	var patched map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/example/app/pulls":
			json.NewEncoder(w).Encode(open)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/example/app/pulls/7":
			if err := json.NewDecoder(r.Body).Decode(&patched); err != nil {
				t.Fatal(err)
			}
			json.NewEncoder(w).Encode(map[string]any{"number": 7, "html_url": "https://github.com/example/app/pull/7"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	spec := GitHubPR{API: srv.URL, Owner: "example", Repo: "app", Head: "viff/train", Title: "retitled"}
	if _, err := UpdateGitHubPR(context.Background(), srv.Client(), "tok", spec); err == nil || !strings.Contains(err.Error(), "no pull request is open") {
		t.Fatalf("updating with none open: %v", err)
	}
	open = append(open, map[string]any{"number": 7, "html_url": "https://github.com/example/app/pull/7"})
	out, err := UpdateGitHubPR(context.Background(), srv.Client(), "tok", spec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "updated pull request #7") {
		t.Errorf("update: %q", out)
	}
	// Only what was given is changed: a title, and neither a body nor a base.
	if patched["title"] != "retitled" || len(patched) != 1 {
		t.Errorf("patched %v, want the title alone", patched)
	}
}

// A TASK READS THE FORGE'S PULL REQUESTS through the runner, with the runner's token: a list that
// pages, and stops at its most and says so; one pull request with its reviews; and the refusals —
// a number that is not one, a pull request that is not there, a read the autonomy denies, and a
// runner with no github system. The forge is a test server answering as GitHub does, which is
// whole repositories on every listing item, so the page size is checked against the answer's.
func TestATaskReadsPullRequestsThroughTheRunner(t *testing.T) {
	var open int // how many pull requests are open; set per case
	var pages []string
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer the-runners-own" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		pull := func(n int) map[string]any {
			return map[string]any{
				"number": n, "title": fmt.Sprintf("change %d", n), "state": "open", "draft": n == 2,
				"user": map[string]any{"login": "ana"}, "base": map[string]any{"ref": "main", "sha": "b0b0", "repo": map[string]any{"full_name": "acme/app"}},
				"head":       map[string]any{"ref": fmt.Sprintf("f%d", n), "label": fmt.Sprintf("acme:f%d", n), "repo": map[string]any{"full_name": "acme/app"}},
				"created_at": "2026-10-20T09:00:00Z", "updated_at": "2026-10-22T09:00:00Z",
				"html_url": fmt.Sprintf("https://github.com/acme/app/pull/%d", n), "body": "why\nand how",
				"requested_reviewers": []map[string]any{{"login": "zed"}},
				"requested_teams":     []map[string]any{{"slug": "platform"}},
			}
		}
		switch path := r.URL.Path; {
		case path == "/repos/acme/app/pulls":
			pages = append(pages, r.URL.Query().Get("page"))
			if r.URL.Query().Get("state") != "open" {
				t.Errorf("listed with state %q", r.URL.Query().Get("state"))
			}
			per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			out := []map[string]any{}
			for n := (page-1)*per + 1; n <= min(page*per, open); n++ {
				out = append(out, pull(n))
			}
			_ = json.NewEncoder(w).Encode(out)
		case path == "/repos/acme/app/pulls/7":
			_ = json.NewEncoder(w).Encode(pull(7))
		case path == "/repos/acme/app/git/ref/heads/main", path == "/repos/acme/app/git/ref/heads/f7":
			// Both branches are on GitHub, so a fetch would bring them.
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": strings.TrimPrefix(path, "/repos/acme/app/git/"), "object": map[string]any{"type": "commit", "sha": "b0b0"}})
		case path == "/graphql":
			_, _ = w.Write([]byte(`{"data": {"repository": {"pullRequest": {"closingIssuesReferences": {"totalCount": 0, "pageInfo": {"hasNextPage": false}, "nodes": []}}}}}`))
		case path == "/repos/acme/app/pulls/7/reviews":
			if r.URL.Query().Get("page") != "1" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"id": 3, "user": {"login": "bo"}, "state": "CHANGES_REQUESTED", "submitted_at": "2026-10-21T10:00:00Z", "body": "one thing\nand another"},
				{"id": 4, "user": {"login": "zed"}, "state": "COMMENTED", "submitted_at": "2026-10-21T11:00:00Z", "body": ""}]`))
		case path == "/repos/acme/app/pulls/7/reviews/5":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 5, "user": map[string]any{"login": "bo"}, "state": "CHANGES_REQUESTED",
				"submitted_at": "2026-10-21T10:00:00Z", "body": strings.Repeat("r", 20<<10), "pull_request_url": "https://api.github.com/repos/acme/app/pulls/7"})
		case path == "/repos/acme/app/issues/comments/800":
			_, _ = w.Write([]byte(`{"id": 800, "user": {"login": "bo"}, "created_at": "2026-10-21T09:00:00Z", "body": "is this the\nright base?",
				"issue_url": "https://api.github.com/repos/acme/app/issues/7"}`))
		case path == "/repos/acme/app/pulls/comments/900":
			_, _ = w.Write([]byte(`{"id": 900, "user": {"login": "bo"}, "created_at": "2026-10-21T10:00:00Z", "body": "rename this", "path": "a/b.go", "line": 12,
				"pull_request_url": "https://api.github.com/repos/acme/app/pulls/7"}`))
		case path == "/repos/acme/app/pulls/comments/950":
			_, _ = w.Write([]byte(`{"id": 950, "user": {"login": "bo"}, "created_at": "t", "body": "elsewhere", "path": "c.go", "line": 1,
				"pull_request_url": "https://api.github.com/repos/acme/app/pulls/72"}`))
		case path == "/repos/acme/app/issues/7/comments":
			if r.URL.Query().Get("page") != "1" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"id": 800, "user": {"login": "bo"}, "created_at": "2026-10-21T09:00:00Z", "body": "is this the\nright base?"}]`))
		case path == "/repos/acme/app/pulls/7/comments":
			if r.URL.Query().Get("page") != "1" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"id": 900, "user": {"login": "bo"}, "created_at": "2026-10-21T10:00:00Z", "body": "rename this", "path": "a/b.go", "line": 12},
				{"id": 902, "user": {"login": "ana"}, "created_at": "2026-10-21T12:00:00Z", "body": "done", "path": "a/b.go", "line": 12, "in_reply_to_id": 900},
				{"id": 903, "user": {"login": "zed"}, "created_at": "2026-10-21T13:00:00Z", "body": "and this", "path": "a/old.go", "line": null, "original_line": 40}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message": "Not Found"}`))
		}
	}))
	defer forge.Close()

	ws := githubTree("acme/app", "https://github.com/acme/app.git")
	s := &Server{Log: io.Discard, Services: Services{GitHubAPI: forge.URL}, Ceilings: performs("github")}
	tk := Task{ID: "r1", Workspace: ws, Launch: within([]string{"acme/app"}, "github"), Credential: func(workspace.Repo) (string, error) { return "the-runners-own", nil }}
	ask := func(req Request) Reply { return s.answer(tk, frame(t, req)) }

	t.Run("a list that pages", func(t *testing.T) {
		open, pages = 60, nil
		rep := ask(Request{Op: OpGitHubListPRs, Fields: map[string]string{"repo": "app"}})
		lines := strings.Split(rep.Out, "\n")
		if !rep.OK || len(lines) != 61 || lines[0] != "acme/app: 60 open pull request(s), most recently changed first" {
			t.Fatalf("reply: %+v", rep)
		}
		if lines[2] != "#2 change 2 — by ana, draft, main <- f2, updated 2026-10-22T09:00:00Z; review requested from zed, teams platform" {
			t.Errorf("a line: %q", lines[2])
		}
		if fmt.Sprint(pages) != "[1 2]" {
			t.Errorf("pages asked: %v", pages)
		}
	})
	t.Run("a list cut at its most says so", func(t *testing.T) {
		open, pages = prsMost+30, nil
		rep := ask(Request{Op: OpGitHubListPRs, Fields: map[string]string{"repo": "app"}})
		if !rep.OK || !strings.HasPrefix(rep.Out, fmt.Sprintf("acme/app: %d open pull request(s), most recently changed first; the first %d, and more may be open", prsMost, prsMost)) {
			t.Fatalf("reply: %.200s", rep.Out)
		}
		if len(pages) != prsMost/prsPerPage {
			t.Errorf("asked %d pages, want %d: the read stops at its most", len(pages), prsMost/prsPerPage)
		}
	})
	t.Run("one pull request with its reviews and its comments", func(t *testing.T) {
		rep := ask(Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": "7"}})
		want := "#7 change 7 (open) https://github.com/acme/app/pull/7\n" +
			"by ana, main at b0b0 <- f7; created 2026-10-20T09:00:00Z, updated 2026-10-22T09:00:00Z\n" +
			"review requested from zed, teams platform\n" +
			"GitHub lists no issue this merge closes\n" +
			"0 file(s) changed, +0 -0: part: files; 0 commit(s): part: commits\n" +
			"the checkout is behind the pull request: the runner gave this checkout no mirror/main (the pull request's base); " +
			"the runner gave this checkout no mirror/f7 (the pull request's head). This task cannot bring them: its environment gives no git.fetch\n" +
			"2 review(s), oldest first\n" +
			"2026-10-21T10:00:00Z bo CHANGES_REQUESTED (review 3): one thing\n    and another\n" +
			"2026-10-21T11:00:00Z zed COMMENTED (review 4)\n" +
			"The description, as its author wrote it:\n    why\n    and how\n" +
			"1 comment(s) on the conversation, oldest first\n" +
			"2026-10-21T09:00:00Z bo (comment 800): is this the\n    right base?\n" +
			"3 comment(s) on the diff, oldest first; part: threads reads them grouped by thread, with whether each is resolved\n" +
			"2026-10-21T10:00:00Z bo (comment 900, on a/b.go:12): rename this\n" +
			"2026-10-21T12:00:00Z ana (comment 902, on a/b.go:12, in reply to 900): done\n" +
			"2026-10-21T13:00:00Z zed (comment 903, on a/old.go, outdated: line 40 when it was made): and this"
		if !rep.OK || rep.Out != want {
			t.Fatalf("reply: %+v\nwant:\n%s", rep, want)
		}
	})
	read := func(fields map[string]string) Reply {
		fields["repo"], fields["pr"] = "app", "7"
		return ask(Request{Op: OpGitHubReadPR, Fields: fields})
	}
	t.Run("TestAPullRequestReadsACommentOfEitherKindByItsId", func(t *testing.T) {
		for comment, want := range map[string]string{
			"800": "#7 change 7 (open) https://github.com/acme/app/pull/7\n" +
				"comment 800 by bo, 2026-10-21T09:00:00Z, as its author wrote it:\n    is this the\n    right base?",
			"900": "#7 change 7 (open) https://github.com/acme/app/pull/7\n" +
				"comment 900 by bo, 2026-10-21T10:00:00Z, on a/b.go:12, as its author wrote it:\n    rename this",
		} {
			if rep := read(map[string]string{"comment": comment}); !rep.OK || rep.Out != want {
				t.Errorf("comment %s: %+v\nwant:\n%s", comment, rep, want)
			}
		}
		for comment, refused := range map[string]string{
			"950": "comment 950 is on pull request #72, not #7",
			"999": "there is no comment 999 at acme/app",
		} {
			if rep := read(map[string]string{"comment": comment}); rep.Refused != refused {
				t.Errorf("comment %s: %+v, want refused %q", comment, rep, refused)
			}
		}
	})
	t.Run("TestAReviewIsReadWholeByItsIdOnItsPullRequest", func(t *testing.T) {
		rep := read(map[string]string{"review": "5"})
		if !rep.OK || !strings.HasPrefix(rep.Out, "#7 change 7 (open) https://github.com/acme/app/pull/7\nreview 5 by bo, 2026-10-21T10:00:00Z, CHANGES_REQUESTED, as its author wrote it:\n    rrr") ||
			strings.Count(rep.Out, "r") < 20<<10 {
			t.Errorf("review 5: %.200q", rep.Out)
		}
		if rep := read(map[string]string{"review": "6"}); rep.Refused != "no review 6 on pull request #7" {
			t.Errorf("a review that is not there: %+v", rep)
		}
		// Under a budget it does not fit, it is read on by offset.
		small := tk
		small.ResultBudget = 8 << 10
		rep = s.answer(small, frame(t, Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": "7", "review": "5"}}))
		head, _, _ := strings.Cut(rep.Out, "\n    ")
		_, next, ok := strings.Cut(head, "; the rest with offset: ")
		if !rep.OK || len(rep.Out) > 8<<10 || !ok {
			t.Fatalf("review 5 in 8 KiB: %d bytes, %.200q", len(rep.Out), rep.Out)
		}
		rep = s.answer(small, frame(t, Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": "7", "review": "5", "offset": next}}))
		if !rep.OK || !strings.Contains(rep.Out, "as its author wrote it, bytes "+next+"-") {
			t.Errorf("review 5 from %s: %.200q", next, rep.Out)
		}
		if rep := read(map[string]string{"review": "5", "comment": "800"}); rep.Refused != "a read is of one thing: give `comment` or `review`, not both" {
			t.Errorf("a review and a comment: %+v", rep)
		}
	})
	for _, tc := range []struct {
		name, pr, refused string
	}{
		{"a number that is not one", "seven", `"seven" is not a pull request number`},
		{"a pull request that is not there", "9", "there is no pull request #9 at acme/app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rep := ask(Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": tc.pr}}); rep.Refused != tc.refused {
				t.Errorf("reply: %+v, want refused %q", rep, tc.refused)
			}
		})
	}
	t.Run("a read the autonomy denies", func(t *testing.T) {
		l := within([]string{"acme/app"}, "github")
		l.Autonomy = task.Autonomy{{Name: "no-reads", Match: &task.Match{System: "github", Verb: "read-pr"}, Then: task.Then{Mode: task.ThenDeny}}, {Then: task.Then{Mode: task.ThenAllow}}}
		denied := Task{ID: "r2", Workspace: ws, Launch: l, Credential: tk.Credential}
		if rep := s.answer(denied, frame(t, Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": "7"}})); !strings.Contains(rep.Refused, "no-reads") {
			t.Errorf("reply: %+v, want the deny row named", rep)
		}
		if rep := s.answer(denied, frame(t, Request{Op: OpGitHubListPRs, Fields: map[string]string{"repo": "app"}})); !rep.OK {
			t.Errorf("a list the row does not name: %+v", rep)
		}
	})
	t.Run("a ceiling that gives only create-pr", func(t *testing.T) {
		writes := &Server{Log: io.Discard, Services: s.Services, Ceilings: map[string]systems.Ceiling{"github": {{Verbs: map[string][]systems.Shape{"create-pr": {{}}}}}}}
		if rep := writes.answer(tk, frame(t, Request{Op: OpGitHubListPRs, Fields: map[string]string{"repo": "app"}})); !strings.Contains(rep.Refused, "ceiling") {
			t.Errorf("reply: %+v, want the ceiling's refusal", rep)
		}
	})
	t.Run("a runner with no github system", func(t *testing.T) {
		none := &Server{Log: io.Discard, Services: s.Services, Ceilings: performs("github-issue")}
		if rep := none.answer(tk, frame(t, Request{Op: OpGitHubListPRs, Fields: map[string]string{"repo": "app"}})); !strings.Contains(rep.Refused, "it has no `github` system") {
			t.Errorf("reply: %+v", rep)
		}
	})
}

// A DRAFT IS ASKED FOR AS ONE: GitHub opens the pull request as a draft, and the answer says so.
func TestOpenGitHubPROpensADraft(t *testing.T) {
	var posted map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte("[]"))
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"number": 9, "html_url": "https://github.com/example/app/pull/9"}`))
	}))
	defer srv.Close()
	out, err := OpenGitHubPR(context.Background(), srv.Client(), "tok", GitHubPR{API: srv.URL, Owner: "example",
		Repo: "app", Head: "viff/sso", Base: "master", Title: "sso", Draft: true})
	if err != nil {
		t.Fatal(err)
	}
	if posted["draft"] != true {
		t.Errorf("opened with %v, want draft: true", posted)
	}
	if !strings.Contains(out, "opened draft pull request #9") {
		t.Errorf("said %q", out)
	}
}

// A PULL REQUEST'S CHECKS ARE READ WITH IT: failing and unfinished by name and link, passing and
// skipped counted, check runs and commit statuses alike.
func TestReadGitHubPRSaysItsHeadsChecks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/app/pulls/9":
			w.Write([]byte(`{"number": 9, "title": "sso", "state": "open", "draft": true, "html_url": "u",
				"user": {"login": "ana"}, "base": {"ref": "master"}, "head": {"ref": "viff/deliver/sso", "sha": "abcdef1234567"}}`))
		case "/repos/acme/app/pulls/9/reviews", "/repos/acme/app/issues/9/comments", "/repos/acme/app/pulls/9/comments":
			w.Write([]byte(`[]`))
		case "/repos/acme/app/commits/abcdef1234567/check-runs":
			w.Write([]byte(`{"check_runs": [
				{"name": "Control Backend CI", "status": "completed", "conclusion": "failure", "html_url": "https://ci/1"},
				{"name": "Control Frontend CI", "status": "in_progress", "html_url": "https://ci/2"},
				{"name": "Detect Changes", "status": "completed", "conclusion": "success"},
				{"name": "IaC", "status": "completed", "conclusion": "skipped"}]}`))
		case "/repos/acme/app/commits/abcdef1234567/status":
			w.Write([]byte(`{"statuses": [{"context": "sandbox", "state": "success"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	out, _, err := ReadGitHubPR(context.Background(), srv.Client(), "tok", srv.URL, "acme", "app", 9, readArgs{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"checks on abcdef123: 1 failing, 1 not done, 2 passing, 1 skipped",
		"failing: Control Backend CI (failure) https://ci/1",
		"not done: Control Frontend CI (in_progress) https://ci/2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the read does not say %q:\n%s", want, out)
		}
	}
}

// A TASK COMMENTS ON A PULL REQUEST through the runner, on its conversation and in an inline
// comment's thread, with the runner's token. The forge is a test server answering as GitHub
// does: pull request 71 with review comments 900 (a thread's first) and 902 (a reply in it), a
// review comment 950 on pull request 72, issue 5, and conversation comment 800. Each refusal
// names what the number or the id is, and where it names a verb, which.
func TestATaskCommentsOnAPullRequestThroughTheRunner(t *testing.T) {
	type posted struct{ path, body string }
	var posts []posted
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer the-runners-own" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		notFound := func() {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message": "Not Found"}`))
		}
		review := func(id, inReplyTo int64, pr int) {
			c := map[string]any{"id": id, "pull_request_url": fmt.Sprintf("https://api.github.com/repos/acme/app/pulls/%d", pr),
				"html_url": fmt.Sprintf("https://github.com/acme/app/pull/%d#discussion_r%d", pr, id)}
			if inReplyTo != 0 {
				c["in_reply_to_id"] = inReplyTo
			}
			_ = json.NewEncoder(w).Encode(c)
		}
		if r.Method == http.MethodPost {
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			posts = append(posts, posted{r.URL.Path, in["body"]})
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"html_url": "https://github.com/acme/app/posted"})
			return
		}
		switch r.URL.Path {
		case "/repos/acme/app/pulls/71":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 71, "state": "closed", "merged": true})
		case "/repos/acme/app/issues/5":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 5})
		case "/repos/acme/app/pulls/comments/900":
			review(900, 0, 71)
		case "/repos/acme/app/pulls/comments/902":
			review(902, 900, 71)
		case "/repos/acme/app/pulls/comments/950":
			review(950, 0, 72)
		case "/repos/acme/app/issues/comments/800":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 800})
		default:
			notFound()
		}
	}))
	defer forge.Close()

	ws := githubTree("acme/app", "https://github.com/acme/app.git")
	s := &Server{Log: io.Discard, Services: Services{GitHubAPI: forge.URL}, Ceilings: performs("github")}
	tk := Task{ID: "c1", Workspace: ws, Launch: within([]string{"acme/app"}, "github"), Credential: func(workspace.Repo) (string, error) { return "the-runners-own", nil }}
	ask := func(req Request) Reply { return s.answer(tk, frame(t, req)) }

	t.Run("a comment on a pull request's conversation, merged or not", func(t *testing.T) {
		posts = nil
		rep := ask(Request{Op: OpGitHubCommentPR, Body: "fixed in abc123", Fields: map[string]string{"repo": "app", "pr": "71"}})
		if !rep.OK || rep.Out != "commented on pull request #71 at acme/app: https://github.com/acme/app/posted" {
			t.Fatalf("reply: %+v", rep)
		}
		if len(posts) != 1 || posts[0] != (posted{"/repos/acme/app/issues/71/comments", "fixed in abc123"}) {
			t.Errorf("posted %v", posts)
		}
	})
	t.Run("a reply in a thread", func(t *testing.T) {
		posts = nil
		rep := ask(Request{Op: OpGitHubReplyComment, Body: "renamed", Fields: map[string]string{"repo": "app", "pr": "71", "comment": "900"}})
		if !rep.OK || rep.Out != "replied in the thread of comment 900 on pull request #71 at acme/app: https://github.com/acme/app/posted" {
			t.Fatalf("reply: %+v", rep)
		}
		if len(posts) != 1 || posts[0] != (posted{"/repos/acme/app/pulls/71/comments/900/replies", "renamed"}) {
			t.Errorf("posted %v", posts)
		}
	})
	t.Run("a reply to a reply lands on the thread's first comment", func(t *testing.T) {
		posts = nil
		rep := ask(Request{Op: OpGitHubReplyComment, Body: "done", Fields: map[string]string{"repo": "app", "pr": "71", "comment": "902"}})
		if !rep.OK || rep.Out != "replied in the thread of comment 900 (902 is a reply in it) on pull request #71 at acme/app: https://github.com/acme/app/posted" {
			t.Fatalf("reply: %+v", rep)
		}
		if len(posts) != 1 || posts[0].path != "/repos/acme/app/pulls/71/comments/900/replies" {
			t.Errorf("posted %v", posts)
		}
	})
	for _, tc := range []struct {
		name    string
		req     Request
		refused string
	}{
		{"an issue's number to comment-pr", Request{Op: OpGitHubCommentPR, Body: "x", Fields: map[string]string{"pr": "5"}}, "#5 is an issue: comment on it with github-issue-comment"},
		{"a number that is nothing", Request{Op: OpGitHubCommentPR, Body: "x", Fields: map[string]string{"pr": "6"}}, "there is no pull request #6 at acme/app"},
		{"a pr that is not a number", Request{Op: OpGitHubCommentPR, Body: "x", Fields: map[string]string{"pr": "seven"}}, `"seven" is not a pull request number`},
		{"a conversation comment to reply-comment", Request{Op: OpGitHubReplyComment, Body: "x", Fields: map[string]string{"pr": "71", "comment": "800"}},
			"comment 800 is on a conversation, not in a review thread, and has no thread to reply in: comment on the pull request with github-comment-pr"},
		{"an id that is no comment", Request{Op: OpGitHubReplyComment, Body: "x", Fields: map[string]string{"pr": "71", "comment": "801"}}, "no comment 801 at acme/app"},
		{"a comment on another pull request", Request{Op: OpGitHubReplyComment, Body: "x", Fields: map[string]string{"pr": "71", "comment": "950"}}, "comment 950 is on pull request #72, not #71"},
		{"a comment id that is not a number", Request{Op: OpGitHubReplyComment, Body: "x", Fields: map[string]string{"pr": "71", "comment": "abc"}}, `"abc" is not a comment id`},
		{"an empty body", Request{Op: OpGitHubCommentPR, Body: " ", Fields: map[string]string{"pr": "71"}}, "a comment needs a body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posts = nil
			tc.req.Fields["repo"] = "app"
			if rep := ask(tc.req); rep.Refused != tc.refused {
				t.Errorf("reply: %+v, want refused %q", rep, tc.refused)
			}
			if len(posts) != 0 {
				t.Errorf("a refusal posted %v", posts)
			}
		})
	}
	t.Run("a row pinning the task to one pull request", func(t *testing.T) {
		l := within([]string{"acme/app"}, "github")
		var only71 task.Row
		if err := only71.FromTony([]byte(`{match: {system: github, verb: reply-comment, pr: 71}, then: allow}`)); err != nil {
			t.Fatal(err)
		}
		l.Autonomy = task.Autonomy{only71, {Name: "nothing-else", Then: task.Then{Mode: task.ThenDeny}}}
		pin := Task{ID: "c2", Workspace: ws, Launch: l, Credential: tk.Credential}
		if rep := s.answer(pin, frame(t, Request{Op: OpGitHubReplyComment, Body: "ok", Fields: map[string]string{"repo": "app", "pr": "71", "comment": "900"}})); !rep.OK {
			t.Errorf("a reply on 71: %+v", rep)
		}
		if rep := s.answer(pin, frame(t, Request{Op: OpGitHubReplyComment, Body: "ok", Fields: map[string]string{"repo": "app", "pr": "72", "comment": "950"}})); !strings.Contains(rep.Refused, "nothing-else") {
			t.Errorf("a reply on 72: %+v, want the deny row named", rep)
		}
	})
	t.Run("a ceiling that lists verbs without them", func(t *testing.T) {
		reads := &Server{Log: io.Discard, Services: s.Services, Ceilings: map[string]systems.Ceiling{"github": {{Verbs: map[string][]systems.Shape{"read-pr": {{}}}}}}}
		if rep := reads.answer(tk, frame(t, Request{Op: OpGitHubCommentPR, Body: "x", Fields: map[string]string{"repo": "app", "pr": "71"}})); !strings.Contains(rep.Refused, "ceiling") {
			t.Errorf("reply: %+v, want the ceiling's refusal", rep)
		}
	})
	t.Run("a runner with no github system", func(t *testing.T) {
		none := &Server{Log: io.Discard, Services: s.Services, Ceilings: performs("github-issue")}
		if rep := none.answer(tk, frame(t, Request{Op: OpGitHubCommentPR, Body: "x", Fields: map[string]string{"repo": "app", "pr": "71"}})); !strings.Contains(rep.Refused, "it has no `github` system") {
			t.Errorf("reply: %+v", rep)
		}
	})
}

// prForge is a forge holding pull request 7 of acme/app, its description desc, its reviews, its
// comments on its conversation and on its diff as many as each says, with bodies of each's size,
// and checks failing on its head; n counts the requests it was sent.
func prForge(t *testing.T, desc string, reviews, conversation, inline, size, failing int, body func(size int) string, n *int) *httptest.Server {
	many := func(r *http.Request, total int, each func(i int) map[string]any) []map[string]any {
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		out := []map[string]any{}
		for i := (page - 1) * per; per > 0 && page > 0 && i < min(page*per, total); i++ {
			out = append(out, each(i))
		}
		return out
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*n++
		var out any
		switch r.URL.Path {
		case "/repos/acme/app/pulls/7":
			out = map[string]any{"number": 7, "title": "big", "state": "open", "body": desc, "comments": conversation, "review_comments": inline,
				"head": map[string]any{"ref": "f", "sha": "abcdef1234567"}, "base": map[string]any{"ref": "main"}}
		case "/repos/acme/app/pulls/7/reviews":
			out = many(r, reviews, func(i int) map[string]any {
				return map[string]any{"id": 100 + i, "user": map[string]any{"login": "bo"}, "state": "COMMENTED", "submitted_at": fmt.Sprintf("r%02d", i), "body": body(size)}
			})
		case "/repos/acme/app/issues/7/comments":
			out = many(r, conversation, func(i int) map[string]any {
				return map[string]any{"id": 1000 + i, "user": map[string]any{"login": "bo"}, "created_at": "t", "body": body(size)}
			})
		case "/repos/acme/app/pulls/7/comments":
			out = many(r, inline, func(i int) map[string]any {
				return map[string]any{"id": 2000 + i, "user": map[string]any{"login": "bo"}, "created_at": "t", "body": body(size), "path": "a.go", "line": i + 1}
			})
		case "/repos/acme/app/commits/abcdef1234567/check-runs":
			runs := []map[string]any{}
			for i := range failing {
				runs = append(runs, map[string]any{"name": fmt.Sprintf("job %d", i), "status": "completed", "conclusion": "failure", "html_url": "https://ci/" + strings.Repeat("u", 100)})
			}
			out = map[string]any{"check_runs": runs}
		case "/repos/acme/app/commits/abcdef1234567/status":
			out = map[string]any{"statuses": []any{}}
		case "/repos/acme/app/pulls/7/files", "/repos/acme/app/pulls/7/commits":
			out = []any{}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A PULL REQUEST'S OVERVIEW HOLDS ITS REVIEWS, CHECKS AND INLINE COMMENTS UNDER THE RULE at its
// worst: more of each than a read holds, each body past its share by itself and mostly newlines,
// which indenting grows. Nothing is cut in place: each review and comment not held is named with
// the call that reads it whole, the description with its part, the checks as they were, and the
// whole is within the budget.
func TestAPullRequestsOverviewKeepsReviewsChecksAndInlineCommentsUnderTheRule(t *testing.T) {
	// Each body is 16 KiB as written and 40 KiB as the read carries it.
	long := func(int) string { return strings.Repeat("x\n", 8<<10) }
	var n int
	forge := prForge(t, strings.Repeat("d\n", 24<<10), 40, 40, 40, 0, 80, long, &n)
	out, refused, err := ReadGitHubPR(t.Context(), forge.Client(), "tok", forge.URL, "acme", "app", 7, readArgs{budget: 128 << 10})
	if err != nil || refused != "" {
		t.Fatal(err, refused)
	}
	if len(out) > 128<<10 {
		t.Errorf("a read of %d bytes, over its budget of 128 KiB", len(out))
	}
	for _, want := range []string{
		"\n40 review(s), oldest first: the newest ",
		"\n  failing: job 0 ", "\n  and 30 more, failing or not done, not named here",
		"\nThe description: left out, 49152 bytes; read it with part: description",
		"\n40 comment(s) on the conversation, oldest first: the newest ",
		"\n40 comment(s) on the diff, oldest first; part: threads reads them grouped by thread, with whether each is resolved: the newest ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the read lacks %q", want)
		}
	}
	for i := range 40 {
		for _, alt := range [][2]string{
			{fmt.Sprintf("(review %d): x", 100+i), fmt.Sprintf("read it whole with review: %d\n", 100+i)},
			{fmt.Sprintf("(comment %d): x", 1000+i), fmt.Sprintf("read it whole with comment: %d\n", 1000+i)},
			{fmt.Sprintf("(comment %d, on a.go:%d): x", 2000+i, i+1), fmt.Sprintf("read it whole with comment: %d\n", 2000+i)},
		} {
			if !strings.Contains(out, alt[0]) && !strings.Contains(out+"\n", alt[1]) {
				t.Errorf("neither held nor named: %q", alt[0])
			}
		}
	}
	// The failing checks are named by name, the first checksNamed of them: job 0, job 1, job 10…
	if strings.Contains(out, "cut here") || strings.Count(out, "\n  failing: job ") != checksNamed || strings.Contains(out, "failing: job 9 ") {
		t.Errorf("the read cuts in place, or names a check past those it names")
	}
}

// EVERY REVIEW AND EVERY COMMENT ON THE DIFF A PULL REQUEST'S READ LEAVES OUT IS REACHED BY A
// CALL A RESULT NAMES, whatever the budget: Daniel's PR #8 (13 reviews) and #11 (10 comments on
// the diff) at 8 KiB, where the overview counted some as `not named here` and nothing read them.
// The walk starts at the overview and follows only the `part:` and `after:` the results name,
// with a limit and without, until each part says it is at its last; it must see every id.
func TestEveryReviewAndDiffCommentIsReachedByTheCallsTheResultsName(t *testing.T) {
	var n int
	forge := prForge(t, "why", 140, 3, 130, 1500, 0, func(size int) string { return strings.Repeat("w", size) }, &n)
	ids := regexp.MustCompile(`\((review|comment) (\d+)`)
	inOrder := regexp.MustCompile(`read them all in order with part: ([a-z-]+)`)
	readOn := regexp.MustCompile(`read on with part: ([a-z-]+), after: (\d+)`)
	for _, limit := range []int{0, 7} {
		seen := map[string]bool{}
		read := func(a readArgs) string {
			a.budget, a.limit = 8<<10, limit
			if a.part == "" {
				a.limit = 0
			}
			out, refused, err := ReadGitHubPR(t.Context(), forge.Client(), "tok", forge.URL, "acme", "app", 7, a)
			if err != nil || refused != "" {
				t.Fatalf("%+v: %v %s", a, err, refused)
			}
			if len(out) > 8<<10 {
				t.Errorf("%+v: %d bytes, over 8 KiB", a, len(out))
			}
			for _, m := range ids.FindAllStringSubmatch(out, -1) {
				seen[m[2]] = true
			}
			return out
		}
		overview := read(readArgs{})
		parts := map[string]bool{}
		for _, m := range inOrder.FindAllStringSubmatch(overview, -1) {
			parts[m[1]] = true
		}
		for p := range parts {
			out := read(readArgs{part: p})
			for range 200 {
				m := readOn.FindStringSubmatch(out)
				if m == nil {
					break
				}
				out = read(readArgs{part: m[1], after: m[2]})
			}
			if !strings.Contains(out, "that is the last of them") {
				t.Errorf("limit %d: part %s ends with no way on: %s", limit, p, out[max(0, len(out)-300):])
			}
		}
		for i := range 140 {
			if !seen[strconv.Itoa(100+i)] {
				t.Errorf("limit %d: review %d is reached by no call a result names", limit, 100+i)
			}
		}
		for i := range 130 {
			if !seen[strconv.Itoa(2000+i)] {
				t.Errorf("limit %d: comment %d on the diff is reached by no call a result names", limit, 2000+i)
			}
		}
	}
	for p, want := range map[string]string{
		"reviews":       "no review 99999 among the reviews of pull request #7; read them from the first with part: reviews",
		"diff-comments": "no comment 99999 among the comments on the diff of pull request #7, nor any made after it; read them from the first with part: diff-comments",
	} {
		if _, refused, err := ReadGitHubPR(t.Context(), forge.Client(), "tok", forge.URL, "acme", "app", 7, readArgs{part: p, after: "99999", budget: 8 << 10}); err != nil || refused != want {
			t.Errorf("part %s after an id not in it: %v %q", p, err, refused)
		}
	}
}

// THE SAME READ IS COMPOSED TO EACH DOER'S BUDGET: what codex keeps holds fewer comments whole and
// names the rest, what the viff agent keeps holds them all, and a task that names no budget is
// composed to the viff agent's.
func TestTheSameReadIsComposedToEachDoersBudget(t *testing.T) {
	var n int
	forge := prForge(t, "why", 0, 20, 0, 5<<10, 0, func(size int) string { return strings.Repeat("c", size) }, &n)
	ws := githubTree("acme/app", "https://github.com/acme/app.git")
	s := &Server{Log: io.Discard, Services: Services{GitHubAPI: forge.URL}, Ceilings: performs("github")}
	read := func(budget int) string {
		tk := Task{ID: "b1", Workspace: ws, Launch: within([]string{"acme/app"}, "github"), ResultBudget: budget,
			Credential: func(workspace.Repo) (string, error) { return "tok", nil }}
		rep := s.answer(tk, frame(t, Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": "7"}}))
		if !rep.OK {
			t.Fatalf("budget %d: %+v", budget, rep)
		}
		return rep.Out
	}
	small, large, none := read(32<<10), read(128<<10), read(0)
	held := func(out string) int { return strings.Count(out, "): ccc") }
	if len(small) > 32<<10 || held(small) >= 20 || held(small) == 0 || !strings.Contains(small, "read it whole with comment: 10") {
		t.Errorf("in 32 KiB: %d bytes, %d of 20 held", len(small), held(small))
	}
	if held(large) != 20 || strings.Contains(large, "left out") {
		t.Errorf("in 128 KiB: %d of 20 held", held(large))
	}
	if none != large {
		t.Errorf("a task naming no budget is not composed as the viff agent's")
	}
}

// A PART A LATER CHANGE GIVES IS REFUSED BY NAME, not read as nothing, and before the forge is
// asked: an issue's links, and a pull request's diff, which a later change gives on the task's own
// checkout. The pull request's threads, files, commits and checks are read.
func TestAPartOfALaterChangeIsRefusedByName(t *testing.T) {
	var n int
	forge := prForge(t, "why", 0, 0, 0, 0, 0, func(int) string { return "" }, &n)
	ws := githubTree("acme/app", "https://github.com/acme/app.git")
	s := &Server{Log: io.Discard, Services: Services{GitHubAPI: forge.URL}, Ceilings: performs("github", "github-issue")}
	tk := Task{ID: "p1", Workspace: ws, Launch: within([]string{"acme/app"}, "github", "github-issue"), Credential: func(workspace.Repo) (string, error) { return "tok", nil }}
	want := `this read does not give the part "links" yet: a later change of the runner brings it. The parts it gives: description, comments`
	if rep := s.answer(tk, frame(t, Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "7", "part": "links"}})); rep.Refused != want {
		t.Errorf("github-issue.read part links: %+v", rep)
	}
	want = `this read does not give the part "diff" yet: a later change gives the diff on the task's own checkout. The overview and part: files give the commits to diff it by there. The parts it gives: description, comments, reviews, diff-comments, threads, files, commits, checks`
	if rep := s.answer(tk, frame(t, Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": "7", "part": "diff"}})); rep.Refused != want {
		t.Errorf("read-pr part diff: %+v", rep)
	}
	// `path` went with the diff: it is refused by name, not read as the whole files list (Scott's
	// fourth review, remainder 1).
	if rep := s.answer(tk, frame(t, Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": "7", "part": "files", "path": "a.go"}})); !strings.HasPrefix(rep.Error, "github.read-pr reads no `path`") {
		t.Errorf("read-pr with path: %+v", rep)
	}
	if n != 0 {
		t.Errorf("the forge was asked %d times", n)
	}
	for _, p := range []string{"threads", "files", "commits", "checks"} {
		rep := s.answer(tk, frame(t, Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": "7", "part": p}}))
		if strings.Contains(rep.Refused, "later change") || strings.Contains(rep.Error, "later change") {
			t.Errorf("read-pr part %s is refused as a later change's: %+v", p, rep)
		}
	}
}

// A PULL REQUEST'S OVERVIEW SAYS THE COMMIT EACH BRANCH IS AT, and a head from a fork as the
// fork's `owner:branch` (Scott's fourth point): `main <- main` read as a branch of this
// repository, and the checks it reports were of a commit it did not name.
func TestAnOverviewNamesEachBranchsCommitAndAForksHead(t *testing.T) {
	repo := func(name string) *ghRepo { return &ghRepo{FullName: name} }
	base := &ghRef{Ref: "main", SHA: "1111", Label: "acme:main", Repo: repo("acme/app")}
	for head, want := range map[*ghRef]string{
		{Ref: "f7", SHA: "2222", Label: "acme:f7", Repo: repo("acme/app")}:           "main at 1111 <- f7 at 2222",
		{Ref: "main", SHA: "3333", Label: "contrib:main", Repo: repo("contrib/app")}: "main at 1111 <- contrib:main at 3333, from the fork contrib/app",
		{Ref: "fix", SHA: "4444", Label: "gone:fix"}:                                 "main at 1111 <- fix at 4444, from a repository that is gone",
	} {
		if got := branches(base, head); got != want {
			t.Errorf("%+v: %q, want %q", head, got, want)
		}
	}
}
