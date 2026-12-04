package viffd

import (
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

// waitTerminal blocks until the record says the run is over.
func waitTerminal(t *testing.T, store entity.Store, id string) {
	t.Helper()
	deadline := time.After(waitLong)
	for {
		if e, ok, _ := store.Get(mirror.Ref(id)); ok {
			if s, _ := entity.ToObj(e.Payload)["status"].(string); task.Status(s).Terminal() {
				return
			}
		}
		select {
		case <-deadline:
			t.Fatalf("%s never reached a terminal status", id)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// A task record says WHICH RUN it describes, and only ever one.
//
// An id named the work, and nothing named the run, so a second run under an id overwrote the
// first field by field, keeping whatever the newer run had not yet written. Staging produced
// this:
//
//	started: "2026-08-13T19:05:16Z"     ← the run that was going
//	ended:   "2026-08-13T18:15:14Z"     ← the run before it, fifty minutes earlier
//	status:  running
//	result:  "…"                        ← and its answer
//
// A reader who trusts `ended` concludes the task is over; one who trusts `status` concludes it
// is running (git-issue gjv063rrh12ksvgnfsn0). The record says its run (`occurrence`), and an
// id names one run: a second run under an id whose run ended is refused, so the record is never
// two runs at once (signadot/viff#22).
func TestATaskRecordSaysWhichRunItIs(t *testing.T) {
	drive := func(l runner.Launch, reg *task.Registry) *task.Task {
		sup := systemstest.Opened(task.NewSupervisor(l.Environment, task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}, reg), l.Environment)
		return task.NewTask(l.ID, sup, &countingDriver{n: 1}, noopExecutor{})
	}
	store := entitytest.Store(t)
	srv := serverWith(t, drive, store)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Something has happened in this viff instance before the run — which is not staging for
	// the test's benefit but the ordinary case: a store at revision 0 has had no commits, so
	// a run in it has no revision to name, and the moment anything is written that stops
	// being true.
	entitytest.Set(t, store, entity.RefAt("demo", "pr", "1"),
		entity.Obj{"stage": "open"}.Payload())

	spawnScoped(t, ts, "run-1", "")
	first := occurrenceOf(t, store, "run-1")
	waitTerminal(t, store, "run-1")
	if first == 0 {
		t.Fatal("a run with no occurrence: the record cannot say which run it is")
	}

	// A second run of the SAME id, once the viff instance has moved on: refused, and the
	// record still says the first run.
	entitytest.Set(t, store, entity.RefAt("demo", "pr", "2"),
		entity.Obj{"stage": "open"}.Payload())
	if code, body := spawnSays(t, ts, "run-1"); code != http.StatusConflict {
		t.Fatalf("a second run of run-1 = %d %s, want 409", code, body)
	}
	if again := occurrenceOf(t, store, "run-1"); again != first {
		t.Fatalf("the refused run moved the record to occurrence %d from %d", again, first)
	}
}

// occurrenceOf waits for the record and answers its occurrence. It waits because the mirror
// writes on the task's own goroutine and a spawn returns before the record lands.
func occurrenceOf(t *testing.T, store entity.Store, id string) int64 {
	t.Helper()
	deadline := time.After(waitLong)
	for {
		if e, ok, _ := store.Get(mirror.Ref(id)); ok {
			if v, isInt := entity.ToObj(e.Payload)["occurrence"].(int64); isInt {
				return v
			}
		}
		select {
		case <-deadline:
			e, _, _ := store.Get(mirror.Ref(id))
			t.Fatalf("no occurrence on %s after waiting: %v", id, entity.ToObj(e.Payload))
		case <-time.After(5 * time.Millisecond):
		}
	}
}
