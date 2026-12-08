package viffd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/launch"
)

// A CALLER DOES NOT CHOOSE AN ID. An id names one run, and the questions it asks are named by it
// (`<id>~2`), so a run under an id that stood before would ask at the earlier run's questions and
// rejoin their answers (signadot/viff#22). A body that says `id` is refused as a key the request
// does not have, however good the id, and nothing is started.
func TestASpawnMayNotChooseItsID(t *testing.T) {
	srv := askingServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	for _, id := range []string{"mine", "a~b", "a/b"} {
		resp := postTony(t, ts.URL+"/tasks", map[string]any{"id": id, "spawn": map[string]any{"script": "true"}})
		if body := readBody(t, resp); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, `unknown field "id"`) {
			t.Fatalf("a spawn saying id %q = %s: %s, want 400 for the key", id, resp.Status, body)
		}
	}
	if left := taskRecords(t, srv); len(left) != 0 {
		t.Fatalf("a spawn that chose its id left a task record: %v", left)
	}
}

// A name is a LABEL: the runtime derives the address from it, so it is readable, unique, and
// cannot be malformed however it was typed.
func TestANameBecomesASafeUniqueID(t *testing.T) {
	srv := askingServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ids := map[string]bool{}
	for range 2 {
		resp := postTony(t, ts.URL+"/tasks", api.Spawn{Name: "re~view me", Spawn: launch.Spec{Script: "true"}})
		sp := spawned(t, resp)
		if strings.ContainsAny(sp.ID, "~/ ") {
			t.Fatalf("a derived id kept a character the id space cannot carry: %q", sp.ID)
		}
		if !strings.HasPrefix(sp.ID, "re_view_me-") {
			t.Fatalf("the derived id does not read as its label: %q", sp.ID)
		}
		if ids[sp.ID] {
			t.Fatalf("two runs with one name got one id: %q", sp.ID)
		}
		ids[sp.ID] = true
	}
	// And with no name at all, the id it always minted.
	resp := postTony(t, ts.URL+"/tasks", api.Spawn{Spawn: launch.Spec{Script: "true"}})
	sp := spawned(t, resp)
	if !strings.HasPrefix(sp.ID, "run-") {
		t.Fatalf("an unnamed run is %q, want run-…", sp.ID)
	}
}

func spawned(t *testing.T, resp *http.Response) api.Spawned {
	t.Helper()
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var sp api.Spawned
	if err := codec.Unmarshal(raw, &sp, codec.Tony); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}
	return sp
}
