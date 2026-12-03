package viffd

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
)

// TestAsksAreListedByTheTaskThatRaisedThem: GET /asks?task=<id> is every ask that task raised,
// whatever became of it, oldest first, with what a reader picks one by — its status, its tool and
// the run that asked; it stands alone, as `ask` does.
func TestAsksAreListedByTheTaskThatRaisedThem(t *testing.T) {
	srv := testServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	put := func(id string, sec int, rec entity.Obj) {
		t.Helper()
		rec["id"] = id
		rec["posedAt"] = at.Add(time.Duration(sec) * time.Second).Format(time.RFC3339)
		entitytest.Set(t, srv.Store, mirror.QuestionRef(id), rec.Payload())
	}
	// Written out of order, so the listing's order is its own.
	put("t~r2.1", 2, entity.Obj{"status": mirror.QuestionOrphaned, mirror.FromField: mirror.FromTask("t", 2)})
	put("t~r1.1", 0, entity.Obj{"status": mirror.QuestionAnswered, "tool": "question-ask", mirror.FromField: mirror.FromTask("t", 1)})
	put("t~r3.1", 1, entity.Obj{"status": mirror.QuestionPending, "tool": "question-ask", mirror.FromField: mirror.FromTask("t", 3)})
	put("u~r1.1", 3, entity.Obj{"status": mirror.QuestionPending, "tool": "question-ask", mirror.FromField: mirror.FromTask("u", 1)})

	resp, err := http.Get(ts.URL + "/asks?task=t")
	if err != nil {
		t.Fatal(err)
	}
	var rows []api.AskRow
	decodeResp(t, resp, &rows)
	want := []struct {
		id, status, tool string
		run              int64
	}{
		{"t~r1.1", mirror.QuestionAnswered, "question-ask", 1},
		{"t~r3.1", mirror.QuestionPending, "question-ask", 3},
		{"t~r2.1", mirror.QuestionOrphaned, "", 2},
	}
	if len(rows) != len(want) {
		t.Fatalf("listed %d asks of t, want %d: %+v", len(rows), len(want), rows)
	}
	for i, w := range want {
		r := rows[i]
		if r.ID != w.id || r.Status != w.status || r.Tool != w.tool || r.From == nil || r.From.Task != "t" || r.From.Run != w.run {
			t.Errorf("row %d = %+v (from %+v), want %+v", i, r, r.From, w)
		}
	}

	for _, q := range []string{"task=t&all=true", "task=t&waiting=me", "task=t&ask=x"} {
		resp, err := http.Get(ts.URL + "/asks?" + q)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET /asks?%s = %s, want 400", q, resp.Status)
		}
	}
}
