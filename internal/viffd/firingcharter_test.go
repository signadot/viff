package viffd

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"
	"go.viff.dev/viff/pkg/task"
)

const ali = "alice@example.com"

// recordsServer is a started server that runs rules as records, with its HTTP surface, and one
// subject of alice's: demo.pr.1, open.
func recordsServer(t *testing.T) (*Server, *httptest.Server, entity.Store) {
	t.Helper()
	srv := issuing(t, serverWith(t, runnerdtest.Scripted, entitytest.Store(t), WithReconciler()))
	t.Cleanup(srv.stopAllIOs)
	t.Cleanup(func() { checkAskRecords(t, srv.Store) })
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	srv.Start(ctx)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	system := entity.As(srv.Store, entity.SystemDefault)
	eventually(t, "the queue's places standing", func() bool { _, err := queue.Processed(system); return err == nil })
	if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
		Value: entity.Obj{"stage": "open"}.Payload()}); err != nil {
		t.Fatal(err)
	}
	return srv, ts, system
}

func install(t *testing.T, ts *httptest.Server, query, charter string) (int, string) {
	t.Helper()
	resp := postAs(t, ali, ts.URL+"/charter"+query, "application/tony", charter)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func headRules(t *testing.T, system entity.Store, at string) map[string]int64 {
	t.Helper()
	heads, err := queue.Heads(system)
	if err != nil {
		t.Fatal(err)
	}
	return heads[at].Rules
}

// An install on a server that runs rules as records is one request on the queue: answered when
// the queue has applied it, with the report an install gives today; the rule stands at its
// charter's head as a revision, and is walked.
func TestAnInstallIsARequestOnTheQueue(t *testing.T) {
	_, ts, system := recordsServer(t)
	code, body := install(t, ts, "?at=demo", `{name: stage, condition: {subject: {path: "demo.pr.*", value: {stage: open}}}, action: {patch: {stage: seen}}}`)
	if code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	var out api.Installed
	if err := codec.Unmarshal([]byte(body), &out, codec.Tony); err != nil {
		t.Fatalf("the install's answer %q: %v", body, err)
	}
	if len(out.Installed) != 1 || out.Installed[0].At != "demo" || out.Installed[0].Rules != 1 {
		t.Errorf("the install's report: %+v", out)
	}
	if got := headRules(t, system, "demo"); len(got) != 1 || got["stage"] == 0 {
		t.Fatalf("the head of demo after the install: %v, want the rule stage at a revision", got)
	}
	eventually(t, "the rule walked", func() bool { return stageOf(t, system, "1") == "seen" })
}

// A request the queue rejects answers 400 with the reason, and nothing of it stands: here two
// charters in one request, the second with a rule no runner can run.
func TestARejectedInstallChangesNothing(t *testing.T) {
	_, ts, system := recordsServer(t)
	code, body := install(t, ts, "", `{at: demo, rules: [{name: fine, condition: {subject: {path: "demo.pr.*"}}, action: {patch: {seen: true}}}]}
---
{at: demo.sub, rules: [{name: nowhere, condition: {subject: {path: "demo.sub.*"}}, action: {spawn: {agent: {name: nobody}, prompt: work}}}]}
`)
	if code != http.StatusBadRequest || !strings.Contains(body, "nowhere") || !strings.Contains(body, "nothing was installed") {
		t.Fatalf("the install answered %d: %s; want 400 naming the rule and saying nothing was installed", code, body)
	}
	if got := headRules(t, system, "demo"); len(got) != 0 {
		t.Errorf("the head of demo after a rejected request: %v, want nothing", got)
	}
	if got := stageOf(t, system, "1"); got != "open" {
		t.Errorf("the subject is at %v", got)
	}
}

// A scope has no charter where rules run as records: every charter command about one is
// refused, and nothing of the scope's or the tree's is changed.
func TestACharterCommandAboutAScopeIsRefused(t *testing.T) {
	_, ts, system := recordsServer(t)
	const rule = `{name: r, condition: {subject: {path: "demo.pr.*", value: {a: todo}}}, action: {patch: {a: done}}}`
	if code, body := install(t, ts, "?at=demo", rule); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	before := system.(interface{ Rev() int64 }).Rev()
	const want = "scope s1: a scope has no charter on a server that runs rules as records"
	do := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(api.PrincipalHeader, ali)
		req.Header.Set("Content-Type", "application/tony")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, c := range [][3]string{
		{http.MethodPost, "/charter?scope=s1&at=demo", rule},
		{http.MethodPost, "/charter/check?scope=s1&at=demo", rule},
		{http.MethodGet, "/charter?scope=s1", ""},
		{http.MethodGet, "/charter/r?scope=s1&at=demo", ""},
		{http.MethodDelete, "/charter/r?scope=s1&at=demo", ""},
		{http.MethodDelete, "/charter?scope=s1&at=demo", ""},
	} {
		if code, body := do(c[0], c[1], c[2]); code != http.StatusBadRequest || !strings.Contains(body, want) {
			t.Errorf("%s %s answered %d: %s", c[0], c[1], code, body)
		}
	}
	if now := system.(interface{ Rev() int64 }).Rev(); now != before {
		t.Errorf("the store went from commit %d to %d", before, now)
	}
	if got := headRules(t, system, "demo"); len(got) != 1 {
		t.Errorf("the head of demo: %v, want the one rule", got)
	}
}

func remove(t *testing.T, as, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(api.PrincipalHeader, as)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// twoRules is a charter of two rules that match nothing standing: the tests that use it are
// about the charter commands, and two rules that keep matching one subject do not settle
// (TestTwoRulesThatKeepMatchingOneSubjectSettle).
const twoRules = `{at: demo, rules: [
  {name: one, condition: {subject: {path: "demo.pr.*", value: {a: todo}}}, action: {patch: {a: done}}},
  {name: two, condition: {subject: {path: "demo.pr.*", value: {b: todo}}}, action: {patch: {b: done}}}]}`

// A removal is a remove request: the rule leaves its charter's head and the other stays; a
// name the charter does not have is not found and asks nothing; and another's rule is not
// theirs to remove.
func TestARemovalIsARequestOnTheQueue(t *testing.T) {
	_, ts, system := recordsServer(t)
	if code, body := install(t, ts, "", twoRules); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	before, err := queue.Processed(system)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := remove(t, ali, ts.URL+"/charter/nosuch?at=demo"); code != http.StatusNotFound {
		t.Errorf("removing a name the charter does not have answered %d: %s", code, body)
	}
	if after, _ := queue.Processed(system); after != before {
		t.Errorf("a removal of nothing added a request: processed %d, was %d", after, before)
	}
	if code, body := remove(t, "mallory@example.com", ts.URL+"/charter/one?at=demo"); code != http.StatusForbidden {
		t.Errorf("another's removal answered %d: %s; want 403", code, body)
	}
	if got := headRules(t, system, "demo"); len(got) != 2 {
		t.Fatalf("the head of demo after the refusals: %v, want both rules", got)
	}
	if code, body := remove(t, ali, ts.URL+"/charter/one?at=demo"); code != http.StatusNoContent {
		t.Fatalf("the removal answered %d: %s", code, body)
	}
	if code, body := remove(t, ali, ts.URL+"/charter?path=demo.rules.two"); code != http.StatusNoContent {
		t.Fatalf("the removal by path answered %d: %s", code, body)
	}
	if got := headRules(t, system, "demo"); len(got) != 0 {
		t.Errorf("the head of demo after both removals: %v, want nothing", got)
	}
}

// An uninstall is an uninstall request: everything at the address leaves the heads; with
// charters under it, it needs recurse, and without it nothing changes; where nothing stands
// it is not found.
func TestAnUninstallIsARequestOnTheQueue(t *testing.T) {
	_, ts, system := recordsServer(t)
	if code, body := install(t, ts, "", twoRules+"\n---\n"+
		`{at: demo.sub, rules: [{name: under, condition: {subject: {path: "demo.sub.*"}}, action: {patch: {seen: true}}}]}`+"\n"); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	if code, body := remove(t, ali, ts.URL+"/charter?at=elsewhere"); code != http.StatusNotFound {
		t.Errorf("uninstalling where nothing stands answered %d: %s", code, body)
	}
	if code, body := remove(t, ali, ts.URL+"/charter?at=demo"); code != http.StatusBadRequest || !strings.Contains(body, "demo.sub") {
		t.Errorf("uninstalling over a charter, without recurse, answered %d: %s", code, body)
	}
	if code, body := remove(t, "mallory@example.com", ts.URL+"/charter?at=demo&recurse=true"); code != http.StatusForbidden {
		t.Errorf("another's uninstall answered %d: %s; want 403", code, body)
	}
	if len(headRules(t, system, "demo")) != 2 || len(headRules(t, system, "demo.sub")) != 1 {
		t.Fatalf("the heads after the refusals: demo %v, demo.sub %v", headRules(t, system, "demo"), headRules(t, system, "demo.sub"))
	}
	if code, body := remove(t, ali, ts.URL+"/charter?at=demo&recurse=true"); code != http.StatusNoContent {
		t.Fatalf("the uninstall answered %d: %s", code, body)
	}
	if len(headRules(t, system, "demo")) != 0 || len(headRules(t, system, "demo.sub")) != 0 {
		t.Errorf("the heads after the uninstall: demo %v, demo.sub %v; want nothing", headRules(t, system, "demo"), headRules(t, system, "demo.sub"))
	}
}

// An uninstall cancels what its rules have running: the task is cancelled on its runner by
// the reconciler, the rule's onCancelled is run, and the firing's record goes.
func TestAnUninstallCancelsItsRulesRunningTasks(t *testing.T) {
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
	if code, body := remove(t, ali, ts.URL+"/charter?at=demo"); code != http.StatusNoContent {
		t.Fatalf("the uninstall answered %d: %s", code, body)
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
}

// A charter written with its fields declares what it reads and nothing else of the file; one
// that says no reads declares that it reads nothing; and bare rules leave the declaration.
func TestWhatAQueuedCharterDeclares(t *testing.T) {
	_, ts, system := recordsServer(t)
	declared := func() string {
		t.Helper()
		heads, err := queue.Heads(system)
		if err != nil {
			t.Fatal(err)
		}
		d := heads["demo"].Declare
		if d == nil {
			return "<none>"
		}
		return strings.Join(strings.Fields(codecText(t, d)), " ")
	}
	rule := `{name: r, condition: {subject: {path: "demo.pr.*"}}, action: {patch: {seen: true}}}`
	for _, c := range []struct{ what, query, charter, want string }{
		{"bare rules, nothing declared before", "?at=demo", rule, "<none>"},
		{"a charter with reads", "", `{at: demo, reads: [other.place], rules: [` + rule + `]}`, "reads: - other.place"},
		{"bare rules after it", "?at=demo", rule, "reads: - other.place"},
		{"a charter that says no reads", "", `{at: demo, rules: [` + rule + `]}`, "{}"},
	} {
		if code, body := install(t, ts, c.query, c.charter); code != http.StatusCreated {
			t.Fatalf("%s: the install answered %d: %s", c.what, code, body)
		}
		if got := declared(); got != c.want {
			t.Errorf("%s: demo declares %q, want %q", c.what, got, c.want)
		}
	}
}

func codecText(t *testing.T, p entity.Payload) string {
	t.Helper()
	b, err := codec.Marshal(entity.AsData(p), codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The charter listing of a server that runs rules as records shows the queue's charters: each
// rule and level at its address, and what the charter declares it reads, beside what the
// server installed itself; a path reaches one rule; and a removed rule is no longer listed.
func TestTheListingShowsTheQueuesCharters(t *testing.T) {
	_, ts, _ := recordsServer(t)
	if code, body := install(t, ts, "", `{at: demo, reads: [other.place],
  strata: [{name: work, level: 10, match: [{path: demo}]}],
  rules: [
    {name: one, stratum: work, condition: {subject: {path: "demo.pr.*", value: {a: todo}}}, action: {patch: {a: done}}},
    {name: two, condition: {subject: {path: "demo.pr.*", value: {b: todo}}}, action: {patch: {b: done}}}]}
`); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	if code, body := install(t, ts, "", `{name: base, condition: {subject: {path: "demo.pr.*", value: {c: todo}}}, action: {patch: {c: done}}}`); code != http.StatusCreated {
		t.Fatalf("the baseline install answered %d: %s", code, body)
	}
	listing := func(query string) (int, map[string]any) {
		t.Helper()
		resp := getAs(t, ali, ts.URL+"/charter"+query)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		var out map[string]any
		if resp.StatusCode == http.StatusOK {
			if err := codec.Unmarshal(body, &out, codec.Tony); err != nil {
				t.Fatalf("the listing %q: %v", body, err)
			}
		}
		return resp.StatusCode, out
	}
	names := func(list any) string {
		var out []string
		l, _ := list.([]any)
		for _, e := range l {
			m, _ := e.(map[string]any)
			out = append(out, fmt.Sprint(m["name"]))
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	code, tree := listing("")
	if code != http.StatusOK {
		t.Fatalf("the listing answered %d", code)
	}
	// Baseline: the server's own rules, from the old engine, and the queue's `base` after them.
	if got := names(tree["rules"]); !strings.Contains(" "+got+" ", " base ") || len(strings.Fields(got)) < 2 {
		t.Errorf("baseline lists the rules %q; want base beside the server's own", got)
	}
	kids, _ := tree["children"].(map[string]any)
	demo, _ := kids["demo"].(map[string]any)
	if got := names(demo["rules"]); got != "one two" {
		t.Errorf("demo lists the rules %q, want one two", got)
	}
	if got := names(demo["strata"]); got != "work" {
		t.Errorf("demo lists the levels %q, want work", got)
	}
	if got := fmt.Sprint(demo["reads"]); got != "[other.place]" {
		t.Errorf("demo reads %s, want [other.place]", got)
	}
	if got := fmt.Sprint(demo["writes"]); got != "demo.*" {
		t.Errorf("demo writes %s, want demo.*", got)
	}
	if code, one := listing("?path=demo.rules.one"); code != http.StatusOK || fmt.Sprint(one["stratum"]) != "work" {
		t.Errorf("the path to one rule answered %d: %v", code, one)
	}
	// A rule that a suspension holds whole says so, and the others do not.
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:one", why: a test}`); code != http.StatusOK {
		t.Fatalf("the suspension answered %d: %s", code, body)
	}
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:two", subject: demo.pr.9, why: a test}`); code != http.StatusOK {
		t.Fatalf("the suspension about one subject answered %d: %s", code, body)
	}
	_, tree = listing("?at=demo")
	for _, e := range tree["rules"].([]any) {
		rule := e.(map[string]any)
		got, want := fmt.Sprint(rule["suspended"]), "<nil>"
		if rule["name"] == "one" {
			want = "[demo:one@*]"
		}
		if got != want {
			t.Errorf("the rule %v is listed as suspended by %s, want %s", rule["name"], got, want)
		}
	}
	if code, body := remove(t, ali, ts.URL+"/charter/two?at=demo"); code != http.StatusNoContent {
		t.Fatalf("the removal answered %d: %s", code, body)
	}
	_, tree = listing("?at=demo")
	if got := names(tree["rules"]); got != "one" {
		t.Errorf("after the removal demo lists the rules %q, want one", got)
	}
}

// Two rules that both still match a subject after acting on it settle: each fires about it
// when the other's write changed it, and no more. A firing marks its write on the subject
// whether or not the write changed anything, and no rule is woken by a mark
// (edge.onlyOwnBookkeeping). Were it, the two would wake each other for ever, the reconciler
// would never be caught up, and the queue would apply nothing, their own uninstall included:
// so the uninstall is asked here too.
func TestTwoRulesThatKeepMatchingOneSubjectSettle(t *testing.T) {
	serial(t) // it measures a pace, which the other tests running beside it would stretch
	srv, ts, system := recordsServer(t)
	if code, body := install(t, ts, "", `{at: demo, rules: [
  {name: one, condition: {subject: {path: "demo.pr.*"}}, action: {patch: {one: true}}},
  {name: two, condition: {subject: {path: "demo.pr.*"}}, action: {patch: {two: true}}}]}`); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	rev := func() int64 { return system.(interface{ Rev() int64 }).Rev() }
	eventually(t, "both rules to have written", func() bool {
		e, ok, err := system.Get(entity.RefAt("demo", "pr", "1"))
		return err == nil && ok && entity.Get(e.Payload, "one") != nil && entity.Get(e.Payload, "two") != nil
	})
	// Settled is three seconds with no commit and nobody writing. How long the last firing
	// takes to come is the machine's: two seconds were allowed for it, and on a busy one it
	// came after them, one run in six. Rules that wake each other for ever are never still,
	// and the wait ends.
	at := rev()
	for deadline := time.Now().Add(waitLong); ; {
		time.Sleep(3 * time.Second)
		now := rev()
		if now == at {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the store went from commit %d to %d in three seconds with nobody writing, %s on: the rules have not settled", at, now, waitLong)
		}
		at = now
	}
	if p := srv.firings.engine.Pace(); p.Steppable != 0 || p.Looked != at {
		t.Errorf("the reconciler's pace is %+v, want nothing to step and looked up to %d", p, at)
	}
	if recs, err := obligation.Records(system); err != nil || len(recs) != 0 {
		t.Errorf("%d firings stand (%v), want none", len(recs), err)
	}
	// A write that changes the subject wakes both again, once.
	if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
		Value: entity.Obj{"stage": "open", "more": true}.Payload()}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both rules to have written again", func() bool {
		e, ok, err := system.Get(entity.RefAt("demo", "pr", "1"))
		return err == nil && ok && entity.Get(e.Payload, "one") != nil && entity.Get(e.Payload, "two") != nil
	})
	if code, body := remove(t, ali, ts.URL+"/charter?at=demo"); code != http.StatusNoContent {
		t.Fatalf("the uninstall answered %d: %s", code, body)
	}
}

// Two rules that each change what the other reads go round for ever: nothing stops them but
// their being suspended or uninstalled. The queue does not wait for them to stop. An apply
// waits for the engine by how many firings it could step, which here is one or two, so an
// install is applied while they go round, and so is their uninstall, after which the store is
// still.
func TestRulesThatGoRoundForEverDoNotHoldTheQueue(t *testing.T) {
	serial(t) // it measures a pace, which the other tests running beside it would stretch
	srv, ts, system := recordsServer(t)
	// The cycle throttle would hold the two to its pace, a second; here they are let go round
	// as fast as they can, which is what would hold a queue that waited for them.
	srv.SetTripPace(time.Millisecond)
	if code, body := install(t, ts, "", `{at: demo, rules: [
  {name: ping, condition: {subject: {path: "demo.pr.*", value: {a: ping}}}, action: {patch: {a: pong}}},
  {name: pong, condition: {subject: {path: "demo.pr.*", value: {a: pong}}}, action: {patch: {a: ping}}}]}`); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	rev := func() int64 { return system.(interface{ Rev() int64 }).Rev() }
	if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
		Value: entity.Obj{"a": "ping"}.Payload()}); err != nil {
		t.Fatal(err)
	}
	// They go round: the store moves with nobody writing.
	time.Sleep(time.Second)
	at := rev()
	time.Sleep(2 * time.Second)
	if now := rev(); now < at+10 {
		t.Fatalf("the store went from commit %d to %d in two seconds: the two rules are not going round, and this test shows nothing", at, now)
	}
	// An install elsewhere is applied meanwhile, and they are still going round after it.
	began := time.Now()
	if code, body := install(t, ts, "", `{at: other, rules: [{name: x, condition: {subject: {path: "other.*", value: {a: todo}}}, action: {patch: {a: done}}}]}`); code != http.StatusCreated {
		t.Fatalf("an install while two rules go round answered %d: %s", code, body)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("an install while two rules go round took %s", took)
	}
	at = rev()
	time.Sleep(2 * time.Second)
	if now := rev(); now < at+10 {
		t.Fatalf("after the install the store went from commit %d to %d in two seconds: the two rules stopped", at, now)
	}
	// Their uninstall is applied, and stops them.
	if code, body := remove(t, ali, ts.URL+"/charter?at=demo"); code != http.StatusNoContent {
		t.Fatalf("the uninstall answered %d: %s", code, body)
	}
	// What stood is wound up, which takes a few commits and a moment; then nothing moves.
	still := false
	for i := 0; i < 10 && !still; i++ {
		at = rev()
		time.Sleep(3 * time.Second)
		still = rev() == at
	}
	if recs, err := obligation.Records(system); err != nil || len(recs) != 0 {
		t.Errorf("%d firings stand after the uninstall (%v), want none", len(recs), err)
	}
	if !still {
		t.Errorf("after the uninstall the store is still moving with nobody writing, at commit %d", rev())
	}
}

