package viffd

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/systems/systemstest"
	"go.viff.dev/viff/pkg/task"
)

// A failed run's records keep its failure, and no second run writes over them.
//
// That is what a run record and a one-run id buy together. The staging record that prompted
// this read `ended` before `started`: a second run under one id patched its fields over the
// first's, and the failure was gone — no record that it happened, no reason, nothing to compare
// against. An id now names one run, so a second run under an id whose run ended is refused
// (signadot/viff#22), and the first run's instance and run record stay as it left them.
//
// The run also writes itself at CREATION rather than only at the terminal, which matters for
// a run that never finishes: staging held one wedged for three-quarters of an hour, and a
// terminal-only record would have lost it (git-issue gjv063rrh12ksvgnfsn0).
func TestAFailedRunsRecordsAreNotWrittenOver(t *testing.T) {
	store := entitytest.Store(t)
	drive := func(l runner.Launch, reg *task.Registry) *task.Task {
		sup := systemstest.Opened(task.NewSupervisor(l.Environment, task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}, reg), l.Environment)
		return task.NewTask(l.ID, sup, &failingDriver{why: "first attempt broke"}, noopExecutor{})
	}
	entitytest.Set(t, store, entity.RefAt("demo", "pr", "1"),
		entity.Obj{"stage": "open"}.Payload())

	srv := serverWith(t, drive, store)
	ts := httptest.NewServer(srv.Handler())
	spawnScoped(t, ts, "run-1", "")
	waitTerminal(t, store, "run-1")
	first := occurrenceOf(t, store, "run-1")
	// The run record is written at the run's start and again at its end, after the instance.
	for deadline := time.Now().Add(waitLong); runRecord(t, store, "run-1", first)["err"] == nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the failed run's record carries no reason: %v", runRecord(t, store, "run-1", first))
		}
	}
	ts.Close()

	// TWO RUNTIMES over one store, because a restart is how an id came to run twice: staging's
	// 18:15 and 19:05 runs. The second runtime refuses it, reading the record the first left.
	entitytest.Set(t, store, entity.RefAt("demo", "pr", "2"),
		entity.Obj{"stage": "open"}.Payload())
	srv2 := serverWith(t, drive, store)
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	if code, body := spawnSays(t, ts2, "run-1"); code != http.StatusConflict {
		t.Fatalf("a second run of run-1 after a restart = %d %s, want 409", code, body)
	}

	inst := entity.ToObj(mustGet(t, store, mirror.Ref("run-1")))
	if inst["err"] == nil || inst["occurrence"] != first {
		t.Fatalf("the refused run wrote over the failed run's record: %v", inst)
	}
	if a := runRecord(t, store, "run-1", first); a["err"] == nil {
		t.Fatalf("the failed run's run record lost its reason: %v", a)
	}
}

// spawnSays posts the hand run spawnScoped does, in baseline, and hands back the status and the
// body's text, whatever they are.
func spawnSays(t *testing.T, ts *httptest.Server, id string) (int, string) {
	t.Helper()
	resp := postTony(t, ts.URL+"/tasks", map[string]any{"id": id, "spawn": map[string]any{"script": "true", "environment": stepEnv, "autonomy": stepAsks}})
	return resp.StatusCode, readBody(t, resp)
}

func runRecord(t *testing.T, store entity.Store, id string, occurrence int64) entity.Obj {
	t.Helper()
	e, ok, err := store.Get(mirror.RunRef(id, occurrence))
	if err != nil || !ok {
		t.Fatalf("no run record for %s@%d: ok=%v err=%v", id, occurrence, ok, err)
	}
	return entity.ToObj(e.Payload)
}

// failingDriver ends the run with a reason, which is the field the two records must differ in.
type failingDriver struct{ why string }

func (d *failingDriver) Next(context.Context, task.StepResult) (task.ToolUse, bool, error) {
	return task.ToolUse{}, false, errors.New(d.why)
}

// A field the mirror clears is ABSENT, not present-and-null.
//
// The mirror cleared `observed` by writing nil, with a comment saying "nil, not delete: a
// write MERGES" — true while a bare null meant removal, and wrong since baa0c459 made a bare
// null data. It was writing `observed: null` where it meant to write nothing, so a charter
// asking `{observed: null}` — tony's present-with-any-value idiom — matched a task the mirror
// had just told it was fine.
func TestAClearedFieldIsAbsent(t *testing.T) {
	store := entitytest.Store(t)
	drive := func(l runner.Launch, reg *task.Registry) *task.Task {
		sup := systemstest.Opened(task.NewSupervisor(l.Environment, task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}, reg), l.Environment)
		return task.NewTask(l.ID, sup, &countingDriver{n: 1}, noopExecutor{})
	}
	srv := serverWith(t, drive, store)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	spawnScoped(t, ts, "run-1", "")
	waitTerminal(t, store, "run-1")

	rec := entity.ToObj(mustGet(t, store, mirror.Ref("run-1")))
	for _, k := range []string{"observed", "pending"} {
		if v, present := rec[k]; present && v == nil {
			t.Fatalf("%q is present holding null; a cleared field must be absent: %v", k, rec)
		}
	}
}

func mustGet(t *testing.T, store entity.Store, ref entity.Ref) entity.Payload {
	t.Helper()
	e, ok, err := store.Get(ref)
	if err != nil || !ok {
		t.Fatalf("get %s: ok=%v err=%v", ref, ok, err)
	}
	return e.Payload
}
