package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// partsForge is pull request 7 of acme/app at a fake GitHub for change 2's parts. It answers only
// what the live API was seen to give, in no order the code may rest on: listings paged by
// per_page and page, in the order the test gave them (not by id, nor by name); a branch's tip at
// git/ref/heads/<branch>; and GraphQL at /graphql, which answers 200 with `errors` where it
// fails, as GitHub's does. Every request's path is kept.
type partsForge struct {
	t              *testing.T
	pr             map[string]any
	tips           map[string]string
	files, commits []map[string]any
	diffComments   []map[string]any
	runs, statuses []map[string]any
	graphql        func(query string, vars map[string]any) string
	mu             sync.Mutex
	asked          []string
	*httptest.Server
}

func newPartsForge(t *testing.T, pr map[string]any) *partsForge {
	f := &partsForge{t: t, pr: pr, tips: map[string]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

// page is the page of items a listing request asks for, by per_page and page.
func page(r *http.Request, items []map[string]any) []map[string]any {
	per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	pg, _ := strconv.Atoi(r.URL.Query().Get("page"))
	out := []map[string]any{}
	for i := (pg - 1) * per; per > 0 && pg > 0 && i < min(pg*per, len(items)); i++ {
		out = append(out, items[i])
	}
	return out
}

func (f *partsForge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.asked = append(f.asked, r.URL.Path)
	f.mu.Unlock()
	var out any
	sha, _ := f.pr["head"].(map[string]any)["sha"].(string)
	checks := "/repos/acme/app/commits/" + sha
	switch p := r.URL.Path; {
	case p == "/graphql" && r.Method == http.MethodPost:
		var in struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if f.graphql == nil {
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"not served here"}]}`))
			return
		}
		_, _ = w.Write([]byte(f.graphql(in.Query, in.Variables)))
		return
	case p == "/repos/acme/app/pulls/7":
		out = f.pr
	case strings.HasPrefix(p, "/repos/acme/app/git/ref/heads/"):
		tip, ok := f.tips[strings.TrimPrefix(p, "/repos/acme/app/git/ref/heads/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		out = map[string]any{"ref": strings.TrimPrefix(p, "/repos/acme/app/git/"), "object": map[string]any{"type": "commit", "sha": tip}}
	case p == "/repos/acme/app/pulls/7/files":
		out = page(r, f.files)
	case p == "/repos/acme/app/pulls/7/commits":
		out = page(r, f.commits)
	case p == "/repos/acme/app/pulls/7/comments":
		out = page(r, f.diffComments)
	case p == "/repos/acme/app/pulls/7/reviews", p == "/repos/acme/app/issues/7/comments":
		out = []any{}
	case sha != "" && p == checks+"/check-runs":
		out = map[string]any{"total_count": len(f.runs), "check_runs": page(r, f.runs)}
	case sha != "" && p == checks+"/status":
		out = map[string]any{"state": "pending", "sha": sha, "total_count": len(f.statuses), "statuses": page(r, f.statuses)}
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

// read is ReadGitHubPR of pull request 7 at the forge.
func (f *partsForge) read(a readArgs) (string, string, error) {
	if a.budget == 0 {
		a.budget = 32 << 10
	}
	return ReadGitHubPR(context.Background(), f.Client(), "tok", f.URL, "acme", "app", 7, a)
}

// sha is a full commit id made of one hex digit.
func sha(c byte) string { return strings.Repeat(string(c), 40) }

// pull is a pull request's payload: base main, head f from acme/app, at head.
func pull(head string) map[string]any {
	return map[string]any{"number": 7, "title": "parts", "state": "open", "html_url": "https://github.com/acme/app/pull/7",
		"user": map[string]any{"login": "ana"}, "created_at": "c", "updated_at": "u",
		"base":          map[string]any{"ref": "main", "sha": sha('b'), "repo": map[string]any{"full_name": "acme/app", "default_branch": "main"}},
		"head":          map[string]any{"ref": "f", "sha": head, "repo": map[string]any{"full_name": "acme/app"}},
		"changed_files": 3, "additions": 10, "deletions": 2, "commits": 2}
}

// recordedAs is a checkout whose record is rec, by branch.
func recordedAs(rec map[string]string, shell, fetch bool) *prCheckout {
	return &prCheckout{
		recorded: func(b string) (string, bool) { id, ok := rec[b]; return id, ok },
		shell:    shell, fetch: fetch,
	}
}

// A HEAD IN ANOTHER REPOSITORY IS NEVER MATCHED BY NAME, whatever its branch is called: a fork's
// `main` while the checkout has a mirror/main, and a head whose repository is gone. The overview
// and part: files say why, hand out no commits and print no command, naming no git-fetch, which
// cannot bring it; part: files still lists the files.
func TestAForkHasNoDiffAndNoCommand(t *testing.T) {
	for _, headRepo := range []any{map[string]any{"full_name": "someone/app"}, nil} {
		pr := pull(sha('9'))
		pr["head"] = map[string]any{"ref": "main", "label": "someone:main", "sha": sha('9'), "repo": headRepo}
		f := newPartsForge(t, pr)
		f.tips["main"] = sha('b')
		f.files = []map[string]any{{"filename": "a.go", "status": "modified", "additions": 1, "deletions": 1}}
		c := recordedAs(map[string]string{"main": sha('b')}, true, true)
		where := "the fork someone/app"
		if headRepo == nil {
			where = "a repository that is gone"
		}
		out, refused, err := f.read(readArgs{checkout: c})
		if err != nil || refused != "" || !strings.Contains(out, "\nthe head is in "+where+", not in this repository: its commits are not in this checkout") ||
			strings.Contains(out, "git diff ") || strings.Contains(out, "the commits to diff") || strings.Contains(out, "git-fetch") {
			t.Errorf("%s: the overview: %v %q\n%s", where, err, refused, out)
		}
		out, refused, err = f.read(readArgs{part: "files", checkout: c})
		if err != nil || refused != "" || !strings.Contains(out, "\nthe head is in "+where) || strings.Contains(out, "git diff ") ||
			strings.Contains(out, "the commits to diff") || !strings.Contains(out, "\nmodified a.go +1 -1") {
			t.Errorf("%s: part: files: %v %q\n%s", where, err, refused, out)
		}
	}
}

// PART: FILES LISTS EVERY FILE UNDER THE RULE: 250 files, listed in no order of their names, one
// renamed, walked on by `after` and back by `before`, each once; with the checkout's notice and
// the commits to diff them by and the command. Past GitHub's 3000, the rest are counted, and for a
// task with a shell the `git diff` that lists them named.
func TestPartFilesListsEveryFileUnderTheRule(t *testing.T) {
	pr := pull(sha('a'))
	pr["changed_files"] = 250
	f := newPartsForge(t, pr)
	f.tips["main"] = sha('b')
	var want []string
	for i := range 250 {
		// Names out of any order: a shuffle by a step prime to 250.
		k := (i * 97) % 250
		name := fmt.Sprintf("dir %d/f%03d.go", k%7, k)
		file := map[string]any{"filename": name, "status": "modified", "additions": k, "deletions": 1}
		if i == 40 {
			file["status"], file["previous_filename"] = "renamed", "old/name.go"
		}
		f.files = append(f.files, file)
		want = append(want, name)
	}
	c := recordedAs(map[string]string{"main": sha('b'), "f": sha('a')}, true, true)
	read := func(a readArgs) string {
		t.Helper()
		a.part, a.checkout, a.budget = "files", c, 8<<10
		out, refused, err := f.read(a)
		if err != nil || refused != "" || len(out) > 8<<10 {
			t.Fatalf("%+v: %v %q, %d bytes", a, err, refused, len(out))
		}
		return out
	}
	line := regexp.MustCompile(`(?m)^(?:modified|renamed) (?:old/name\.go -> )?(.+) \+\d+ -\d+$`)
	paths := func(out string) []string {
		var got []string
		for _, m := range line.FindAllStringSubmatch(out, -1) {
			got = append(got, m[1])
		}
		return got
	}
	out := read(readArgs{})
	// The files are in GitHub's order, and their lines say so, not oldest first (the person's
	// words, 2).
	if !strings.Contains(out, "\n250 file(s), in the order GitHub lists them, from the first: ") {
		t.Errorf("part: files does not say its order:\n%.600s", out)
	}
	if back := read(readArgs{before: want[200], limit: 5}); !strings.Contains(back, "file(s), in the order GitHub lists them, just before file "+want[200]+": ") ||
		!strings.Contains(back, " earlier before file ") || strings.Contains(back, "older") {
		t.Errorf("part: files back does not say its order:\n%.600s", back)
	}
	for _, want := range []string{
		"\nthe checkout has the pull request's commits: mirror/main at " + sha('b') + ", as on GitHub; mirror/f at " + sha('a') + ", as on GitHub",
		"\nthe commits to diff them by in the checkout: base " + sha('b') + ", head " + sha('a') + "\n",
		"\nto diff them in the checkout: git diff " + sha('b') + "..." + sha('a'),
		"\nrenamed old/name.go -> " + want[40] + " +",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("part: files lacks %q:\n%.800s", want, out)
		}
	}
	var forward []string
	const on = "read on with part: files, after: "
	for range 100 {
		forward = append(forward, paths(out)...)
		i := strings.Index(out, on)
		if i < 0 {
			if !strings.Contains(out, "that is the last of them") {
				t.Fatalf("the walk on ends with no way on: %.300s", out)
			}
			break
		}
		after, _, _ := strings.Cut(out[i+len(on):], "\n")
		out = read(readArgs{after: after})
	}
	if strings.Join(forward, "|") != strings.Join(want, "|") {
		t.Errorf("the walk on read %d files, want each of 250 once in the listing's order", len(forward))
	}
	// Back from the last, by the before each page names.
	var back []string
	before := want[249]
	back = append(back, before)
	for range 100 {
		out = read(readArgs{before: before})
		back = append(paths(out), back...)
		i := strings.Index(out, "read back with part: files, before: ")
		if i < 0 {
			if !strings.Contains(out, "that is the first of them") {
				t.Fatalf("the walk back ends with no way on: %.300s", out)
			}
			break
		}
		before, _, _ = strings.Cut(out[i+len("read back with part: files, before: "):], "\n")
	}
	if strings.Join(back, "|") != strings.Join(want, "|") {
		t.Errorf("the walk back read %d files, want each of 250 once in the listing's order", len(back))
	}

	// Past GitHub's 3000.
	big := pull(sha('a'))
	big["changed_files"] = 3005
	g := newPartsForge(t, big)
	for i := range 3000 {
		g.files = append(g.files, map[string]any{"filename": fmt.Sprintf("g%04d", 2999-i), "status": "added", "additions": 1})
	}
	out, refused, err := g.read(readArgs{part: "files", after: "g0001", checkout: c})
	if err != nil || refused != "" || !strings.HasSuffix(out, "that is the last of them; GitHub lists 3000 of the 3005 files changed, and 5 more are not listed: in the checkout, git diff --name-status "+
		sha('b')+"..."+sha('a')+" lists every one") {
		t.Errorf("past 3000: %v %q\n%.300s", err, refused, out[max(0, len(out)-300):])
	}
	// With no commits handed out (nothing recorded), or no shell, no command is named.
	none := recordedAs(map[string]string{}, true, true)
	noShell := recordedAs(map[string]string{"main": sha('b'), "f": sha('a')}, false, true)
	for _, c := range []*prCheckout{none, noShell} {
		out, refused, err = g.read(readArgs{part: "files", after: "g0001", checkout: c})
		if err != nil || refused != "" || !strings.HasSuffix(out, "GitHub lists 3000 of the 3005 files changed, and 5 more are not listed: GitHub lists no more, and no read here does") {
			t.Errorf("past 3000 with no command: %v %q\n%.300s", err, refused, out[max(0, len(out)-300):])
		}
	}
}

// A FILE'S PATH IS NAMED AS IT IS (Scott's second review, finding 5): `after` and `before` are not
// trimmed, so a file whose name begins or ends with a space is a cursor like any other.
func TestAPathWithSpacesAtItsEndsIsACursor(t *testing.T) {
	f := newPartsForge(t, pull(sha('a')))
	f.files = []map[string]any{{"filename": " lead.go", "status": "added"}, {"filename": "mid.go", "status": "added"}, {"filename": "trail.go ", "status": "added"}}
	a, why := readArgsOf(OpGitHubReadPR, map[string]string{"part": "files", "after": " lead.go"})
	if why != "" || a.after != " lead.go" {
		t.Fatalf("after %q: %q", a.after, why)
	}
	if out, refused, err := f.read(readArgs{part: "files", after: " lead.go"}); err != nil || refused != "" || !strings.Contains(out, "from past file  lead.go: 2 here, file mid.go to file trail.go ") {
		t.Errorf("after a leading space: %v %q\n%s", err, refused, out)
	}
	if out, refused, err := f.read(readArgs{part: "files", before: "trail.go "}); err != nil || refused != "" || !strings.Contains(out, "just before file trail.go : 2 here, file  lead.go to file mid.go") {
		t.Errorf("before a trailing space: %v %q\n%s", err, refused, out)
	}
}

// closingPages answers GitHub's GraphQL for the overview: the issues a merge closes, 100 of this
// repository's on a first page and one of acme/other's on a second, through an opaque cursor. A
// query that asks for anything else (the review threads' count, which the overview no longer
// asks beside it: Scott's third review, point 2) is refused.
func closingPages() func(string, map[string]any) string {
	return func(query string, vars map[string]any) string {
		if !strings.Contains(query, "closingIssuesReferences") || strings.Contains(query, "reviewThreads") {
			return `{"data":null,"errors":[{"message":"unexpected query"}]}`
		}
		var nodes []string
		next, cursor := false, ""
		switch vars["after"] {
		case nil:
			for i := 100; i >= 1; i-- {
				nodes = append(nodes, fmt.Sprintf(`{"number":%d,"repository":{"nameWithOwner":"acme/app"}}`, i))
			}
			next, cursor = true, "Y3Vyc29yOnYyOpHOAAA"
		case "Y3Vyc29yOnYyOpHOAAA":
			// A null node, as one the token cannot see may be: named as nothing (Scott's second review,
			// finding 4).
			nodes = append(nodes, `{"number":3,"repository":{"nameWithOwner":"acme/other"}}`, `null`)
		default:
			return `{"data":null,"errors":[{"message":"a cursor it did not give"}]}`
		}
		return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"totalCount":101,"pageInfo":{"hasNextPage":%v,"endCursor":%q},"nodes":[%s]}}}}}`,
			next, cursor, strings.Join(nodes, ","))
	}
}

