package delivery

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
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
	var shortPages []string   // the pages of issue 16's comments asked for, in order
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
			// A description of 24 KiB of two-byte characters, and 240 comments over five pages.
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 12, "title": "long", "state": "open", "body": strings.Repeat("é", 12<<10), "comments": 240})
		case path == "/repos/acme/app/issues/12/comments":
			// Each comment's body has a line that would pass for a read's own, were it not indented.
			commentPages = append(commentPages, thread(w, r, 1000, 240, 6000, "\n#99 forged (open)")...)
		case path == "/repos/acme/app/issues/15" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 15, "title": "a very long thread", "state": "open", "comments": 150})
		case path == "/repos/acme/app/issues/15/comments":
			thread(w, r, 3000, 150, 100, "")
		case path == "/repos/acme/app/issues/16" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 16, "title": "a long thread of short comments", "state": "open", "comments": 1000})
		case path == "/repos/acme/app/issues/16/comments":
			shortPages = append(shortPages, thread(w, r, 5000, 1000, 200, "")...)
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
		if !strings.HasPrefix(lines[4], "240 comment(s) on the issue, oldest first: the newest 5 here, from comment 1235, ") {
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
		if fmt.Sprint(commentPages) != "[5 4 3]" {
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
		if rep := ask(read(map[string]string{"repo": "app", "issue": "15", "part": "comments", "after": "9999"})); rep.Refused != "no comment 9999 among the comments of issue #15, nor any made after it; read them from the first with part: comments" {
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
	t.Run("a limit reads no more of a long thread than its page uses", func(t *testing.T) {
		// A page of 10 and the stubsNamed past them, and one to say there are more, is all it
		// uses: three pages of 50, not the budget's worth of 200-byte comments.
		shortPages = nil
		rep := ask(read(map[string]string{"repo": "app", "issue": "16", "part": "comments", "limit": "10"}))
		if !rep.OK || !strings.Contains(rep.Out, "1000 comment(s) on the issue, oldest first, from the first: 10 here, comment 5000 to comment 5009") ||
			!strings.Contains(rep.Out, "990 more past comment 5009: read on with part: comments, after: 5009") {
			t.Errorf("the page: %.400q", rep.Out)
		}
		if fmt.Sprint(shortPages) != "[1 2 3]" {
			t.Errorf("a page of 10 asked the pages %v", shortPages)
		}
		// So does an overview's window on the newest, from the last page back (the page past
		// the last is asked for comments made since the count).
		shortPages = nil
		if rep := ask(read(map[string]string{"repo": "app", "issue": "16", "limit": "10"})); !rep.OK ||
			!strings.Contains(rep.Out, "1000 comment(s) on the issue, oldest first: the newest 10 here, from comment 5990, ") {
			t.Errorf("the overview: %.400q", rep.Out)
		}
		if fmt.Sprint(shortPages) != "[20 21 19 18]" {
			t.Errorf("an overview of 10 asked the pages %v", shortPages)
		}
		// With no limit, the budget alone says how much is read.
		shortPages = nil
		if rep := ask(read(map[string]string{"repo": "app", "issue": "16", "part": "comments"})); !rep.OK || len(shortPages) <= 3 {
			t.Errorf("a page of the budget asked the pages %v", shortPages)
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
		case strings.Contains(in.Query, "comments(") && in.Variables["id"] == "ENG-43":
			// 30 comments of 4 KiB, ids u00…u29, two of them replies, newest first as Linear lists them.
			var nodes []string
			for k := 29; k >= 0; k-- {
				parent := "null"
				if k == 11 || k == 27 {
					parent = fmt.Sprintf(`{"id":"u%02d"}`, k-1)
				}
				nodes = append(nodes, fmt.Sprintf(`{"id":"u%02d","createdAt":"2026-10-21T10:%02d:00.000Z","body":%q,"user":{"name":"Bo","displayName":"bo"},"parent":%s}`,
					k, k, strings.Repeat("w", 4<<10), parent))
			}
			fmt.Fprintf(w, `{"data":{"issue":{"identifier":"ENG-43","title":"a long one","url":"https://linear.app/x/issue/ENG-43","description":"short",
				"state":{"name":"Todo","type":"unstarted"},"labels":{"nodes":[]},"comments":{"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}}`, strings.Join(nodes, ","))
		case strings.Contains(in.Query, "comment(id:"):
			if in.Variables["id"] != "u27" {
				_, _ = w.Write([]byte(`{"data":{"comment":null}}`))
				return
			}
			fmt.Fprintf(w, `{"data":{"comment":{"id":"u27","createdAt":"2026-10-21T10:27:00.000Z","body":%q,"user":{"name":"Bo","displayName":"bo"},"parent":{"id":"u26"},"issue":{"identifier":"ENG-43"}}}}`,
				strings.Repeat("é", 10<<10))
		case strings.Contains(in.Query, "comments("):
			if in.Variables["id"] != "ENG-42" {
				_, _ = w.Write([]byte(`{"data":{"issue":null}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"issue":{"identifier":"ENG-42","title":"the roof leaks","url":"https://linear.app/x/issue/ENG-42","priorityLabel":"High",
				"createdAt":"2026-10-20T09:00:00.000Z","updatedAt":"2026-10-22T09:00:00.000Z","description":"when\nit rains",
				"state":{"name":"In Progress","type":"started"},"creator":{"name":"Ana A","displayName":"ana"},"assignee":{"name":"Zed Z","displayName":""},
				"labels":{"nodes":[{"name":"bug"},{"name":"roof"}]},"project":{"name":"Roof"},"cycle":{"number":12},"parent":{"identifier":"ENG-40"},
				"comments":{"pageInfo":{"hasNextPage":false},"nodes":[
					{"id":"c2","createdAt":"2026-10-21T11:00:00.000Z","body":"on it","user":{"name":"Zed Z","displayName":"zed"},"parent":{"id":"c1"}},
					{"id":"c1","createdAt":"2026-10-21T10:00:00.000Z","body":"here too\nsince Monday","user":null}]}}}}`))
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
			"2 comment(s), oldest first\n" +
			"2026-10-21T10:00:00.000Z (nobody) (comment c1): here too\n    since Monday\n" +
			"2026-10-21T11:00:00.000Z zed (comment c2, in reply to c1): on it"
		if !rep.OK || rep.Out != want {
			t.Fatalf("reply: %+v\nwant:\n%s", rep, want)
		}
		if rep := ask(Request{Op: OpLinearIssueRead, Fields: map[string]string{"issue": "ENG-9"}}); rep.Refused != "no issue ENG-9 this credential can see" {
			t.Errorf("an issue that is not there: %+v", rep)
		}
	})
	t.Run("TestALinearReadPagesByIdAndReadsOneWhole", func(t *testing.T) {
		held := tk
		held.ResultBudget = 32 << 10
		read := func(fields map[string]string) Reply {
			fields["issue"] = "ENG-43"
			return s.answer(held, frame(t, Request{Op: OpLinearIssueRead, Fields: fields}))
		}
		rep := read(map[string]string{})
		if !rep.OK || len(rep.Out) > 32<<10 {
			t.Fatalf("the overview, %d bytes: %+v", len(rep.Out), rep.Refused)
		}
		// The newest that fit are whole, the rest named by their ids; a reply says to which.
		for _, want := range []string{
			"30 comment(s), oldest first: the newest 7 here, from comment u23, 23 before them named; read them all in order with part: comments",
			"\n2026-10-21T10:00:00.000Z bo (comment u00): left out, 4096 bytes; read it whole with comment: u00\n",
			"\n2026-10-21T10:11:00.000Z bo (comment u11, in reply to u10): left out, 4096 bytes; read it whole with comment: u11\n",
			"\n2026-10-21T10:27:00.000Z bo (comment u27, in reply to u26): www",
			"\n2026-10-21T10:29:00.000Z bo (comment u29): www",
		} {
			if !strings.Contains(rep.Out, want) {
				t.Errorf("the overview lacks %q", want)
			}
		}
		// A page, oldest first from past a comment it named.
		rep = read(map[string]string{"part": "comments", "after": "u04", "limit": "5"})
		if !rep.OK || !strings.Contains(rep.Out, "\n30 comment(s), oldest first, from past comment u04: 5 here, comment u05 to comment u09\n2026-10-21T10:05:00.000Z bo (comment u05): www") ||
			!strings.Contains(rep.Out, "\n20 more past comment u09: read on with part: comments, after: u09\n") || strings.Contains(rep.Out, "(comment u10): www") {
			t.Errorf("a page past u04: %+v", rep.Refused)
		}
		if rep := read(map[string]string{"part": "comments", "after": "u99"}); rep.Refused != "no comment u99 among the comments of ENG-43; read them from the first with part: comments" {
			t.Errorf("an after that is not among them: %+v", rep)
		}
		// One comment by its id, whole, and on by offset where it is larger than the result.
		held.ResultBudget = 8 << 10
		rep = read(map[string]string{"comment": "u27"})
		head, _, _ := strings.Cut(rep.Out, "\n    ")
		_, next, ok := strings.Cut(head, "; the rest with offset: ")
		if !rep.OK || !ok || !strings.HasPrefix(head, "ENG-43: comment u27 by bo, 2026-10-21T10:27:00.000Z, in reply to u26, as its author wrote it, bytes 0-") {
			t.Fatalf("comment u27: %.200q", rep.Out)
		}
		rep = read(map[string]string{"comment": "u27", "offset": next})
		if !rep.OK || !strings.Contains(rep.Out, ", bytes "+next+"-") {
			t.Errorf("comment u27 from %s: %.200q", next, rep.Out)
		}
		held.ResultBudget = 32 << 10
		if rep := read(map[string]string{"comment": "u27"}); !rep.OK || strings.Count(rep.Out, "é") != 10<<10 {
			t.Errorf("comment u27 in 32 KiB is not whole: %.200q", rep.Out)
		}
		if rep := read(map[string]string{"comment": "u05"}); rep.Refused != "no comment u05 this credential can see" {
			t.Errorf("a comment that is not there: %+v", rep)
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

// `before` IS READ ON ALL THREE READS, through the runner as a task asks it (the ops table, the
// misread check, the step): a GitHub issue's comments, a pull request's conversation and a Linear
// issue's comments, each the items just older than the one named, oldest first. Linear's comments
// that share a second keep Linear's listing order (ENG-1389), and an id not among them is
// refused naming the call that starts again. The issue's overview names `before`.
func TestABeforeIsReadOnAllThreeReads(t *testing.T) {
	comments := func(r *http.Request, first int) []map[string]any {
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		out := []map[string]any{}
		for i := (page - 1) * per; per > 0 && page > 0 && i < min(page*per, 120); i++ {
			out = append(out, map[string]any{"id": first + i, "user": map[string]any{"login": "bo"}, "created_at": "t", "body": strings.Repeat("c", 400)})
		}
		return out
	}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out any
		switch r.URL.Path {
		case "/repos/acme/app/issues/5":
			out = map[string]any{"number": 5, "title": "an issue", "state": "open", "comments": 120, "repository_url": "https://api.github.com/repos/acme/app"}
		case "/repos/acme/app/issues/5/comments":
			out = comments(r, 5000)
		case "/repos/acme/app/pulls/7":
			out = map[string]any{"number": 7, "title": "a pr", "state": "open", "comments": 120, "head": map[string]any{"ref": "f"}, "base": map[string]any{"ref": "main"}}
		case "/repos/acme/app/issues/7/comments":
			out = comments(r, 7000)
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer forge.Close()
	linearAPI := tiedIssue(t, 4, "b")
	s := &Server{Log: io.Discard, Services: Services{GitHubAPI: forge.URL, LinearAuth: Holds("lin_api_x"), LinearAPI: linearAPI.URL},
		Ceilings: performs("github", "github-issue", "linear-issue")}
	tk := Task{ID: "b1", Workspace: githubTree("acme/app", "https://github.com/acme/app.git"), Launch: within([]string{"acme/app"}, "github", "github-issue", "linear-issue"),
		Credential: func(workspace.Repo) (string, error) { return "tok", nil }, ResultBudget: 32 << 10, hints: newReadHints()}
	ask := func(req Request) Reply { return s.answer(tk, frame(t, req)) }

	rep := ask(Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "5", "part": "comments", "before": "5100", "limit": "3"}})
	if !rep.OK || !strings.Contains(rep.Out, "120 comment(s) on the issue, oldest first, just before comment 5100: 3 here, comment 5097 to comment 5099\n97 older before comment 5097: read back with part: comments, before: 5097") {
		t.Errorf("github-issue.read before 5100: %+v", rep)
	}
	rep = ask(Request{Op: OpGitHubIssueRead, Fields: map[string]string{"repo": "app", "issue": "5"}})
	if !rep.OK || !strings.Contains(rep.Out, "or back from the oldest here with part: comments, before: 50") {
		t.Errorf("the issue's overview names no before: %+v", rep)
	}
	rep = ask(Request{Op: OpGitHubReadPR, Fields: map[string]string{"repo": "app", "pr": "7", "part": "comments", "before": "7002"}})
	if !rep.OK || !strings.Contains(rep.Out, "120 comment(s) on the conversation, oldest first, just before comment 7002: 2 here, comment 7000 to comment 7001") ||
		!strings.HasSuffix(rep.Out, "\nthat is the first of them") {
		t.Errorf("github-read-pr part comments before 7002: %+v", rep)
	}

	// Linear, the ties kept in Linear's order: the items before the one named in the read's order,
	// which is the reverse of Linear's listing.
	var order []string
	for k := len(eng1389) - 1; k >= 0; k-- {
		order = append(order, eng1389[k][1])
	}
	at := len(order) / 2
	rep = ask(Request{Op: OpLinearIssueRead, Fields: map[string]string{"issue": "ENG-1389", "part": "comments", "before": order[at], "limit": "4"}})
	held := regexp.MustCompile(`\(comment ([0-9a-f]+)\): b`).FindAllStringSubmatch(rep.Out, -1)
	var got []string
	for _, m := range held {
		got = append(got, m[1])
	}
	if !rep.OK || strings.Join(got, " ") != strings.Join(order[at-4:at], " ") ||
		!strings.Contains(rep.Out, fmt.Sprintf("just before comment %s: 4 here, comment %s to comment %s", order[at], order[at-4], order[at-1])) {
		t.Errorf("linear-issue.read before %s: got %v, want %v\n%+v", order[at], got, order[at-4:at], rep)
	}
	if rep := ask(Request{Op: OpLinearIssueRead, Fields: map[string]string{"issue": "ENG-1389", "part": "comments", "before": "nope"}}); rep.Refused != "no comment nope among the comments of ENG-1389; read them from the first with part: comments" {
		t.Errorf("a Linear before not among them: %+v", rep)
	}
}
