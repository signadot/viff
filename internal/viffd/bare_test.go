package viffd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/flowtree"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"
	"go.viff.dev/viff/pkg/task"
)

// runByHand has ali run a task by hand under the name, about the subject where one is given,
// waits for it to be running, and answers its id.
func runByHand(t *testing.T, srv *Server, ts *httptest.Server, name, subject string) string {
	t.Helper()
	spec := map[string]any{"script": "sleep 300"}
	if subject != "" {
		spec["subject"] = subject
	}
	resp := postAsTony(t, ali, ts.URL+"/tasks", map[string]any{"name": name, "spawn": spec})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("running %s by hand = %s: %s", name, resp.Status, readBody(t, resp))
	}
	id := spawned(t, resp).ID
	waitTaskStatus(t, srv, id, string(task.Running))
	return id
}

// flowsBrief is the flows listing as "task subject [held by]", and the suspensions as their ids.
func flowsBrief(t *testing.T, ts *httptest.Server, query string) (out []string) {
	t.Helper()
	for _, row := range flows(t, ts, query) {
		switch row.Kind {
		case api.FlowRowTask:
			line := row.Task + " " + row.Subject
			if row.Charter != "" {
				line += " of " + row.Charter
			}
			if len(row.HeldBy) > 0 {
				line += " held by " + strings.Join(row.HeldBy, ",")
			}
			out = append(out, line)
		default:
			out = append(out, "suspension "+row.ID)
		}
	}
	return out
}