// THE OVERVIEW SAYS WHAT THE CHECKOUT HAS AND WHAT A MERGE CLOSES: the issues a merge of the pull
// request would close, by id, every page of them; what it changes and the parts that read it;
// whether the checkout's mirror/main and mirror/f are the pull request's, from the runner's record
// (the head moved on at GitHub here), naming git-fetch; for a task with a shell the `git diff` of
// the recorded commits by their ids (decided); and beside its flat comments on the diff, the
// part that reads them by thread (decided). A GraphQL answer with errors is a line that says it
// was not read, and the rest of the overview stands.
func TestTheOverviewSaysWhatTheCheckoutHasAndWhatAMergeCloses(t *testing.T) {
	b1, h1, h2 := sha('b'), sha('1'), sha('2')
	pr := pull(h2)
	pr["review_comments"] = 5
	f := newPartsForge(t, pr)
	f.tips["main"], f.tips["f"] = b1, h2
	f.graphql = closingPages()
	for i := range 5 {
		f.diffComments = append(f.diffComments, map[string]any{"id": 900 + i, "user": map[string]any{"login": "bo"}, "created_at": "t", "body": "x", "path": "a.go", "line": i + 1})
	}
	overview := func(c *prCheckout) string {
		t.Helper()
		out, refused, err := f.read(readArgs{checkout: c})
		if err != nil || refused != "" {
			t.Fatalf("%v %q", err, refused)
		}
		return out
	}
	full := overview(recordedAs(map[string]string{"main": b1, "f": h1}, true, true))
	var issues []string
	for i := 1; i <= 100; i++ {
		issues = append(issues, fmt.Sprintf("#%d", i))
	}
	slices.Reverse(issues)
	for _, want := range []string{
		"\na merge closes: " + strings.Join(issues, ", ") + ", acme/other#3\n",
		"\n3 file(s) changed, +10 -2: part: files; 2 commit(s): part: commits\n",
		"\nthe checkout is behind the pull request: mirror/f is at " + h1 + ", and its head on GitHub is at " + h2 + "; mirror/main at " + b1 + ", as on GitHub. A git-fetch brings the checkout up to GitHub",
		"\nthe commits to diff it by in the checkout: base " + b1 + ", head " + h1 + "\n",
		"\nto diff it in the checkout: git diff " + b1 + "..." + h1 + "\n",
		"\n5 comment(s) on the diff, oldest first; part: threads reads them grouped by thread, with whether each is resolved",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("the overview lacks %q:\n%s", want, full)
		}
	}
	// Every task is given the commits; only one with a shell the command (Scott's proposal).
	if out := overview(recordedAs(map[string]string{"main": b1, "f": h1}, false, true)); strings.Contains(out, "git diff") ||
		!strings.Contains(out, "\nthe commits to diff it by in the checkout: base "+b1+", head "+h1+"\n") {
		t.Errorf("a task with no shell:\n%s", out)
	}
	if out := overview(recordedAs(map[string]string{"main": b1, "f": h1}, true, false)); !strings.Contains(out, ". This task cannot bring them: its environment gives no git.fetch") ||
		strings.Contains(out, "git-fetch") {
		t.Errorf("a task that cannot fetch:\n%s", out)
	}
	if out := overview(recordedAs(map[string]string{"main": b1, "f": h2}, true, true)); !strings.Contains(out,
		"\nthe checkout has the pull request's commits: mirror/main at "+b1+", as on GitHub; mirror/f at "+h2+", as on GitHub\n") || strings.Contains(out, "git-fetch") {
		t.Errorf("a checkout that has them:\n%s", out)
	}

	// GraphQL fails, answering 200 with errors: said, and the rest as it was.
	f.graphql = func(string, map[string]any) string {
		return `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`
	}
	failed := overview(recordedAs(map[string]string{"main": b1, "f": h1}, true, true))
	if !strings.Contains(failed, "\nissues a merge would close: not read (GitHub's GraphQL: API rate limit exceeded)\n") {
		t.Errorf("a GraphQL failure is not said:\n%s", failed)
	}
	norm := regexp.MustCompile(`(?m)^(a merge closes|issues a merge would close).*$`)
	if norm.ReplaceAllString(failed, "") != norm.ReplaceAllString(full, "") {
		t.Errorf("a GraphQL failure changed the rest of the overview:\n%s\nwas:\n%s", failed, full)
	}

	// Into a branch that is not the default: GitHub closes the issues only on a merge into it.
	pr["base"] = map[string]any{"ref": "release", "sha": b1, "repo": map[string]any{"full_name": "acme/app", "default_branch": "main"}}
	f.tips["release"] = b1
	f.graphql = closingPages()
	out := overview(recordedAs(map[string]string{"release": b1, "f": h2}, true, true))
	if !strings.Contains(out, ", acme/other#3 (GitHub closes them only on a merge into main, the default branch of acme/app, and this pull request is into release)\n") {
		t.Errorf("into a branch that is not the default:\n%s", out)
	}
}

