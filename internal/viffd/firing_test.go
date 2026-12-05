package viffd

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"
	"go.viff.dev/viff/pkg/task"
)

// eventually waits for what to hold, with nobody stepping anything: the server's own loops
// are what move the world.
func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %s", what)
		}
	}
}

func applyTo(t *testing.T, system entity.Store, at string, rules map[string]string) {
	t.Helper()
	defs := map[string]entity.Payload{}
	for name, src := range rules {
		n, err := codec.ParseNode([]byte("name: "+name+"\n"+src), codec.Tony)
		if err != nil {
			t.Fatalf("rule %s: %v", name, err)
		}
		defs[name] = n
	}
	n, err := queue.Add(system, me, queue.Request{Kind: queue.Apply, At: at, Charters: map[string]queue.Charter{at: {Rules: defs}}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := queue.Wait(t.Context(), system, n, 10*time.Millisecond)
	if err != nil || a.Outcome != queue.Applied {
		t.Fatalf("the request was answered %+v, %v; want applied", a, err)
	}
}

func stageOf(t *testing.T, system entity.Store, pr string) any {
	t.Helper()
	e, _, err := system.Get(entity.RefAt("demo", "pr", pr))
	if err != nil {
		t.Fatal(err)
	}
	return entity.ToObj(e.Payload)["stage"]
}

// A server made with the reconciler and started: a charter request added to its queue is
// processed, and its rules are walked to their ends by the server's own loops, with nothing
// stepped from outside. One rule spawns a script and its hook reads the end; one asks a gate,
// answered over the server's route.
func TestAStartedServerProcessesItsQueueAndWalksItsFirings(t *testing.T) {
	srv := issuing(t, serverWith(t, runnerdtest.Scripted, entitytest.Store(t), WithReconciler()))
	t.Cleanup(srv.stopAllIOs)
	t.Cleanup(func() { checkAskRecords(t, srv.Store) })
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	srv.Start(ctx)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	system := entity.As(srv.Store, entity.SystemDefault)
	eventually(t, "the reconciler started", func() bool {
		_, err := queue.Processed(system)
		_, cerr := obligation.Cursor(system)
		return err == nil && cerr == nil
	})
	for pr, run := range map[string]string{"1": "ok", "2": "gated"} {
		if _, _, err := entity.As(system, me).Write(entity.Write{At: entity.RefAt("demo", "pr", pr).At(),
			Value: entity.Obj{"stage": "open", "run": run}.Payload()}); err != nil {
			t.Fatal(err)
		}
	}
	applyTo(t, system, "demo", map[string]string{
		"ok": fmt.Sprintf(spawningRules, "ok", `{script: "true"}`),
		"gated": `condition:
  subject: {path: "demo.pr.*", value: {stage: open, run: gated}}
gates: [{name: approval, mode: ask, answerers: ["` + me + `"]}]
action:
  patch: {stage: approved}
`})
	// And a request the checks refuse is rejected, saying why, and changes nothing: here a rule
	// whose spawn no runner offers.
	bad, err := codec.ParseNode([]byte("name: nowhere\n"+fmt.Sprintf(spawningRules, "x", `{agent: {name: nobody}, prompt: "work"}`)), codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	n, err := queue.Add(system, me, queue.Request{Kind: queue.Apply, At: "demo", Charters: map[string]queue.Charter{"demo": {Rules: map[string]entity.Payload{"nowhere": bad}}}})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := queue.Wait(t.Context(), system, n, 10*time.Millisecond); err != nil || a.Outcome != queue.Rejected || !strings.Contains(a.Why, "nowhere") {
		t.Fatalf("a rule no runner can run was answered %+v, %v; want rejected, naming the rule", a, err)
	}
	if heads, err := queue.Heads(system); err != nil || heads["demo"].Rules["nowhere"] != 0 || len(heads["demo"].Rules) != 2 {
		t.Fatalf("the heads after the rejection: %+v, %v", heads["demo"], err)
	}
	eventually(t, "the spawning rule's subject built", func() bool { return stageOf(t, system, "1") == "built" })
	var ask string
	eventually(t, "the gate's ask pending", func() bool {
		ents, _ := entity.BelowErr(system, nil, 1, entity.ViffRoot, mirror.AskSystem)
		for _, e := range ents {
			if entity.Str(e.Payload, mirror.FiringField) != "" && entity.Str(e.Payload, "status") == mirror.QuestionPending {
				ask = e.Ref.Name()
			}
		}
		return ask != ""
	})
	if code := answerAsk(t, ts, ask, "proceed"); code != http.StatusNoContent {
		t.Fatalf("the answer was taken as %d", code)
	}
	eventually(t, "the gated rule's subject approved", func() bool { return stageOf(t, system, "2") == "approved" })
	eventually(t, "every firing gone", func() bool {
		recs, err := obligation.Records(system)
		return err == nil && len(recs) == 0
	})
}

// viff stopped with two firings' tasks outstanding, one running on its runner and one whose
// record stands and names its runner, which was never asked. The server started after it
// leaves both to the reconciler: neither is orphaned by the start; the first is attached to,
// the second is launched, and both rules' hooks run.
func TestAStartLeavesFiringsTasksToTheReconciler(t *testing.T) {
	w := newFiringWorld(t)
	ctx, stop := context.WithCancel(t.Context())
	w.srv.ctx = ctx
	gate := filepath.Join(t.TempDir(), "go")
	waits := `condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
action:
  patch: {stage: started}
  spawn: {script: "while [ ! -f ` + gate + ` ]; do sleep 0.05; done"}
  onDone:
    patch: {stage: built}
  onFailed:
    patch: {stage: broken, why: .[err]}
`
	w.open("1")
	w.apply("demo", map[string]string{"waits": waits})
	status := func(pr string) (id, status, runner string) {
		for _, e := range entity.Below(w.system, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System) {
			if e.Ref.Under(entity.ViffRoot, mirror.System, mirror.InstanceKind) && strings.Contains(entity.Str(e.Payload, "flow"), `"`+pr+`"`) {
				return e.Ref.Name(), entity.Str(e.Payload, "status"), entity.Str(e.Payload, "runner")
			}
		}
		return "", "", ""
	}
	w.until(false, 0, "the first task running", func() bool { _, st, _ := status("1"); return st == string(task.Running) })
	// The second subject, one step at a time, to the moment its task is placed and not asked.
	w.open("2")
	e := w.engine()
	for i := 0; ; i++ {
		if _, st, runner := status("2"); runner != "" {
			if st != string(task.Created) {
				t.Fatalf("the second task is %s one step after it was placed, want created", st)
			}
			break
		}
		if _, err := e.Once(1); err != nil || i > 200 {
			t.Fatalf("stepping to the placed record: step %d, %v", i, err)
		}
	}
	stop()

	r := localOf(t, w.srv)
	next := issuing(t, NewWithStore(w.srv.Store, WithReconciler()))
	t.Cleanup(next.stopAllIOs)
	if err := next.RegisterLocalRunner(r.URL, r.Subject); err != nil {
		t.Fatal(err)
	}
	nctx, nstop := context.WithCancel(t.Context())
	defer nstop()
	next.Start(nctx)
	eventually(t, "the second task launched by the new server", func() bool { _, st, _ := status("2"); return st == string(task.Running) })
	if id, st, _ := status("1"); st != string(task.Running) {
		t.Fatalf("the first task %s is %s after the start, want it still running", id, st)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, pr := range []string{"1", "2"} {
		eventually(t, "subject "+pr+" built", func() bool {
			if stageOf(t, w.system, pr) == "broken" {
				t.Fatalf("subject %s: its task failed: %v", pr, w.subject("demo.pr."+pr))
			}
			return stageOf(t, w.system, pr) == "built"
		})
	}
}
