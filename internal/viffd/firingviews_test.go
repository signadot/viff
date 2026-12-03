package viffd

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/suspend"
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

	// Nor does a suspension of another rule, about every subject.
	if code, body := install(t, ts, "?at=demo", `{name: idle, condition: {subject: {path: "demo.pr.*", value: {a: todo}}}, action: {patch: {a: done}}}`); code != http.StatusCreated {
		t.Fatalf("the second rule's install answered %d: %s", code, body)
	}
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:idle", why: a test}`); code != http.StatusOK {
		t.Fatalf("the suspension of another rule answered %d: %s", code, body)
	}
	if rows := flows(t, ts, ""); len(rows) != 2 || !same(rows[0]) || rows[1].Holding == nil || rows[1].Holding.Tasks != 0 {
		t.Fatalf("flows under a suspension of another rule: %+v, want the task held by nothing and the suspension holding nothing", rows)
	}
	if code, body := flowDo(t, ts, "resume", `{charter: "demo:idle"}`); code != http.StatusOK {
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

// An operator's hold on one task of a firing's is a mark the reconciler reads: the task is
// held on its runner and the listing says the operator holds it; a suspension placed and lifted
// over it leaves it held, and while the suspension stands the task's resume is refused naming
// it; the operator's resume lets it go on; and a hold goes with the firing's wait on the task.
func TestAnOperatorHoldsOneTaskOfAFirings(t *testing.T) {
	srv, ts, system, id := running(t)
	paused := func(want bool) func() bool {
		return func() bool { return (recordAt(t, srv, id)["paused"] == true) == want }
	}
	heldBy := func() []string {
		t.Helper()
		rows := flows(t, ts, "")
		for _, row := range rows {
			if row.Kind == api.FlowRowTask && row.Task == id {
				return row.HeldBy
			}
		}
		t.Fatalf("flows has no row for the task: %+v", rows)
		return nil
	}
	marked := func() bool {
		t.Helper()
		_, held, err := obligation.TaskHeld(system, id)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	stays := func(what string) {
		t.Helper()
		for i := 0; i < 10; i++ {
			time.Sleep(100 * time.Millisecond)
			if recordAt(t, srv, id)["paused"] != true {
				t.Fatalf("the task went on %s", what)
			}
		}
	}
	if code, body := flowDo(t, ts, "suspend", "{task: '"+id+"'}"); code != http.StatusOK || !strings.Contains(body, flow.HeldByOperator) {
		t.Fatalf("the hold answered %d: %s; want the task's row, held by the operator", code, body)
	}
	eventually(t, "the task paused", paused(true))
	stays("under the operator's hold")
	if by, held, err := obligation.TaskHeld(system, id); err != nil || !held || by != "user:"+ali {
		t.Errorf("the hold's mark: by %q held=%v err=%v, want it placed by ali", by, held, err)
	}
	if got := heldBy(); !slices.Equal(got, []string{flow.HeldByOperator}) {
		t.Errorf("the task is held by %v, want the operator", got)
	}

	// A suspension over it, and its lift: the operator's hold is not the suspension's to lift.
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:long", why: "a test"}`); code != http.StatusOK {
		t.Fatalf("the suspension answered %d: %s", code, body)
	}
	if got := heldBy(); len(got) != 2 || got[0] != flow.HeldByOperator {
		t.Errorf("under the suspension the task is held by %v, want the operator and the suspension", got)
	}
	if code, body := flowDo(t, ts, "resume", "{task: '"+id+"'}"); code != http.StatusConflict || !strings.Contains(body, "is held by") {
		t.Errorf("the task's resume under the suspension answered %d: %s; want 409 naming the suspension", code, body)
	}
	if !marked() {
		t.Fatal("the refused resume lifted the operator's hold")
	}
	if code, body := flowDo(t, ts, "resume", `{charter: "demo:long"}`); code != http.StatusOK {
		t.Fatalf("the suspension's lift answered %d: %s", code, body)
	}
	stays("when the suspension over it was lifted")

	if code, body := flowDo(t, ts, "resume", "{task: '"+id+"'}"); code != http.StatusOK {
		t.Fatalf("the resume answered %d: %s", code, body)
	}
	eventually(t, "the task going on", paused(false))
	if marked() || len(heldBy()) != 0 {
		t.Errorf("after the resume: marked=%v held by %v, want neither", marked(), heldBy())
	}

	// Held again and cancelled: the hold goes with the firing's wait on the task.
	if code, body := flowDo(t, ts, "suspend", "{task: '"+id+"'}"); code != http.StatusOK {
		t.Fatalf("the second hold answered %d: %s", code, body)
	}
	eventually(t, "the task paused again", paused(true))
	if code, body := flowDo(t, ts, "cancel", "{task: '"+id+"'}"); code != http.StatusOK {
		t.Fatalf("the cancel answered %d: %s", code, body)
	}
	eventually(t, "the firing gone", func() bool {
		recs, err := obligation.Records(system)
		return err == nil && len(recs) == 0
	})
	if marked() {
		t.Error("the hold's mark outlived the firing's wait on the task")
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
	if st := statusOf(t, ts); st.Suspensions == nil || *st.Suspensions != (api.SuspensionCount{Count: 1, Questions: 1}) {
		t.Errorf("the status counts %+v, want one suspension holding one question", st.Suspensions)
	}
	// One that names no rule standing is refused: it would hold nothing, now or later.
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:nosuch", why: a test}`); code != http.StatusBadRequest || !strings.Contains(body, "names no rule that stands") {
		t.Errorf("a suspension of a rule that does not stand answered %d: %s; want 400", code, body)
	}
}

// A hold on a suspension is on the rules standing when it is placed that its holder may then
// suspend, and on no other: worked out once, written on the hold, and what the reconciler
// reads. A rule installed later is not held. A second holder's hold has its own rules, and
// the suspension holds the rules of both.
func TestAHoldIsOnTheRulesStandingWhenItIsPlaced(t *testing.T) {
	const bob, carol = "bob@example.com", "carol@example.com"
	_, ts, system := recordsServer(t)
	rule := func(name, path string) string {
		return `{name: ` + name + `, condition: {subject: {path: "` + path + `", value: {a: todo}}}, action: {patch: {a: done}}}`
	}
	if code, body := install(t, ts, "", `{at: demo, rules: [`+rule("one", "demo.pr.*")+`, `+rule("two", "demo.issue.*")+`]}`+"\n---\n"+
		`{at: demo.sub, rules: [`+rule("under", "demo.sub.*")+`]}`+"\n"); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	// A rule the system installed at demo, which only the system suspends.
	def, err := codec.ParseNode([]byte(rule("sys", "demo.pr.*")), codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	n, err := queue.Add(system, entity.SystemDefault, queue.Request{Kind: queue.Apply, At: "demo",
		Charters: map[string]queue.Charter{"demo": {Rules: map[string]entity.Payload{"sys": def}}}})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := queue.Wait(t.Context(), system, n, 10*time.Millisecond); err != nil || a.Outcome != queue.Applied {
		t.Fatalf("the system's rule: %+v, %v", a, err)
	}
	// bob controls the charter's address; carol controls the prs and no charter.
	for who, at := range map[string]entity.Ref{bob: entity.RefAt("demo"), carol: entity.RefAt("demo", "pr")} {
		if err := entity.SetLevel(system, at, entity.Control, []string{"user:" + who}); err != nil {
			t.Fatal(err)
		}
	}
	suspendAs := func(who, body string) (int, string) {
		t.Helper()
		resp := postAs(t, who, ts.URL+"/flow/suspend", "application/tony", body)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	held := func(id string) map[string]string {
		t.Helper()
		e, ok, err := system.Get(suspend.Ref(id))
		if err != nil || !ok {
			t.Fatalf("the suspension %s: standing=%v err=%v", id, ok, err)
		}
		sus, err := suspend.Of(e.Payload)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for who, h := range sus.Held {
			out[who] = strings.Join(h.Rules, " ")
		}
		return out
	}
	const all = `{charter: demo, recursive: true, why: a test}`
	code, body := suspendAs(ali, all)
	var row api.FlowRow
	if err := codec.Unmarshal([]byte(body), &row, codec.Tony); code != http.StatusOK || err != nil {
		t.Fatalf("the suspension answered %d: %s (%v)", code, body, err)
	}
	if got := held(row.ID); len(got) != 1 || got["user:"+ali] != "demo.sub:under demo:one demo:two" {
		t.Errorf("ali's hold is on %q, want the three rules of ali's standing at and under demo, and not the system's", got)
	}
	// A rule installed after the hold is not held by it; a later hold by another is on it too.
	if code, body := install(t, ts, "?at=demo", rule("three", "demo.pr.*")); code != http.StatusCreated {
		t.Fatalf("the later install answered %d: %s", code, body)
	}
	if got := held(row.ID); got["user:"+ali] != "demo.sub:under demo:one demo:two" {
		t.Errorf("after a later install ali's hold is on %q", got["user:"+ali])
	}
	suspended := func() string {
		t.Helper()
		resp := getAs(t, ali, ts.URL+"/charter?at=demo&depth=0")
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		var tree map[string]any
		if err := codec.Unmarshal(b, &tree, codec.Tony); err != nil {
			t.Fatalf("the listing %q: %v", b, err)
		}
		var out []string
		for _, e := range tree["rules"].([]any) {
			if r := e.(map[string]any); r["suspended"] != nil {
				out = append(out, fmt.Sprint(r["name"]))
			}
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	if got := suspended(); got != "one two" {
		t.Errorf("the rules at demo listed as suspended: %q, want one two", got)
	}
	if code, body := suspendAs(bob, all); code != http.StatusOK {
		t.Fatalf("bob's hold answered %d: %s", code, body)
	}
	// bob's control is at demo and not beneath it, so the rule under demo.sub is not bob's to hold.
	if got := held(row.ID); got["user:"+bob] != "demo:one demo:three demo:two" || got["user:"+ali] != "demo.sub:under demo:one demo:two" {
		t.Errorf("the holds: %q; want bob's on the three rules at demo and ali's as it was", got)
	}
	if got := suspended(); got != "one three two" {
		t.Errorf("the rules at demo listed as suspended under both holds: %q, want one three two", got)
	}
	// A person's resume lifts the suspension, whoever holds it, as today.
	resp := postAs(t, bob, ts.URL+"/flow/resume", "application/tony", `{charter: demo, recursive: true}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bob's resume answered %d", resp.StatusCode)
	}
	if got := suspended(); got != "" {
		t.Errorf("the rules at demo listed as suspended after the lift: %q, want none", got)
	}
	if _, standing, err := system.Get(suspend.Ref(row.ID)); err != nil || standing {
		t.Errorf("the suspension after the lift: standing=%v err=%v", standing, err)
	}
	// From the subject side: carol controls the prs, and holds every rule but the system's
	// whose subjects can be among them, whoever's charter it is in.
	code, body = suspendAs(carol, `{subject: "demo.pr.*", why: a test}`)
	if err := codec.Unmarshal([]byte(body), &row, codec.Tony); code != http.StatusOK || err != nil {
		t.Fatalf("carol's suspension answered %d: %s (%v)", code, body, err)
	}
	if got := held(row.ID); got["user:"+carol] != "demo:one demo:three" {
		t.Errorf("carol's hold is on %q, want the two rules about prs that are not the system's", got["user:"+carol])
	}
	// Naming subjects one has no control over gives nothing from the subject side: bob, by the
	// charter at demo, holds demo's rules and not the one under demo.sub that is about them.
	code, body = suspendAs(bob, `{charter: demo, recursive: true, subject: "demo.sub.*", why: a test}`)
	if err := codec.Unmarshal([]byte(body), &row, codec.Tony); code != http.StatusOK || err != nil {
		t.Fatalf("bob's suspension about demo.sub answered %d: %s (%v)", code, body, err)
	}
	if got := held(row.ID); got["user:"+bob] != "demo:one demo:three demo:two" {
		t.Errorf("bob's hold about demo.sub is on %q, want the three rules at demo", got["user:"+bob])
	}
	// Somebody with control of neither side is refused at the door, as today.
	if code, body := suspendAs("mallory@example.com", all); code != http.StatusForbidden {
		t.Errorf("mallory's suspension answered %d: %s; want 403", code, body)
	}
}
