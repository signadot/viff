package delivery

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
)

// A LINEAR PAGE PAST AN ID READS ON FROM WHERE THE TASK LAST SAW IT, not by walking every page
// (Scott's third point): ENG-50 has 250 comments, id000…id249, which Linear lists newest first a
// hundred to a page, by the cursors c100 and c200. Once a read has walked them, a page past
// id010 reads its own page and the one before it; a walk of the thread from its oldest to its
// newest reads every comment once and asks Linear far fewer times than a walk per page. A
// comment made since, which moves the pages, is caught by where the pages meet, and the read
// walks every page as it did; so is an `after` the hints have never seen.
func TestALinearPageReadsOnFromWhereTheTaskLastSawIt(t *testing.T) {
	n := 250 // how many comments ENG-50 has
	var cursors []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		after, _ := in.Variables["after"].(string)
		cursors = append(cursors, after)
		// Linear's cursors name the last comment of the page before: from c<k>, the comments
		// below id k, newest first.
		top := n
		if after != "" {
			_, _ = fmt.Sscanf(after, "c%d", &top)
		}
		var nodes []string
		for k := top - 1; k >= max(0, top-100); k-- {
			nodes = append(nodes, fmt.Sprintf(`{"id":"id%03d","createdAt":"2026-10-21T%02d:%02d:00.000Z","body":"b%d","user":{"name":"Bo","displayName":"bo"},"parent":null}`, k, k/60, k%60, k))
		}
		end := max(0, top-100)
		fmt.Fprintf(w, `{"data":{"issue":{"identifier":"ENG-50","title":"long","url":"u","description":"d","state":{"name":"Todo","type":"unstarted"},"labels":{"nodes":[]},
			"comments":{"pageInfo":{"hasNextPage":%v,"endCursor":"c%d"},"nodes":[%s]}}}}`, end > 0, end, strings.Join(nodes, ","))
	}))
	defer api.Close()
	s := &Server{Log: io.Discard, Services: Services{LinearAuth: Holds("lin_api_x"), LinearAPI: api.URL}, Ceilings: performs("linear-issue")}
	tk := Task{ID: "l1", Workspace: &workspace.Workspace{}, Launch: within(nil, "linear-issue"), ResultBudget: 32 << 10, hints: newReadHints()}
	read := func(fields map[string]string) Reply {
		fields["issue"] = "ENG-50"
		return s.answer(tk, frame(t, Request{Op: OpLinearIssueRead, Fields: fields}))
	}
	if rep := read(map[string]string{}); !rep.OK || fmt.Sprint(cursors) != "[ c150 c50]" {
		t.Fatalf("the overview walks every page: %v %+v", cursors, rep.Refused)
	}
	// Where the hints hold: id010 is on the page from c50, and those made after it there and on
	// the page before it are enough for a page of 5 and the stubs past it.
	cursors = nil
	rep := read(map[string]string{"part": "comments", "after": "id010", "limit": "5"})
	if !rep.OK || fmt.Sprint(cursors) != "[c50 c150]" {
		t.Fatalf("a page past id010 asked from %v: %+v", cursors, rep.Refused)
	}
	if !strings.Contains(rep.Out, "\ncomment(s), oldest first, from past comment id010: 5 here, comment id011 to comment id015\n") ||
		!strings.Contains(rep.Out, "\nmore than 134 past comment id015: read on with part: comments, after: id015\n") ||
		!strings.HasSuffix(rep.Out, "\nand more after those, not read here") {
		t.Errorf("a page past id010: %.600q", rep.Out)
	}
	// A page that reaches the newest knows how many are left.
	cursors = nil
	rep = read(map[string]string{"part": "comments", "after": "id240", "limit": "5"})
	if !rep.OK || fmt.Sprint(cursors) != "[]" || !strings.Contains(rep.Out, "\n4 more past comment id245: read on with part: comments, after: id245") {
		t.Errorf("a page past id240, from %v: %.600q", cursors, rep.Out)
	}
	// A walk from the oldest to the newest, 20 at a time, reads each comment whole once.
	cursors = nil
	seen, after, results := map[string]bool{}, "id000", 0
	readOn := regexp.MustCompile(`read on with part: comments, after: (id\d+)`)
	for {
		rep := read(map[string]string{"part": "comments", "after": after, "limit": "20"})
		if !rep.OK {
			t.Fatalf("past %s: %+v", after, rep)
		}
		results++
		for _, m := range regexp.MustCompile(`\(comment (id\d+)\): b`).FindAllStringSubmatch(rep.Out, -1) {
			seen[m[1]] = true
		}
		m := readOn.FindStringSubmatch(rep.Out)
		if m == nil {
			break
		}
		after = m[1]
	}
	if len(seen) != 249 || len(cursors) > 2*results {
		t.Errorf("the walk read %d comments whole in %d results, asking Linear %d times", len(seen), results, len(cursors))
	}
	// A comment made since moves the first page: from id140's page, the page before it no
	// longer ends where id140's begins, so what lay between them is not where it was, and the
	// read walks them all, and is right.
	n = 251
	cursors = nil
	rep = read(map[string]string{"part": "comments", "after": "id140", "limit": "5"})
	if !rep.OK || !strings.Contains(rep.Out, "\n251 comment(s), oldest first, from past comment id140: 5 here, comment id141 to comment id145\n") ||
		fmt.Sprint(cursors) != "[c150   c151 c51]" {
		t.Errorf("after a comment made since, from %v: %.300q", cursors, rep.Out)
	}
	// An id the hints have not seen is read as before: a walk, and the refusal that restarts.
	if rep := read(map[string]string{"part": "comments", "after": "nope"}); rep.Refused != "no comment nope among the comments of ENG-50; read them from the first with part: comments" {
		t.Errorf("an id never named: %+v", rep)
	}
}