// THE CLOSES LINE SAYS WHAT GITHUB LISTS, AND ONLY WHERE A MERGE IS TO COME (Scott's third review,
// point 1): an open pull request with none listed reads "GitHub lists no issue this merge closes";
// a merged one names the issues GitHub lists as closed by it, and says nothing where there are
// none; a closed one has no line, and GitHub's GraphQL is not asked.
func TestTheClosesLineSaysWhatGitHubLists(t *testing.T) {
	none := func(string, map[string]any) string {
		return `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}`
	}
	one := func(string, map[string]any) string {
		return `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"pageInfo":{"hasNextPage":false},"nodes":[{"number":12,"repository":{"nameWithOwner":"acme/app"}}]}}}}}`
	}
	for _, tc := range []struct {
		state   string
		merged  bool
		graphql func(string, map[string]any) string
		want    string
	}{
		{"open", false, none, "\nGitHub lists no issue this merge closes\n"},
		{"open", false, one, "\na merge closes: #12\n"},
		{"closed", true, one, "\nGitHub lists these issues as closed by it: #12\n"},
		{"closed", true, none, ""},
		{"closed", false, one, ""},
	} {
		pr := pull(sha('a'))
		pr["state"], pr["merged"] = tc.state, tc.merged
		f := newPartsForge(t, pr)
		f.graphql = tc.graphql
		out, refused, err := f.read(readArgs{})
		if err != nil || refused != "" {
			t.Fatalf("%s merged %v: %v %q", tc.state, tc.merged, err, refused)
		}
		closes := regexp.MustCompile(`(?m)^.*(closes|closed by it).*$`).FindString(out)
		if tc.want != "" && !strings.Contains(out, tc.want) || tc.want == "" && closes != "" {
			t.Errorf("%s merged %v: the closes line is %q, want %q", tc.state, tc.merged, closes, tc.want)
		}
		if asked := slices.Contains(f.asked, "/graphql"); tc.state == "closed" && !tc.merged && asked {
			t.Errorf("a closed pull request asked GitHub's GraphQL what it closes")
		}
	}
}

