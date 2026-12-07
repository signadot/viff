package delivery

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// A TASK READS AND CHANGES THE FORGE'S ISSUES through the runner, with the runner's token: a list
// of the open issues that leaves the pull requests GitHub lists among them to github.list-prs,
// and stops at its most and says so; one issue with its description and its comments; and an
// update that sends only what it names. A read is a step: an autonomy denies it by name, and a
// ceiling that lists the writes alone does not give it.
func TestATaskReadsAndUpdatesIssuesThroughTheRunner(t *testing.T) {
	var open int // how many items are open, every third a pull request; set per case
	var pages []string
	var patches []map[string]string
	var asked int             // how many requests the forge was sent
	var commentPages []string // the pages of issue 12's comments asked for, in order
	// thread is n comments of size bytes, ids from first on, as GitHub pages them by per_page.
	thread := func(w http.ResponseWriter, r *http.Request, first, n, size int, tail string) []string {
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		out := []map[string]any{}
		for i := (page - 1) * per; i < min(page*per, n) && per > 0 && page > 0; i++ {
			out = append(out, map[string]any{"id": first + i, "user": map[string]any{"login": "bo"}, "created_at": fmt.Sprintf("t%04d", i),
				"body": strings.Repeat("x", size) + tail})
		}
		_ = json.NewEncoder(w).Encode(out)
		return []string{r.URL.Query().Get("page")}
	}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if r.Header.Get("Authorization") != "Bearer the-runners-own" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		item := func(n int) map[string]any {
			i := map[string]any{
				"number": n, "title": fmt.Sprintf("problem %d", n), "state": "open", "user": map[string]any{"login": "ana"},
				"labels": []map[string]any{{"name": "bug"}, {"name": "roof"}}, "assignees": []map[string]any{{"login": "zed"}},
				"comments": 2, "created_at": "2026-10-20T09:00:00Z", "updated_at": "2026-10-22T09:00:00Z",
				"html_url": fmt.Sprintf("https://github.com/acme/app/issues/%d", n), "body": "when\nit rains",
			}
			if n%3 == 0 {
				i["pull_request"] = map[string]any{"url": "https://api.github.com/repos/acme/app/pulls/" + strconv.Itoa(n)}
			}
			return i
		}
		switch path := r.URL.Path; {
		case path == "/repos/acme/app/issues" && r.Method == http.MethodGet:
			pages = append(pages, r.URL.Query().Get("page"))
			if q := r.URL.Query(); q.Get("state") != "open" || q.Get("sort") != "updated" || q.Get("direction") != "desc" {
				t.Errorf("listed with %s", r.URL.RawQuery)
			}
			per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			out := []map[string]any{}
			for n := (page-1)*per + 1; n <= min(page*per, open); n++ {
				out = append(out, item(n))
			}
			_ = json.NewEncoder(w).Encode(out)
		case path == "/repos/acme/app/issues/7" && r.Method == http.MethodGet:
			i := item(7)
			i["milestone"] = map[string]any{"title": "v2"}
			_ = json.NewEncoder(w).Encode(i)
		case path == "/repos/acme/app/issues/8" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"number": 8, "title": "done with", "state": "closed", "state_reason": "not_planned", "user": {"login": "bo"},
				"created_at": "2026-10-20T09:00:00Z", "updated_at": "2026-10-21T09:00:00Z", "html_url": "https://github.com/acme/app/issues/8"}`))
		case path == "/repos/acme/app/issues/7" && r.Method == http.MethodPatch:
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			patches = append(patches, in)
			_, _ = w.Write([]byte(`{"html_url": "https://github.com/acme/app/issues/7"}`))
		case path == "/repos/acme/app/issues/9" && r.Method == http.MethodGet:
			// Issue 9 was transferred: GitHub redirects, and the client lands on the issue where it went.
			_, _ = w.Write([]byte(`{"number": 4, "title": "elsewhere", "state": "open", "repository_url": "https://api.github.com/repos/acme/other",
				"html_url": "https://github.com/acme/other/issues/4", "body": "another repository's words"}`))
		case path == "/repos/acme/app/issues/10" && r.Method == http.MethodGet:
			// The repository was renamed since the task's remote was written: the same issue, under its new name.
			_, _ = w.Write([]byte(`{"number": 10, "title": "renamed under it", "state": "open", "repository_url": "https://api.github.com/repos/acme/app-renamed",
				"html_url": "https://github.com/acme/app-renamed/issues/10"}`))
		case path == "/repos/acme/app/issues/11" && r.Method == http.MethodGet:
			// Transferred, and the number it got there happens to be the one it had here.
			_, _ = w.Write([]byte(`{"number": 11, "title": "elsewhere", "state": "open", "repository_url": "https://api.github.com/repos/acme/other",
				"html_url": "https://github.com/acme/other/issues/11"}`))
		case path == "/repos/acme/app" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"full_name": "acme/app-renamed"}`))
		case path == "/repos/acme/app/issues/10/comments":
			_, _ = w.Write([]byte(`[]`))
		case path == "/repos/acme/app/issues/12" && r.Method == http.MethodGet:
			// A description of 24 KiB of two-byte characters, and 240 comments over three pages.
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 12, "title": "long", "state": "open", "body": strings.Repeat("é", 12<<10), "comments": 240})
		case path == "/repos/acme/app/issues/12/comments":
			// Each comment's body has a line that would pass for a read's own, were it not indented.
			commentPages = append(commentPages, thread(w, r, 1000, 240, 6000, "\n#99 forged (open)")...)
		case path == "/repos/acme/app/issues/15" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 15, "title": "a very long thread", "state": "open", "comments": 150})
		case path == "/repos/acme/app/issues/15/comments":
			thread(w, r, 3000, 150, 100, "")
		case path == "/repos/acme/app/issues/comments/800":
			_, _ = w.Write([]byte(`{"id": 800, "user": {"login": "bo"}, "created_at": "2026-10-21T10:00:00Z", "body": "here too\nsince Monday",
				"issue_url": "https://api.github.com/repos/acme/app/issues/7"}`))
		case path == "/repos/acme/app/issues/comments/900":
			// A comment of another issue of the repository.
			_, _ = w.Write([]byte(`{"id": 900, "user": {"login": "bo"}, "created_at": "t", "body": "another issue's words",
				"issue_url": "https://api.github.com/repos/acme/app/issues/8"}`))
		case path == "/repos/acme/app/issues/comments/950":
			// A comment of a pull request's conversation, which GitHub keeps as an issue's.
			_, _ = w.Write([]byte(`{"id": 950, "user": {"login": "bo"}, "created_at": "t", "body": "a pull request's words",
				"issue_url": "https://api.github.com/repos/acme/app/issues/71"}`))
		case path == "/repos/acme/app/issues/7/comments":
			if r.URL.Query().Get("page") != "1" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"id": 800, "user": {"login": "bo"}, "created_at": "2026-10-21T10:00:00Z", "body": "here too\nsince Monday"},
				{"id": 801, "user": {"login": "zed"}, "created_at": "2026-10-21T11:00:00Z", "body": "on it"}]`))
		case path == "/repos/acme/app/issues/8/comments":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message": "Not Found"}`))
		}
	}))
	defer forge.Close()

	ws := githubTree("acme/app", "https://github.com/acme/app.git")
	s := &Server{Log: io.Discard, Services: Services{GitHubAPI: forge.URL}, Ceilings: performs("github-issue")}
	tk := Task{ID: "r1", Workspace: ws, Launch: within([]string{"acme/app"}, "github-issue"), Credential: func(workspace.Repo) (string, error) { return "the-runners-own", nil }}
	ask := func(req Request) Reply { return s.answer(tk, frame(t, req)) }

	t.Run("a list that pages, without the pull requests", func(t *testing.T) {
		open, pages = 60, nil
		rep := ask(Request{Op: OpGitHubIssueList, Fields: map[string]string{"repo": "app"}})
		lines := strings.Split(rep.Out, "\n")
		if !rep.OK || len(lines) != 41 || lines[0] != "acme/app: 40 open issue(s), most recently changed first" {
			t.Fatalf("reply: %+v", rep)
		}
		if lines[2] != "#2 problem 2 — by ana, labelled bug, roof; assigned to zed; 2 comment(s), updated 2026-10-22T09:00:00Z" {
			t.Errorf("a line: %q", lines[2])
		}
		if strings.Contains(rep.Out, "#3 ") || fmt.Sprint(pages) != "[1 2]" {
			t.Errorf("pull request 3 is listed, or the pages asked are not the two: %v", pages)
		}
	})
	t.Run("a list cut at its most says so", func(t *testing.T) {
		open, pages = prsMost+30, nil
		rep := ask(Request{Op: OpGitHubIssueList, Fields: map[string]string{"repo": "app"}})
		issues := prsMost - prsMost/3
		want := fmt.Sprintf("acme/app: %d open issue(s), most recently changed first; those among the first %d open issues and pull requests, and more may be open", issues, prsMost)
		if !rep.OK || !strings.HasPrefix(rep.Out, want+"\n") {
			t.Fatalf("reply: %.200s", rep.Out)
		}
		if len(pages) != prsMost/prsPerPage {
			t.Errorf("asked %d pages, want %d: the read stops at its most", len(pages), prsMost/prsPerPage)
		}
	})
	t.Run("one issue with its description and its comments", func(t *testing.T) {
		rep := ask(Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "7"}})
		want := "#7 problem 7 (open) https://github.com/acme/app/issues/7\n" +
			"by ana; created 2026-10-20T09:00:00Z, updated 2026-10-22T09:00:00Z\n" +
			"labelled bug, roof; assigned to zed; milestone v2\n" +
			"The description, as its author wrote it:\n    when\n    it rains\n" +
			"2 comment(s) on the issue, oldest first\n" +
			"2026-10-21T10:00:00Z bo (comment 800): here too\n    since Monday\n" +
			"2026-10-21T11:00:00Z zed (comment 801): on it"
		if !rep.OK || rep.Out != want {
			t.Fatalf("reply: %+v\nwant:\n%s", rep, want)
		}
	})
	t.Run("a closed issue with nothing on it says what it lacks", func(t *testing.T) {
		rep := ask(Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "8"}})
		want := "#8 done with (closed, not_planned) https://github.com/acme/app/issues/8\n" +
			"by bo; created 2026-10-20T09:00:00Z, updated 2026-10-21T09:00:00Z\n" +
			"no labels; nobody assigned\n" +
			"0 comment(s) on the issue"
		if !rep.OK || rep.Out != want {
			t.Fatalf("reply: %+v\nwant:\n%s", rep, want)
		}
	})
	t.Run("an update sends what it names, and nothing else", func(t *testing.T) {
		patches = nil
		rep := ask(Request{Op: OpGitHubIssueUpdate, Fields: map[string]string{"repo": "app", "issue": "7", "title": "the roof leaks in rain"}})
		if !rep.OK || rep.Out != "updated issue #7 at acme/app: https://github.com/acme/app/issues/7" {
			t.Fatalf("reply: %+v", rep)
		}
		rep = ask(Request{Op: OpGitHubIssueUpdate, Body: "only when it rains", Fields: map[string]string{"repo": "app", "issue": "7"}})
		if !rep.OK {
			t.Fatalf("reply: %+v", rep)
		}
		if fmt.Sprint(patches) != "[map[title:the roof leaks in rain] map[body:only when it rains]]" {
			t.Errorf("the forge was sent %v", patches)
		}
		patches = nil
		if rep := ask(Request{Op: OpGitHubIssueUpdate, Fields: map[string]string{"repo": "app", "issue": "7"}}); rep.Refused != "an update names a title or a body" || len(patches) != 0 {
			t.Errorf("an update that names nothing: %+v, sent %v", rep, patches)
		}
	})
	t.Run("an issue transferred to another repository is not read or changed", func(t *testing.T) {
		patches = nil
		want := "issue #9 of acme/app is not there any more: it is now https://github.com/acme/other/issues/4"
		for _, req := range []Request{
			{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "9"}},
			{Op: OpGitHubIssueUpdate, Body: "x", Fields: map[string]string{"repo": "app", "issue": "9"}},
		} {
			if rep := ask(req); rep.Refused != want || len(patches) != 0 {
				t.Errorf("%s: %+v, sent %v, want refused %q", req.Op, rep, patches, want)
			}
		}
	})
	t.Run("a transfer that kept its number is one too, and a renamed repository is not", func(t *testing.T) {
		if rep := ask(Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "11"}}); rep.Refused != "issue #11 of acme/app is not there any more: it is now https://github.com/acme/other/issues/11" {
			t.Errorf("a transfer: %+v", rep)
		}
		if rep := ask(Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "10"}}); !rep.OK || !strings.HasPrefix(rep.Out, "#10 renamed under it (open)") {
			t.Errorf("an issue of the repository under its new name: %+v", rep)
		}
	})
	// The same task, its reads composed to a budget of n bytes.
	budget := func(n int) func(Request) Reply {
		held := tk
		held.ResultBudget = n
		return func(req Request) Reply { return s.answer(held, frame(t, req)) }
	}
	read := func(fields map[string]string) Request { return Request{Op: OpGitHubIssueRead, Fields: fields} }
	t.Run("TestAnIssueOverviewHoldsTheNewestAndNamesTheRest", func(t *testing.T) {
		commentPages = nil
		rep := budget(32 << 10)(read(map[string]string{"repo": "app", "issue": "12"}))
		if !rep.OK || len(rep.Out) > 32<<10 {
			t.Fatalf("a read of %d bytes, over 32 KiB: %.300s", len(rep.Out), rep.Out)
		}
		lines := strings.Split(rep.Out, "\n")
		// The description is too long for its share, and is named with the part that reads it.
		if lines[3] != "The description: left out, 24576 bytes; read it with part: description" {
			t.Errorf("the description: %.200q", lines[3])
		}
		// The newest comments that fit are whole; those before them named, with id and size.
		if !strings.HasPrefix(lines[4], "240 comment(s) on the issue, oldest first; this read covers the newest 5, from comment 1235; the 235 before them are left out: read them in order with part: comments") {
			t.Errorf("the count line: %q", lines[4])
		}
		for _, id := range []int{1235, 1239} {
			if !strings.Contains(rep.Out, fmt.Sprintf("(comment %d): xxx", id)) {
				t.Errorf("comment %d, among the newest, is not whole", id)
			}
		}
		if !strings.Contains(rep.Out, "\nt0234 bo (comment 1234): left out, 6018 bytes; read it whole with comment: 1234\n") ||
			strings.Contains(rep.Out, "(comment 1234): xxx") || !strings.Contains(rep.Out, " more, older, not named here\n") {
			t.Errorf("the comments before the newest are not named:\n%s", strings.Join(lines[4:min(len(lines), 12)], "\n"))
		}
		// The forge was asked the last page first, and no more than the window needs.
		if fmt.Sprint(commentPages) != "[3 2]" {
			t.Errorf("the pages asked: %v", commentPages)
		}
		for _, l := range lines {
			if strings.HasPrefix(l, "#99") {
				t.Errorf("a comment's line passes for the read's own: %q", l)
			}
		}
		if !utf8.ValidString(rep.Out) {
			t.Error("the read is cut inside a character")
		}
	})
	t.Run("TestASmallIssueIsOneCall", func(t *testing.T) {
		rep := budget(0)(read(map[string]string{"repo": "app", "issue": "7"}))
		for _, want := range []string{"\n    it rains\n", "here too\n    since Monday", ": on it"} {
			if !rep.OK || !strings.Contains(rep.Out, want) {
				t.Errorf("the read lacks %q: %+v", want, rep)
			}
		}
		if strings.Contains(rep.Out, "left out") || strings.Contains(rep.Out, "part:") || strings.Contains(rep.Out, "read it whole") {
			t.Errorf("a small issue's read names a call for more:\n%s", rep.Out)
		}
	})
	t.Run("TestACommentsPageRunsOldestFirstFromAfter", func(t *testing.T) {
		rep := ask(read(map[string]string{"repo": "app", "issue": "15", "part": "comments", "after": "3040", "limit": "10"}))
		lines := strings.Split(rep.Out, "\n")
		if !rep.OK || lines[0] != "#15 a very long thread (open) " ||
			lines[1] != "150 comment(s) on the issue, oldest first, from past comment 3040: 10 here, comment 3041 to comment 3050" {
			t.Fatalf("reply: %.300q", rep.Out)
		}
		for k := range 10 {
			if want := fmt.Sprintf("t%04d bo (comment %d): xxx", 41+k, 3041+k); !strings.HasPrefix(lines[2+k], want) {
				t.Errorf("line %d: %.60q, want %q", 2+k, lines[2+k], want)
			}
		}
		if lines[12] != "99 more past comment 3050: read on with part: comments, after: 3050" ||
			lines[13] != "t0051 bo (comment 3051): left out, 100 bytes; read it whole with comment: 3051" || len(lines) != 14+98 {
			t.Errorf("past the page: %q, %q, %d lines", lines[12], lines[13], len(lines))
		}
		if rep := ask(read(map[string]string{"repo": "app", "issue": "15", "part": "comments", "after": "9999"})); rep.Refused != "no comment 9999 among the comments of issue #15" {
			t.Errorf("an after that is not among them: %+v", rep)
		}
		// Arguments that make no read are refused before the forge is asked anything.
		asked = 0
		for fields, refused := range map[string]map[string]string{
			"`after` reads on in a part, past an item it named: give it with `part: comments`":                                                  {"after": "3040"},
			"`limit` is the most items a page holds, a whole number from 0, and \"-1\" is none":                                                 {"part": "comments", "limit": "-1"},
			"this read has no part \"threads\". The parts it gives: description, comments":                                                      {"part": "threads"},
			"this read does not give the part \"links\" yet: a later change of the runner brings it. The parts it gives: description, comments": {"part": "links"},
		} {
			refused["repo"], refused["issue"] = "app", "15"
			if rep := ask(read(refused)); rep.Refused != fields {
				t.Errorf("%v: %+v, want refused %q", refused, rep, fields)
			}
		}
		if asked != 0 {
			t.Errorf("the forge was asked %d times about reads that are none", asked)
		}
	})
	t.Run("TestABodyLargerThanTheBudgetIsReadByOffset", func(t *testing.T) {
		small := budget(8 << 10)
		var body strings.Builder
		offset := "0"
		for range 10 {
			rep := small(read(map[string]string{"repo": "app", "issue": "12", "part": "description", "offset": offset}))
			if !rep.OK || len(rep.Out) > 8<<10 || !utf8.ValidString(rep.Out) {
				t.Fatalf("from %s: %d bytes: %+v", offset, len(rep.Out), rep.Refused)
			}
			lines := strings.SplitN(rep.Out, "\n", 3)
			if !strings.HasPrefix(lines[1], "The description, as its author wrote it, bytes "+offset+"-") {
				t.Errorf("the line before the body: %q", lines[1])
			}
			body.WriteString(strings.TrimPrefix(lines[2], "    "))
			var ok bool
			if _, offset, ok = strings.Cut(lines[1], "; the rest with offset: "); !ok {
				if !strings.HasSuffix(lines[1], fmt.Sprintf("-%d of %d", 24576, 24576)) {
					t.Errorf("the last piece: %q", lines[1])
				}
				break
			}
		}
		if body.String() != strings.Repeat("é", 12<<10) {
			t.Errorf("the pieces are %d bytes, not the description", body.Len())
		}
		if rep := small(read(map[string]string{"repo": "app", "issue": "12", "part": "description", "offset": "99999"})); rep.Refused != "offset 99999 is past the end of the description, which is 24576 bytes" {
			t.Errorf("an offset past the end: %+v", rep)
		}
		if rep := small(read(map[string]string{"repo": "app", "issue": "12", "part": "comments", "offset": "10"})); !strings.HasPrefix(rep.Refused, "`offset` reads on in one body") {
			t.Errorf("an offset in a part of items: %+v", rep)
		}
	})
	t.Run("TestACommentIsReadWholeByItsIdAndOnlyOfThatIssue", func(t *testing.T) {
		want := "#7 problem 7 (open) https://github.com/acme/app/issues/7\n" +
			"comment 800 by bo, 2026-10-21T10:00:00Z, as its author wrote it:\n    here too\n    since Monday"
		if rep := ask(read(map[string]string{"repo": "app", "issue": "7", "comment": "800"})); !rep.OK || rep.Out != want {
			t.Errorf("reply: %+v\nwant:\n%s", rep, want)
		}
		// The step was decided on the issue, so a comment of another is refused, and so is no comment.
		for comment, refused := range map[string]string{
			"900": "comment 900 is on #8, not on issue #7",
			"901": "there is no comment 901 at acme/app",
			"950": "comment 950 is on #71, not on issue #7",
			"x":   "`comment` is a comment's id, a number, and \"x\" is none",
		} {
			if rep := ask(read(map[string]string{"repo": "app", "issue": "7", "comment": comment})); rep.Refused != refused {
				t.Errorf("comment %s: %+v, want refused: %s", comment, rep, refused)
			}
		}
		if rep := ask(read(map[string]string{"repo": "app", "issue": "7", "comment": "800", "part": "comments"})); !strings.HasPrefix(rep.Refused, "a read is of one thing") {
			t.Errorf("a comment with a part: %+v", rep)
		}
	})
	t.Run("a row on an issue's number decides however the number is spelled", func(t *testing.T) {
		l := within([]string{"acme/app"}, "github-issue")
		l.Autonomy = task.Autonomy{{Name: "not-7", Match: &task.Match{System: "github-issue", Verb: "read", Params: map[string]*ir.Node{"issue": ir.FromString("7")}},
			Then: task.Then{Mode: task.ThenDeny}}, {Then: task.Then{Mode: task.ThenAllow}}}
		held := Task{ID: "r3", Workspace: ws, Launch: l, Credential: tk.Credential}
		for _, spelled := range []string{"7", "07", "+7"} {
			if rep := s.answer(held, frame(t, Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": spelled}})); !strings.Contains(rep.Refused, "not-7") {
				t.Errorf("issue %q: %+v, want the deny row named", spelled, rep)
			}
		}
		if rep := s.answer(held, frame(t, Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "8"}})); !rep.OK {
			t.Errorf("another issue: %+v", rep)
		}
	})
	t.Run("a number that is not one", func(t *testing.T) {
		if rep := ask(Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "seven"}}); rep.Refused != `"seven" is not an issue number` {
			t.Errorf("reply: %+v", rep)
		}
	})
	t.Run("a read the autonomy denies", func(t *testing.T) {
		l := within([]string{"acme/app"}, "github-issue")
		l.Autonomy = task.Autonomy{{Name: "no-reads", Match: &task.Match{System: "github-issue", Verb: "read"}, Then: task.Then{Mode: task.ThenDeny}}, {Then: task.Then{Mode: task.ThenAllow}}}
		denied := Task{ID: "r2", Workspace: ws, Launch: l, Credential: tk.Credential}
		if rep := s.answer(denied, frame(t, Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "7"}})); !strings.Contains(rep.Refused, "no-reads") {
			t.Errorf("reply: %+v, want the deny row named", rep)
		}
		open = 3
		if rep := s.answer(denied, frame(t, Request{Op: OpGitHubIssueList, Fields: map[string]string{"repo": "app"}})); !rep.OK {
			t.Errorf("a list the row does not name: %+v", rep)
		}
	})
	t.Run("a ceiling that lists the writes alone", func(t *testing.T) {
		writes := &Server{Log: io.Discard, Services: s.Services, Ceilings: map[string]systems.Ceiling{"github-issue": {{Verbs: map[string][]systems.Shape{"create": {{}}, "comment": {{}}, "close": {{}}}}}}}
		for _, req := range []Request{
			{Op: OpGitHubIssueList, Fields: map[string]string{"repo": "app"}},
			{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "7"}},
			{Op: OpGitHubIssueUpdate, Body: "x", Fields: map[string]string{"repo": "app", "issue": "7"}},
		} {
			if rep := writes.answer(tk, frame(t, req)); !strings.Contains(rep.Refused, "ceiling") {
				t.Errorf("%s: %+v, want the ceiling's refusal", req.Op, rep)
			}
		}
	})
}

