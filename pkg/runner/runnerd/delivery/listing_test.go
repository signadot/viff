package delivery

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// threadForge is an issue, #5, whose comments are ids, as GitHub pages them oldest first by
// per_page and page; it counts the requests for the comments.
func threadForge(t *testing.T, ids []int, size int, asked *int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/issues/5/comments" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		*asked++
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		out := []map[string]any{}
		for i := (page - 1) * per; per > 0 && page > 0 && i < min(page*per, len(ids)); i++ {
			out = append(out, map[string]any{"id": ids[i], "user": map[string]any{"login": "bo"}, "created_at": fmt.Sprintf("t%05d", i), "body": strings.Repeat("x", size)})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A WALK OF A LONG THREAD COSTS IN PROPORTION TO ITS LENGTH, not to its square (Scott's third
// point): 2,000 comments read 20 at a time, from the first page to the last by the `after` each
// result names. A page finds its place by the ids, from the page the task's hints name, so each
// result asks for the pages it reads and about one more; without hints, a search of about log2
// of the pages. Reading each from page 1, as the reads did, takes over 2,000.
func TestAWalkOfALongThreadIsNotQuadratic(t *testing.T) {
	ids := make([]int, 2000)
	for i := range ids {
		ids[i] = 10000 + i
	}
	readOn := regexp.MustCompile(`read on with part: comments, after: (\d+)`)
	for _, c := range []struct {
		name  string
		hints *readHints
		most  int
	}{{"with the task's hints", newReadHints(), 400}, {"with none", nil, 1300}} {
		var asked int
		forge := threadForge(t, ids, 100, &asked)
		i := ghIssue{Number: 5, Title: "long", State: "open", Comments: len(ids)}
		seen, results := map[string]bool{}, 0
		after := ""
		for {
			out, refused, err := readGitHubIssue(t.Context(), forge.Client(), "tok", forge.URL+"/repos/acme/app/issues/5", "acme", "app", i,
				readArgs{part: "comments", after: after, limit: 20, budget: 32 << 10, hints: c.hints})
			if err != nil || refused != "" {
				t.Fatalf("%s: %v %s", c.name, err, refused)
			}
			results++
			for _, m := range regexp.MustCompile(`\(comment (\d+)\): x`).FindAllStringSubmatch(out, -1) {
				seen[m[1]] = true
			}
			m := readOn.FindStringSubmatch(out)
			if m == nil {
				if !strings.Contains(out, "that is the last of them") {
					t.Fatalf("%s: the walk ends with no way on: %.300s", c.name, out[max(0, len(out)-300):])
				}
				break
			}
			after = m[1]
		}
		if len(seen) != len(ids) || results != 100 {
			t.Errorf("%s: %d comments read whole in %d results, want 2000 in 100", c.name, len(seen), results)
		}
		if asked > c.most {
			t.Errorf("%s: the walk asked the forge %d times, want at most %d", c.name, asked, c.most)
		}
		t.Logf("%s: %d requests for 100 results", c.name, asked)
	}
}

// AN `after` THAT IS NO LONGER LISTED IS PASSED BY THE FIRST MADE AFTER IT (Scott's first
// point): GitHub's ids rise in the order made, so a comment deleted since a result named it
// loses the task nothing. One past every comment, with none made after it, is refused naming
// the call that starts again; the last one reads as the last. A hint that is wrong is checked
// by the ids on its page and searched past.
func TestAnAfterDeletedSinceReadsOnFromTheNextMade(t *testing.T) {
	var ids []int // even ids: every odd one was deleted
	for i := range 300 {
		ids = append(ids, 10000+2*i)
	}
	var asked int
	forge := threadForge(t, ids, 10, &asked)
	i := ghIssue{Number: 5, Title: "long", State: "open", Comments: len(ids)}
	read := func(after string, hints *readHints) (string, string) {
		out, refused, err := readGitHubIssue(t.Context(), forge.Client(), "tok", forge.URL+"/repos/acme/app/issues/5", "acme", "app", i,
			readArgs{part: "comments", after: after, limit: 3, budget: 32 << 10, hints: hints})
		if err != nil {
			t.Fatal(err)
		}
		return out, refused
	}
	out, refused := read("10241", nil)
	if refused != "" || !strings.Contains(out, "from past comment 10241, which is no longer among them: from the first made after it: 3 here, comment 10242 to comment 10246") {
		t.Errorf("a deleted after: %q %.400q", refused, out)
	}
	if !strings.Contains(out, "300 comment(s) on the issue") || !strings.Contains(out, "176 more past comment 10246") {
		t.Errorf("the counts past a deleted after: %.400q", out)
	}
	if out, refused := read("10001", nil); refused != "" || !strings.Contains(out, "3 here, comment 10002 to comment 10006") {
		t.Errorf("one deleted before the first page's second: %q %.300q", refused, out)
	}
	if _, refused := read("20000", nil); refused != "no comment 20000 among the comments of issue #5, nor any made after it; read them from the first with part: comments" {
		t.Errorf("an after past every comment: %q", refused)
	}
	if out, refused := read("10598", nil); refused != "" || !strings.Contains(out, ": none, that was the last of them") {
		t.Errorf("the last comment: %q %.300q", refused, out)
	}
	// A hint that names the wrong page: checked by the ids there, and searched past.
	hints := newReadHints()
	hints.put(forge.URL+"/repos/acme/app/issues/5/comments\x0010240", "6")
	if out, refused := read("10240", hints); refused != "" || !strings.Contains(out, "3 here, comment 10242 to comment 10246") {
		t.Errorf("a wrong hint: %q %.300q", refused, out)
	}
	// A right one goes straight to its page: the page it names, and the next for the stubs past it.
	asked = 0
	if out, refused := read("10240", hints); refused != "" || !strings.Contains(out, "3 here, comment 10242 to comment 10246") || asked > 3 {
		t.Errorf("a right hint: %q, %d requests, %.300q", refused, asked, out)
	}
}

// reviewsForge is pull request 7 of acme/app whose reviews are ids in the order GitHub lists them,
// paged by per_page and page; it counts the requests for the reviews.
func reviewsForge(t *testing.T, ids []int, asked *int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out any
		switch r.URL.Path {
		case "/repos/acme/app/pulls/7":
			out = map[string]any{"number": 7, "title": "reviewed", "state": "open", "body": "why",
				"head": map[string]any{"ref": "f", "sha": "abcdef1234567"}, "base": map[string]any{"ref": "main"}}
		case "/repos/acme/app/pulls/7/reviews":
			*asked++
			per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			rs := []map[string]any{}
			for i := (page - 1) * per; per > 0 && page > 0 && i < min(page*per, len(ids)); i++ {
				rs = append(rs, map[string]any{"id": ids[i], "user": map[string]any{"login": "bo"}, "state": "COMMENTED", "submitted_at": fmt.Sprintf("s%05d", i), "body": "r"})
			}
			out = rs
		case "/repos/acme/app/issues/7/comments", "/repos/acme/app/pulls/7/comments":
			out = []any{}
		case "/repos/acme/app/commits/abcdef1234567/check-runs":
			out = map[string]any{"check_runs": []any{}}
		case "/repos/acme/app/commits/abcdef1234567/status":
			out = map[string]any{"statuses": []any{}}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// pendingReviews is 300 reviews as GitHub lists them, by when each was submitted, whose ids were
// given when each was started, as kubernetes/enhancements#3064's are: mostly rising, with
// adjacent pairs out of order (one across the boundary of pages 1 and 2, at 50 a page) and one
// review started early and submitted 58 places, more than a page, after its id's place. They are
// placed where walks at limit 20 and 25 name their `after`, which is where a search by ids goes
// wrong.
func pendingReviews() []int {
	ids := make([]int, 300)
	for i := range ids {
		ids[i] = 850000000 + 1000*i
	}
	swap := func(a, b int) { ids[a], ids[b] = ids[b], ids[a] }
	swap(49, 50)   // across a page boundary: a walk at limit 25 names 49 as its after
	swap(119, 120) // within a page: a walk at limit 20 names 119
	swap(253, 254)
	// The review at 141 by its id is submitted 58 places later, at 199, which a walk at limit 20
	// names as its after.
	late := ids[141]
	copy(ids[141:199], ids[142:200])
	ids[199] = late
	return ids
}

// A PULL REQUEST'S REVIEWS ARE PAGED BY THEIR PLACE IN THE LISTING, NOT BY THEIR IDS: GitHub lists
// reviews by when each was submitted, and a review's id is given when it is started, so ids do
// not rise through the listing (kubernetes/enhancements#3064, 546 reviews: 61 read twice, and two
// that exist said to be no longer among them). A walk of `part: reviews` at limit 20, from the
// `after` each result names, with the task's hints and with none, reads every review once, in
// the listing's order, and never says one is gone; one that is really gone is refused only
// once every page has been looked at, naming the call that starts again.
func TestReviewsArePagedByTheirPlaceNotTheirIds(t *testing.T) {
	ids := pendingReviews()
	readOn := regexp.MustCompile(`read on with part: reviews, after: (\d+)`)
	held := regexp.MustCompile(`\(review (\d+)\): r`)
	for _, c := range []struct {
		name  string
		hints *readHints
		limit int
	}{{"with the task's hints", newReadHints(), 20}, {"with none", nil, 20}, {"with the task's hints", newReadHints(), 25}, {"with none", nil, 25}} {
		var asked int
		forge := reviewsForge(t, ids, &asked)
		var got []string
		after, results := "", 0
		for ; results < 100; results++ {
			out, refused, err := ReadGitHubPR(t.Context(), forge.Client(), "tok", forge.URL, "acme", "app", 7,
				readArgs{part: "reviews", after: after, limit: c.limit, budget: 32 << 10, hints: c.hints})
			if err != nil || refused != "" {
				t.Fatalf("%s, limit %d, after %s: %v %s", c.name, c.limit, after, err, refused)
			}
			if strings.Contains(out, "no longer among them") {
				t.Errorf("%s, limit %d: a review that is there is said to be gone: %.300s", c.name, c.limit, out)
			}
			for _, m := range held.FindAllStringSubmatch(out, -1) {
				got = append(got, m[1])
			}
			m := readOn.FindStringSubmatch(out)
			if m == nil {
				if !strings.Contains(out, "that is the last of them") {
					t.Fatalf("%s: the walk ends with no way on: %s", c.name, out[max(0, len(out)-300):])
				}
				break
			}
			after = m[1]
		}
		want := make([]string, len(ids))
		for k, id := range ids {
			want[k] = strconv.Itoa(id)
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s, limit %d: the walk read %d reviews, want each of %d once in the listing's order; first difference at %d",
				c.name, c.limit, len(got), len(ids), firstDifference(got, want))
		}
		t.Logf("%s, limit %d: %d requests for the reviews in %d results", c.name, c.limit, asked, results+1)
	}
	// A review that is really gone: refused once every page is looked at, naming the restart call.
	var asked int
	forge := reviewsForge(t, ids, &asked)
	_, refused, err := ReadGitHubPR(t.Context(), forge.Client(), "tok", forge.URL, "acme", "app", 7,
		readArgs{part: "reviews", after: "850141500", limit: 20, budget: 32 << 10})
	if err != nil || refused != "no review 850141500 among the reviews of pull request #7; read them from the first with part: reviews" {
		t.Errorf("an after that is gone: %v %q", err, refused)
	}
	if asked < 7 {
		t.Errorf("refused after looking at %d pages of the reviews, want all 7", asked)
	}
}

// A LISTING OF COMMENTS FOUND OUT OF ID ORDER IS SEARCHED BY PLACE: the comments' ids are taken to
// rise through their listing, but where a page read shows they do not, an `after` is looked for
// by its place, so nothing is lost or read twice.
func TestCommentsFoundOutOfIdOrderAreSearchedByPlace(t *testing.T) {
	ids := pendingReviews() // the same inversions, as comment ids
	for _, c := range []struct {
		hints *readHints
		limit int
	}{{newReadHints(), 20}, {nil, 20}, {newReadHints(), 25}, {nil, 25}} {
		hints := c.hints
		var asked int
		forge := threadForge(t, ids, 10, &asked)
		i := ghIssue{Number: 5, Title: "long", State: "open", Comments: len(ids)}
		readOn := regexp.MustCompile(`read on with part: comments, after: (\d+)`)
		held := regexp.MustCompile(`\(comment (\d+)\): x`)
		var got []string
		after := ""
		for range 100 {
			out, refused, err := readGitHubIssue(t.Context(), forge.Client(), "tok", forge.URL+"/repos/acme/app/issues/5", "acme", "app", i,
				readArgs{part: "comments", after: after, limit: c.limit, budget: 32 << 10, hints: hints})
			if err != nil || refused != "" {
				t.Fatalf("after %s: %v %s", after, err, refused)
			}
			if strings.Contains(out, "no longer among them") {
				t.Errorf("a comment that is there is said to be gone: %.300s", out)
			}
			for _, m := range held.FindAllStringSubmatch(out, -1) {
				got = append(got, m[1])
			}
			m := readOn.FindStringSubmatch(out)
			if m == nil {
				break
			}
			after = m[1]
		}
		want := make([]string, len(ids))
		for k, id := range ids {
			want[k] = strconv.Itoa(id)
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("hints %v, limit %d: read %d comments, want each of %d once in order; first difference at %d", hints != nil, c.limit, len(got), len(ids), firstDifference(got, want))
		}
	}
}

func firstDifference(a, b []string) int {
	for k := range min(len(a), len(b)) {
		if a[k] != b[k] {
			return k
		}
	}
	return min(len(a), len(b))
}

// `before` READS THE ITEMS JUST OLDER than one a result named, oldest first, and names the
// `before` that reads further back: by the ids where they rise (comments), so a comment deleted
// since reads back from the last made before it, and by place where they do not (reviews), so an
// id not among them is refused naming the call that starts again. A walk back from the overview
// reads every comment once.
func TestBeforeReadsTheItemsJustOlder(t *testing.T) {
	ids := make([]int, 2000)
	for i := range ids {
		ids[i] = 10000 + i
	}
	var asked int
	forge := threadForge(t, ids, 100, &asked)
	i := ghIssue{Number: 5, Title: "long", State: "open", Comments: len(ids)}
	read := func(a readArgs, f *httptest.Server, i ghIssue) string {
		t.Helper()
		a.budget = cmp.Or(a.budget, 32<<10)
		out, refused, err := readGitHubIssue(t.Context(), f.Client(), "tok", f.URL+"/repos/acme/app/issues/5", "acme", "app", i, a)
		if err != nil || refused != "" {
			t.Fatalf("%+v: %v %s", a, err, refused)
		}
		return out
	}
	held := regexp.MustCompile(`\(comment (\d+)\): x`)
	out := read(readArgs{part: "comments", before: "11500", limit: 20}, forge, i)
	var got []string
	for _, m := range held.FindAllStringSubmatch(out, -1) {
		got = append(got, m[1])
	}
	if len(got) != 20 || got[0] != "11480" || got[19] != "11499" {
		t.Errorf("before 11500, limit 20: %v", got)
	}
	for _, want := range []string{
		"2000 comment(s) on the issue, oldest first, just before comment 11500: 20 here, comment 11480 to comment 11499",
		"\n1480 older before comment 11480: read back with part: comments, before: 11480",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("before 11500 lacks %q:\n%.600s", want, out)
		}
	}

	// From the overview back to the first, by the `before` each result names: every comment once.
	back := regexp.MustCompile(`part: comments, before: (\d+)`)
	seen := map[string]int{}
	out = read(readArgs{}, forge, i)
	for results := 0; results < 200; results++ {
		for _, m := range held.FindAllStringSubmatch(out, -1) {
			seen[m[1]]++
		}
		m := back.FindStringSubmatch(out)
		if m == nil {
			if !strings.Contains(out, "that is the first of them") {
				t.Fatalf("the walk back ends with no way on: %.300s", out)
			}
			break
		}
		out = read(readArgs{part: "comments", before: m[1], limit: 20}, forge, i)
	}
	for _, id := range ids {
		if n := seen[strconv.Itoa(id)]; n != 1 {
			t.Errorf("comment %d held %d times in the walk back", id, n)
		}
	}

	// Comments deleted since: every odd id.
	var even []int
	for k := range 300 {
		even = append(even, 10000+2*k)
	}
	gone := threadForge(t, even, 10, &asked)
	i.Comments = len(even)
	if out := read(readArgs{part: "comments", before: "10241", limit: 3}, gone, i); !strings.Contains(out,
		"just before comment 10241, which is no longer among them: from the last made before it: 3 here, comment 10236 to comment 10240") {
		t.Errorf("a deleted before: %.400s", out)
	}
	if out := read(readArgs{part: "comments", before: "10000"}, gone, i); !strings.Contains(out, "just before comment 10000: none, that is the first of them") {
		t.Errorf("before the first: %.300s", out)
	}
	if out := read(readArgs{part: "comments", before: "10006"}, gone, i); (!strings.Contains(out, "3 here, comment 10000 to comment 10004\n") || !strings.HasSuffix(out, "(comment 10004): xxxxxxxxxx\nthat is the first of them")) {
		t.Errorf("back to the first: %.300s", out)
	}

	// Reviews, whose ids are not in the order they are listed: by place.
	rids := pendingReviews()
	reviews := reviewsForge(t, rids, &asked)
	pr := func(before string) (string, string) {
		out, refused, err := ReadGitHubPR(t.Context(), reviews.Client(), "tok", reviews.URL, "acme", "app", 7,
			readArgs{part: "reviews", before: before, limit: 20, budget: 32 << 10, hints: newReadHints()})
		if err != nil {
			t.Fatal(err)
		}
		return out, refused
	}
	out, refused := pr(strconv.Itoa(rids[200]))
	got = nil
	for _, m := range regexp.MustCompile(`\(review (\d+)\): r`).FindAllStringSubmatch(out, -1) {
		got = append(got, m[1])
	}
	var want []string
	for _, id := range rids[180:200] {
		want = append(want, strconv.Itoa(id))
	}
	if refused != "" || strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("before review %d: %q, got %v, want %v", rids[200], refused, got, want)
	}
	if _, refused := pr("850141500"); refused != "no review 850141500 among the reviews of pull request #7; read them from the first with part: reviews" {
		t.Errorf("before a review not among them: %q", refused)
	}
}
