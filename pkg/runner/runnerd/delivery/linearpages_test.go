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

// eng1389 is ENG-1389's comments as Linear listed them, newest first: most written by an
// integration in bursts, so groups of 6, 3, 3, 3, 2 and 2 share one createdAt to the second, and
// within a group Linear listed them by id descending (observed, not documented: the read must not
// rely on it).
var eng1389 = [][2]string{
	{"2026-12-03T14:24:48.000Z", "35e58246"}, {"2026-12-03T14:24:46.000Z", "e52b143e"},
	{"2026-12-03T14:24:45.000Z", "3f12f5e3"}, {"2026-12-03T14:24:45.000Z", "38b55cc7"},
	{"2026-12-03T14:24:44.000Z", "edb2067a"}, {"2026-12-03T14:24:44.000Z", "93a92a0c"}, {"2026-12-03T14:24:44.000Z", "156af4e1"},
	{"2026-12-03T14:24:43.000Z", "2d5d7fea"}, {"2026-12-03T14:24:43.000Z", "19889858"}, {"2026-12-03T14:24:43.000Z", "029bd0ce"},
	{"2026-12-03T14:24:42.000Z", "3d2022e3"},
	{"2026-12-03T14:24:41.000Z", "58d8b660"}, {"2026-12-03T14:24:41.000Z", "496bb6db"},
	{"2026-12-03T14:24:40.000Z", "78177ba7"},
	{"2026-11-27T16:03:48.000Z", "ceb5884f"}, {"2026-11-27T16:03:46.000Z", "9b1d2f30"},
	{"2026-11-27T16:03:45.000Z", "c79b7ffa"}, {"2026-11-27T16:03:42.000Z", "49e394c2"},
	{"2026-11-27T16:03:41.000Z", "b1c0b167"}, {"2026-11-27T16:03:41.000Z", "9a379e38"}, {"2026-11-27T16:03:41.000Z", "9797bd38"},
	{"2026-11-27T16:03:39.000Z", "e68c6d08"}, {"2026-11-27T16:03:39.000Z", "cf0ea3a0"}, {"2026-11-27T16:03:39.000Z", "6c93f360"},
	{"2026-11-27T16:03:39.000Z", "4ec9769f"}, {"2026-11-27T16:03:39.000Z", "400b4fa4"}, {"2026-11-27T16:03:39.000Z", "10be15c1"},
	{"2026-11-27T16:03:38.000Z", "58e72d10"}, {"2026-11-27T16:03:21.196Z", "d4d2c010"},
}

// tiedIssue is a Linear API holding ENG-1389 with eng1389's comments, listed newest first, per
// to a page, by cursors that name the place the page starts at.
func tiedIssue(t *testing.T, per int, body string) *httptest.Server {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		after, _ := in.Variables["after"].(string)
		from := 0
		if after != "" {
			_, _ = fmt.Sscanf(after, "p%d", &from)
		}
		to := min(len(eng1389), from+per)
		var nodes []string
		for _, c := range eng1389[from:to] {
			nodes = append(nodes, fmt.Sprintf(`{"id":%q,"createdAt":%q,"body":%q,"user":null,"botActor":{"name":"GitHub","type":"integration"},"parent":null}`, c[1], c[0], body))
		}
		fmt.Fprintf(w, `{"data":{"issue":{"identifier":"ENG-1389","title":"tied","url":"u","description":"d","state":{"name":"Todo","type":"unstarted"},"labels":{"nodes":[]},
			"comments":{"pageInfo":{"hasNextPage":%v,"endCursor":"p%d"},"nodes":[%s]}}}}`, to < len(eng1389), to, strings.Join(nodes, ","))
	}))
	t.Cleanup(api.Close)
	return api
}

