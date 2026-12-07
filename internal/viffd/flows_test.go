package viffd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/task"
)

// idleHandle is a task that is running and does nothing: the engine holds a flow open around
// it until its record ends, which is what makes "there is live work about this subject" a state
// a test can stand in rather than race against. It counts each control verb it is sent, so a
// test can say WHICH task a steer reached rather than only how many.
type idleHandle struct {
	ch    chan task.Event
	mu    sync.Mutex
	verbs map[string]int
}

func newIdleHandle(t *testing.T) *idleHandle {
	h := &idleHandle{ch: make(chan task.Event), verbs: map[string]int{}}
	t.Cleanup(func() { close(h.ch) })
	return h
}

func (h *idleHandle) got(verb string) error {
	h.mu.Lock()
	h.verbs[verb]++
	h.mu.Unlock()
	return nil
}

// count is how many times the handle was sent verb.
func (h *idleHandle) count(verb string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.verbs[verb]
}

func (h *idleHandle) Subscribe() (<-chan task.Event, func())           { return h.ch, func() {} }
func (h *idleHandle) SubscribeSince(int64) (<-chan task.Event, func()) { return h.ch, func() {} }
func (h *idleHandle) Pause(string) error                               { return h.got("pause") }
func (h *idleHandle) Resume(string) error                              { return h.got("resume") }
func (h *idleHandle) Cancel(string, string) error                      { return h.got("cancel") }
func (h *idleHandle) Steer(string, string, string) error               { return h.got("say") }
func (h *idleHandle) SetAutonomy(task.Autonomy, string) error          { return h.got("policy") }
func (h *idleHandle) Result() string                                   { return "" }
func (h *idleHandle) Err() string                                      { return "" }
func (*idleHandle) Refused() map[string]int                            { return nil }
func (*idleHandle) Agent() (string, map[string]string)                 { return "", nil }

// flowRows lists the rows `GET /flows` answers, narrowed by a selection.
func flowRows(t *testing.T, ts *httptest.Server, sel api.FlowSelect) []api.FlowRow {
	t.Helper()
	q := url.Values{}
	for k, v := range map[string]string{"task": sel.Task, "charter": sel.Charter, "subject": sel.Subject} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if sel.Recursive {
		q.Set("recursive", "true")
	}
	resp, err := http.Get(ts.URL + "/flows?" + q.Encode())
	if err != nil {
		t.Fatalf("flows: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("flows %s = %s %s", q.Encode(), resp.Status, readBody(t, resp))
	}
	var out []api.FlowRow
	decodeResp(t, resp, &out)
	return out
}

// taskIDs is the live tasks among rows, in order.
func taskIDs(rows []api.FlowRow) []string {
	var out []string
	for _, row := range rows {
		if row.Kind == api.FlowRowTask {
			out = append(out, row.Task)
		}
	}
	return out
}

// flowAct posts a flow verb as a principal, and hands back the status and the body's text.
func flowAct(t *testing.T, ts *httptest.Server, verb, as string, sel api.FlowSelect) (int, string) {
	t.Helper()
	u := ts.URL + "/flow/" + verb
	doc, err := codec.Marshal(sel, codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	if as == "" {
		as = tester // a steer is somebody's; a caller that does not care who is the tester
	}
	resp := postAs(t, as, u, "application/tony", string(doc))
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(raw))
}

// steered decodes a say's or a cancel's answer.
func steered(t *testing.T, msg string) api.Steered {
	t.Helper()
	var out api.Steered
	if err := codec.Unmarshal([]byte(msg), &out, codec.Tony); err != nil {
		t.Fatalf("decoding %s: %v", msg, err)
	}
	return out
}

// A task somebody runs by hand is a flow, as a rule's is: `task run --subject demo.pr.1` is
// listed by `viff flow` and held by `flow suspend --task`. One about no subject is the flow of its own id.
func TestAHandSpawnedTaskIsAFlow(t *testing.T) {
	srv := askingServer(t) // each run blocks on its first action, so it is live while this looks
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	run := func(name, subject string) string {
		t.Helper()
		url := ts.URL + "/tasks"
		spec := map[string]any{"script": "true", "environment": stepEnv, "autonomy": stepAsks}
		if subject != "" {
			spec["subject"] = subject
		}
		body := map[string]any{"name": name, "spawn": spec}
		resp := postTony(t, url, body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("task run %s: %s %s", name, resp.Status, readBody(t, resp))
		}
		return spawned(t, resp).ID
	}
	hold := func(id string) []string {
		t.Helper()
		code, msg := flowAct(t, ts, "suspend", tester, api.FlowSelect{Task: id})
		if code != http.StatusOK {
			t.Fatalf("flow suspend --task %s = %d %s", id, code, msg)
		}
		var row api.FlowRow
		if err := codec.Unmarshal([]byte(msg), &row, codec.Tony); err != nil {
			t.Fatal(err)
		}
		return row.HeldBy
	}

	base := run("base-run", "demo.pr.1")
	loose := run("loose-run", "")

	subjects := func(rows []api.FlowRow) string {
		var out []string
		for _, row := range rows {
			out = append(out, row.Task+"@"+row.Subject)
		}
		return strings.Join(out, ",")
	}
	if got, want := subjects(flowRows(t, ts, api.FlowSelect{})), base+"@demo.pr.1,"+loose+"@"+loose; got != want {
		t.Fatalf("flows = %v, want the subject run by hand and the subjectless run as its own id", got)
	}
	for _, id := range []string{base, loose} {
		if by := hold(id); len(by) != 1 || by[0] != "operator" {
			t.Fatalf("flow suspend --task %s is held by %v, want the operator", id, by)
		}
	}
}

// spawnTask posts a task run named name, and answers the id it was minted.
func spawnTask(t *testing.T, ts *httptest.Server, name string) string {
	t.Helper()
	resp := postTony(t, ts.URL+"/tasks", map[string]any{"name": name, "spawn": map[string]any{"script": "true", "environment": stepEnv, "autonomy": stepAsks}})
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("spawn %s: %s: %s", name, resp.Status, strings.TrimSpace(string(raw)))
	}
	return spawned(t, resp).ID
}

// control posts a control write — a task verb or a gate answer — as the tester, and hands back
// the status and the body's text.
func control(t *testing.T, ts *httptest.Server, path string, body any) (int, string) {
	t.Helper()
	resp := postTony(t, ts.URL+path, body)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(raw))
}
