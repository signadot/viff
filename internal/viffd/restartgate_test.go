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
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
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

// A question whose task did not survive must leave the docket. The task is orphaned by
// reconcile — its in-process runtime died with the previous viff — and a question nobody can
// answer, listed as though somebody could, is worse than no listing: it asks a person to
// decide something that will never be read.
func TestARestartTakesADeadTasksQuestionWithIt(t *testing.T) {
	srv := testServer(t)
	entitytest.Set(t, srv.Store, mirror.Ref("run-1"), entity.Obj{
		"status": string(task.Running), "runner": "local",
	}.Payload())
	mirror.PostQuestion(srv.Store, task.Pending{
		Question: task.GateQuestion{ID: "run-1~d1", Origin: "run-1", Gate: "write"},
		Tool:     "write_file",
	}, "run-1")

	reconcile(t, srv)

	if got := docket(t, srv); len(got) != 0 {
		t.Fatalf("the docket kept a dead task's question: %v", got)
	}
	// The record stays, settled rather than deleted: what was asked and why it was never
	// answered is the trail, and an entry that vanishes is one nobody can account for.
	e, ok, _ := srv.Store.Get(mirror.QuestionRef("run-1~d1"))
	if !ok {
		t.Fatal("the question was deleted rather than settled")
	}
	if got := entity.ToObj(e.Payload); got["status"] != mirror.QuestionOrphaned {
		t.Fatalf("status = %v, want orphaned: %+v", got["status"], got)
	}
}

// A question follows its task's fate rather than being judged on its own — including where
// that fate is a BELIEF. The runner client's Attach returns a handle with no reachability
// check, so a remote-hosted task is re-adopted whether or not the remote is still there,
// and it stays `running` on that belief; its question stays pending on the same belief.
//
// The optimism is pre-existing (see TestReconcileKeepsClaimsForResumedRuns, where the run
// claim follows the same rule). What this pins is that the question does not diverge from it:
// a docket that orphaned questions the reconcile believed alive would drop answerable ones,
// and one that kept questions the reconcile orphaned would list unanswerable ones. Either way
// the docket and the fleet would be telling the operator two different things.
func TestAQuestionFollowsItsTasksFate(t *testing.T) {
	srv := testServer(t)
	entitytest.Set(t, srv.Store, mirror.Ref("remote-1"), entity.Obj{
		"status": string(task.Running),
		"runner": "http://elsewhere.invalid", // remote → re-attached, believed alive
	}.Payload())
	mirror.PostQuestion(srv.Store, task.Pending{
		Question: task.GateQuestion{ID: "remote-1~d1", Origin: "remote-1", Gate: "write"},
	}, "remote-1")

	reconcile(t, srv)

	e, _, _ := srv.Store.Get(mirror.QuestionRef("remote-1~d1"))
	if got := entity.ToObj(e.Payload); got["status"] != mirror.QuestionPending {
		t.Fatalf("status = %v, want still pending — the task was believed alive: %+v",
			got["status"], got)
	}
}

// The firing case, deterministically: a question no task raised is orphaned by a restart,
// whatever the store still says about it. The round trip below then shows it coming back —
// but only this pins that it went away, since a docket that never settled anything would pass
// that test by never having emptied.
func TestARestartOrphansAFiringsQuestion(t *testing.T) {
	srv := testServer(t)
	mirror.PostQuestion(srv.Store, task.Pending{
		Question: task.GateQuestion{ID: "mirror.trigger.guard.approval~1", Origin: "guard", Gate: "approval"},
	}, "") // no task: a firing posed it, before anything spawned

	reconcile(t, srv)

	e, _, _ := srv.Store.Get(mirror.QuestionRef("mirror.trigger.guard.approval~1"))
	got := entity.ToObj(e.Payload)
	if got["status"] != mirror.QuestionOrphaned {
		t.Fatalf("status = %v, want orphaned — the firing that waited on it died with us: %+v",
			got["status"], got)
	}
	if len(docket(t, srv)) != 0 {
		t.Fatal("the orphaned question is still on the docket")
	}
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
	if err := first.Eng.AddTrigger(rule); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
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
