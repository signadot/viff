package viffd

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"

	"go.viff.dev/viff/pkg/entity/entitytest"
)

// The engine removes a rule through its own store, which is the system's. So whether the
// REQUESTER may is asked by the engine, before anything is touched: asked nowhere, a stranger
// deletes anybody's rule — the base charter's included — and its owner record with it, and the
// name is theirs to install; asked only of the write that puts a replacement down, a refused
// POST has already removed the rule it is refused over.

func deleteAs(t *testing.T, as, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Viff-Principal", as)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

const alicesRule = `{name: alices, condition: {subject: {path: "demo.al.*", value: {stage: open}}}, action: {patch: {stage: seen}}}`

// A source's removal stops its reflector, and the write that removes the registration comes
// last — so checked only there, a stranger's DELETE is refused with the reflector already
// stopped: installed, not running, its hints answered 503. It is asked first, and answers 403.
func TestAStrangersRemovalLeavesASourceRunning(t *testing.T) {
	requireGit(t)
	srv := testServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	dir := repoWithCommit(t)
	if resp := postTony(t, ts.URL+"/iods", map[string]any{
		"root": "git", "name": "local", "dir": dir,
	}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("install = %s: %s", resp.Status, bodyOf(t, resp))
	}
	t.Cleanup(srv.stopAllIOs)
	running := func() bool {
		srv.srcMu.Lock()
		defer srv.srcMu.Unlock()
		return len(srv.ioRuns) == 1
	}
	if !running() {
		t.Fatal("the fixture is wrong: the source is not running")
	}
	for _, q := range []string{"?keep=true", "?forget=true"} {
		resp := deleteAs(t, "mallory@example.com", ts.URL+"/iods/local"+q)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("mallory's DELETE%s: %s, want 403", q, resp.Status)
		}
		if !running() {
			t.Fatalf("mallory's refused DELETE%s stopped the reflector", q)
		}
	}
}

// A schedule's timer is this process's and its record is its installer's, so the record goes
// first: a stranger's removal is refused with the schedule still ticking — the base charter's
// own included, which is the calendar every rule reads.
func TestAStrangersRemovalLeavesAScheduleTicking(t *testing.T) {
	srv := serverWith(t, runnerdtest.Scripted, entitytest.Store(t))
	srv.Zone = time.UTC
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	if resp := installAs(t, "alice@example.com", ts.URL, `[{name: hourly-mine, every: 1h}]`); resp.StatusCode != http.StatusCreated {
		t.Fatalf("install: %s", resp.Status)
	}
	armed := func(id string) bool {
		srv.clocks.mu.Lock()
		defer srv.clocks.mu.Unlock()
		return srv.clocks.timers[id] != nil
	}
	for _, id := range []string{"hourly-mine", "minutely"} {
		if !armed(id) {
			t.Fatalf("the fixture is wrong: %s is not armed", id)
		}
		resp := deleteAs(t, "mallory@example.com", ts.URL+"/charter/"+id)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("mallory's DELETE /charter/%s: %s, want 403", id, resp.Status)
		}
		if !armed(id) {
			t.Errorf("mallory's refused removal stopped %s", id)
		}
	}
	resp := deleteAs(t, "alice@example.com", ts.URL+"/charter/hourly-mine")
	if body := bodyOf(t, resp); resp.StatusCode != http.StatusNoContent || armed("hourly-mine") {
		t.Errorf("alice removing her own schedule: %s, still armed %v: %s", resp.Status, armed("hourly-mine"), body)
	}
}