// COMMENTS THAT SHARE A SECOND ARE READ IN ONE ORDER, every one once (live, ENG-1389): the walk of
// every page sorted by createdAt kept Linear's order inside a tie and reversed it across them, a
// page read on from the task's hints took Linear's listing as it is, and a walk from page to page
// lost up to five comments and read one twice. The order is now the reverse of Linear's listing
// everywhere. Walked from the overview's own calls and each page's `after`, at limit 3, 4 and a
// small budget, with the task's hints kept between calls and with a fresh task each call, on one
// page of comments and on pages of 4 that cut through the ties, every id is read once, in that
// order; and a page past an id in the middle of a tie group begins at the one Linear lists just
// before it.
func TestCommentsThatShareASecondAreReadInOneOrder(t *testing.T) {
	var want []string
	for k := len(eng1389) - 1; k >= 0; k-- {
		want = append(want, eng1389[k][1])
	}
	held := regexp.MustCompile(`\(comment ([0-9a-f]{8})\): b`)
	readAll := regexp.MustCompile(`read them all in order with part: comments`)
	readOn := regexp.MustCompile(`read on with part: comments, after: ([0-9a-f]{8})`)
	for _, per := range []int{100, 4} {
		for _, c := range []struct {
			name   string
			limit  string
			budget int
			body   string
			warm   bool
		}{
			{"limit 3, hints kept", "3", 32 << 10, "b", true},
			{"limit 3, a fresh task each call", "3", 32 << 10, "b", false},
			{"limit 4, hints kept", "4", 32 << 10, "b", true},
			{"limit 4, a fresh task each call", "4", 32 << 10, "b", false},
			{"a small budget, hints kept", "", 8 << 10, "b" + strings.Repeat("x", 1500), true},
			{"a small budget, a fresh task each call", "", 8 << 10, "b" + strings.Repeat("x", 1500), false},
		} {
			api := tiedIssue(t, per, c.body)
			s := &Server{Log: io.Discard, Services: Services{LinearAuth: Holds("lin_api_x"), LinearAPI: api.URL}, Ceilings: performs("linear-issue")}
			hints := newReadHints()
			read := func(fields map[string]string) string {
				if !c.warm {
					hints = newReadHints()
				}
				tk := Task{ID: "l1", Workspace: &workspace.Workspace{}, Launch: within(nil, "linear-issue"), ResultBudget: c.budget, hints: hints}
				fields["issue"] = "ENG-1389"
				rep := s.answer(tk, frame(t, Request{Op: OpLinearIssueRead, Fields: fields}))
				if !rep.OK {
					t.Fatalf("pages of %d, %s, %v: %+v", per, c.name, fields, rep)
				}
				return rep.Out
			}
			overview := read(map[string]string{})
			if per == 100 && c.limit != "" && !strings.Contains(overview, "(comment 35e58246): b") {
				t.Errorf("pages of %d, %s: the overview holds the newest: %.400s", per, c.name, overview)
			}
			// An overview that holds them all holds them in the one order; one that does not names
			// the part that reads them all, which the walk follows.
			if !readAll.MatchString(overview) {
				var all []string
				for _, m := range held.FindAllStringSubmatch(overview, -1) {
					all = append(all, m[1])
				}
				if strings.Join(all, " ") != strings.Join(want, " ") {
					t.Errorf("pages of %d, %s: the overview names no part and holds\n %v", per, c.name, all)
				}
			}
			fields := map[string]string{"part": "comments"}
			var got []string
			for range 40 {
				if c.limit != "" {
					fields["limit"] = c.limit
				}
				out := read(fields)
				for _, m := range held.FindAllStringSubmatch(out, -1) {
					got = append(got, m[1])
				}
				m := readOn.FindStringSubmatch(out)
				if m == nil {
					if !strings.Contains(out, "that is the last of them") && !strings.Contains(out, "that was the last of them") {
						t.Errorf("pages of %d, %s: the walk ends with no way on: %s", per, c.name, out[max(0, len(out)-300):])
					}
					break
				}
				fields = map[string]string{"part": "comments", "after": m[1]}
			}
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Errorf("pages of %d, %s: the walk read\n %v\nwant each once in Linear's listing reversed\n %v", per, c.name, got, want)
			}
		}
		// Past an id in the middle of a tie group: 4ec9769f, which Linear lists after 6c93f360,
		// cf0ea3a0 and e68c6d08, all made at 16:03:39, so those are the three after it. With
		// hints warm (after the overview read the pages) and cold.
		api := tiedIssue(t, per, "b")
		s := &Server{Log: io.Discard, Services: Services{LinearAuth: Holds("lin_api_x"), LinearAPI: api.URL}, Ceilings: performs("linear-issue")}
		for _, hints := range []*readHints{newReadHints(), nil} {
			tk := Task{ID: "l1", Workspace: &workspace.Workspace{}, Launch: within(nil, "linear-issue"), ResultBudget: 32 << 10, hints: hints}
			if hints != nil {
				s.answer(tk, frame(t, Request{Op: OpLinearIssueRead, Fields: map[string]string{"issue": "ENG-1389"}}))
			}
			rep := s.answer(tk, frame(t, Request{Op: OpLinearIssueRead, Fields: map[string]string{"issue": "ENG-1389", "part": "comments", "after": "4ec9769f", "limit": "3"}}))
			if !rep.OK || !strings.Contains(rep.Out, "from past comment 4ec9769f: 3 here, comment 6c93f360 to comment e68c6d08\n") ||
				!regexp.MustCompile(`(?s)comment 6c93f360\): b\n.*comment cf0ea3a0\): b\n.*comment e68c6d08\): b\n`).MatchString(rep.Out) {
				t.Errorf("pages of %d, hints %v: past 4ec9769f: %+v", per, hints != nil, rep)
			}
		}
	}
}
