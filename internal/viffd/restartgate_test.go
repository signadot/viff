package viffd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/condition"
	"go.viff.dev/viff/internal/trigger/gate"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// docket reads `viff gate` off a server.
func docket(t *testing.T, srv *Server) []map[string]any {
	t.Helper()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/asks?all=true")
	if err != nil {
		t.Fatalf("get the docket: %v", err)
	}
	defer resp.Body.Close()
	var gates []map[string]any
	decodeResp(t, resp, &gates)
	return gates
}

// A firing's question is a different case from a task's, and the one easy to miss: the
// thing waiting on the answer was a goroutine in the viff instance, so a restart ends it whatever the
// store still says. Left pending, the docket would list a question whose answer nothing could
// receive — and answering it returns 404, because the registry that held it is empty.
//
// It comes back by being ASKED AGAIN. The rule is reinstalled, replays over what already
// matches, and poses the same question under the same id — which is what a deterministic gate
// id buys and what makes settling the stale one safe.
func TestARestartReposesAFiringsQuestion(t *testing.T) {
	addr := entitytest.Addr(t)
	rule := rules.Trigger{
		Name:      "guard",
		Condition: condition.Condition{Subject: matchAt("demo.pr.*", map[string]any{"stage": "open"})},
		Gates:     []gate.Gate{{Name: "approval", Mode: "ask"}},
		Action:    action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
	}

	first := serverWith(t, runnerdtest.Scripted, entitytest.StoreAt(t, addr))
	ctx, stop := context.WithCancel(t.Context())
	first.Start(ctx)
	queueRule(t, first, rule)
	// Walter's pr, so walter answers its gate: one naming nobody is answered by whoever may write
	// what it is about.
	owns(t, first, "user:walter@example.com", nil, entity.RefAt("demo", "pr", "1"))
	entitytest.Set(t, first.Store, entity.RefAt("demo", "pr", "1"),
		entity.Obj{"stage": "open"}.Payload())
	var posed string
	for range 400 {
		if g := docket(t, first); len(g) == 1 {
			posed, _ = g[0]["id"].(string)
			break
		}
	}
	if posed == "" {
		t.Fatal("the rule never posed its gate")
	}
	stop() // the viff instance goes down, and the firing waiting on that answer goes with it

	second := serverWith(t, runnerdtest.Scripted, entitytest.StoreAt(t, addr))
	second.Start(t.Context())

	// Same id, and answerable: the replay re-posed it, so the record the reconcile settled
	// is pending again with something actually waiting on it this time.
	var back bool
	for range 400 {
		for _, g := range docket(t, second) {
			if g["id"] == posed {
				back = true
			}
		}
		if back {
			break
		}
	}
	if !back {
		t.Fatalf("the question did not come back under its own id (%s); docket = %v", posed, docket(t, second))
	}

	ops := httptest.NewServer(second.Handler())
	defer ops.Close()
	resp := postTony(t, ops.URL+answerPath(posed), api.Resolve{Choice: "proceed", By: "user:walter@example.com"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("answering the re-posed question = %s, want 204 — it is listed but nothing is waiting", resp.Status)
	}
}
