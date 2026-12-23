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
	"testing"
)

const (
	apiKey       = "ut_test_key"
	testProject  = "8444cd0b-0000-0000-0000-000000000001"
	otherProject = "8444cd0b-0000-0000-0000-000000000002"
)

// words is what every conversation of the fake carries in the fields nobody selected. None of it
// may be seen again: not in a node, not in an error.
var words = []string{
	"ZZTITLE", "ZZSUMMARY", "ZZDESCRIPTION", "ZZINITIAL", "ZZLATEST", "ZZCUSTOMERNAME", "ZZPERSON", "ZZTAG",
}

// wantSelect is the `select` every request must carry, exactly. It is written out here rather
// than read from the package: it is the list of what Unthread is asked to send of a ticket.
var wantSelect = []any{
	"id", "friendlyId", "status", "priority", "assignedToUserId", "customerId",
	"projectId", "sourceType", "createdAt", "closedAt", "respondedAt",
	"statusUpdatedAt", "latestMessage.timestamp", "triageThreads.channelId",
	"triageThreads.ts", "triageThreads.createdAt",
}

type row = map[string]any

// fakeUnthread is Unthread's list call, answered from fixtures. It fails the test on any other
// request, and on one that selects anything but wantSelect.
type fakeUnthread struct {
	t  *testing.T
	mu sync.Mutex

	rows []row

	// What it gets wrong, when told to. Unthread answers a filter or an order it does not know
	// with 200 and every row, so ignoring one is a thing the real one does.
	ignoreProject, ignoreStatus, ignoreOrder bool
	status                                   int    // answer every request with this, and body
	body                                     string // the body with status, or instead of a page
	skew                                     int    // added to totalCount
	between                                  func() // run once, after the open list is read
	redirect                                 string // answer with a 307 to here

	asked    []string // the project uuid of each request, in order
	limits   []int
	requests int
}

func newFake(t *testing.T) *fakeUnthread { return &fakeUnthread{t: t} }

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
	return r
}

// closedTicket is one closed at the minute given, so a larger one is the more recently closed.
func (f *fakeUnthread) closedTicket(project string, n, minute int) row {
	r := f.ticket(project, n, "closed")
	r["closedAt"] = fmt.Sprintf("2026-12-18T10:%02d:00.000Z", minute)
	return r
}

func (f *fakeUnthread) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if r.Method != http.MethodPost || r.URL.Path != "/api/conversations/list" {
		f.t.Errorf("the source asked for %s %s, and it only lists conversations", r.Method, r.URL.Path)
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