// Two rules that each write what the other matches are held to the cycle throttle's pace once
// their chain has run past the number of rules standing: a second where config sets none, one
// write for each. With the pace set to zero the firing that trips does not run, and the store
// comes to rest.
func TestRulesThatGoRoundAreHeldToThePace(t *testing.T) {
	serial(t) // it measures a pace, which the other tests running beside it would stretch
	srv, ts, system := recordsServer(t)
	if code, body := install(t, ts, "", `{at: demo, rules: [
  {name: ping, condition: {subject: {path: "demo.pr.*", value: {a: ping}}}, action: {patch: {a: pong}}},
  {name: pong, condition: {subject: {path: "demo.pr.*", value: {a: pong}}}, action: {patch: {a: ping}}}]}`); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	one := entity.RefAt("demo", "pr", "1")
	if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: one.At(), Value: entity.Obj{"a": "ping"}.Payload()}); err != nil {
		t.Fatal(err)
	}
	a := func() string {
		e, _, err := system.Get(one)
		if err != nil {
			t.Fatal(err)
		}
		return entity.Str(e.Payload, "a")
	}
	// flips is how often the subject changed hands in a while.
	flips := func(d time.Duration) (n int) {
		was := a()
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if now := a(); now != was {
				was, n = now, n+1
			}
		}
		return n
	}
	eventually(t, "the chain tripping", func() bool { return srv.firings.chains.Tracker.TripCount() > 0 })
	// The pace is the least time between two writes of a tripped chain, so it bounds the
	// writes from above; from below what bounds them is how long a firing takes, which is
	// not the throttle's. Each bound here is one the other pace cannot meet.
	if got := flips(5 * time.Second); got < 3 || got > 6 {
		t.Errorf("in five seconds at the default pace of a second the subject changed hands %d times, want 3 to 6", got)
	}
	srv.SetTripPace(200 * time.Millisecond)
	flips(1200 * time.Millisecond) // the firing that waits a second goes; those after it wait a fifth
	if got := flips(3 * time.Second); got < 5 || got > 16 {
		t.Errorf("in three seconds at a pace of a fifth of a second the subject changed hands %d times, want 5 to 16", got)
	}
	srv.SetTripPace(0)
	rev := func() int64 { return system.(interface{ Rev() int64 }).Rev() }
	still := false
	for i := 0; i < 10 && !still; i++ {
		at := rev()
		time.Sleep(time.Second)
		still = rev() == at
	}
	if !still {
		t.Errorf("with the pace at zero the store is still moving, at commit %d", rev())
	}
	if recs, err := obligation.Records(system); err != nil || len(recs) != 0 {
		t.Errorf("%d firings stand with the pace at zero (%v), want none", len(recs), err)
	}
}

