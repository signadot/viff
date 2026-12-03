package viffd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// running is a records server on which the rule demo:long has one task running about
// demo.pr.1; it answers the task's id.
func running(t *testing.T) (*Server, *httptest.Server, entity.Store, string) {
	t.Helper()
	srv, ts, system := recordsServer(t)
	if code, body := install(t, ts, "?at=demo", "name: long\n"+longRule); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	var id string
	eventually(t, "the task running", func() bool {
		for _, e := range entity.Below(system, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System) {
			if e.Ref.Under(entity.ViffRoot, mirror.System, mirror.InstanceKind) && entity.Str(e.Payload, "status") == string(task.Running) {
				id = e.Ref.Name()
			}
		}
		return id != ""
	})
	return srv, ts, system, id
}

func flows(t *testing.T, ts *httptest.Server, query string) []api.FlowRow {
	t.Helper()
	resp := getAs(t, ali, ts.URL+"/flows"+query)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the flows listing answered %d: %s", resp.StatusCode, body)
	}
	var rows []api.FlowRow
	if err := codec.Unmarshal(body, &rows, codec.Tony); err != nil {
		t.Fatalf("the flows listing %q: %v", body, err)
	}
	return rows
}

func flowDo(t *testing.T, ts *httptest.Server, verb, body string) (int, string) {
	t.Helper()
	resp := postAs(t, ali, ts.URL+"/flow/"+verb, "application/tony", body)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The flows listing of a server that runs rules as records shows a firing's task as today's
// shows a rule's: its id, its charter and its subject; by task, and by a selection that
// covers it and not by one that does not. A suspension that covers it is placed as today,
// holds the task on its runner, is named on the task's row and counts it; lifted, the task
// goes on.
func TestTheFlowsListingShowsAFiringsTask(t *testing.T) {
	srv, ts, _, id := running(t)
	want := api.FlowRow{Kind: api.FlowRowTask, Task: id, Charter: "demo:long", Subject: `demo.pr."1"`}
	same := func(got api.FlowRow, heldBy ...string) bool {
		return got.Kind == want.Kind && got.Task == want.Task && got.Charter == want.Charter && got.Subject == want.Subject &&
			len(got.HeldBy) == len(heldBy) && (len(heldBy) == 0 || got.HeldBy[0] == heldBy[0])
	}
	for _, query := range []string{"", "?task=" + id, "?charter=demo:long", "?charter=demo&recursive=true", "?subject=demo.pr.1"} {
		if rows := flows(t, ts, query); len(rows) != 1 || !same(rows[0]) {
			t.Errorf("flows%s: %+v, want the one row %+v", query, rows, want)
		}
	}
	for _, query := range []string{"?task=nosuch", "?charter=demo:other", "?subject=demo.pr.2"} {
		if rows := flows(t, ts, query); len(rows) != 0 {
			t.Errorf("flows%s: %+v, want none", query, rows)
		}
	}

	// A suspension of the rule about another subject neither holds the task nor counts it.
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:long", subject: demo.pr.2, why: a test}`); code != http.StatusOK {
		t.Fatalf("the suspension about another subject answered %d: %s", code, body)
	}
	if rows := flows(t, ts, ""); len(rows) != 2 || !same(rows[0]) || rows[1].Holding == nil || rows[1].Holding.Tasks != 0 {
		t.Fatalf("flows under a suspension about another subject: %+v, want the task held by nothing and the suspension holding nothing", rows)
	}
	if code, body := flowDo(t, ts, "resume", `{charter: "demo:long", subject: demo.pr.2}`); code != http.StatusOK {
		t.Fatalf("its lift answered %d: %s", code, body)
	}

	code, body := flowDo(t, ts, "suspend", `{charter: "demo:long", why: a test}`)
	var sus api.FlowRow
	if err := codec.Unmarshal([]byte(body), &sus, codec.Tony); code != http.StatusOK || err != nil {
		t.Fatalf("the suspension answered %d: %s (%v)", code, body, err)
	}
	if sus.Covers == nil || !*sus.Covers {
		t.Errorf("the suspension says it covers nothing that stands: %s", body)
	}
	paused := func(want bool) func() bool {
		return func() bool { return (recordAt(t, srv, id)["paused"] == true) == want }
	}
	eventually(t, "the task paused", paused(true))
	rows := flows(t, ts, "")
	if len(rows) != 2 || !same(rows[0], sus.ID) {
		t.Fatalf("flows under the suspension: %+v, want the task held by %s, and the suspension", rows, sus.ID)
	}
	if got := rows[1]; got.Kind != api.FlowRowSuspension || got.Holding == nil || got.Holding.Tasks != 1 || got.Holding.Questions != 0 || got.Holding.Launches != 0 {
		t.Errorf("the suspension's row: %+v holding %+v, want one task held", got, got.Holding)
	}
	if code, body := flowDo(t, ts, "resume", `{charter: "demo:long"}`); code != http.StatusOK {
		t.Fatalf("the lift answered %d: %s", code, body)
	}
	eventually(t, "the task going on", paused(false))
	if rows := flows(t, ts, ""); len(rows) != 1 || !same(rows[0]) {
		t.Errorf("flows after the lift: %+v, want the one row %+v", rows, want)
	}
}