// A HINTED CURSOR LINEAR REFUSES IS A FAILED HINT, not the read's answer (review round 4): once
// the overview has walked ENG-50's pages, Linear answers the cursor c50 the hints name for id010
// with a request error, or `Entity not found`, and names its pages by other cursors (d150, d50)
// since. The read walks every page, from the first, and gives the page past id010; asked again,
// it reads on from the hints that walk made. A failure of the call (a 500) is the read's
// error, as for any read.
func TestALinearHintLinearRefusesIsWalkedPast(t *testing.T) {
	for _, c := range []struct {
		name, answer string
		status       int
		ok           bool
	}{
		{"a cursor Linear will not take", `{"errors":[{"message":"Argument Validation Error: invalid cursor","extensions":{"type":"invalid input","userError":true}}]}`, 200, true},
		{"a cursor whose comment is gone", `{"errors":[{"message":"Entity not found: Comment","extensions":{"type":"invalid input","userError":true}}]}`, 200, true},
		{"a failure of the call", `{}`, 500, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, reject := 250, false
			var cursors []string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in struct {
					Variables map[string]any `json:"variables"`
				}
				_ = json.NewDecoder(r.Body).Decode(&in)
				after, _ := in.Variables["after"].(string)
				cursors = append(cursors, after)
				if reject && after == "c50" {
					w.WriteHeader(c.status)
					fmt.Fprint(w, c.answer)
					return
				}
				top := n
				if after != "" {
					_, _ = fmt.Sscanf(after[1:], "%d", &top)
				}
				prefix := "c"
				if reject {
					prefix = "d"
				}
				var nodes []string
				for k := top - 1; k >= max(0, top-100); k-- {
					nodes = append(nodes, fmt.Sprintf(`{"id":"id%03d","createdAt":"2026-10-21T%02d:%02d:00.000Z","body":"b%d","user":{"name":"Bo","displayName":"bo"},"parent":null}`, k, k/60, k%60, k))
				}
				end := max(0, top-100)
				fmt.Fprintf(w, `{"data":{"issue":{"identifier":"ENG-50","title":"long","url":"u","description":"d","state":{"name":"Todo","type":"unstarted"},"labels":{"nodes":[]},
			"comments":{"pageInfo":{"hasNextPage":%v,"endCursor":"%s%d"},"nodes":[%s]}}}}`, end > 0, prefix, end, strings.Join(nodes, ","))
			}))
			defer api.Close()
			s := &Server{Log: io.Discard, Services: Services{LinearAuth: Holds("lin_api_x"), LinearAPI: api.URL}, Ceilings: performs("linear-issue")}
			tk := Task{ID: "l1", Workspace: &workspace.Workspace{}, Launch: within(nil, "linear-issue"), ResultBudget: 32 << 10, hints: newReadHints()}
			read := func(fields map[string]string) Reply {
				fields["issue"] = "ENG-50"
				return s.answer(tk, frame(t, Request{Op: OpLinearIssueRead, Fields: fields}))
			}
			if rep := read(map[string]string{}); !rep.OK {
				t.Fatalf("the overview: %+v", rep)
			}
			reject = true
			for range 2 {
				cursors = nil
				rep := read(map[string]string{"part": "comments", "after": "id010", "limit": "5"})
				if !c.ok {
					if rep.OK || rep.Refused != "" || rep.Error == "" || cursors[0] != "c50" {
						t.Fatalf("a 500 on the hinted page, from %v: %+v", cursors, rep)
					}
					continue
				}
				if !rep.OK || rep.Refused != "" || !strings.Contains(rep.Out, "comment(s), oldest first, from past comment id010: 5 here, comment id011 to comment id015\n") {
					t.Fatalf("from %v: %+v", cursors, rep)
				}
				if fmt.Sprint(cursors) != "[c50  d150 d50]" && fmt.Sprint(cursors) != "[d50 d150]" {
					t.Errorf("the hinted page, then the walk from the first; then the hints the walk made: %v", cursors)
				}
			}
		})
	}
}
