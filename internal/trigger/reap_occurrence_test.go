package trigger

import (
	"testing"

	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// A TERMINAL RECORD OF THE RUN BEFORE does not end the run that took its id. An id is per
// (owner, chain, subject), so a second firing about the same subject writes to the record the
// first one left, and the first run's terminal event can reach reap after the second run is
// tracked: a refused launch, whose claim is released by track's own hook while its mirror is
// still writing `failed` (mirror.Reflect's record goroutine), or a terminal that stood when the
// watch opened and is replayed after the engine has opened and fired again. reap takes the
// entry only for the run the record is about, as reapEnded does.
func TestReapLeavesTheRunThatTookTheID(t *testing.T) {
	const id, subj = "rev-1", `demo.pr."1"`
	const run2 = 7 // the commit that caused the second firing
	for _, c := range []struct {
		name   string
		record entity.Obj
		takes  bool
	}{
		{"the run before's terminal", entity.Obj{"status": string(task.Failed), "occurrence": int64(run2 - 3)}, false},
		{"a terminal naming no run", entity.Obj{"status": string(task.Failed)}, false},
		{"this run's terminal", entity.Obj{"status": string(task.Done), "occurrence": int64(run2)}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			eng := New(entitytest.Store(t), task.AutoResolver{})
			sup := task.NewSupervisor(systems.Environment{}, task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}, task.AutoResolver{})
			h := task.NewTask(id, sup, blockForever{}, noExec{})
			eng.tasks.Track(flow.Task{ID: id, Subject: subj, Handle: h, Occurrence: run2})

			eng.tasks.Reap(entity.Event{Ref: mirror.Ref(id), Op: entity.Set, To: c.record.Payload()})

			got, live := eng.Handle(id)
			if c.takes {
				if live {
					t.Fatalf("this run's terminal record left the task live")
				}
				return
			}
			if !live || got != h {
				t.Fatalf("a terminal record of another run retired the live task (live=%v)", live)
			}
			ends := eng.flow.EndsOwed()
			if ends != 0 {
				t.Fatalf("an end is owed (%d) for a task that did not end: a hook would run", ends)
			}
		})
	}
}