// A firing's task cancelled by an operator ends cancelled on its runner; the reconciler
// reads that end as any, runs the rule's onCancelled, and the firing's record goes.
func TestAnOperatorCancelsAFiringsTask(t *testing.T) {
	srv, ts, system, id := running(t)
	if code, body := flowDo(t, ts, "cancel", "{task: '"+id+"'}"); code != http.StatusOK {
		t.Fatalf("the cancel answered %d: %s", code, body)
	}
	eventually(t, "the firing gone", func() bool {
		recs, err := obligation.Records(system)
		return err == nil && len(recs) == 0
	})
	if got := recordAt(t, srv, id)["status"]; got != string(task.Cancelled) {
		t.Errorf("the task ended %v, want cancelled", got)
	}
	if got := stageOf(t, system, "1"); got != "stopped" {
		t.Errorf("the subject is at %v, want stopped by onCancelled", got)
	}
	if rows := flows(t, ts, ""); len(rows) != 0 {
		t.Errorf("flows after the cancel: %+v, want none", rows)
	}
}

// An operator's hold on one task of a firing's is refused, saying so, and the task is left
// running: the reconciler would resume it at its next round, and the mark the design has for
// it is not built.
func TestAnOperatorsHoldOnOneTaskOfAFiringsIsRefused(t *testing.T) {
	srv, ts, _, id := running(t)
	for _, verb := range []string{"suspend", "resume"} {
		if code, body := flowDo(t, ts, verb, "{task: '"+id+"'}"); code != http.StatusNotImplemented || !strings.Contains(body, "a hold on one task") {
			t.Errorf("%s of the one task answered %d: %s; want 501 saying it is not carried", verb, code, body)
		}
	}
	for i := 0; i < 10; i++ {
		time.Sleep(100 * time.Millisecond)
		if recordAt(t, srv, id)["paused"] == true {
			t.Fatalf("the task was paused")
		}
	}
}

// A suspension that covers a firing at its gate counts it as a question held, and not as a
// task; the flows listing shows no task for it.
func TestASuspensionCountsAFiringAtItsGate(t *testing.T) {
	_, ts, system := recordsServer(t)
	if code, body := install(t, ts, "?at=demo", "name: review\n"+askingGates(`[{name: ok, mode: ask}]`)); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	eventually(t, "the firing at its gate, asking", func() bool {
		recs, err := obligation.Records(system)
		return err == nil && len(recs) == 1 && recs[0].At == obligation.Gate && len(recs[0].Outside) == 1
	})
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:review", why: a test}`); code != http.StatusOK {
		t.Fatalf("the suspension answered %d: %s", code, body)
	}
	rows := flows(t, ts, "")
	if len(rows) != 1 || rows[0].Kind != api.FlowRowSuspension {
		t.Fatalf("flows: %+v, want the suspension alone", rows)
	}
	if h := rows[0].Holding; h == nil || h.Questions != 1 || h.Tasks != 0 || h.Launches != 0 {
		t.Errorf("the suspension holds %+v, want one question", h)
	}
	if rows[0].Covers == nil || !*rows[0].Covers {
		t.Errorf("the suspension says it covers nothing that stands")
	}
	// One that names no rule standing says so.
	code, body := flowDo(t, ts, "suspend", `{charter: "demo:nosuch", why: a test}`)
	var other api.FlowRow
	if err := codec.Unmarshal([]byte(body), &other, codec.Tony); code != http.StatusOK || err != nil {
		t.Fatalf("the second suspension answered %d: %s (%v)", code, body, err)
	}
	if other.Covers == nil || *other.Covers || other.Holding == nil || other.Holding.Questions != 0 {
		t.Errorf("a suspension of a rule that does not stand: covers %v, holding %+v; want neither", other.Covers, other.Holding)
	}
}