// A TASK NO RULE STARTED IS A FLOW WHERE RULES RUN AS RECORDS, as it is today: listed by its id,
// by its subject and among everything, and by no charter; counted; held by an operator, whose
// hold a resume lifts; and held by a suspension of everything about its subject, on its runner,
// from the moment it is placed or the task is started, until it is lifted. One about no
// subject is the flow of its own id, and no subject's suspension holds it.
func TestATaskNoRuleStartedIsAFlowWhereRulesRunAsRecords(t *testing.T) {
	srv, ts, _ := recordsServer(t)
	hand := runByHand(t, srv, ts, "hand", "demo.pr.1")
	loose := runByHand(t, srv, ts, "loose", "")
	paused := func(id string, want bool) func() bool {
		return func() bool { return (recordAt(t, srv, id)["paused"] == true) == want }
	}
	same := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %q, want %q", what, got, want)
		}
	}

	same("every flow", flowsBrief(t, ts, ""), hand+" demo.pr.1", loose+" "+loose)
	same("by its id", flowsBrief(t, ts, "?task="+hand), hand+" demo.pr.1")
	same("by its subject", flowsBrief(t, ts, "?subject=demo.pr.1"), hand+" demo.pr.1")
	same("by another subject", flowsBrief(t, ts, "?subject=demo.pr.2"))
	same("by a charter", flowsBrief(t, ts, "?charter=demo&recursive=true"))
	same("by an id nothing has", flowsBrief(t, ts, "?task=nosuch"))
	if st := statusOf(t, ts); st.Flows.Tasks != 2 || st.Flows.Subjects != 2 || st.Suspensions != nil {
		t.Fatalf("status: flows %+v, suspensions %+v; want two tasks about two subjects and nothing suspended", st.Flows, st.Suspensions)
	}

	// An operator's hold on the one task, and its lift.
	if code, body := flowDo(t, ts, "suspend", "{task: "+hand+"}"); code != http.StatusOK || !strings.Contains(body, flow.HeldByOperator) {
		t.Fatalf("the operator's hold answered %d: %s", code, body)
	}
	eventually(t, "the task held", paused(hand, true))
	same("under the operator's hold", flowsBrief(t, ts, ""), hand+" demo.pr.1 held by operator", loose+" "+loose)
	if recordAt(t, srv, loose)["paused"] == true {
		t.Fatal("the operator's hold on one task held another")
	}
	if code, body := flowDo(t, ts, "resume", "{task: "+hand+"}"); code != http.StatusOK || strings.Contains(body, flow.HeldByOperator) {
		t.Fatalf("the lift answered %d: %s", code, body)
	}
	eventually(t, "the task going on", paused(hand, false))
	same("after the lift", flowsBrief(t, ts, ""), hand+" demo.pr.1", loose+" "+loose)

	// A suspension of a rule holds none of them: it names a rule, and no rule started them.
	if code, body := install(t, ts, "?at=demo", `{name: idle, condition: {subject: {path: "demo.pr.*", value: {a: todo}}}, action: {patch: {a: done}}}`); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:idle", subject: demo.pr.1, why: a test}`); code != http.StatusOK {
		t.Fatalf("the rule's suspension answered %d: %s", code, body)
	}
	same("under a rule's suspension", flowsBrief(t, ts, ""), hand+" demo.pr.1", loose+" "+loose, `suspension demo:idle@demo.pr."1"`)
	// An operator's hold meanwhile is not something the suspension holds.
	if code, body := flowDo(t, ts, "suspend", "{task: "+hand+"}"); code != http.StatusOK {
		t.Fatalf("the operator's hold answered %d: %s", code, body)
	}
	if st := statusOf(t, ts); st.Suspensions == nil || *st.Suspensions != (api.SuspensionCount{Count: 1}) {
		t.Errorf("status under a rule's suspension and an operator's hold: %+v, want one in force holding nothing", st.Suspensions)
	}
	if code, body := flowDo(t, ts, "resume", "{task: "+hand+"}"); code != http.StatusOK {
		t.Fatalf("the lift answered %d: %s", code, body)
	}
	eventually(t, "the task going on again", paused(hand, false))
	if code, body := flowDo(t, ts, "resume", `{charter: "demo:idle", subject: demo.pr.1}`); code != http.StatusOK {
		t.Fatalf("its lift answered %d: %s", code, body)
	}

	// A suspension of everything about the subject: placed though no rule could select the
	// subject, since it names the work no rule started. It holds the task about the subject.
	code, body := flowDo(t, ts, "suspend", `{subject: demo.pr.1, why: a test}`)
	var sus api.FlowRow
	if err := codec.Unmarshal([]byte(body), &sus, codec.Tony); code != http.StatusOK || err != nil {
		t.Fatalf("the suspension answered %d: %s (%v)", code, body, err)
	}
	if sus.Covers == nil || !*sus.Covers || sus.Holding == nil || sus.Holding.Tasks != 1 {
		t.Errorf("the suspension's row: covers %v, holding %+v; want it to cover, and to hold the one task", sus.Covers, sus.Holding)
	}
	eventually(t, "the task held by the suspension", paused(hand, true))
	same("under the suspension", flowsBrief(t, ts, ""), hand+" demo.pr.1 held by "+sus.ID, loose+" "+loose, "suspension "+sus.ID)
	if recordAt(t, srv, loose)["paused"] == true {
		t.Fatal("a subject's suspension held a task about nothing")
	}
	if st := statusOf(t, ts); st.Suspensions == nil || *st.Suspensions != (api.SuspensionCount{Count: 1, Tasks: 1, Subjects: 1}) {
		t.Errorf("status under the suspension: %+v, want one in force holding one task about one subject", st.Suspensions)
	}
	// The operator's lift of the one task is refused, naming the suspension.
	if code, body := flowDo(t, ts, "resume", "{task: "+hand+"}"); code != http.StatusConflict || !strings.Contains(body, sus.ID) {
		t.Errorf("a resume of the task under the suspension answered %d: %s; want a conflict naming %s", code, body, sus.ID)
	}
	// A task run by hand about the subject now is held from its start; one about another is not.
	late := runByHand(t, srv, ts, "late", "demo.pr.1")
	other := runByHand(t, srv, ts, "other", "demo.pr.2")
	eventually(t, "the late task held", paused(late, true))
	same("with a task started under the suspension", flowsBrief(t, ts, "?subject=demo.pr.*"),
		hand+" demo.pr.1 held by "+sus.ID, late+" demo.pr.1 held by "+sus.ID, other+" demo.pr.2") // and no suspension spelled so
	if recordAt(t, srv, other)["paused"] == true {
		t.Fatal("the suspension held a task about another subject")
	}
	if got, _ := recordAt(t, srv, late)[mirror.HeldByField].([]any); len(got) != 1 || got[0] != sus.ID {
		t.Errorf("the late task's record says it is held by %v, want %s", got, sus.ID)
	}
	// The tree says the task is in hand and what holds it.
	var tree []flowtree.Tree
	_, raw := get(t, ts, "/flow/tree?format=tony&subject=demo.pr.*")
	if err := codec.Unmarshal([]byte(raw), &tree, codec.Tony); err != nil {
		t.Fatalf("the tree %q: %v", raw, err)
	}
	if len(tree) != 2 || len(tree[1].Roots) != 1 || tree[1].Roots[0].ID != other || len(tree[1].Roots[0].HeldBy) != 0 {
		t.Errorf("the trees of demo.pr.*: %+v; want a second, of demo.pr.2, with the task other that nothing holds", tree)
	}
	if len(tree) < 1 || !tree[0].Active || len(tree[0].Roots) != 2 || tree[0].Roots[0].ID != hand || tree[0].Roots[0].Kind != "task" ||
		!slices.Equal(tree[0].Roots[0].HeldBy, []string{sus.ID}) || tree[0].Roots[1].ID != late {
		t.Errorf("the tree of demo.pr.1: %+v; want it active, with hand and late, hand held by %s", tree, sus.ID)
	}

	// Lifted: both go on.
	if code, body := flowDo(t, ts, "resume", `{subject: demo.pr.1}`); code != http.StatusOK {
		t.Fatalf("the lift answered %d: %s", code, body)
	}
	eventually(t, "the tasks going on", func() bool { return paused(hand, false)() && paused(late, false)() })
	same("after the suspension's lift", flowsBrief(t, ts, ""), hand+" demo.pr.1", late+" demo.pr.1", loose+" "+loose, other+" demo.pr.2")

	// Ended, it is no flow.
	if code, body := flowDo(t, ts, "cancel", "{task: "+hand+"}"); code != http.StatusOK {
		t.Fatalf("the cancel answered %d: %s", code, body)
	}
	waitTaskStatus(t, srv, hand, string(task.Cancelled))
	same("after the cancel", flowsBrief(t, ts, ""), late+" demo.pr.1", loose+" "+loose, other+" demo.pr.2")
}