// PART: COMMITS HOLDS WHOLE MESSAGES AND STUBS LONG ONES (decided): each commit with its whole
// message, and one too long for the page a stub naming `commit: <id>`, which reads it whole by the
// first digits of its id, on by `offset`, from the pull request's own listing with no other call.
// Digits that name two commits are refused naming both; a commit not in the pull request is
// refused. Past GitHub's 250 the rest are counted and, for a task with a shell, `git log` named.
func TestPartCommitsHoldsWholeMessagesAndStubsLongOnes(t *testing.T) {
	long := strings.Repeat("a long message line\n", 2<<10) // 40 KiB
	commit := func(id, date, msg string) map[string]any {
		return map[string]any{"sha": id, "commit": map[string]any{"message": msg, "author": map[string]any{"name": "Ana A", "date": date}},
			"author": map[string]any{"login": "ana"}}
	}
	ids := []string{"abcdef1" + strings.Repeat("1", 33), "abcdef1" + strings.Repeat("2", 33), "0123456" + strings.Repeat("3", 33), sha('4'), sha('5')}
	f := newPartsForge(t, pull(sha('a')))
	// Not in the order of their dates, nor of their ids.
	f.commits = []map[string]any{commit(ids[3], "2026-10-03", "fix: the third\n\nwith a body"), commit(ids[0], "2026-10-01", "the first"),
		commit(ids[4], "2026-10-02", long), commit(ids[2], "2026-10-05", "the fifth"), commit(ids[1], "2026-10-04", "the fourth")}
	out, refused, err := f.read(readArgs{part: "commits"})
	if err != nil || refused != "" {
		t.Fatal(err, refused)
	}
	for _, want := range []string{
		"5 commit(s), oldest first, from the first: 5 here, commit " + ids[3] + " to commit " + ids[1],
		"\n2026-10-03 Ana A (ana) (commit " + ids[3] + "): fix: the third\n    \n    with a body",
		"\n2026-10-02 Ana A (ana) (commit " + ids[4] + "): left out, 40960 bytes; read it whole with commit: " + ids[4],
		"\n2026-10-04 Ana A (ana) (commit " + ids[1] + "): the fourth",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("part: commits lacks %q:\n%.1000s", want, out)
		}
	}
	// The long one, whole, by offset.
	var got strings.Builder
	from := 0
	for range 10 {
		out, refused, err := f.read(readArgs{commit: ids[4][:7], offset: from})
		if err != nil || refused != "" || len(out) > 32<<10 {
			t.Fatalf("commit %s from %d: %v %q", ids[4][:7], from, err, refused)
		}
		head, body, _ := strings.Cut(out, "\n    ")
		got.WriteString(strings.ReplaceAll(body, "\n    ", "\n"))
		if !strings.Contains(head, "commit "+ids[4]+" by Ana A (ana), 2026-10-02, its message as its author wrote it") {
			t.Errorf("its line: %q", head)
		}
		_, next, more := strings.Cut(head, "; the rest with offset: ")
		if !more {
			break
		}
		from, _ = strconv.Atoi(next)
	}
	if got.String() != long {
		t.Errorf("the long message read on is %d bytes of %d", got.Len(), len(long))
	}
	if _, refused, _ := f.read(readArgs{commit: "abcdef1"}); refused != fmt.Sprintf("commit abcdef1 names 2 commits of pull request #7: %s, %s; give more of its digits", ids[0], ids[1]) {
		t.Errorf("an ambiguous commit: %q", refused)
	}
	if _, refused, _ := f.read(readArgs{commit: "9999999"}); refused != "no commit 9999999 among the commits of pull request #7" {
		t.Errorf("a commit not in the pull request: %q", refused)
	}
	for _, p := range f.asked {
		if strings.HasPrefix(p, "/repos/acme/app/commits/") && !strings.HasSuffix(p, "/check-runs") && !strings.HasSuffix(p, "/status") {
			t.Errorf("a commit was read by its own route: %s", p)
		}
	}
	// after and before by place, with a short id.
	if out, _, _ := f.read(readArgs{part: "commits", after: ids[0][:8]}); !strings.Contains(out, "from past commit "+ids[0][:8]+": 3 here, commit "+ids[4]+" to commit "+ids[1]) {
		t.Errorf("after a short id:\n%.400s", out)
	}
	if out, _, _ := f.read(readArgs{part: "commits", before: ids[4]}); !strings.Contains(out, "just before commit "+ids[4]+": 2 here, commit "+ids[3]+" to commit "+ids[0]) {
		t.Errorf("before:\n%.400s", out)
	}
	// Digits that name two commits are refused as a cursor as they are by commit: (review 1,
	// finding 4), not taken to be the first of them.
	for _, a := range []readArgs{{part: "commits", after: "abcdef1"}, {part: "commits", before: "abcdef1"}} {
		if _, refused, _ := f.read(a); refused != fmt.Sprintf("commit abcdef1 names 2 commits of pull request #7: %s, %s; give more of its digits", ids[0], ids[1]) {
			t.Errorf("an ambiguous cursor %+v: %q", a, refused)
		}
	}

	// Past GitHub's 250.
	many := pull(sha('a'))
	many["commits"] = 260
	g := newPartsForge(t, many)
	g.tips["main"] = sha('b')
	for i := range 250 {
		g.commits = append(g.commits, commit(fmt.Sprintf("%040x", 1000+i), "d", "c"))
	}
	c := recordedAs(map[string]string{"main": sha('b'), "f": sha('a')}, true, true)
	out, refused, err = g.read(readArgs{part: "commits", after: fmt.Sprintf("%040x", 1000+240), checkout: c})
	if err != nil || refused != "" || !strings.HasSuffix(out, "that is the last of them; GitHub lists 250 of the 260 commits, and 10 more are not listed: in the checkout, git log "+
		sha('b')+".."+sha('a')+" lists every one") {
		t.Errorf("past 250, with a shell: %v %q\n%s", err, refused, out[max(0, len(out)-300):])
	}
	c.shell = false
	if out, _, _ := g.read(readArgs{part: "commits", after: fmt.Sprintf("%040x", 1000+240), checkout: c}); !strings.HasSuffix(out, "10 more are not listed: GitHub lists no more, and no read here does") {
		t.Errorf("past 250, with no shell:\n%s", out[max(0, len(out)-300):])
	}
}

