package viffd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/stock"
	"go.viff.dev/viff/pkg/task"
)

// A HAND RUN IS CHECKED AS THE RUNNER WILL CHECK IT, at the prompt: a run with nothing to do, a
// script given a prompt or an agent, is a 400 with the reason, and leaves no record of a task.
func TestAHandRunIsCheckedAsTheRunnerWillCheckIt(t *testing.T) {
	srv := testServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	for _, c := range []struct {
		what  string
		spawn map[string]any
		want  string
	}{
		{"nothing to do", map[string]any{"id": "bare"}, "a `prompt`, for an agent, or a `script`"},
		{"a script given a prompt", map[string]any{"id": "both", "spawn": map[string]any{"script": "true", "prompt": "go"}}, "exclude each other"},
		{"a script given an agent", map[string]any{"id": "agented", "spawn": map[string]any{"script": "true", "agent": map[string]any{"name": "viff"}}}, "a script takes no `agent`"},
		// Written by hand, it is read as strictly as a charter's spawn and binds nothing.
		{"a key the spawn does not have", map[string]any{"id": "doer", "spawn": map[string]any{"prompt": "go", "doer": map[string]any{"agent": "viff"}}}, `unknown field "doer"`},
		{"a key the request does not have", map[string]any{"id": "flat", "prompt": "go"}, `unknown field "prompt"`},
		{"an expression where a firing binds one", map[string]any{"id": "dollar", "spawn": map[string]any{"prompt": "review it", "subject": "$[subject.ref]"}}, "spawn.subject: an expression is bound when a rule fires"},
		{"what only a firing sets", map[string]any{"id": "chained", "spawn": map[string]any{"script": "true", "chain": "review"}}, "spawn.chain: a firing's"},
		{"rows of no shape", map[string]any{"id": "rowless", "spawn": map[string]any{"script": "true", "autonomy": []map[string]any{{"then": "sometimes"}}}}, "spawn.autonomy[0]: "},
	} {
		t.Run(c.what, func(t *testing.T) {
			resp := postTony(t, ts.URL+"/tasks", c.spawn)
			if body := readBody(t, resp); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, c.want) {
				t.Fatalf("spawn = %s: %s, want 400 saying %q", resp.Status, body, c.want)
			}
			if _, ok, _ := srv.Store.Get(entity.ViffRef("task", "instance", c.spawn["id"].(string))); ok {
				t.Fatal("a refused run left a task record")
			}
		})
	}
}

// A FIRING REFUSED BEFORE ITS LAUNCH IS GIVEN NO CREDENTIAL. The launch as bound is checked
// against what the runners offer before anything is minted for it, so a refused spawn's record
// says why and holds no token, and none went out.
func TestAFiringRefusedBeforeItsLaunchIsGivenNoCredential(t *testing.T) {
	srv, ts, idp := credentialServer(t)
	ana := idp.Token(authClient, "sub-ana", person("ana@example.com"))
	if code, out := bearer(t, http.MethodPost, ts.URL+"/charter", ana, "",
		deployRule(`[{name: ok, mode: auto}]`, `agent: {name: codex}, prompt: go, credential: {audience: `+credAudience+`}`)); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, out)
	}
	// This viff instance's own runner describes itself after the install, and offers no codex.
	describeLocal(t, srv, offering())
	if code, out := bearer(t, http.MethodPost, ts.URL+"/entity", ana, "", func() string {
		b, _ := codec.Marshal(api.PutEntity{At: "demo.pr.1", Payload: entity.Obj{"stage": "ready"}.Payload()}, codec.Tony)
		return string(b)
	}()); code/100 != 2 {
		t.Fatalf("put = %d %s", code, out)
	}
	rec := ruleTask(t, srv, `demo.pr."1"`)
	if rec["status"] != string(task.Failed) || !strings.Contains(entity.Str(entity.Obj(rec).Payload(), "err"), "no runner offers the agent codex") {
		t.Fatalf("the task = %v, want it failed for the offer", rec)
	}
	if rec["credential"] != nil {
		t.Fatalf("a refused spawn holds a credential: %v", rec["credential"])
	}
}

// A CHARTER'S NETWORK REACHES ITS FIRING. The spawn is checked as written at install and as bound
// at each firing, so a `with` fact the binding drops passes the first and fails the second: on
// `viff up`, whose runner builds only the open network, the firing would launch with none.
func TestACharterFiresWithItsNetwork(t *testing.T) {
	srv := testServer(t)
	describeLocal(t, srv, stock.Open().Describe([]string{runner.NetworkOpen}))
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	installCharter(t, ts, "", `[{name: r, condition: {subject: {path: "demo.pr.*", value: {stage: ready}}},
	  action: {patch: {stage: done}, spawn: {script: "echo hi", environment: {systems: {network: {mode: open}}}, autonomy: [{then: allow}]}}}]`)
	if resp := postTony(t, ts.URL+"/entity", api.PutEntity{At: "demo.pr.1", Payload: entity.Obj{"stage": "ready"}.Payload()}); resp.StatusCode/100 != 2 {
		t.Fatalf("put = %s: %s", resp.Status, readBody(t, resp))
	} else {
		resp.Body.Close()
	}
	if rec := ruleTask(t, srv, `demo.pr."1"`); rec["status"] != string(task.Done) {
		t.Fatalf("the firing's task = %v, want it done with the network its charter gave it", rec)
	}
}

// AN ID NAMES ONE RUN. A hand run under an id that stands, even the caller's own, is refused, so
// the questions a run asks (`<id>~2`) are that run's and no other's (signadot/viff#22); a `name`
// is minted a new id each time, so two runs of one name are two tasks.
func TestAHandRunUnderAnIdThatStandsIsRefused(t *testing.T) {
	srv := testServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	spawn := func(body map[string]any) (int, string) {
		t.Helper()
		resp := postTony(t, ts.URL+"/tasks", body)
		return resp.StatusCode, readBody(t, resp)
	}
	once := map[string]any{"id": "once", "spawn": map[string]any{"script": "true"}}
	if code, body := spawn(once); code != http.StatusOK {
		t.Fatalf("the first run = %d %s", code, body)
	}
	waitTerminal(t, srv.Store, "once")
	first, ok, err := srv.Store.Get(entity.ViffRef("task", "instance", "once"))
	if err != nil || !ok {
		t.Fatalf("the first run left no record: %v", err)
	}
	if code, body := spawn(once); code != http.StatusConflict || !strings.Contains(body, `task id "once" stands`) {
		t.Fatalf("a second run under the id = %d %s, want 409 saying it stands", code, body)
	}
	if again, _, _ := srv.Store.Get(entity.ViffRef("task", "instance", "once")); entity.Str(again.Payload, "startedAt") != entity.Str(first.Payload, "startedAt") {
		t.Fatalf("the refused run wrote over the first run's record: %v", entity.ToObj(again.Payload))
	}
	named := map[string]any{"name": "twice", "spawn": map[string]any{"script": "true"}}
	_, a := spawn(named)
	_, b := spawn(named)
	if a == b || !strings.Contains(a, "twice-") || !strings.Contains(b, "twice-") {
		t.Fatalf("two runs of one name = %q and %q, want two ids", a, b)
	}
}
