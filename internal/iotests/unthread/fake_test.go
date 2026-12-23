package unthread_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	apiKey       = "ut_test_key"
	testProject  = "0a0a0a0a-0000-0000-0000-000000000001"
	otherProject = "0a0a0a0a-0000-0000-0000-000000000002"
)

// words is what every conversation of the fake carries in the fields nobody selected. None of it
// may be seen again: not in a node, not in an error.
var words = []string{
	"ZZTITLE", "ZZSUMMARY", "ZZDESCRIPTION", "ZZINITIAL", "ZZLATEST", "ZZCUSTOMERNAME", "ZZPERSON", "ZZTAG", "ZZMESSAGE",
}

// wantSelect is the `select` every request must carry, exactly. It is written out here rather
// than read from the package: it is the list of what Unthread is asked to send of a ticket.
var wantSelect = []any{
	"id", "friendlyId", "status", "priority", "assignedToUserId", "customerId",
	"projectId", "sourceType", "createdAt", "closedAt", "respondedAt",
	"statusUpdatedAt", "latestMessage.timestamp", "triageThreads.channelId",
	"triageThreads.ts", "triageThreads.createdAt", "updatedAt",
}

// wantMessageSelect is the same, of a ticket's messages.
var wantMessageSelect = []any{
	"id", "conversationId", "timestamp", "deletedAt", "isExternal", "isPrivateNote",
}

type row = map[string]any

// fakeUnthread is Unthread's two list calls, answered from fixtures. It fails the test on any other
// request, and on one that selects anything but what is wanted.
type fakeUnthread struct {
	t  *testing.T
	mu sync.Mutex

	rows     []row
	messages map[string][]row // by conversation id

	// What it gets wrong, when told to. Unthread answers a filter or an order it does not know
	// with 200 and every row, so ignoring one is a thing the real one does.
	ignoreProject, ignoreStatus, ignoreOrder bool
	status                                   int    // answer every request with this, and body
	body                                     string // the body with status, or instead of a page
	skew                                     int    // added to totalCount
	between                                  func() // run once, after the open list is read
	redirect                                 string // answer with a 307 to here

	failMessages map[string]int // the status to answer these conversations' messages with
	messageSkew  map[string]int // added to the totalCount of these conversations' messages
	slow         bool           // take a while over each list of messages

	read         []string // the conversation of each request for messages, in order
	reading, top atomic.Int32

	asked    []string // the project uuid of each request, in order
	limits   []int
	requests int
}

func newFake(t *testing.T) *fakeUnthread { return &fakeUnthread{t: t, messages: map[string][]row{}} }

func (f *fakeUnthread) serve() string {
	f.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	f.t.Cleanup(srv.Close)
	return srv.URL + "/api"
}

// ticket adds a conversation, with every field the real one has and the words it must not leak.
func (f *fakeUnthread) ticket(project string, n int, status string) row {
	r := row{
		"id": fmt.Sprintf("uuid-%d", n), "friendlyId": n, "status": status, "projectId": project,
		"priority": nil, "assignedToUserId": nil, "customerId": "cust-1", "sourceType": "slack",
		"createdAt": "2026-12-17T18:50:52.000Z", "closedAt": nil, "respondedAt": nil,
		"statusUpdatedAt": "2026-12-17T18:50:53.000Z",
		"latestMessage": row{
			"timestamp": "2026-12-17T18:50:52.500Z", "text": "ZZLATEST", "blocks": []any{"ZZLATEST"},
		},
		"triageThreads": []any{},

		"title": "ZZTITLE", "resolvedTitle": []any{"ZZTITLE"}, "summary": "ZZSUMMARY",
		"description": "ZZDESCRIPTION", "resolvedDescription": row{"a": "ZZDESCRIPTION"},
		"initialMessage":   row{"text": "ZZINITIAL"},
		"customer":         row{"name": "ZZCUSTOMERNAME"},
		"submitterUser":    row{"name": "ZZPERSON"},
		"assignedToUser":   row{"name": "ZZPERSON"},
		"tags":             []any{row{"name": "ZZTAG"}},
		"lastActivityAt":   "2026-12-20T00:00:00.000Z",
		"updatedAt":        "2026-12-20T00:00:00.000Z",
		"tenantId":         "tenant",
		"ticketTypeFields": row{},
	}
	f.rows = append(f.rows, r)
	f.message(r, "2026-12-17T18:50:52.500Z", true)
	return r
}

// message writes one in a ticket, as the customer's side (external) or staff, and moves what
// Unthread moves.
func (f *fakeUnthread) message(ticket row, at string, external bool) row {
	id := ticket["id"].(string)
	m := row{
		"id": fmt.Sprintf("%s-message-%d", id, len(f.messages[id])), "conversationId": id,
		"timestamp": at, "deletedAt": nil, "isExternal": external, "isPrivateNote": false,
		// What comes without being selected, and what must not have been.
		"htmlContent": "ZZMESSAGE", "resolvedContent": []any{"ZZMESSAGE"}, "text": "ZZMESSAGE",
		"user": row{"name": "ZZPERSON"},
	}
	f.messages[id] = append(f.messages[id], m)
	ticket["latestMessage"] = row{"timestamp": at, "text": "ZZLATEST"}
	ticket["updatedAt"] = at
	return m
}

// remove deletes a message as Unthread does: the record stays, and the ticket's updatedAt moves.
func (f *fakeUnthread) remove(ticket, message row, at string) {
	message["deletedAt"], ticket["updatedAt"] = at, at
}