// PART: CHECKS LISTS EVERY CHECK BY NAME (decided): 150 check runs over two pages, listed in no
// order of their names and mixing failing, unfinished, passing and skipped, and 3 commit statuses.
// Each line has its state and its link, a failing one its conclusion; ids are run-N and
// status-N; walks on by `after` and back by `before` each read all 153 once, every page under
// the counts of them all. The overview counts all 153 (no longer the first page alone), names
// part: checks, and still lists the failing first.
func TestPartChecksListsEveryCheckByName(t *testing.T) {
	f := newPartsForge(t, pull(sha('a')))
	conclusions := []string{"failure", "", "success", "skipped", "success", "timed_out"}
	for i := range 150 {
		k := (i * 37) % 150 // names out of order
		run := map[string]any{"id": 5000 + i, "name": fmt.Sprintf("check %03d", k), "status": "completed", "conclusion": conclusions[k%6], "html_url": fmt.Sprintf("https://ci/run/%d", 5000+i)}
		if conclusions[k%6] == "" {
			run["status"], run["conclusion"] = "in_progress", nil
		}
		f.runs = append(f.runs, run)
	}
	f.statuses = []map[string]any{
		{"id": 3, "context": "check 010", "state": "failure", "target_url": "https://ci/s/3"},
		{"id": 1, "context": "deploy", "state": "pending", "target_url": "https://ci/s/1"},
		{"id": 2, "context": "a lint", "state": "success", "target_url": "https://ci/s/2"},
	}
	counts := "\nchecks on aaaaaaaaa: 51 failing, 26 not done, 51 passing, 25 skipped"
	line := regexp.MustCompile(`(?m)^(failing|not done|passing|skipped): (.+) \((check run|commit status) ((?:run|status)-\d+), ([a-z_]+)\) (https://\S+)$`)
	read := func(a readArgs) (string, [][]string) {
		t.Helper()
		a.part, a.budget = "checks", 8<<10
		out, refused, err := f.read(a)
		if err != nil || refused != "" || len(out) > 8<<10 {
			t.Fatalf("%+v: %v %q, %d bytes", a, err, refused, len(out))
		}
		if !strings.Contains(out, counts+"\n") {
			t.Errorf("a page does not restate the counts:\n%.300s", out)
		}
		return out, line.FindAllStringSubmatch(out, -1)
	}
	var on []string
	out, lines := read(readArgs{})
	// The checks are by name, and their lines say so, not oldest first (the person's words, 2).
	if !strings.Contains(out, counts+"\n153 check(s), by name, from the first: ") || strings.Contains(out, "oldest") {
		t.Errorf("part: checks does not say its order:\n%.600s", out)
	}
	if back, _ := read(readArgs{before: "status-1", limit: 5}); !strings.Contains(back, "153 check(s), by name, just before check status-1: ") ||
		!strings.Contains(back, " earlier before check ") || strings.Contains(back, "older") {
		t.Errorf("part: checks back does not say its order:\n%.600s", back)
	}
	for range 50 {
		for _, l := range lines {
			on = append(on, l[2]+" "+l[4])
			if l[1] == "failing" && (l[5] == "" || !strings.HasPrefix(l[6], "https://ci/")) {
				t.Errorf("a failing check without its conclusion or link: %q", l[0])
			}
		}
		i := strings.Index(out, "read on with part: checks, after: ")
		if i < 0 {
			break
		}
		after, _, _ := strings.Cut(out[i+len("read on with part: checks, after: "):], "\n")
		out, lines = read(readArgs{after: after})
	}
	if len(on) != 153 || !slices.IsSortedFunc(on, strings.Compare) {
		t.Errorf("the walk on read %d checks, sorted %v: %v", len(on), slices.IsSorted(on), on)
	}
	if !slices.Contains(on, "check 010 status-3") {
		t.Errorf("the status beside a run of the same name is not read: %v", on)
	}
	var back []string
	last := on[len(on)-1]
	before := last[strings.LastIndex(last, " ")+1:]
	back = append(back, last)
	for range 50 {
		out, lines = read(readArgs{before: before})
		var page []string
		for _, l := range lines {
			page = append(page, l[2]+" "+l[4])
		}
		back = append(page, back...)
		i := strings.Index(out, "read back with part: checks, before: ")
		if i < 0 {
			break
		}
		before, _, _ = strings.Cut(out[i+len("read back with part: checks, before: "):], "\n")
	}
	if strings.Join(back, "|") != strings.Join(on, "|") {
		t.Errorf("the walk back read %d checks, want the 153 of the walk on", len(back))
	}
	if _, refused, _ := f.read(readArgs{part: "checks", after: "run-1"}); !strings.HasPrefix(refused, "no check run-1 among the checks on aaaaaaaaa") || !strings.HasSuffix(refused, "read them from the first with part: checks") {
		t.Errorf("a check not among them: %q", refused)
	}

	// The overview: all of them counted, the failing named first, part: checks named.
	out, refused, err := f.read(readArgs{})
	if err != nil || refused != "" || !strings.Contains(out, counts+"; part: checks lists every one by name\n  failing: ") ||
		!strings.Contains(out, "not named here: part: checks reads every check") {
		t.Errorf("the overview's checks: %v %q\n%s", err, refused, out)
	}
	if i, j := strings.LastIndex(out, "\n  failing: "), strings.Index(out, "\n  not done: "); j >= 0 && i > j {
		t.Errorf("the overview does not list the failing first")
	}
}

