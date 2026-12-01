package trigger

import (
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// THE REAP WATCHES WHERE TASK RECORDS ARE WRITTEN. A scoped engine retires a task when its
// record reaches a terminal status, seen on its own watch of the mirror. The record is the only
// way a task is retired, and a watch opened anywhere but under `mirror` never sees it.
func TestAScopedEngineReapsFromTheTaskRecord(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, task.AutoResolver{})
	eng.ObserveScoped(t.Context())
	<-eng.Opened() // an end is taken once the engine is open

	const id = "run-reaped"
	eng.flow.Put(flow.Task{ID: id, Subject: "demo.pr.1"})

	if _, _, err := store.Write(entity.Write{
		At: mirror.Ref(id).At(), Value: entity.Obj{"status": string(task.Done)}.Payload(),
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, live := eng.flow.Get(id)
		if !live {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the engine never retired %s after its record at %s went terminal", id, mirror.Ref(id))
		}
		time.Sleep(20 * time.Millisecond)
	}
}
