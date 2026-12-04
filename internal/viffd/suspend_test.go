package viffd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
)

// suspendAs posts `flow suspend` or `flow resume` as a principal, in scope when one is named, and
// hands back the status, the row when there is one, and the body's text.
func suspendAs(t *testing.T, ts *httptest.Server, verb, as, scope string, sel api.FlowSelect) (int, api.FlowRow, string) {
	t.Helper()
	code, msg := flowAct(t, ts, verb, as, scope, sel)
	var out api.FlowRow
	if code == http.StatusOK {
		if err := codec.Unmarshal([]byte(msg), &out, codec.Tony); err != nil {
			t.Fatalf("decoding %s: %v\n%s", verb, err, msg)
		}
	}
	return code, out, msg
}

// suspensionsIn lists the suspensions in force in a scope: the listing's suspension rows.
func suspensionsIn(t *testing.T, ts *httptest.Server, scope string) []api.FlowRow {
	t.Helper()
	var out []api.FlowRow
	for _, row := range flowRows(t, ts, scope, api.FlowSelect{}) {
		if row.Kind == api.FlowRowSuspension {
			out = append(out, row)
		}
	}
	return out
}

// startedServer is a server that has run its restore, serving.
func startedServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	srv := testServer(t)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts
}

// A suspension says what it is for, names something somebody could stand behind, and is made
// only by the route: not by a raw put, and not by a rule's derive.
func TestASuspensionIsMadeOnlyByTheRouteAndSaysWhy(t *testing.T) {
	_, ts := startedServer(t)

	if code, _, msg := suspendAs(t, ts, "suspend", "", "", api.FlowSelect{Charter: "viff-dev.drift", Subject: "*"}); code != http.StatusBadRequest || !strings.Contains(msg, "why") {
		t.Fatalf("suspend with no why = %d %s, want 400 asking for it", code, msg)
	}
	if code, _, msg := suspendAs(t, ts, "suspend", "", "", api.FlowSelect{Charter: "*", Subject: "*", Why: "everything"}); code != http.StatusBadRequest {
		t.Fatalf("suspend of every charter about every subject = %d %s, want 400", code, msg)
	}
	resp := putAs(t, "", ts.URL, "mirror.trigger.suspension.x", entity.Obj{"charter": "*"}.Payload())
	body := readBody(t, resp)
	if resp.StatusCode/100 == 2 {
		t.Fatalf("a raw put of a suspension record = %s %s, want it refused", resp.Status, body)
	}
	resp, err := httpPost(ts.URL+"/charter", "application/tony", strings.NewReader(`{
		name: suspender, stratum: prs,
		condition: {subject: {path: "demo.pr.*"}},
		action: {derive: [{path: "mirror.trigger.suspension", value: {charter: "*"}}]},
	}`))
	if err != nil {
		t.Fatal(err)
	}
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "suspension") {
		t.Fatalf("a rule deriving a suspension = %s %s, want it refused at install", resp.Status, body)
	}
	if !strings.Contains(body, "viff flow suspend") {
		t.Fatalf("the refusal = %s, want it to name viff flow suspend", body)
	}
}

// questionRecord reads a question's record.
func questionRecord(t *testing.T, srv *Server, id string) entity.Payload {
	t.Helper()
	e, ok, err := srv.Store.Get(mirror.QuestionRef(id))
	if err != nil || !ok {
		t.Fatalf("no record for question %s (ok=%v err=%v)", id, ok, err)
	}
	return e.Payload
}