// threadsGraphQL answers GitHub's GraphQL for a pull request's review threads, threads a page
// through opaque cursors, as many a page as the query asks for (`first: N`).
func threadsGraphQL(t *testing.T, threads []string) func(string, map[string]any) string {
	first := regexp.MustCompile(`reviewThreads\(first: (\d+)`)
	return func(query string, vars map[string]any) string {
		m := first.FindStringSubmatch(query)
		if m == nil {
			if strings.Contains(query, "closingIssuesReferences") {
				return `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}`
			}
			return `{"data":null,"errors":[{"message":"unexpected query"}]}`
		}
		per, _ := strconv.Atoi(m[1])
		from := 0
		if after, ok := vars["after"].(string); ok {
			if _, err := fmt.Sscanf(after, "Y3Vyc29y%d==", &from); err != nil {
				return `{"data":null,"errors":[{"type":"INVALID_CURSOR_ARGUMENTS","message":"bad cursor"}]}`
			}
		}
		to := min(len(threads), from+per)
		return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"reviewThreads":{"totalCount":%d,"pageInfo":{"hasNextPage":%v,"endCursor":"Y3Vyc29y%d=="},"nodes":[%s]}}}}}`,
			len(threads), to < len(threads), to, strings.Join(threads[from:to], ","))
	}
}

// PART: THREADS GROUPS THE COMMENTS ON THE DIFF BY THREAD, WITH RESOLVED STATE: each thread by its
// id, whether it is resolved and by whom, outdated, its file and line; its comments in order with
// their REST ids and the one each replies to; a thread too long for the result named with each
// comment's stub, never cut. Paged by place over GraphQL's cursors both ways, with node ids in no
// order. A GraphQL answer with errors is an error, never an empty part; and part: diff-comments
// still reads the same comments as one list (decided).
func TestPartThreadsGroupsDiffCommentsWithResolvedState(t *testing.T) {
	comment := func(id int, at, body string, reply int) string {
		r := "null"
		if reply != 0 {
			r = fmt.Sprintf(`{"databaseId":%d}`, reply)
		}
		return fmt.Sprintf(`{"databaseId":%d,"createdAt":%q,"body":%q,"author":{"login":"bo"},"replyTo":%s}`, id, at, body, r)
	}
	thread := func(id string, resolved, outdated bool, by, path string, line, original int, comments ...string) string {
		who := "null"
		if by != "" {
			who = fmt.Sprintf(`{"login":%q}`, by)
		}
		l := "null"
		if line > 0 {
			l = strconv.Itoa(line)
		}
		return fmt.Sprintf(`{"id":%q,"isResolved":%v,"isOutdated":%v,"resolvedBy":%s,"path":%q,"line":%s,"originalLine":%d,"comments":{"totalCount":%d,"nodes":[%s]}}`,
			id, resolved, outdated, who, path, l, original, len(comments), strings.Join(comments, ","))
	}
	var threads, ids []string
	for i := range 40 {
		// Node ids in no order.
		id := fmt.Sprintf("PRRT_kwDO%04d", (i*23)%40*7)
		ids = append(ids, id)
		switch i {
		case 0:
			threads = append(threads, thread(id, true, false, "ana", "a.go", 12, 12, comment(900, "t0", "rename this", 0)))
		case 1:
			threads = append(threads, thread(id, false, true, "", "old.go", 0, 40, comment(910, "t1", "and this", 0)))
		case 2:
			threads = append(threads, thread(id, false, false, "", "b.go", 3, 3,
				comment(920, "t2", "why?", 0), comment(925, "t3", "because", 920), comment(930, "t4", "ok", 920)))
		case 3:
			threads = append(threads, thread(id, false, false, "", "c.go", 9, 9, comment(940, "t5", strings.Repeat("y", 40<<10), 0), comment(941, "t6", "short", 940)))
		default:
			threads = append(threads, thread(id, i%2 == 0, false, "zed", "d.go", i, i, comment(1000+i, "t", "note", 0)))
		}
	}
	pr := pull(sha('a'))
	pr["review_comments"] = 2
	f := newPartsForge(t, pr)
	f.graphql = threadsGraphQL(t, threads)
	f.diffComments = []map[string]any{{"id": 900, "user": map[string]any{"login": "bo"}, "created_at": "t0", "body": "rename this", "path": "a.go", "line": 12},
		{"id": 910, "user": map[string]any{"login": "bo"}, "created_at": "t1", "body": "and this", "path": "old.go", "original_line": 40}}
	read := func(a readArgs) string {
		t.Helper()
		a.part, a.budget = "threads", 32<<10
		out, refused, err := f.read(a)
		if err != nil || refused != "" || len(out) > 32<<10 {
			t.Fatalf("%+v: %v %q, %d bytes", a, err, refused, len(out))
		}
		return out
	}
	out := read(readArgs{hints: newReadHints()})
	for _, want := range []string{
		"40 review thread(s), oldest first, from the first: ",
		"\nthread " + ids[0] + " on a.go:12, resolved by ana, 1 comment(s)\n  t0 bo (comment 900): rename this",
		"\nthread " + ids[1] + " on old.go, line 40 when it was made, outdated, unresolved, 1 comment(s)\n  t1 bo (comment 910): and this",
		"\nthread " + ids[2] + " on b.go:3, unresolved, 3 comment(s)\n  t2 bo (comment 920): why?\n  t3 bo (comment 925, in reply to 920): because\n  t4 bo (comment 930, in reply to 920): ok",
		"\nthread " + ids[3] + " on c.go:9, unresolved, 2 comment(s)\n  t5 bo (comment 940): left out, 40960 bytes; read it whole with comment: 940\n  t6 bo (comment 941, in reply to 940): left out, 5 bytes; read it whole with comment: 941",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("part: threads lacks %q:\n%.1500s", want, out)
		}
	}
	// The threads a page covers, by the run its first line says, each of which it holds.
	covers := regexp.MustCompile(`: \d+ here, thread (\w+) to thread (\w+)`)
	held := func(out string) []string {
		m := covers.FindStringSubmatch(out)
		if m == nil {
			return nil
		}
		from, to := slices.Index(ids, m[1]), slices.Index(ids, m[2])
		if from < 0 || to < from {
			t.Errorf("a page covers %s to %s", m[1], m[2])
			return nil
		}
		for _, id := range ids[from : to+1] {
			if !strings.Contains(out, "\nthread "+id+" on ") {
				t.Errorf("thread %s is covered and not held", id)
			}
		}
		return ids[from : to+1]
	}
	var walked []string
	hints := newReadHints()
	for after, results := "", 0; results < 20; results++ {
		out := read(readArgs{after: after, limit: 7, hints: hints})
		walked = append(walked, held(out)...)
		i := strings.Index(out, "read on with part: threads, after: ")
		if i < 0 {
			if !strings.HasSuffix(out, "that is the last of them") {
				t.Fatalf("the walk on ends with no way on: %.300s", out)
			}
			break
		}
		after, _, _ = strings.Cut(out[i+len("read on with part: threads, after: "):], "\n")
	}
	if strings.Join(walked, " ") != strings.Join(ids, " ") {
		t.Errorf("the walk on read %v, want %v", walked, ids)
	}
	for _, hints := range []*readHints{hints, nil} {
		out = read(readArgs{before: ids[30], limit: 7, hints: hints})
		got := held(out)
		if strings.Join(got, " ") != strings.Join(ids[23:30], " ") || !strings.Contains(out, "read back with part: threads, before: "+ids[23]) {
			t.Errorf("before %s: %v, want %v\n%.300s", ids[30], got, ids[23:30], out)
		}
	}
	if _, refused, _ := f.read(readArgs{part: "threads", after: "PRRT_gone"}); refused != "no thread PRRT_gone among the review threads of pull request #7; read them from the first with part: threads" {
		t.Errorf("a thread not among them: %q", refused)
	}
	if out, refused, err := f.read(readArgs{part: "diff-comments"}); err != nil || refused != "" || !strings.Contains(out, "(comment 900, on a.go:12): rename this") ||
		!strings.Contains(out, "(comment 910, on old.go, outdated: line 40 when it was made): and this") {
		t.Errorf("part: diff-comments beside threads: %v %q\n%s", err, refused, out)
	}
	f.graphql = func(string, map[string]any) string {
		return `{"data":{"repository":null},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`
	}
	if out, refused, err := f.read(readArgs{part: "threads"}); err == nil || !strings.Contains(err.Error(), "Resource not accessible by integration") || out != "" || refused != "" {
		t.Errorf("a GraphQL failure: %v %q %q", err, refused, out)
	}
}

// A THREAD PAST ITS FIRST 100 COMMENTS SAYS WHERE THE REST ARE (Scott's third review, point 3):
// among the comments on the diff after the last held, with other threads' comments, each naming
// the comment it replies to; the call it names is one the read takes.
func TestAThreadPastItsFirstHundredCommentsSaysWhereTheRestAre(t *testing.T) {
	var nodes []string
	for i := range 100 {
		nodes = append(nodes, fmt.Sprintf(`{"databaseId":%d,"createdAt":"t","body":"c","author":{"login":"bo"},"replyTo":{"databaseId":1000}}`, 1000+i))
	}
	var th ghThread
	if err := json.Unmarshal([]byte(`{"id":"PRRT_kw1","path":"a.go","line":3,"comments":{"totalCount":103,"nodes":[`+strings.Join(nodes, ",")+`]}}`), &th); err != nil {
		t.Fatal(err)
	}
	want := "\n  and 3 more comment(s) in this thread, not read here: they are among the comments on the diff after comment 1099, with other threads' comments, " +
		"each naming the comment it replies to; read them with part: diff-comments, after: 1099"
	it := threadItem(th)
	for _, text := range []string{it.text, it.short} {
		if !strings.HasSuffix(text, want) {
			t.Errorf("the thread ends %q", text[max(0, len(text)-300):])
		}
	}
	if !takes(OpGitHubReadPR, "after", "1099") || ReadRefusal(OpGitHubReadPR, map[string]string{"part": "diff-comments", "after": "1099"}) != "" {
		t.Errorf("the call it names is not one the read takes")
	}
}

// A HEAD BRANCH GONE FROM GITHUB NAMES NO FETCH (review 1, finding 1): a merged pull request
// whose branch was deleted, the usual end of one, has no mirror/<head>, and no fetch brings a
// branch GitHub no longer has. So the overview and part: files say the branch is gone, name no
// git-fetch for it and hand out no commits, naming part: files. Where the checkout still has an
// older head, its commits are handed out under the notice, again with no fetch.
func TestAHeadBranchGoneFromGitHubNamesNoFetch(t *testing.T) {
	pr := pull(sha('h'))
	pr["state"], pr["merged"] = "closed", true
	f := newPartsForge(t, pr)
	f.tips["main"] = sha('m') // and no f: GitHub answers 404 for it
	f.files = []map[string]any{{"filename": "a.go", "status": "modified", "additions": 1, "deletions": 1}}
	c := recordedAs(map[string]string{"main": sha('m')}, true, true)
	gone := "the pull request's head branch f is gone from GitHub, so no git-fetch brings it"
	for _, a := range []readArgs{{checkout: c}, {part: "files", checkout: c}} {
		out, refused, err := f.read(a)
		if err != nil || refused != "" || !strings.Contains(out, "the runner gave this checkout no mirror/f (the pull request's head), and "+gone) ||
			strings.Contains(out, "A git-fetch") || strings.Contains(out, "git diff") || strings.Contains(out, "the commits to diff") ||
			!strings.Contains(out, "part: files lists the files it changed") {
			t.Errorf("part %q: %v %q\n%s", a.part, err, refused, out)
		}
	}

	// Closed with its branch deleted, while the checkout still has an older head: its commits,
	// under a notice that names no fetch.
	pr["merged"] = false
	c = recordedAs(map[string]string{"main": sha('m'), "f": sha('1')}, true, true)
	out, refused, err := f.read(readArgs{checkout: c})
	if err != nil || refused != "" || !strings.Contains(out, "mirror/f is at "+sha('1')+", and its head on GitHub is at "+sha('h')+", and "+gone) ||
		strings.Contains(out, "A git-fetch") || !strings.Contains(out, "\nto diff it in the checkout: git diff "+sha('m')+"..."+sha('1')+"\n") {
		t.Errorf("an older head of a deleted branch: %v %q\n%s", err, refused, out)
	}

	// A head branch still on GitHub at the pull request's head is fetched as before.
	f.tips["f"] = sha('h')
	if out, _, _ := f.read(readArgs{checkout: c}); !strings.Contains(out, "A git-fetch brings the checkout up to GitHub") || strings.Contains(out, "gone from GitHub") {
		t.Errorf("a head branch on GitHub:\n%s", out)
	}
}

// A CLOSED PULL REQUEST'S BRANCH AT ANOTHER COMMIT HANDS OUT NO COMMITS (Scott's third review,
// points 4 and 5): a closed or merged pull request whose branch is still on GitHub at another
// commit than the pull request's head, as a long-lived develop merged by a release PR and pushed
// to since. GitHub keeps the PR's head at its last commit, while a fetch records the branch's
// tip, so the checkout's mirror/<head> is not the pull request's. The read says the branch is at
// another commit (no ancestry is looked at), names no git-fetch, hands out no commits and names
// part: files. An open pull request whose branch GitHub has not caught up with is only stale.
func TestAClosedPullRequestsBranchAtAnotherCommitHandsOutNoCommits(t *testing.T) {
	elsewhere := "the pull request's head branch f is at another commit on GitHub, " + sha('n') + ", so no git-fetch brings the pull request's head"
	for _, merged := range []bool{false, true} {
		pr := pull(sha('h'))
		pr["state"], pr["merged"] = "closed", merged
		pr["base"].(map[string]any)["sha"] = sha('b')
		f := newPartsForge(t, pr)
		f.tips["main"], f.tips["f"] = sha('m'), sha('n')
		f.files = []map[string]any{{"filename": "a.go", "status": "modified", "additions": 1, "deletions": 1}}
		// At the branch's tip, and behind it: neither is the pull request's head.
		for _, at := range []string{sha('n'), sha('1')} {
			c := recordedAs(map[string]string{"main": sha('m'), "f": at}, true, true)
			for _, a := range []readArgs{{checkout: c}, {part: "files", checkout: c}} {
				out, refused, err := f.read(a)
				if err != nil || refused != "" || !strings.Contains(out, "mirror/f is at "+at+", and its head on GitHub is at "+sha('h')+", and "+elsewhere) ||
					strings.Contains(out, "A git-fetch brings the checkout") || strings.Contains(out, "the commits to diff") || strings.Contains(out, "git diff") ||
					!strings.Contains(out, "part: files lists the files it changed, as GitHub has them") || strings.Contains(out, "moved past") {
					t.Errorf("merged %v, at %.7s, part %q: %v %q\n%s", merged, at, a.part, err, refused, out)
				}
			}
		}
	}

	// Open, with the branch at another commit than GitHub's head for it: stale, fetched as ever.
	f := newPartsForge(t, pull(sha('h')))
	f.tips["main"], f.tips["f"] = sha('m'), sha('n')
	c := recordedAs(map[string]string{"main": sha('m'), "f": sha('n')}, true, true)
	if out, _, err := f.read(readArgs{checkout: c}); err != nil || strings.Contains(out, "another commit") || !strings.Contains(out, "A git-fetch brings the checkout up to GitHub") ||
		!strings.Contains(out, "\nthe commits to diff it by in the checkout: base "+sha('m')+", head "+sha('n')+"\n") {
		t.Errorf("an open pull request: %v\n%s", err, out)
	}
}

// A FETCH THAT BRINGS ONLY THE BASE SAYS SO (Scott's fourth review, remainder 2): a closed pull
// request whose head no fetch brings (its branch gone, or at another commit) while the base is
// behind too. The fetch brings the base alone, so the notice says the base and not the checkout.
func TestAFetchThatBringsOnlyTheBaseSaysSo(t *testing.T) {
	for _, headTip := range []string{"", sha('n')} {
		pr := pull(sha('h'))
		pr["state"], pr["merged"] = "closed", false
		f := newPartsForge(t, pr)
		f.tips["main"] = sha('m')
		if headTip != "" {
			f.tips["f"] = headTip
		}
		for _, fetch := range []bool{true, false} {
			c := recordedAs(map[string]string{"main": sha('1'), "f": sha('2')}, true, fetch)
			out, refused, err := f.read(readArgs{checkout: c})
			want := ". A git-fetch brings the base up to GitHub; read again after it"
			if !fetch {
				want = ". This task cannot bring the base: its environment gives no git.fetch"
			}
			if err != nil || refused != "" || !strings.Contains(out, want) || strings.Contains(out, "brings the checkout up") || strings.Contains(out, "cannot bring them") {
				t.Errorf("head tip %q, fetch %v: %v %q\n%s", headTip, fetch, err, refused, out)
			}
		}
	}

	// The base gone from GitHub while the runner recorded it, the head behind: a fetch brings the
	// head alone (the independent review of these fixes, finding 1).
	f := newPartsForge(t, pull(sha('h'))) // open; no main on GitHub
	f.tips["f"] = sha('h')
	c := recordedAs(map[string]string{"main": sha('1'), "f": sha('2')}, true, true)
	if out, refused, err := f.read(readArgs{checkout: c}); err != nil || refused != "" ||
		!strings.Contains(out, ". A git-fetch brings the head up to GitHub; read again after it") || strings.Contains(out, "brings the checkout up") {
		t.Errorf("a base gone from GitHub: %v %q\n%s", err, refused, out)
	}

	// No base recorded, and the head gone with none recorded: the base is fetched, no commits are
	// handed out, and part: files is named (finding 2).
	pr := pull(sha('h'))
	pr["state"] = "closed"
	f = newPartsForge(t, pr)
	f.tips["main"] = sha('m')
	c = recordedAs(map[string]string{}, true, true)
	if out, refused, err := f.read(readArgs{checkout: c}); err != nil || refused != "" ||
		!strings.Contains(out, ". A git-fetch brings the base up to GitHub; read again after it") ||
		!strings.Contains(out, "part: files lists the files it changed") || strings.Contains(out, "the commits to diff") {
		t.Errorf("no base recorded, the head gone: %v %q\n%s", err, refused, out)
	}
}

// A MERGED PULL REQUEST'S BASE IS ITS OWN BASE COMMIT (review 1, finding 2, decided; Scott's
// second review, finding 3): once merged with a merge commit, the base branch holds the head, and
// the diff of the two branches is empty. So the commits handed out, and the command, take the
// base commit GitHub gives the pull request, by its id. Nothing is looked for in the runner's
// mirror: the read says the checkout may not have that commit, and what brings it.
func TestAMergedPullRequestIsDiffedFromItsBase(t *testing.T) {
	base, head, merge := sha('b'), sha('h'), sha('e')
	pr := pull(head)
	pr["state"], pr["merged"] = "closed", true
	pr["base"].(map[string]any)["sha"] = base
	f := newPartsForge(t, pr)
	f.tips["main"], f.tips["f"] = merge, head
	c := recordedAs(map[string]string{"main": merge, "f": head}, true, true)
	merged := "the pull request is merged, so its diff is from the base commit GitHub gives it, " + base + ", and not from mirror/main, and the checkout may not have that commit: "
	for _, a := range []readArgs{{checkout: c}, {part: "files", checkout: c}} {
		out, refused, err := f.read(a)
		if err != nil || refused != "" || !strings.Contains(out, "\nthe checkout has the pull request's head: "+merged+"a git-fetch brings it; mirror/f at "+head+", as on GitHub\n") ||
			!strings.Contains(out, " by in the checkout: base "+base+", head "+head+"\n") || !strings.Contains(out, " in the checkout: git diff "+base+"..."+head+"\n") {
			t.Errorf("part %q: %v %q\n%s", a.part, err, refused, out)
		}
	}
	for _, p := range f.asked {
		if strings.HasSuffix(p, "/git/ref/heads/main") {
			t.Errorf("a merged pull request's base branch was read: %s", p)
		}
	}
	c.fetch = false
	if out, _, _ := f.read(readArgs{checkout: c}); !strings.Contains(out, merged+"this task cannot bring it: its environment gives no git.fetch") {
		t.Errorf("a task that cannot fetch:\n%s", out)
	}
}

// takes is whether op's read takes the argument name, given value: one it reads changes what it is
// asked for or is refused for its value, and one it does not take does neither.
func takes(op, name, value string) bool {
	a, why := readArgsOf(op, map[string]string{name: value})
	return why != "" || a.part != "" || a.after != "" || a.before != "" || a.comment != "" || a.review != "" ||
		a.commit != "" || a.limit != 0 || a.offset != 0
}

// calls are the calls a result names: `with` and then one or more `name: value`, as in `read it
// whole with comment: 12` and `read on with part: files, after: a.go`.
var calls = regexp.MustCompile(`with ([a-z][a-z-]*: [^,;\n]+(?:, [a-z][a-z-]*: [^,;\n]+)*)`)

// NO STUB OF A READ NAMES AN ARGUMENT THE READ DOES NOT TAKE: every call any page of the pull
// request's listings names, on from the first and back from the last a few items at a time with
// items too long for the page among them, is of arguments github-read-pr takes. An item with
// nothing in it to read but its line, a changed file or a check, is its line wherever it is,
// held or named past the page: never "left out", and no call to read it whole (seen live: `file:`
// and `check:`, which no read takes).
func TestNoStubOfAReadNamesAnArgumentTheReadDoesNotTake(t *testing.T) {
	f := newPartsForge(t, pull(sha('a')))
	f.tips["main"] = sha('b')
	long := strings.Repeat("y", 12<<10)
	for i := range 9 {
		f.files = append(f.files, map[string]any{"filename": fmt.Sprintf("internal/f%d.go", 9-i), "status": "removed", "additions": 0, "deletions": 110})
		f.runs = append(f.runs, map[string]any{"id": 700 + i, "name": fmt.Sprintf("job %d", (i*4)%9), "status": "completed", "conclusion": "skipped", "html_url": "https://ci/r"})
		body := "x"
		if i == 3 {
			body = long
		}
		f.commits = append(f.commits, map[string]any{"sha": fmt.Sprintf("%040x", 0xabc0000+i), "commit": map[string]any{"message": body, "author": map[string]any{"name": "Ana", "date": "d"}}})
		f.diffComments = append(f.diffComments, map[string]any{"id": 900 + i, "user": map[string]any{"login": "bo"}, "created_at": "t", "body": body, "path": "a.go", "line": i + 1})
	}
	f.statuses = []map[string]any{{"id": 1, "context": "deploy", "state": "pending", "target_url": "https://ci/s/1"}}
	c := recordedAs(map[string]string{"main": sha('b'), "f": sha('a')}, true, true)
	var pages []string
	read := func(a readArgs) string {
		t.Helper()
		a.checkout, a.budget = c, 8<<10
		out, refused, err := f.read(a)
		if err != nil || refused != "" {
			t.Fatalf("%+v: %v %q", a, err, refused)
		}
		pages = append(pages, out)
		return out
	}
	read(readArgs{})
	cursor := func(out, way string) string {
		_, rest, ok := strings.Cut(out, "with part: ")
		for ok {
			call, _, _ := strings.Cut(rest, "\n")
			if _, v, found := strings.Cut(call, ", "+way+": "); found {
				return v
			}
			_, rest, ok = strings.Cut(rest, "with part: ")
		}
		return ""
	}
	for _, p := range []string{"files", "checks", "commits", "diff-comments"} {
		for _, limit := range []int{1, 2} {
			// On from the first, then back from where the walk ended.
			out, last := read(readArgs{part: p, limit: limit}), ""
			for range 12 {
				after := cursor(out, "after")
				if after == "" {
					break
				}
				out, last = read(readArgs{part: p, limit: limit, after: after}), after
			}
			if last == "" {
				t.Fatalf("part: %s, limit %d, names no after: %.400s", p, limit, out)
			}
			out = read(readArgs{part: p, limit: limit, before: last})
			for range 12 {
				before := cursor(out, "before")
				if before == "" {
					break
				}
				out = read(readArgs{part: p, limit: limit, before: before})
			}
		}
	}
	named := 0
	for _, out := range pages {
		for _, m := range calls.FindAllStringSubmatch(out, -1) {
			for _, arg := range strings.Split(m[1], ", ") {
				name, value, _ := strings.Cut(arg, ": ")
				named++
				if !takes(OpGitHubReadPR, name, value) {
					t.Errorf("a result names `%s`, which github-read-pr does not take: %q", name, m[0])
				}
			}
		}
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "left out, 0 bytes") || (strings.Contains(l, "left out") && !strings.Contains(l, "read it whole with")) {
				t.Errorf("an item with nothing to read but its line is named as left out: %q", l)
			}
		}
	}
	// The walks named stubs too long for their page, and files and checks past it.
	for _, want := range []string{"read it whole with commit: ", "read it whole with comment: 903", "\nremoved internal/f5.go +0 -110\n", "\nskipped: job 4 (check run run-701, skipped) https://ci/r\n"} {
		if !strings.Contains(strings.Join(pages, "\n"), want) {
			t.Errorf("no page has %q", want)
		}
	}
	if named < 50 {
		t.Errorf("the pages name %d arguments in all: the walks did not run", named)
	}
	// And the rule itself refuses a call of an argument no read takes.
	for _, bad := range []string{"file", "check", "thread"} {
		if takes(OpGitHubReadPR, bad, "x") {
			t.Errorf("takes says github-read-pr takes `%s`", bad)
		}
	}
}