// A suspension holds a task no rule started only where somebody holding it may hold work about
// the task's subject now: the system, or one who holds control there.
func TestWhoseSuspensionHoldsATaskNoRuleStarted(t *testing.T) {
	srv, ts, _ := recordsServer(t)
	hand := runByHand(t, srv, ts, "hand", "demo.pr.1")
	held := func(sus suspend.Suspension, holders ...string) []string {
		t.Helper()
		sus.Held = map[string]suspend.Holder{}
		for _, h := range holders {
			sus.Held[h] = suspend.Holder{}
		}
		got, err := srv.bareHeldBy([]suspend.Suspension{sus}, bareTask{id: hand, subject: "demo.pr.1"})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	about := func(charter, rule, subject string) suspend.Suspension {
		t.Helper()
		sus, err := suspend.New(charter, rule, subject, false)
		if err != nil {
			t.Fatal(err)
		}
		return sus
	}
	every := about(suspend.Every, suspend.Every, "demo.pr.1")
	for _, c := range []struct {
		name    string
		sus     suspend.Suspension
		holders []string
		want    bool
	}{
		{"held by the subject's owner", every, []string{"user:" + ali}, true},
		{"held by the system", every, []string{entity.SystemDefault}, true},
		{"held by somebody with no control there", every, []string{"user:mallory@example.com"}, false},
		{"held by both", every, []string{"user:mallory@example.com", "user:" + ali}, true},
		{"held by nobody", every, nil, false},
		{"about another subject", about(suspend.Every, suspend.Every, "demo.pr.2"), []string{"user:" + ali}, false},
		{"about every subject of the kind", about(suspend.Every, suspend.Every, "demo.pr.*"), []string{"user:" + ali}, true},
		{"of one charter", about("demo", suspend.Every, "demo.pr.1"), []string{"user:" + ali}, false},
		{"of one rule of every charter", about(suspend.Every, "idle", "demo.pr.1"), []string{"user:" + ali}, false},
	} {
		if got := held(c.sus, c.holders...); (len(got) == 1 && got[0] == c.sus.ID()) != c.want || len(got) > 1 {
			t.Errorf("%s: held by %v, want held %v", c.name, got, c.want)
		}
	}
}

// A task no rule started that is on its runner when viff stops is a flow of the server that
// comes after, with nothing handed to it: listed, held by an operator there, and its end
// reaches its record.
func TestATaskNoRuleStartedIsAFlowAfterARestart(t *testing.T) {
	store := entitytest.Store(t)
	first := issuing(t, serverWith(t, runnerdtest.Scripted, store, WithReconciler()))
	t.Cleanup(first.stopAllIOs)
	ctx, stop := context.WithCancel(t.Context())
	first.Start(ctx)
	ts := httptest.NewServer(first.Handler())
	system := entity.As(store, entity.SystemDefault)
	eventually(t, "the queue's places standing", func() bool { _, err := queue.Processed(system); return err == nil })
	if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
		Value: entity.Obj{"stage": "open"}.Payload()}); err != nil {
		t.Fatal(err)
	}
	hand := runByHand(t, first, ts, "hand", "demo.pr.1")
	ts.Close()
	stop()

	r := localOf(t, first)
	next := issuing(t, NewWithStore(store, WithReconciler()))
	t.Cleanup(next.stopAllIOs)
	if err := next.RegisterLocalRunner(r.URL, r.Subject); err != nil {
		t.Fatal(err)
	}
	ctx2, stop2 := context.WithCancel(t.Context())
	t.Cleanup(stop2)
	next.Start(ctx2)
	ts2 := httptest.NewServer(next.Handler())
	t.Cleanup(ts2.Close)
	eventually(t, "the new server restored", func() bool { return next.restored.Load() })
	if got := flowsBrief(t, ts2, ""); !slices.Equal(got, []string{hand + " demo.pr.1"}) {
		t.Fatalf("the flows of the server that came after: %q, want the one task, once", got)
	}
	if code, body := flowDo(t, ts2, "suspend", "{task: "+hand+"}"); code != http.StatusOK {
		t.Fatalf("the operator's hold answered %d: %s", code, body)
	}
	eventually(t, "the task held", func() bool { return recordAt(t, next, hand)["paused"] == true })
	if code, body := flowDo(t, ts2, "resume", "{task: "+hand+"}"); code != http.StatusOK {
		t.Fatalf("the lift answered %d: %s", code, body)
	}
	if code, body := flowDo(t, ts2, "cancel", "{task: "+hand+"}"); code != http.StatusOK {
		t.Fatalf("the cancel answered %d: %s", code, body)
	}
	waitTaskStatus(t, next, hand, string(task.Cancelled))
	if got := flowsBrief(t, ts2, ""); len(got) != 0 {
		t.Errorf("the flows after the cancel: %q, want none", got)
	}
}

