package viffd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// spawnFor starts a run named name about a subject, and answers the id it was minted.
func spawnFor(t *testing.T, ts *httptest.Server, name, subject string) string {
	t.Helper()
	resp := postTony(t, ts.URL+"/tasks", map[string]any{"name": name, "spawn": map[string]any{"script": "true", "subject": subject}})
	// Loudly: a test whose run never started fails three assertions later as a timeout.
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("spawn %s: %s: %s", name, resp.Status, strings.TrimSpace(string(raw)))
	}
	return spawned(t, resp).ID
}

func pr(t *testing.T, srv *Server, id, area string) entity.Ref {
	t.Helper()
	ref := entity.RefAt("change", "pr", id)
	entitytest.Set(t, srv.Store, ref, entity.Obj{"area": area}.Payload())
	return ref
}

func addRule(t *testing.T, ts *httptest.Server, doc string) {
	t.Helper()
	resp, err := httpPost(ts.URL+"/charter", "application/tony", strings.NewReader(doc))
	if err != nil {
		t.Fatalf("trigger add: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("trigger add = %s", resp.Status)
	}
}