// closedTicket is one closed at the minute given, so a larger one is the more recently closed.
func (f *fakeUnthread) closedTicket(project string, n, minute int) row {
	r := f.ticket(project, n, "closed")
	r["closedAt"] = fmt.Sprintf("2026-12-18T10:%02d:00.000Z", minute)
	return r
}

func (f *fakeUnthread) handle(w http.ResponseWriter, r *http.Request) {
	id, ofMessages := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/conversations/"), "/messages/list")
	if ofMessages {
		if n := f.reading.Add(1); n > f.top.Load() {
			f.top.Store(n)
		}
		defer f.reading.Add(-1)
		if f.slow {
			time.Sleep(10 * time.Millisecond)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if r.Method != http.MethodPost || !ofMessages && r.URL.Path != "/api/conversations/list" {
		f.t.Errorf("the source asked for %s %s, and it only lists conversations and messages", r.Method, r.URL.Path)
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("X-Api-Key") != apiKey {
		http.Error(w, "ZZLATEST", http.StatusUnauthorized)
		return
	}
	if f.redirect != "" {
		http.Redirect(w, r, f.redirect, http.StatusTemporaryRedirect)
		return
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		fmt.Fprint(w, f.body)
		return
	}
	if f.body != "" {
		fmt.Fprint(w, f.body)
		return
	}
	if ofMessages {
		f.listMessages(w, r, id)
		return
	}
	var req struct {
		Limit  int
		Select []any
		Where  []struct{ Field, Operator, Value string }
		Order  []string
		Desc   bool `json:"descending"`
		Cursor string
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		f.t.Errorf("an undecodable request: %v", err)
		return
	}
	if !reflect.DeepEqual(req.Select, wantSelect) {
		f.t.Errorf("select %v, want %v", req.Select, wantSelect)
	}
	f.limits = append(f.limits, req.Limit)

	var project, op string
	for _, c := range req.Where {
		switch {
		case c.Field == "projectId" && c.Operator == "==":
			project = c.Value
		case c.Field == "status" && c.Value == "closed":
			op = c.Operator
		default:
			f.t.Errorf("an unexpected condition %+v", c)
		}
	}
	f.asked = append(f.asked, project)
	var all []row
	for _, r := range f.rows {
		if !f.ignoreProject && r["projectId"] != project {
			continue
		}
		if !f.ignoreStatus && (r["status"] == "closed") != (op == "==") {
			continue
		}
		all = append(all, r)
	}
	if op == "==" {
		if !slices.Equal(req.Order, []string{"closedAt", "id"}) || !req.Desc {
			f.t.Errorf("the closed list was asked for in order %v, descending %v", req.Order, req.Desc)
		}
		if !f.ignoreOrder {
			at := func(i int) string { s, _ := all[i]["closedAt"].(string); return s }
			// Descending, so the empty string of a null is last, as Unthread's are.
			sort.SliceStable(all, func(i, j int) bool { return at(i) > at(j) })
		}
	}
	if op == "!=" && (!slices.Equal(req.Order, []string{"id"}) || req.Desc) {
		f.t.Errorf("the open list was asked for in order %v, descending %v", req.Order, req.Desc)
	}
	from := 0
	if req.Cursor != "" {
		fmt.Sscanf(req.Cursor, "cursor-%d", &from)
	}
	to := min(from+req.Limit, len(all))
	data := append([]row{}, all[from:to]...)
	_ = json.NewEncoder(w).Encode(row{
		"data": data, "totalCount": len(all) + f.skew,
		// `next` is there on the last page too, as Unthread's is.
		"cursors": row{"hasNext": to < len(all), "hasPrevious": from > 0,
			"next": fmt.Sprintf("cursor-%d", to), "previous": ""},
	})
	if f.between != nil && op == "!=" && to == len(all) {
		f.between()
		f.between = nil
	}
}

// failing sets which conversations' messages are answered with a status, and with which. It is under
// the lock since a request that a source called off can still be on its way here.
func (f *fakeUnthread) failing(status map[string]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failMessages = status
}

// readsSoFar answers which conversations' messages were asked for since it was last called, sorted.
// It waits for the requests a source called off, whose handlers can outlive the pass.
func (f *fakeUnthread) readsSoFar() []string {
	for f.reading.Load() != 0 {
		time.Sleep(time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	read := f.read
	f.read = nil
	slices.Sort(read)
	return read
}

func (f *fakeUnthread) listMessages(w http.ResponseWriter, r *http.Request, id string) {
	f.read = append(f.read, id)
	if status := f.failMessages[id]; status != 0 {
		http.Error(w, "ZZMESSAGE", status)
		return
	}
	var req struct {
		Limit  int
		Select []any
		Order  []string
		Cursor string
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		f.t.Errorf("an undecodable request for messages: %v", err)
		return
	}
	if !reflect.DeepEqual(req.Select, wantMessageSelect) || !slices.Equal(req.Order, []string{"timestamp", "id"}) {
		f.t.Errorf("messages were asked for with select %v, order %v", req.Select, req.Order)
	}
	all := f.messages[id]
	from := 0
	if req.Cursor != "" {
		fmt.Sscanf(req.Cursor, "cursor-%d", &from)
	}
	to := min(from+req.Limit, len(all))
	_ = json.NewEncoder(w).Encode(row{
		"data": append([]row{}, all[from:to]...), "totalCount": len(all) + f.messageSkew[id],
		"cursors": row{"hasNext": to < len(all), "next": fmt.Sprintf("cursor-%d", to)},
	})
}

// holdsWords reports which of a ticket's words s holds.
func holdsWords(s string) []string {
	var out []string
	for _, w := range words {
		if strings.Contains(s, w) {
			out = append(out, w)
		}
	}
	return out
}