// The task an ask's `then` starts is one of them too, about its ask: listed once, and held from
// its start by a suspension of everything about the ask that the asker holds, which its record
// names.
func TestAThensTaskIsAFlowWhereRulesRunAsRecords(t *testing.T) {
	srv, ts, _ := recordsServer(t)
	const victor, oscar = "user:victor@example.com", "user:oscar@example.com"
	id := askID(t, ask(t, victor, ts.URL, `{name: land, question: "Land it?", to: [oscar@example.com], on: [{match: {verdict: proceed}, then: {spawn: {script: "sleep 300"}}}]}`))
	land := mirror.AskRef(id)
	posed(t, srv, land)
	code, body := flowAct(t, ts, "suspend", victor, api.FlowSelect{Subject: land.String(), Why: "a test"})
	var sus api.FlowRow
	if err := codec.Unmarshal([]byte(body), &sus, codec.Tony); code != http.StatusOK || err != nil {
		t.Fatalf("the suspension answered %d: %s (%v)", code, body, err)
	}
	if sus.Covers == nil || !*sus.Covers {
		t.Errorf("the suspension's row says it covers %v, want that it does: it names the work no rule started", sus.Covers)
	}
	if resp := answerAs(t, oscar, ts.URL, id); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("oscar's answer: %s: %s", resp.Status, bodyOf(t, resp))
	}
	then := thenTaskOf(t, srv, land).Ref.Name()
	eventually(t, "the then's task held", func() bool { return recordAt(t, srv, then)["paused"] == true })
	if got, _ := recordAt(t, srv, then)[mirror.HeldByField].([]any); len(got) != 1 || got[0] != sus.ID {
		t.Errorf("the then's record says it is held by %v, want %s", got, sus.ID)
	}
	want := []string{then + " " + land.String() + " held by " + sus.ID, "suspension " + sus.ID}
	if got := flowsBrief(t, ts, ""); !slices.Equal(got, want) {
		t.Errorf("the flows: %q, want %q", got, want)
	}
}