// A TASK CLOSES A PULL REQUEST through the runner, unmerged, by its number. The forge here holds
// pull request 71 open, 72 closed, 73 merged, and issue 5: an open one is closed, a closed one is
// left and said to be, a merged one is refused since a close undoes no merge, an issue's number
// is refused naming github-issue-close, and a number that is nothing is no pull request.
func TestATaskClosesAPullRequestThroughTheRunner(t *testing.T) {
	var writes []string
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			writes = append(writes, r.Method+" "+r.URL.Path+" "+in["state"])
			_, _ = w.Write([]byte(`{"html_url": "https://github.com/acme/app/pull/71"}`))
			return
		}
		switch r.URL.Path {
		case "/repos/acme/app/pulls/71":
			_, _ = w.Write([]byte(`{"number": 71, "state": "open", "html_url": "https://github.com/acme/app/pull/71"}`))
		case "/repos/acme/app/pulls/72":
			_, _ = w.Write([]byte(`{"number": 72, "state": "closed", "html_url": "https://github.com/acme/app/pull/72"}`))
		case "/repos/acme/app/pulls/73":
			_, _ = w.Write([]byte(`{"number": 73, "state": "closed", "merged": true}`))
		case "/repos/acme/app/issues/5":
			_, _ = w.Write([]byte(`{"number": 5}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message": "Not Found"}`))
		}
	}))
	defer forge.Close()
	ws := githubTree("acme/app", "https://github.com/acme/app.git")
	s := &Server{Log: io.Discard, Services: Services{GitHubAPI: forge.URL}, Ceilings: performs("github")}
	tk := Task{ID: "c2", Workspace: ws, Launch: within([]string{"acme/app"}, "github"), Credential: func(workspace.Repo) (string, error) { return "tok", nil }}
	closing := func(pr string) Reply {
		return s.answer(tk, frame(t, Request{Op: OpGitHubClosePR, Fields: map[string]string{"repo": "app", "pr": pr}}))
	}

	if rep := closing("71"); !rep.OK || rep.Out != "closed pull request #71 at acme/app, unmerged: https://github.com/acme/app/pull/71" {
		t.Errorf("an open one: %+v", rep)
	}
	if strings.Join(writes, "; ") != "PATCH /repos/acme/app/pulls/71 closed" {
		t.Errorf("the forge was sent %v", writes)
	}
	writes = nil
	if rep := closing("72"); !rep.OK || rep.Out != "pull request #72 at acme/app was closed already: https://github.com/acme/app/pull/72" {
		t.Errorf("a closed one: %+v", rep)
	}
	for pr, refused := range map[string]string{
		"73":    "pull request #73 is merged, and a close does not undo a merge",
		"5":     "#5 is an issue: close it with github-issue-close",
		"9":     "there is no pull request #9 at acme/app",
		"seven": `"seven" is not a pull request number`,
	} {
		if rep := closing(pr); rep.Refused != refused {
			t.Errorf("#%s: %+v, want refused %q", pr, rep, refused)
		}
	}
	if len(writes) != 0 {
		t.Errorf("a close that closed nothing wrote %v", writes)
	}
	if rep := s.answer(tk, frame(t, Request{Op: OpGitHubClosePR, Body: "superseded", Fields: map[string]string{"repo": "app", "pr": "71"}})); !strings.Contains(rep.Error, "reads no body") || len(writes) != 0 {
		t.Errorf("a close given a comment: %+v, wrote %v", rep, writes)
	}
	l := within([]string{"acme/app"}, "github")
	l.Autonomy = task.Autonomy{{Name: "only-71", Match: &task.Match{System: "github", Verb: "close-pr"}, Then: task.Then{Mode: task.ThenDeny}}, {Then: task.Then{Mode: task.ThenAllow}}}
	if rep := s.answer(Task{ID: "c3", Workspace: ws, Launch: l, Credential: tk.Credential}, frame(t, Request{Op: OpGitHubClosePR, Fields: map[string]string{"repo": "app", "pr": "71"}})); !strings.Contains(rep.Refused, "only-71") || len(writes) != 0 {
		t.Errorf("a close the autonomy denies: %+v, wrote %v", rep, writes)
	}
}

