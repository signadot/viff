package viffd

import (
	"fmt"
	"os"
	"sync"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/task"
)

// THE ORDER OF A LAUNCH (internal/trigger/TASK-RECORDS.md, steps 2 and 3): the task's record,
// then the runner written on the record, then the runner asked, then the run followed. So
// whatever is asked of a runner has a record that says so, and a crash at any point leaves a
// record that says how far the launch got.
//
// "Is this id being worked" is read from the record: a live record is a run in progress, and a
// launch that finds one joins it, starting nothing that is already started.

// followedRun is a run this process follows: its mirror is running here.
type followedRun struct {
	run mirror.Run
	h   task.Handle
}

// runs is what this process follows, by task id, and the launches of an id one at a time.
type runs struct {
	mu        sync.Mutex
	following map[string]followedRun
	launching map[string]*sync.Mutex
}

// lock holds the launches of id apart: one at a time in this process.
func (r *runs) lock(id string) (unlock func()) {
	r.mu.Lock()
	if r.launching == nil {
		r.launching = map[string]*sync.Mutex{}
	}
	m := r.launching[id]
	if m == nil {
		m = &sync.Mutex{}
		r.launching[id] = m
	}
	r.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// follow says this process follows run, and reports whether it did not already: one mirror for
// a run in a process.
func (r *runs) follow(id string, run mirror.Run, h task.Handle) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.following[id]; ok && f.run == run {
		return false
	}
	if r.following == nil {
		r.following = map[string]followedRun{}
	}
	r.following[id] = followedRun{run, h}
	return true
}

// followed is the handle of run where this process follows it.
func (r *runs) followed(id string, run mirror.Run) (task.Handle, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.following[id]
	return f.h, ok && f.run == run
}

// over says run is followed no more.
func (r *runs) over(id string, run mirror.Run) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.following[id]; ok && f.run == run {
		delete(r.following, id)
	}
}

// launch starts a run of id on the runner it was routed to, or joins the run of it that is
// being worked, and answers its handle.
//
//   - No record, or one with an end: a new run. Its record is opened, the runner is written on
//     it, the runner is asked, and the run is followed.
//   - A live record whose run this process follows: nothing is started.
//   - A live record nobody here follows, `created`: a launch that stopped part way. It carries
//     on from where the record says it got to: placed if it names no runner, and the runner it
//     names asked, which answers with the task it has where it has one.
//   - A live record nobody here follows, taken by a runner: the run is attached to and
//     followed. One that ran in this process ended with the process that ran it, is ended so,
//     and the launch is of a new run.
//
// A launch the runner refuses is a run that failed, on its record.
func (s *Server) launch(store entity.Store, id string, ht hostedTask, place placed, l runner.Launch, meta mirror.Meta) task.Handle {
	defer s.runs.lock(id)()
	for {
		run, opened, err := mirror.Open(store, id, meta)
		if err != nil {
			return task.FailedHandle(fmt.Sprintf("launch %s: its record could not be written, and nothing was started: %v", id, err))
		}
		launcher, name, subject := place.launcher, place.name, place.subject
		named := false // the record names its runner already
		if !opened {
			if h, ok := s.runs.followed(id, run); ok {
				return h
			}
			ent, ok, err := store.Get(mirror.Ref(id))
			if err != nil {
				return task.FailedHandle(fmt.Sprintf("launch %s: its record could not be read, and nothing was started: %v", id, err))
			}
			if !ok || mirror.RunOf(ent.Payload) != run {
				continue // it changed as it was read
			}
			at := entity.Str(ent.Payload, "runner")
			switch status := task.Status(entity.Str(ent.Payload, "status")); {
			case status == task.Created && at == "":
			case at == "local" || at == "":
				// Its runtime was a process that is gone: this one does not follow it.
				if _, _, err := mirror.WriteEnd(store, id, run, mirror.Orphaned(mirror.OrphanedWithViff).Payload()); err != nil {
					return task.FailedHandle(fmt.Sprintf("launch %s: the run before could not be ended, and nothing was started: %v", id, err))
				}
				continue
			case status == task.Created:
				named = true
				name, subject = entity.Str(ent.Payload, "runnerName"), entity.Str(ent.Payload, "runnerSubject")
				if at != launcher.Ref() {
					launcher = s.dialAt(at)
				}
			default:
				h := attachOn(task.Runner(s.dialAt(at)), id)
				meta.Run, meta.Runner = run, at
				meta.RunnerName, meta.RunnerSubject = entity.Str(ent.Payload, "runnerName"), entity.Str(ent.Payload, "runnerSubject")
				s.reflect(store, id, s.host(id, ht), h, meta)
				return h
			}
		}
		if !named {
			placed, err := mirror.Place(store, id, run, launcher.Ref(), name, subject)
			if err != nil {
				why := fmt.Sprintf("launch %s: where it runs could not be written on its record, and no runner was asked: %v", id, err)
				s.endFailed(store, id, run, why)
				return task.FailedHandle(why)
			}
			if !placed {
				continue // the record is not as it was read: read it again
			}
		}
		meta.Run, meta.Runner, meta.RunnerName, meta.RunnerSubject = run, launcher.Ref(), name, subject
		serial := s.host(id, ht)
		h := launcher.Launch(l)
		s.reflect(store, id, serial, h, meta)
		return h
	}
}

// refuse records a launch that was refused before any runner was asked, as a run of id that
// failed with the reason, and answers its handle. Where the id is being worked, the refusal is
// the caller's alone: that run's record is not this launch's to write on.
func (s *Server) refuse(store entity.Store, id string, meta mirror.Meta, why string) task.Handle {
	defer s.runs.lock(id)()
	h := task.FailedHandle(why)
	run, opened, err := mirror.Open(store, id, meta)
	if err != nil || !opened {
		fmt.Fprintf(os.Stderr, "viff: %s (not recorded: %s)\n", why, notRecorded(err))
		return h
	}
	meta.Run = run
	s.reflect(store, id, 0, h, meta)
	return h
}

func notRecorded(err error) string {
	if err != nil {
		return err.Error()
	}
	return "the id is being worked"
}

// endFailed ends a run failed, with the reason, where it has no end.
func (s *Server) endFailed(store entity.Store, id string, run mirror.Run, why string) {
	end := entity.Obj{"status": string(task.Failed), "err": why, "ended": s.now().UTC().Format(time.RFC3339)}
	if _, _, err := mirror.WriteEnd(store, id, run, end.Payload()); err != nil {
		fmt.Fprintf(os.Stderr, "viff: task %s: its end could not be written: %v\n", id, err)
	}
}
