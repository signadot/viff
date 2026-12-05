package viffd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/entity"
)

// Scopes were removed. A request that still names one is refused and writes nothing: answered
// as if it named none, what its sender meant to keep apart would land in the shared store.
func TestARequestThatNamesAScopeIsRefused(t *testing.T) {
	srv := testServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp := postTony(t, ts.URL+"/entity?scope=me", map[string]any{"at": "demo.x.1", "value": map[string]any{"k": "v"}})
	if body := readBody(t, resp); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "scopes were removed") {
		t.Fatalf("a write naming a scope = %s: %s", resp.Status, body)
	}
	if _, ok, err := srv.Store.Get(entity.RefAt("demo", "x", "1")); err != nil || ok {
		t.Errorf("the refused write landed (found=%v, err=%v)", ok, err)
	}
	get, err := http.Get(ts.URL + "/status?scope=me")
	if err != nil {
		t.Fatal(err)
	}
	if body := readBody(t, get); get.StatusCode != http.StatusBadRequest {
		t.Errorf("a read naming a scope = %s: %s", get.Status, body)
	}
}