// A TASK READS AND CHANGES LINEAR'S ISSUES through the runner, with the runner's credential: a
// team's open issues by its key, one issue with its description and its comments, oldest first
// however Linear lists them, and an update that sends only what it names. The step names the team
// or the issue in upper case, as a row is written, however the task spelled it.
func TestATaskReadsAndUpdatesLinearIssuesThroughTheRunner(t *testing.T) {
	var updates []any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "lin_api_x" {
			t.Errorf("Linear saw the credential %q", r.Header.Get("Authorization"))
		}
		var in struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch {
		case strings.Contains(in.Query, "teams("):
			if in.Variables["key"] != "ENG" {
				_, _ = w.Write([]byte(`{"data":{"teams":{"nodes":[]}}}`))
				return
			}
			if !strings.Contains(in.Query, `nin: ["completed", "canceled"]`) || !strings.Contains(in.Query, "orderBy: updatedAt") {
				t.Errorf("the list asks: %s", in.Query)
			}
			_, _ = w.Write([]byte(`{"data":{"teams":{"nodes":[{"issues":{"pageInfo":{"hasNextPage":false},"nodes":[
				{"identifier":"ENG-42","title":"the roof leaks","url":"https://linear.app/x/issue/ENG-42","priorityLabel":"High","updatedAt":"2026-10-22T09:00:00.000Z",
				 "state":{"name":"In Progress","type":"started"},"assignee":{"name":"Zed Z","displayName":"zed"},"labels":{"nodes":[{"name":"bug"}]}},
				{"identifier":"ENG-40","title":"the roof","url":"https://linear.app/x/issue/ENG-40","priorityLabel":"No priority","updatedAt":"2026-10-21T09:00:00.000Z",
				 "state":{"name":"Backlog","type":"backlog"},"labels":{"nodes":[]}}]}}]}}}`))
		case strings.Contains(in.Query, "comments("):
			if in.Variables["id"] != "ENG-42" {
				_, _ = w.Write([]byte(`{"data":{"issue":null}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"issue":{"identifier":"ENG-42","title":"the roof leaks","url":"https://linear.app/x/issue/ENG-42","priorityLabel":"High",
				"createdAt":"2026-10-20T09:00:00.000Z","updatedAt":"2026-10-22T09:00:00.000Z","description":"when\nit rains",
				"state":{"name":"In Progress","type":"started"},"creator":{"name":"Ana A","displayName":"ana"},"assignee":{"name":"Zed Z","displayName":""},
				"labels":{"nodes":[{"name":"bug"},{"name":"roof"}]},"project":{"name":"Roof"},"cycle":{"number":12},"parent":{"identifier":"ENG-40"},
				"comments":{"pageInfo":{"hasNextPage":true},"nodes":[
					{"createdAt":"2026-10-21T11:00:00.000Z","body":"on it","user":{"name":"Zed Z","displayName":"zed"}},
					{"createdAt":"2026-10-21T10:00:00.000Z","body":"here too\nsince Monday","user":null}]}}}}`))
		case strings.Contains(in.Query, "issueUpdate("):
			updates = append(updates, in.Variables["id"], in.Variables["input"])
			_, _ = w.Write([]byte(`{"data":{"issueUpdate":{"success":true,"issue":{"identifier":"ENG-42","url":"https://linear.app/x/issue/ENG-42"}}}}`))
		case strings.Contains(in.Query, "issue(id:"):
			_, _ = w.Write([]byte(`{"data":{"issue":{"id":"i42","identifier":"ENG-42"}}}`))
		default:
			t.Errorf("unexpected query: %s", in.Query)
		}
	}))
	defer api.Close()
	s := &Server{Log: io.Discard, Services: Services{LinearAuth: Holds("lin_api_x"), LinearAPI: api.URL}, Ceilings: performs("linear-issue")}
	tk := Task{ID: "l1", Workspace: &workspace.Workspace{}, Launch: within(nil, "linear-issue")}
	ask := func(req Request) Reply { return s.answer(tk, frame(t, req)) }

	t.Run("a team's open issues", func(t *testing.T) {
		rep := ask(Request{Op: OpLinearIssueList, Fields: map[string]string{"team": "eng"}})
		want := "ENG: 2 open issue(s), most recently changed first\n" +
			"ENG-42 the roof leaks — In Progress, started, priority High; labelled bug; assigned to zed; updated 2026-10-22T09:00:00.000Z\n" +
			"ENG-40 the roof — Backlog, priority No priority; no labels; nobody assigned; updated 2026-10-21T09:00:00.000Z"
		if !rep.OK || rep.Out != want {
			t.Fatalf("reply: %+v\nwant:\n%s", rep, want)
		}
		if rep := ask(Request{Op: OpLinearIssueList, Fields: map[string]string{"team": "NOPE"}}); rep.Refused != "no team NOPE this credential can see" {
			t.Errorf("an unknown team: %+v", rep)
		}
	})
	t.Run("one issue with its description and its comments", func(t *testing.T) {
		rep := ask(Request{Op: OpLinearIssueRead, Fields: map[string]string{"issue": "eng-42"}})
		want := "ENG-42 the roof leaks (In Progress, started) https://linear.app/x/issue/ENG-42\n" +
			"by ana; created 2026-10-20T09:00:00.000Z, updated 2026-10-22T09:00:00.000Z\n" +
			"priority High; labelled bug, roof; assigned to Zed Z; project Roof; cycle 12; parent ENG-40\n" +
			"The description, as its author wrote it:\n    when\n    it rains\n" +
			"2 comment(s), oldest first; these are the newest, and the issue has older ones this read does not hold\n" +
			"2026-10-21T10:00:00.000Z (nobody): here too\n    since Monday\n" +
			"2026-10-21T11:00:00.000Z zed: on it"
		if !rep.OK || rep.Out != want {
			t.Fatalf("reply: %+v\nwant:\n%s", rep, want)
		}
		if rep := ask(Request{Op: OpLinearIssueRead, Fields: map[string]string{"issue": "ENG-9"}}); rep.Refused != "no issue ENG-9 this credential can see" {
			t.Errorf("an issue that is not there: %+v", rep)
		}
	})
	t.Run("an update sends what it names, and nothing else", func(t *testing.T) {
		rep := ask(Request{Op: OpLinearIssueUpdate, Body: "only when it rains", Fields: map[string]string{"issue": "ENG-42"}})
		if !rep.OK || rep.Out != "updated ENG-42: https://linear.app/x/issue/ENG-42" {
			t.Fatalf("reply: %+v", rep)
		}
		if fmt.Sprint(updates) != "[i42 map[description:only when it rains]]" {
			t.Errorf("Linear was sent %v", updates)
		}
		updates = nil
		if rep := ask(Request{Op: OpLinearIssueUpdate, Fields: map[string]string{"issue": "ENG-42"}}); rep.Refused != "an update names a title or a description" || len(updates) != 0 {
			t.Errorf("an update that names nothing: %+v, sent %v", rep, updates)
		}
	})
	t.Run("a row holds a list off one team, however the team is spelled", func(t *testing.T) {
		l := within(nil, "linear-issue")
		l.Autonomy = task.Autonomy{{Name: "not-eng", Match: &task.Match{System: "linear-issue", Verb: "list", Params: map[string]*ir.Node{"team": ir.FromString("ENG")}},
			Then: task.Then{Mode: task.ThenDeny}}, {Then: task.Then{Mode: task.ThenAllow}}}
		denied := Task{ID: "l2", Workspace: &workspace.Workspace{}, Launch: l}
		for _, spelled := range []string{"eng", " ENG "} {
			if rep := s.answer(denied, frame(t, Request{Op: OpLinearIssueList, Fields: map[string]string{"team": spelled}})); !strings.Contains(rep.Refused, "not-eng") {
				t.Errorf("team %q: %+v, want the deny row named", spelled, rep)
			}
		}
		if rep := s.answer(denied, frame(t, Request{Op: OpLinearIssueRead, Fields: map[string]string{"issue": "ENG-42"}})); !rep.OK {
			t.Errorf("a read the row does not name: %+v", rep)
		}
	})
}