// waitQuestionStatus waits for a question's record to reach a status.
func waitQuestionStatus(t *testing.T, srv *Server, id, status string) entity.Payload {
	t.Helper()
	deadline := time.After(waitLong)
	for {
		if e, ok, _ := srv.Store.Get(mirror.QuestionRef(id)); ok && entity.Str(e.Payload, "status") == status {
			return e.Payload
		}
		select {
		case <-deadline:
			e, _, _ := srv.Store.Get(mirror.QuestionRef(id))
			t.Fatalf("question %s never became %s; record %v", id, status, e.Payload)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// pendingHas reports whether the registry has a question pending.
func pendingHas(srv *Server, id string) bool {
	for _, p := range srv.Reg.Pending() {
		if p.Question.ID == id {
			return true
		}
	}
	return false
}

// A firing waiting at its gate is withdrawn from in front of people when a suspension lands:
// the record goes orphaned with the suspension as its why, keeps the ballot already cast, and
// cannot be answered while withdrawn. Lifted, the same question is on the docket again, joining
// what was cast, and the next ballot settles it.
func TestAWithdrawnQuestionKeepsItsBallotsAndIsAskedAgain(t *testing.T) {
	srv, ts := startedServer(t)
	addRule(t, ts, `{
		name: ship,
		condition: {subject: {path: "demo.release.*", value: {stage: open}}},
		gates: [{name: approvals, need: 2}],
		action: {patch: {stage: shipped}},
	}`)
	subject := entity.RefAt("demo", "release", "1")
	entitytest.Set(t, asTester(srv), subject, entity.Obj{"stage": "open"}.Payload())
	// Alice and bob may write the release, so they answer for it.
	if err := entity.SetLevel(srv.Store, subject, entity.ReadWrite, []string{"user:alice@example.com", "user:bob@example.com"}); err != nil {
		t.Fatal(err)
	}
	id := waitRuleQuestion(t, srv, "ship", subject.String())

	ballot := func(by string) int {
		t.Helper()
		resp := postTony(t, ts.URL+answerPath(id), api.Resolve{Choice: "proceed", By: by})
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := ballot("user:alice@example.com"); code != http.StatusAccepted {
		t.Fatalf("alice's ballot = %d, want it recorded as 1 of 2", code)
	}

	code, held, msg := suspendAs(t, ts, "suspend", "", "", api.FlowSelect{Charter: "*", Subject: "demo.release.1", Why: "hold the release"})
	if code != http.StatusOK {
		t.Fatalf("suspend = %d %s", code, msg)
	}
	rec := waitQuestionStatus(t, srv, id, mirror.QuestionOrphaned)
	_ = held
	if why := entity.Str(rec, "why"); !strings.Contains(why, "suspended") {
		t.Fatalf("the withdrawn question says why %q, want it to say its rule is suspended", why)
	}
	if entity.Get(entity.Get(rec, "ballots"), "user:alice@example.com") == nil {
		t.Fatalf("the withdrawal lost alice's ballot: %v", rec)
	}
	if pendingHas(srv, id) {
		t.Fatal("the withdrawn question is still pending in the registry")
	}
	for deadline := time.Now().Add(waitLong); ; {
		st := statusOf(t, ts).Suspensions
		if st != nil && *st == (api.SuspensionCount{Count: 1, Questions: 1}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status says suspensions %+v, want one in force holding the withdrawn question", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Refused as what it is: settled with nobody's decision, held by the suspension until it is
	// asked again — not "no such question", and nothing written.
	resp := postTony(t, ts.URL+answerPath(id), api.Resolve{Choice: "proceed", By: "user:bob@example.com"})
	refusal, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || !strings.HasPrefix(string(refusal), settledWithoutAnswerSays) ||
		!strings.Contains(string(refusal), "held by a suspension") {
		t.Fatalf("a ballot on a withdrawn question = %s %q, want 409 settled without an answer, held by a suspension", resp.Status, refusal)
	}
	stays := func() {
		t.Helper()
		time.Sleep(200 * time.Millisecond)
		if e, _, _ := srv.Store.Get(subject); entity.Str(e.Payload, "stage") != "open" {
			t.Fatalf("the release moved while suspended: %v", e.Payload)
		}
	}
	stays()

	if code, _, msg := suspendAs(t, ts, "resume", "", "", api.FlowSelect{Charter: "*", Subject: "demo.release.1"}); code != http.StatusOK {
		t.Fatalf("resume = %d %s", code, msg)
	}
	rec = waitQuestionStatus(t, srv, id, mirror.QuestionPending)
	if entity.Get(entity.Get(rec, "ballots"), "user:alice@example.com") == nil || entity.Get(rec, "askedAgain") == nil {
		t.Fatalf("the question asked again = %v, want alice's ballot on it and askedAgain", rec)
	}
	if code := ballot("user:bob@example.com"); code != http.StatusNoContent {
		t.Fatalf("bob's ballot after the lift = %d, want it to settle the question", code)
	}
	deadline := time.After(waitLong)
	for {
		if e, _, _ := srv.Store.Get(subject); entity.Str(e.Payload, "stage") == "shipped" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("the release did not ship on the second ballot")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// A withdrawn question's clock stops: one withdrawn with ten minutes left and lifted an hour
// later has ten minutes left.
func TestAWithdrawnQuestionsClockStops(t *testing.T) {
	srv, ts := startedServer(t)
	addRule(t, ts, `{
		name: ship,
		condition: {subject: {path: "demo.release.*", value: {stage: open}}},
		gates: [{name: ok, mode: ask, deadline: {within: "10m", default: deny}}],
		action: {patch: {stage: shipped}},
	}`)
	subject := entity.RefAt("demo", "release", "1")
	entitytest.Set(t, asTester(srv), subject, entity.Obj{"stage": "open"}.Payload())
	id := waitRuleQuestion(t, srv, "ship", subject.String())

	if code, _, msg := suspendAs(t, ts, "suspend", "", "", api.FlowSelect{Charter: "*", Subject: "demo.release.1", Why: "hold"}); code != http.StatusOK {
		t.Fatalf("suspend = %d %s", code, msg)
	}
	waitQuestionStatus(t, srv, id, mirror.QuestionOrphaned)
	// An hour ago, with ten minutes left.
	withdrawn := time.Now().Add(-time.Hour).UTC()
	if _, _, err := srv.Store.Write(entity.Write{At: mirror.QuestionRef(id).At(), Value: entity.Obj{
		"orphanedAt": withdrawn.Format(time.RFC3339Nano),
		"deadline":   entity.Obj{"at": withdrawn.Add(10 * time.Minute).Format(time.RFC3339Nano)},
	}.Payload()}); err != nil {
		t.Fatal(err)
	}
	if code, _, msg := suspendAs(t, ts, "resume", "", "", api.FlowSelect{Charter: "*", Subject: "demo.release.1"}); code != http.StatusOK {
		t.Fatalf("resume = %d %s", code, msg)
	}
	rec := waitQuestionStatus(t, srv, id, mirror.QuestionPending)
	_, _, at := mirror.DeadlineOf(rec)
	fires, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		t.Fatalf("the question asked again has deadline.at %q: %v", at, err)
	}
	if left := time.Until(fires); left < 9*time.Minute || left > 11*time.Minute {
		t.Fatalf("the question asked again has %s left, want ten minutes", left.Round(time.Second))
	}
}

// A rule that stops selecting its subject during a suspension ends its firing: the question is
// moot, and the lift asks nothing.
func TestMootnessDuringASuspensionEndsTheFiring(t *testing.T) {
	srv, ts := startedServer(t)
	addRule(t, ts, `{
		name: ship,
		condition: {subject: {path: "demo.release.*", value: {stage: open}}},
		gates: [{name: ok, mode: ask}],
		action: {patch: {stage: shipped}},
	}`)
	subject := entity.RefAt("demo", "release", "1")
	entitytest.Set(t, asTester(srv), subject, entity.Obj{"stage": "open"}.Payload())
	id := waitRuleQuestion(t, srv, "ship", subject.String())
	if code, _, msg := suspendAs(t, ts, "suspend", "", "", api.FlowSelect{Charter: "*", Subject: "demo.release.1", Why: "hold"}); code != http.StatusOK {
		t.Fatalf("suspend = %d %s", code, msg)
	}
	waitQuestionStatus(t, srv, id, mirror.QuestionOrphaned)
	entitytest.Set(t, asTester(srv), subject, entity.Obj{"stage": "withdrawn"}.Payload())
	time.Sleep(200 * time.Millisecond)
	if code, _, msg := suspendAs(t, ts, "resume", "", "", api.FlowSelect{Charter: "*", Subject: "demo.release.1"}); code != http.StatusOK {
		t.Fatalf("resume = %d %s", code, msg)
	}
	time.Sleep(300 * time.Millisecond)
	if pendingHas(srv, id) {
		t.Fatal("the lift asked a question the rule no longer selects the subject for")
	}
	if got := entity.Str(questionRecord(t, srv, id), "status"); got != mirror.QuestionOrphaned {
		t.Fatalf("the moot question is %s after the lift, want it left orphaned", got)
	}
}

// runVerb posts `flow suspend|resume --task` and hands back the status and the body's text.
func runVerb(t *testing.T, ts *httptest.Server, verb, id string) (int, string) {
	t.Helper()
	return flowAct(t, ts, verb, "", "", api.FlowSelect{Task: id})
}
