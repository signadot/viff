package viffd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// shellGate is one gate over the scripted task's one action, with the question it poses.
func shellGate(need int, clock *task.Deadline) task.Autonomy {
	ask := &task.Ask{Need: need}
	if clock != nil {
		ask.Within, ask.Default = clock.Within, clock.Default
	}
	return task.Autonomy{
		{Name: "shell", Match: &task.Match{System: "commands", Verb: "run"}, Then: task.Then{Mode: task.ThenAsk, Ask: ask}},
		{Then: task.Then{Mode: task.ThenAllow}},
	}
}

// waitTaskEnded waits for the mirrored task to reach any terminal status.
func waitTaskEnded(t *testing.T, srv *Server, id string) {
	t.Helper()
	deadline := time.After(waitLong)
	for {
		e, ok, _ := srv.Store.Get(mirror.Ref(id))
		if ok && task.Status(entity.Str(e.Payload, "status")).Terminal() {
			return
		}
		select {
		case <-deadline:
			e, _, _ := srv.Store.Get(mirror.Ref(id))
			t.Fatalf("%s never ended; have %+v", id, entity.ToObj(e.Payload))
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// A task's own gate takes a threshold: the question it poses says so, and the loop does not
// pass until the second ballot. This is the runtime half of the one gate record — a task's
// action gates used to pose two-option questions whatever the record could carry.
func TestARunsGateTakesAThreshold(t *testing.T) {
	srv := serverWith(t, stepBuilder(t), entitytest.Store(t))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp := postTony(t, ts.URL+"/tasks", api.Spawn{Name: "voted", Spawn: launch.Spec{Script: "true", Environment: stepEnv, Autonomy: shellGate(2, nil)}})
	if resp.StatusCode >= 300 {
		resp.Body.Close()
		t.Fatalf("spawn = %s", resp.Status)
	}
	voted := spawned(t, resp).ID
	qid := waitQuestion(t, srv, voted)
	q := questionDoc(t, srv, qid)
	opts, _ := q["options"].([]any)
	if len(opts) != 2 {
		t.Fatalf("the record does not carry the gate's options: %+v", q)
	}
	if first, _ := opts[0].(map[string]any); first["id"] != task.Proceed || first["need"] != int64(2) {
		t.Fatalf("proceed is not at the gate's threshold: %+v", q["options"])
	}

	one := postTony(t, ts.URL+answerPath(qid), api.Resolve{Choice: task.Proceed, By: "user:a@example.com"})
	one.Body.Close()
	if one.StatusCode != http.StatusAccepted {
		t.Fatalf("the first ballot = %s, want 202 — one of two is not a settle", one.Status)
	}
	if q := questionDoc(t, srv, qid); q["status"] != mirror.QuestionPending {
		t.Fatalf("one ballot settled a two-ballot question: %+v", q)
	}
	noTerminalWithin(t, srv, voted, 100*time.Millisecond)

	two := postTony(t, ts.URL+answerPath(qid), api.Resolve{Choice: task.Proceed, By: "user:b@example.com"})
	two.Body.Close()
	if two.StatusCode != http.StatusNoContent {
		t.Fatalf("the second ballot = %s, want 204", two.Status)
	}
	if q := settledQuestion(t, srv, qid); q["verdict"] != task.Proceed {
		t.Fatalf("two ballots settled on %v: %+v", q["verdict"], q)
	}
	waitTaskStatus(t, srv, voted, string(task.Done))
}

// noTerminalWithin fails if the task ends inside d — a gate that let it through early.
func noTerminalWithin(t *testing.T, srv *Server, id string, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		if e, ok, _ := srv.Store.Get(mirror.Ref(id)); ok && task.Status(entity.Str(e.Payload, "status")).Terminal() {
			t.Fatalf("%s ended before its question settled: %+v", id, entity.ToObj(e.Payload))
		}
		select {
		case <-deadline:
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// A task's own gate takes a deadline, and the clock's default is delivered to the loop as an
// answer: the run that hits an `ask` with nobody attached no longer parks until somebody finds
// it — with `default: deny` the action fails back to the task as a refusal it can re-plan
// around, and the record says the clock decided.
func TestARunsGateDeadlineAnswersTheLoop(t *testing.T) {
	srv := serverWith(t, stepBuilder(t), entitytest.Store(t))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp := postTony(t, ts.URL+"/tasks", api.Spawn{Name: "unattended", Spawn: launch.Spec{Script: "true", Environment: stepEnv, Autonomy: shellGate(0, &task.Deadline{Within: "150ms", Default: task.Deny})}})
	if resp.StatusCode >= 300 {
		resp.Body.Close()
		t.Fatalf("spawn = %s", resp.Status)
	}
	unattended := spawned(t, resp).ID
	qid := waitQuestion(t, srv, unattended)
	rec, _, _ := srv.Store.Get(mirror.QuestionRef(qid))
	if within, dflt, _ := mirror.DeadlineOf(rec.Payload); within != "150ms" || dflt != task.Deny {
		t.Fatalf("the record does not carry the gate's deadline: %+v", questionDoc(t, srv, qid))
	}

	// Nobody answers. The clock does, as itself.
	q := settledQuestion(t, srv, qid)
	if q["by"] != task.ByDeadline || q["verdict"] != task.Deny {
		t.Fatalf("settled by %v on %v, want the deadline on its default: %+v", q["by"], q["verdict"], q)
	}
	// And the loop heard it: the one action was refused, so the run ends rather than standing.
	waitTaskEnded(t, srv, unattended)
}

// A gate whose question cannot be posed as written refuses the spawn, before anything runs.
func TestASpawnWithAGateThatAsksNobodyIsRefused(t *testing.T) {
	srv := serverWith(t, stepBuilder(t), entitytest.Store(t))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	gates := shellGate(2, nil)
	gates[0].Match = nil // a row about every call before the last decides for the rows after it
	resp := postTony(t, ts.URL+"/tasks", api.Spawn{Name: "malformed", Spawn: launch.Spec{Script: "true", Autonomy: gates}})
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "spawn.autonomy[0]") {
		t.Fatalf("spawn = %s %s, want 400 naming the gate", resp.Status, strings.TrimSpace(string(raw)))
	}
	noTaskNamed(t, srv, "malformed")
	// The same document over the running task's dial is refused the same way.
	running := spawned(t, postTony(t, ts.URL+"/tasks", api.Spawn{Name: "running", Spawn: launch.Spec{Script: "sleep 5", Environment: openNet, Autonomy: task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}}})).ID
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/tasks/"+running+"/autonomy",
		strings.NewReader(`{autonomy: [{name: shell, match: {system: commands, verb: run}, then: {ask: {need: 2}}}, {then: sometimes}], by: "user:walter@example.com"}`))
	req.Header.Set("Content-Type", "application/tony")
	req.Header.Set(api.PrincipalHeader, tester)
	slid, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gates: %v", err)
	}
	slid.Body.Close()
	if slid.StatusCode != http.StatusBadRequest {
		t.Fatalf("setting a malformed gating = %s, want 400", slid.Status)
	}
}

// noTaskNamed fails if a task record stands whose id was minted from name: what a refused spawn,
// whose id nobody was told, must not leave.
func noTaskNamed(t *testing.T, srv *Server, name string) {
	t.Helper()
	ents, err := entity.ListAtErr(srv.Store, []string{entity.ViffRoot, mirror.System, mirror.InstanceKind}, 4, nil)
	if err != nil {
		t.Fatalf("listing task records: %v", err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Ref.Name(), name+"-") {
			t.Fatalf("a refused spawn was mirrored anyway, at %s", e.Ref)
		}
	}
}