// A PULL REQUEST'S READ STAYS UNDER HALF OF WHAT A DOER KEEPS, at its worst: more reviews,
// comments of both kinds and failing checks than it carries, and a description past its cut.
// The reviews and the checks are cut as the comments are, and each cut says what it left out.
func TestAPullRequestsReadIsBoundedAtItsWorst(t *testing.T) {
	// Bodies that are mostly newlines, which indenting grows fivefold: the worst a read is given.
	long := strings.Repeat("x\n", bodyMost)
	many := func(n int, each func(i int) map[string]any) []map[string]any {
		out := []map[string]any{}
		for i := range n {
			out = append(out, each(i))
		}
		return out
	}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first := r.URL.Query().Get("page") == "1"
		switch r.URL.Path {
		case "/repos/acme/app/pulls/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "title": "big", "state": "open", "body": strings.Repeat("d\n", 2*descriptionMost),
				"head": map[string]any{"ref": "f", "sha": "abcdef1234567"}, "base": map[string]any{"ref": "main"}})
		case "/repos/acme/app/pulls/7/reviews":
			out := []map[string]any{}
			if first {
				out = many(40, func(i int) map[string]any {
					return map[string]any{"user": map[string]any{"login": "bo"}, "state": "COMMENTED", "submitted_at": fmt.Sprintf("r%02d", i), "body": long}
				})
			}
			_ = json.NewEncoder(w).Encode(out)
		case "/repos/acme/app/issues/7/comments", "/repos/acme/app/pulls/7/comments":
			out := []map[string]any{}
			if first {
				out = many(40, func(i int) map[string]any {
					return map[string]any{"id": 1000 + i, "user": map[string]any{"login": "bo"}, "created_at": "t", "body": long}
				})
			}
			_ = json.NewEncoder(w).Encode(out)
		case "/repos/acme/app/commits/abcdef1234567/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": many(80, func(i int) map[string]any {
				return map[string]any{"name": fmt.Sprintf("job %d", i), "status": "completed", "conclusion": "failure", "html_url": "https://ci/" + strings.Repeat("u", 100)}
			})})
		case "/repos/acme/app/commits/abcdef1234567/status":
			_, _ = w.Write([]byte(`{"statuses": []}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer forge.Close()
	out, err := ReadGitHubPR(t.Context(), forge.Client(), "tok", forge.URL, "acme", "app", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > 128<<10 {
		t.Errorf("a read of %d bytes, want under 128 KiB", len(out))
	}
	for _, want := range []string{
		"40 review(s), oldest first; the 38 oldest are left out, to keep this read short",
		"\n  failing: job 49 ", "\n  and 30 more, failing or not done, not named here",
		"40 comment(s) on the conversation, oldest first; the 37 oldest are left out",
		"40 comment(s) on the diff, oldest first; the 37 oldest are left out",
		"(comment 1039)", "(cut here: ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the read lacks %q", want)
		}
	}
	if strings.Contains(out, "failing: job 50 ") || strings.Contains(out, "\nr37 ") {
		t.Errorf("the read names a check or a review past its budget")
	}
}
