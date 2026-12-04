package viffd

import (
	"fmt"
	"sync"
	"time"

	"go.viff.dev/viff/internal/trigger/bind"
	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// firingTasks is the tasks firings start, as the reconciler asks about them (obligation.Tasks):
// this server's routing, runners and mirrors, asked for one record's position at a time. A
// task's record is the reconciler's to create and to place; what is here binds the spawn,
// prepares it as a spawn is prepared today (Server.prepare), asks the runner the record names,
// and follows the run.
//
// It keeps one thing, which decides nothing a restart needs: when each task was first asked to
// cancel. Losing it starts that wait again.
type firingTasks struct {
	s     *Server
	store entity.Store // the system's
	rules *bind.Rules
	// cancelWithin is how long a task asked to cancel is given to end before it is overdue.
	cancelWithin time.Duration

	mu    sync.Mutex
	asked map[string]time.Time
}

var _ obligation.Tasks = (*firingTasks)(nil)

// prepare binds what the record's position starts and makes it ready. by is who the task acts
// as: the rule revision, or the pair with whoever it acts for.
func (ft *firingTasks) prepare(r obligation.Record, id string, mint bool) (p prepared, by, refused string, err error) {
	spec, refused, err := ft.rules.Spawn(r)
	if err != nil {
		return p, "", "", err
	}
	rule := r.Rev.Principal()
	by = rule
	if spec.ActsFor != "" && !entity.IsSystem(spec.ActsFor) {
		by = entity.Pair(spec.ActsFor, rule)
	}
	spec.Refusal = refused
	t, terr := ft.rules.Trigger(r.Rev)
	p, refused = ft.s.prepare(ft.store, id, spec, spawning{by: by, rule: rule, charter: r.Rev.At, mint: mint, named: mirror.RuleRef(r.Rev.At, r.Rev.Rule).String(),
		taskRule: func() (rules.Trigger, bool) { return t, terr == nil },
		heldBy:   func() []string { return nil }})
	return p, by, refused, nil
}

// Spec is what the record's position starts, as its record is opened with, and why it cannot
// be started at all.
func (ft *firingTasks) Spec(r obligation.Record) (mirror.Meta, string, error) {
	p, _, refused, err := ft.prepare(r, r.TaskID(), false)
	return p.meta, refused, err
}

// Runner is the runner the task is routed to, as it is routed now.
func (ft *firingTasks) Runner(r obligation.Record, id string) (addr, name, subject string, err error) {
	p, _, refused, err := ft.prepare(r, id, false)
	if err != nil {
		return "", "", "", err
	}
	if refused != "" {
		return "", "", "", fmt.Errorf("task %s cannot be placed: %s", id, refused)
	}
	return p.place.launcher.Ref(), p.place.name, p.place.subject, nil
}

// Refuse leaves the record of a task that cannot be started: opened as the task's would be, and
// ended failed with the reason, as a spawn the launch refuses is. A record that stands at the id
// already is left as it is, ended or not: an end is written once.
func (ft *firingTasks) Refuse(r obligation.Record, id, why string) error {
	p, _, _, err := ft.prepare(r, id, false)
	if err != nil {
		return err
	}
	m := p.meta
	if m.Occurrence == 0 {
		m.Occurrence = r.Matched
	}
	store := obligation.TaskAs(func(rev queue.Rev) entity.Store { return entity.As(ft.store, rev.Principal()) }, r.Rev, m.ActsFor)
	if _, err := mirror.Create(store, id, m); err != nil {
		return err
	}
	ent, ok, err := store.Get(mirror.Ref(id))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("task %s was refused, and its record could not be left", id)
	}
	if task.Status(entity.Str(ent.Payload, "status")).IsLive() {
		end := entity.Obj{"status": string(task.Failed), "err": fmt.Sprintf("spawn %s: %s", id, why), "ended": ft.s.now().UTC().Format(time.RFC3339)}
		if _, _, err := mirror.WriteEnd(store, id, mirror.RunOf(ent.Payload), end.Payload()); err != nil {
			return err
		}
	}
	return nil
}

// as is the store the task's record is kept through: as whoever created it, the rule revision
// or the pair with whom the task acts for (obligation.TaskAs), which its record says.
func (ft *firingTasks) as(r obligation.Record, id string) entity.Store {
	actsFor := ""
	if ent, ok, err := entity.As(ft.store, entity.SystemDefault).Get(mirror.Ref(id)); err == nil && ok {
		actsFor = entity.Str(ent.Payload, "actsFor")
	}
	return obligation.TaskAs(func(rev queue.Rev) entity.Store { return entity.As(ft.store, rev.Principal()) }, r.Rev, actsFor)
}