// A pruning install over HTTP uninstalls the charter it leaves out and cancels that charter's
// rule revisions, as an uninstall's are; a rule it takes off the charter it names is removed
// and not cancelled.
func TestAPruningInstallCancelsTheCharterItLeavesOut(t *testing.T) {
	_, ts, system := recordsServer(t)
	rule := func(name, at string) string {
		return `{name: ` + name + `, condition: {subject: {path: "` + at + `.pr.*", value: {stage: open}}}, action: {patch: {stage: seen}}}`
	}
	for _, file := range []string{
		`{at: demo, reads: [demo], rules: [` + rule("keep", "demo") + `, ` + rule("drop", "demo") + `]}`,
		`{at: demo.sub, reads: [demo.sub], rules: [` + rule("under", "demo.sub") + `]}`,
	} {
		if code, body := install(t, ts, "", file); code != http.StatusCreated {
			t.Fatalf("install = %d %s", code, body)
		}
	}
	keep, drop, under := headRules(t, system, "demo")["keep"], headRules(t, system, "demo")["drop"], headRules(t, system, "demo.sub")["under"]
	if keep == 0 || drop == 0 || under == 0 {
		t.Fatalf("before the prune: keep@%d drop@%d under@%d, want all standing", keep, drop, under)
	}
	if code, body := install(t, ts, "?prune=demo", `{at: demo, reads: [demo], rules: [`+rule("keep", "demo")+`]}`); code != http.StatusCreated {
		t.Fatalf("the pruning install = %d %s", code, body)
	}
	if got := headRules(t, system, "demo"); len(got) != 1 || got["keep"] != keep {
		t.Errorf("after the prune demo's rules are %v, want keep@%d alone", got, keep)
	}
	if got := headRules(t, system, "demo.sub"); len(got) != 0 {
		t.Errorf("after the prune demo.sub's rules are %v, want none", got)
	}
	for rev, want := range map[queue.Rev]bool{
		{At: "demo.sub", Rule: "under", N: under}: true,
		{At: "demo", Rule: "drop", N: drop}:       false,
		{At: "demo", Rule: "keep", N: keep}:       false,
	} {
		if gone, err := queue.Cancelled(system, rev); err != nil || gone != want {
			t.Errorf("%s is cancelled = %v (%v), want %v", rev, gone, err, want)
		}
	}
}
