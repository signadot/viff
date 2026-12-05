package viffd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"

	"go.viff.dev/viff/pkg/entity/entitytest"
)

// The scope overlay is honored end-to-end through the HTTP surface, and
// POST /scope/delete tears it down — the teardown path a client drives.
func TestScopeOverHTTP(t *testing.T) {
	srv := serverWith(t, runnerdtest.Scripted, entitytest.Store(t))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	put := func(scope, ref, stage string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"at": ref, "payload": map[string]any{"stage": stage}})
		u := ts.URL + "/entity"
		if scope != "" {
			u += "?scope=" + scope
		}
		resp, err := httpPost(u, "application/json", strings.NewReader(string(body)))
		if err != nil {
			t.Fatalf("put: %v", err)
		}
		resp.Body.Close()
	}
	stageOf := func(scope, ref string) (string, bool) {
		t.Helper()
		q := url.Values{"at": {ref}}
		if scope != "" {
			q.Set("scope", scope)
		}
		resp, err := http.Get(ts.URL + "/entity?" + q.Encode())
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return "", false
		}
		var out struct {
			Payload map[string]any `tony:"field=payload"`
		}
		decodeResp(t, resp, &out)
		s, _ := out.Payload["stage"].(string)
		return s, true
	}

	put("", "demo.pr.1", "open") // baseline

	// Scope reads baseline through, then its write is isolated.
	if s, _ := stageOf("me", "demo.pr.1"); s != "open" {
		t.Fatalf("scope did not read baseline through: %q", s)
	}
	put("me", "demo.pr.1", "scoped")
	if s, _ := stageOf("me", "demo.pr.1"); s != "scoped" {
		t.Fatalf("scope write not visible in scope: %q", s)
	}
	if s, _ := stageOf("", "demo.pr.1"); s != "open" {
		t.Fatalf("scope write leaked into baseline: %q", s)
	}

	// Teardown drops the overlay.
	resp, err := httpPost(ts.URL+"/scope/delete?scope=me", "application/json", nil)
	if err != nil {
		t.Fatalf("scope delete: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("scope delete status = %d, want 204", resp.StatusCode)
	}
	if s, _ := stageOf("me", "demo.pr.1"); s != "open" {
		t.Fatalf("after delete, overlay survived: %q", s)
	}
}