// Work asks the runner the task's record names to work it, and follows the run. A run this
// process follows is left alone; one a runner already has is attached to and followed from its
// record, as a restart does today; and one no runner was asked for yet is prepared and
// launched. A task that can no longer be prepared, since a runner offers less than it did or a
// credential may not be spent, is ended failed with the reason.
func (ft *firingTasks) Work(r obligation.Record, id string) error {
	defer ft.s.runs.lock(id)()
	store := ft.as(r, id)
	ent, ok, err := store.Get(mirror.Ref(id))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("task %s has no record to work from", id)
	}
	status, run, at := task.Status(entity.Str(ent.Payload, "status")), mirror.RunOf(ent.Payload), entity.Str(ent.Payload, "runner")
	if !status.IsLive() {
		return nil // it ended
	}
	if _, ok := ft.s.runs.followed(id, run); ok {
		return nil
	}
	if at == "" {
		return fmt.Errorf("task %s names no runner yet", id)
	}
	launcher := ft.s.dialAt(at)
	if status != task.Created {
		if h := attachOn(task.Runner(launcher), id); h != nil {
			ft.s.follow(store, "", ent, h, func() []string { return nil })
		}
		return nil
	}
	p, _, refused, err := ft.prepare(r, id, true)
	if err != nil {
		return err
	}
	if refused != "" {
		ft.s.endFailed(store, id, run, fmt.Sprintf("spawn %s: %s", id, refused))
		return nil
	}
	meta := p.meta
	meta.Run, meta.Runner = run, at
	meta.RunnerName, meta.RunnerSubject = entity.Str(ent.Payload, "runnerName"), entity.Str(ent.Payload, "runnerSubject")
	serial := ft.s.host(id, p.ht)
	ft.s.reflect(store, id, serial, launcher.Launch(p.l), meta)
	return nil
}

// handle is the handle of a task that is being worked: the one this process follows, or one
// attached to on the runner its record names. nil where it has ended or no runner has it.
func (ft *firingTasks) handle(id string) (task.Handle, error) {
	ent, ok, err := ft.store.Get(mirror.Ref(id))
	if err != nil || !ok {
		return nil, err
	}
	status, run, at := task.Status(entity.Str(ent.Payload, "status")), mirror.RunOf(ent.Payload), entity.Str(ent.Payload, "runner")
	if !status.IsLive() || status == task.Created {
		return nil, nil
	}
	if h, ok := ft.s.runs.followed(id, run); ok {
		return h, nil
	}
	if at == "" || at == "local" {
		return nil, nil
	}
	return attachOn(task.Runner(ft.s.dialAt(at)), id), nil
}

func (ft *firingTasks) tell(id string, what func(task.Handle) error) error {
	h, err := ft.handle(id)
	if err != nil || h == nil {
		return err
	}
	return what(h)
}

// Hold, Resume and Cancel ask the task's runner for that, as the engine does today.
func (ft *firingTasks) Hold(id string) error {
	return ft.tell(id, func(h task.Handle) error { return h.Pause(flow.Actor) })
}

func (ft *firingTasks) Resume(id string) error {
	return ft.tell(id, func(h task.Handle) error { return h.Resume(flow.Actor) })
}

func (ft *firingTasks) Cancel(id string) error {
	ft.mu.Lock()
	if ft.asked == nil {
		ft.asked = map[string]time.Time{}
	}
	if _, ok := ft.asked[id]; !ok {
		ft.asked[id] = ft.s.now()
	}
	ft.mu.Unlock()
	return ft.tell(id, func(h task.Handle) error { return h.Cancel("its rule's revision was cancelled", flow.Actor) })
}

// Lost reports that nothing can work the task any more: a runner had it, the runner was a
// process that is gone, and this one does not follow it.
func (ft *firingTasks) Lost(id string) (bool, error) {
	ent, ok, err := ft.store.Get(mirror.Ref(id))
	if err != nil || !ok {
		return false, err
	}
	status, run, at := task.Status(entity.Str(ent.Payload, "status")), mirror.RunOf(ent.Payload), entity.Str(ent.Payload, "runner")
	if !status.IsLive() || status == task.Created || (at != "" && at != "local") {
		return false, nil
	}
	_, followed := ft.s.runs.followed(id, run)
	return !followed, nil
}

// Overdue reports that the task was asked to cancel longer ago than a cancel is given.
func (ft *firingTasks) Overdue(id string) (bool, error) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	at, ok := ft.asked[id]
	return ok && ft.s.now().Sub(at) >= ft.cancelWithin, nil
}
