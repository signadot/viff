package linear

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// graphql is a Linear that answers each query with what answer says of it.
func graphql(t *testing.T, answer func(query string, vars map[string]any) string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		_, _ = w.Write([]byte(answer(in.Query, in.Variables)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// AN ISSUE IS READ BY THE IDENTIFIER A PERSON TYPES, in one call, with its description and its
// comments. The comments come oldest first whatever order Linear lists them in, with their ids and
// the comment each replies to, and a comment with no user (an integration's) has no author.
// An issue the credential cannot see is refused by name, and no identifier asks Linear nothing.
func TestReadIssueReadsTheIssueAndItsDiscussion(t *testing.T) {
	calls := 0
	srv := graphql(t, func(q string, vars map[string]any) string {
		calls++
		if id, _ := vars["id"].(string); !strings.EqualFold(id, "ENG-42") && id != "ENG-41" && id != "0b1f-a-uuid" {
			return `{"data":{"issue":null}}`
		}
		if vars["comments"] != float64(CommentsMost) {
			t.Errorf("asked for %v comments", vars["comments"])
		}
		return `{"data":{"issue":{"identifier":"ENG-42","title":"the roof leaks","url":"u","priorityLabel":"High",
			"createdAt":"2026-10-20T09:00:00.000Z","updatedAt":"2026-10-22T09:00:00.000Z","description":"when it rains",
			"state":{"name":"In Progress","type":"started"},"creator":{"name":"Ana A","displayName":"ana"},"assignee":null,
			"labels":{"nodes":[{"name":"bug"}]},"project":null,"cycle":{"number":12},"parent":null,
			"comments":{"pageInfo":{"hasNextPage":false},"nodes":[
				{"id":"c2","createdAt":"2026-10-21T11:00:00.000Z","body":"second","user":{"name":"Zed Z","displayName":""},"parent":{"id":"c1"}},
				{"id":"c1","createdAt":"2026-10-21T10:00:00.000Z","body":"first","user":null}]}}}}`
	})
	got, err := ReadIssue(context.Background(), "k", srv.URL, nil, " ENG-42 ")
	if err != nil {
		t.Fatal(err)
	}
	if got.Identifier != "ENG-42" || got.State != "In Progress" || got.StateType != "started" || got.Priority != "High" ||
		got.Creator != "ana" || got.Assignee != "" || strings.Join(got.Labels, ",") != "bug" || got.Project != "" || got.Cycle != 12 ||
		got.Description != "when it rains" {
		t.Errorf("the issue: %+v", got)
	}
	if fmt.Sprint(got.Comments) != "[{c1 2026-10-21T10:00:00.000Z  first } {c2 2026-10-21T11:00:00.000Z Zed Z second c1}]" {
		t.Errorf("the comments: %v", got.Comments)
	}
	if _, err := ReadIssue(context.Background(), "k", srv.URL, nil, "ENG-9"); err == nil || !strings.Contains(err.Error(), "no issue ENG-9") {
		t.Errorf("an issue that is not there: %v", err)
	}
	if _, err := ReadIssue(context.Background(), "k", srv.URL, nil, " "); err == nil || calls != 2 {
		t.Errorf("no identifier: %v, after %d calls", err, calls)
	}
	// Linear answers for a uuid, and for the identifier an issue had before it moved, with the
	// issue as it is named now: that is not the issue asked for by name, and is not read.
	for _, other := range []string{"ENG-41", "0b1f-a-uuid"} {
		if got, err := ReadIssue(context.Background(), "k", srv.URL, nil, other); err == nil || !strings.Contains(err.Error(), "name it as ENG-42") || got.Description != "" {
			t.Errorf("%s, answered as ENG-42: %+v, %v", other, got, err)
		}
	}
	if got, err := ReadIssue(context.Background(), "k", srv.URL, nil, "eng-42"); err != nil || got.Identifier != "ENG-42" {
		t.Errorf("the identifier in lower case: %+v, %v", got, err)
	}
}

// EVERY COMMENT OF AN ISSUE IS READ, a page at a time by the cursor the page before ended at,
// however Linear orders them, and they come oldest first with their ids and parents.
func TestReadIssueWalksEveryCommentPageWithTheCursor(t *testing.T) {
	var cursors []any
	srv := graphql(t, func(q string, vars map[string]any) string {
		cursors = append(cursors, vars["after"])
		from := map[any]int{nil: 0, "c100": 100, "c200": 200}[vars["after"]]
		var nodes []string
		// Newest first, as Linear pages: comment k was made at minute k.
		for k := 249 - from; k >= max(0, 249-from-99); k-- {
			parent := "null"
			if k%10 == 1 {
				parent = fmt.Sprintf(`{"id":"id%03d"}`, k-1)
			}
			nodes = append(nodes, fmt.Sprintf(`{"id":"id%03d","createdAt":"2026-10-21T%02d:%02d:00.000Z","body":"b%d","user":null,"parent":%s}`, k, k/60, k%60, k, parent))
		}
		next := from + 100
		return fmt.Sprintf(`{"data":{"issue":{"identifier":"ENG-42","title":"t","description":"d","comments":{"pageInfo":{"hasNextPage":%v,"endCursor":"c%d"},"nodes":[%s]}}}}`,
			next < 250, next, strings.Join(nodes, ","))
	})
	got, err := ReadIssue(context.Background(), "k", srv.URL, nil, "ENG-42")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(cursors) != "[<nil> c100 c200]" {
		t.Errorf("the cursors asked with: %v", cursors)
	}
	if len(got.Comments) != 250 {
		t.Fatalf("%d comments, want 250", len(got.Comments))
	}
	// How Linear paged them, so a caller reads one page of them again (ReadIssueFrom).
	if len(got.CommentPages) != 3 || got.CommentPages[1].After != "c100" || len(got.CommentPages[2].IDs) != 50 || got.CommentPages[0].IDs[0] != "id249" {
		t.Errorf("the pages: %d, %+v", len(got.CommentPages), got.CommentPages[1].After)
	}
	cursors = nil
	one, next, err := ReadIssueFrom(context.Background(), "k", srv.URL, nil, "ENG-42", "c100")
	if err != nil || next != "c200" || len(one.Comments) != 100 || one.Comments[0].ID != "id149" || fmt.Sprint(cursors) != "[c100]" {
		t.Errorf("the page from c100: %v, next %q, %d comments, asked %v", err, next, len(one.Comments), cursors)
	}
	for k, c := range got.Comments {
		want := IssueComment{ID: fmt.Sprintf("id%03d", k), At: fmt.Sprintf("2026-10-21T%02d:%02d:00.000Z", k/60, k%60), Body: fmt.Sprint("b", k)}
		if k%10 == 1 {
			want.Parent = fmt.Sprintf("id%03d", k-1)
		}
		if c != want {
			t.Fatalf("comment %d: %+v, want %+v", k, c, want)
		}
	}
}

// A COMMENT IS READ BY ITS ID ONLY AS ONE OF THE ISSUE NAMED: one of another issue is refused,
// saying which, and one this credential cannot see is refused as none.
func TestReadCommentIsOfTheIssueNamed(t *testing.T) {
	srv := graphql(t, func(q string, vars map[string]any) string {
		if !strings.Contains(q, "comment(id: $id)") {
			t.Errorf("asked: %s", q)
		}
		switch vars["id"] {
		case "c42":
			return `{"data":{"comment":{"id":"c42","createdAt":"2026-10-21T10:00:00.000Z","body":"on it","user":{"name":"Zed Z","displayName":"zed"},"parent":{"id":"c41"},"issue":{"identifier":"ENG-42"}}}}`
		case "c7":
			return `{"data":{"comment":{"id":"c7","createdAt":"t","body":"another's","user":null,"parent":null,"issue":{"identifier":"ENG-7"}}}}`
		}
		return `{"data":{"comment":null}}`
	})
	c, err := ReadComment(context.Background(), "k", srv.URL, nil, "eng-42", "c42")
	if err != nil || c != (IssueComment{ID: "c42", At: "2026-10-21T10:00:00.000Z", By: "zed", Body: "on it", Parent: "c41"}) {
		t.Errorf("comment c42: %+v, %v", c, err)
	}
	if _, err := ReadComment(context.Background(), "k", srv.URL, nil, "ENG-42", "c7"); !IsRefusal(err) || !strings.Contains(err.Error(), "comment c7 is on ENG-7, not on ENG-42") {
		t.Errorf("a comment of another issue: %v", err)
	}
	if _, err := ReadComment(context.Background(), "k", srv.URL, nil, "ENG-42", "c9"); !IsRefusal(err) || !strings.Contains(err.Error(), "no comment c9 this credential can see") {
		t.Errorf("no comment: %v", err)
	}
}

// A COMMENT OR AN ISSUE AN INTEGRATION WROTE NAMES IT, not `(nobody)`: Daniel's ENG-1389, whose
// 29 comments are Docker Scout's. Linear's `botActor` (an ActorBot, its `name` and `type`) is
// asked for beside the user, and named where there is no user; the schema is taken on trust.
func TestABotsCommentAndIssueNameTheBot(t *testing.T) {
	srv := graphql(t, func(q string, vars map[string]any) string {
		if !strings.Contains(q, "botActor { name type }") {
			t.Errorf("the bot is not asked for: %s", q)
		}
		if strings.Contains(q, "comment(id: $id)") {
			return `{"data":{"comment":{"id":"c5","createdAt":"t","body":"scan","user":null,"botActor":{"name":"Docker Scout","type":"integration"},"parent":null,"issue":{"identifier":"ENG-1389"}}}}`
		}
		return `{"data":{"issue":{"identifier":"ENG-1389","title":"CVEs","creator":null,"botActor":{"name":null,"type":"workflow"},
			"comments":{"pageInfo":{"hasNextPage":false},"nodes":[
			{"id":"c1","createdAt":"2026-10-21T10:00:00.000Z","body":"scan","user":null,"botActor":{"name":"Docker Scout","type":"integration"}},
			{"id":"c2","createdAt":"2026-10-21T11:00:00.000Z","body":"ok","user":{"name":"Zed Z","displayName":"zed"},"botActor":null},
			{"id":"c3","createdAt":"2026-10-21T12:00:00.000Z","body":"?","user":null,"botActor":null}]}}}}`
	})
	i, err := ReadIssue(context.Background(), "k", srv.URL, nil, "ENG-1389")
	if err != nil {
		t.Fatal(err)
	}
	if i.Creator != "workflow (bot)" {
		t.Errorf("the issue's creator: %q", i.Creator)
	}
	var by []string
	for _, c := range i.Comments {
		by = append(by, c.By)
	}
	if strings.Join(by, "|") != "Docker Scout (bot)|zed|" {
		t.Errorf("the comments' authors: %q", by)
	}
	c, err := ReadComment(context.Background(), "k", srv.URL, nil, "ENG-1389", "c5")
	if err != nil || c.By != "Docker Scout (bot)" {
		t.Errorf("comment c5 by id: %+v, %v", c, err)
	}
}

// A TEAM'S OPEN ISSUES ARE LISTED A PAGE AT A TIME, most recently changed first, asking Linear
// for every state that is neither completed nor canceled. The list stops at its most and says
// whether there was more; a team the credential cannot see is refused by name.
func TestListIssuesPagesAndStopsAtItsMost(t *testing.T) {
	const open = 120
	var afters []any
	srv := graphql(t, func(q string, vars map[string]any) string {
		if vars["key"] != "ENG" {
			return `{"data":{"teams":{"nodes":[]}}}`
		}
		if !strings.Contains(q, `nin: ["completed", "canceled"]`) || !strings.Contains(q, "orderBy: updatedAt") {
			t.Errorf("the list asks: %s", q)
		}
		afters = append(afters, vars["after"])
		from := 0
		if a, ok := vars["after"].(string); ok {
			fmt.Sscanf(a, "c%d", &from)
		}
		to := min(from+int(vars["page"].(float64)), open)
		var nodes []string
		for n := from + 1; n <= to; n++ {
			nodes = append(nodes, fmt.Sprintf(`{"identifier":"ENG-%d","title":"t","state":{"name":"Todo","type":"unstarted"},"labels":{"nodes":[]}}`, n))
		}
		return fmt.Sprintf(`{"data":{"teams":{"nodes":[{"issues":{"pageInfo":{"hasNextPage":%v,"endCursor":"c%d"},"nodes":[%s]}}]}}}`,
			to < open, to, strings.Join(nodes, ","))
	})
	all, cut, err := ListIssues(context.Background(), "k", srv.URL, nil, "ENG", 500)
	if err != nil || cut || len(all) != open || all[0].Identifier != "ENG-1" || all[open-1].Identifier != "ENG-120" {
		t.Fatalf("%d issues, cut %v, %v", len(all), cut, err)
	}
	if fmt.Sprint(afters) != "[<nil> c50 c100]" {
		t.Errorf("pages asked after %v", afters)
	}
	afters = nil
	some, cut, err := ListIssues(context.Background(), "k", srv.URL, nil, "ENG", 75)
	if err != nil || !cut || len(some) != 75 || len(afters) != 2 {
		t.Errorf("a list with a most of 75: %d issues, cut %v, %v, after %v", len(some), cut, err, afters)
	}
	if exact, cut, err := ListIssues(context.Background(), "k", srv.URL, nil, "ENG", open); err != nil || cut || len(exact) != open {
		t.Errorf("a most that is all of them: %d issues, cut %v, %v", len(exact), cut, err)
	}
	if _, _, err := ListIssues(context.Background(), "k", srv.URL, nil, "NOPE", 500); err == nil || !strings.Contains(err.Error(), "no team NOPE") {
		t.Errorf("an unknown team: %v", err)
	}
}

// AN UPDATE CHANGES WHAT IT NAMES: the identifier is resolved to the uuid, and the mutation's
// input holds the title or the description only where one was given. One that names neither is
// refused before Linear is asked anything, and an issue that is not there is refused by name.
func TestUpdateIssueSendsOnlyWhatItNames(t *testing.T) {
	var inputs []any
	calls := 0
	srv := graphql(t, func(q string, vars map[string]any) string {
		calls++
		switch {
		case strings.Contains(q, "issueUpdate("):
			inputs = append(inputs, vars["id"], vars["input"])
			return `{"data":{"issueUpdate":{"success":true,"issue":{"identifier":"ENG-42","url":"u"}}}}`
		case vars["id"] == "ENG-42", vars["id"] == "ENG-41":
			return `{"data":{"issue":{"id":"i42","identifier":"ENG-42"}}}`
		}
		return `{"data":{"issue":null}}`
	})
	if got, err := UpdateIssue(context.Background(), "k", srv.URL, nil, "ENG-42", "the roof leaks in rain", ""); err != nil || got != (Updated{Identifier: "ENG-42", URL: "u"}) {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := UpdateIssue(context.Background(), "k", srv.URL, nil, "ENG-42", "a", "b"); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(inputs) != "[i42 map[title:the roof leaks in rain] i42 map[description:b title:a]]" {
		t.Errorf("Linear was sent %v", inputs)
	}
	calls = 0
	if _, err := UpdateIssue(context.Background(), "k", srv.URL, nil, "ENG-42", " ", ""); err == nil || !strings.Contains(err.Error(), "a title or a description") || calls != 0 {
		t.Errorf("an update that names nothing: %v, after %d calls", err, calls)
	}
	if _, err := UpdateIssue(context.Background(), "k", srv.URL, nil, "ENG-9", "a", ""); err == nil || !strings.Contains(err.Error(), "no issue ENG-9") {
		t.Errorf("an issue that is not there: %v", err)
	}
	inputs = nil
	if _, err := UpdateIssue(context.Background(), "k", srv.URL, nil, "ENG-41", "a", ""); err == nil || !strings.Contains(err.Error(), "name it as ENG-42") || len(inputs) != 0 {
		t.Errorf("an issue answered under another name: %v, sent %v", err, inputs)
	}
}

// WHAT LINEAR SAYS IS THE REQUEST'S OWN ERROR IS A REFUSAL WHERE A NAME IS LOOKED UP, saying what
// was asked for: `issue(id:)` fails for an issue that is not there, with an error it marks
// `userError`, which is said as GitHub's reads say theirs (Daniel saw `Entity not found: Issue`).
// An error it does not mark so is a failure of the call. So is one it marks so on a MUTATION: a
// credential without the scope to write is the operator's to see, not the task's to plan around.
func TestAUserErrorIsARefusal(t *testing.T) {
	answer := `{"data":null,"errors":[{"message":"Entity not found: Issue","extensions":{"userError":true}}]}`
	srv := graphql(t, func(string, map[string]any) string { return answer })
	if _, err := ReadIssue(context.Background(), "k", srv.URL, nil, "ENG-9"); !IsRefusal(err) || err.Error() != "linear: no issue ENG-9 this credential can see" {
		t.Errorf("a user error: %v (a refusal: %v)", err, IsRefusal(err))
	}
	answer = `{"data":null,"errors":[{"message":"Entity not found: Comment","extensions":{"userError":true}}]}`
	if _, err := ReadComment(context.Background(), "k", srv.URL, nil, "ENG-9", "c9"); !IsRefusal(err) || err.Error() != "linear: no comment c9 this credential can see" {
		t.Errorf("a comment that is not there: %v (a refusal: %v)", err, IsRefusal(err))
	}
	answer = `{"data":null,"errors":[{"message":"Argument Validation Error","extensions":{"userError":true}}]}`
	if _, err := ReadIssue(context.Background(), "k", srv.URL, nil, "ENG-9"); !IsRefusal(err) || err.Error() != "linear: issue ENG-9 could not be read: Linear says Argument Validation Error" {
		t.Errorf("another user error: %v (a refusal: %v)", err, IsRefusal(err))
	}
	answer = `{"data":null,"errors":[{"message":"Internal server error"}]}`
	if _, err := ReadIssue(context.Background(), "k", srv.URL, nil, "ENG-9"); err == nil || IsRefusal(err) {
		t.Errorf("an error that is not the request's: %v (a refusal: %v)", err, IsRefusal(err))
	}
	writes := graphql(t, func(q string, _ map[string]any) string {
		if strings.Contains(q, "issueUpdate(") || strings.Contains(q, "commentCreate(") {
			return `{"data":null,"errors":[{"message":"You don't have permission to do that","extensions":{"userError":true}}]}`
		}
		return `{"data":{"issue":{"id":"i42","identifier":"ENG-42","team":{"key":"ENG","states":{"nodes":[{"id":"s9","name":"Done","type":"completed"}]}}}}}`
	})
	_, updating := UpdateIssue(context.Background(), "k", writes.URL, nil, "ENG-42", "a", "")
	_, commenting := Comment(context.Background(), "k", writes.URL, nil, "ENG-42", "b")
	_, closing := CloseIssue(context.Background(), "k", writes.URL, nil, "ENG-42")
	for what, err := range map[string]error{"an update": updating, "a comment": commenting, "a close": closing} {
		if err == nil || IsRefusal(err) || !strings.Contains(err.Error(), "permission") {
			t.Errorf("%s Linear will not let the credential make: %v (a refusal: %v)", what, err, IsRefusal(err))
		}
	}
}
