package delivery

import (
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
