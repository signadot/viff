package viffd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func addScopedRule(t *testing.T, ts *httptest.Server, scope, doc string) {
	t.Helper()
	resp, err := httpPost(ts.URL+"/charter?scope="+scope, "application/tony", strings.NewReader(doc))
	if err != nil {
		t.Fatalf("scoped trigger add: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("scoped trigger add = %s", resp.Status)
	}
}
