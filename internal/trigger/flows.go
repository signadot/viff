package trigger

import (
	"sort"

	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

func (e *Engine) Spawn(id string, spec launch.Spec) task.Handle {
	return e.spawnHooked(id, spec, nil, "")
}

// Adopt registers an already-running task (id + governing handle) under a flow — the
// resume path on restart, when a remote-hosted task outlived viff. It re-tracks it
// exactly as Spawn does a fresh one, so the resumed task is steerable (`viff flow` say,
// cancel, suspend) and reaped from the flow when it ends — not merely observed. subject
// "" is a no-op.
func (e *Engine) Adopt(subject, id string, h task.Handle) {
	e.tasks.AdoptChain(subject, id, "", h)
}

// SelectFlow is the live tasks a selection names, sorted by id, signalling none of them. A
// selection is spelled as a suspension is — a charter, a rule of it, a subject — so what a
// listing shows is exactly what a suspension in the same words would hold now.
func (e *Engine) SelectFlow(sel suspend.Suspension) []flow.LiveTask {
	at := e.atSegs()
	var out []flow.LiveTask
	for _, fp := range e.flow.Tasks() {
		lt := fp.Listing()
		if sel.CoversCharter(at, lt.Rule) && sel.CoversSubject(flow.SubjectRef(fp.Subject)) {
			out = append(out, lt)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// TaskSuspended is what suspends one live task by id: what resuming it is refused naming, since
// resuming it would run covered work.
func (e *Engine) TaskSuspended(id string) []string {
	fp, ok := e.flow.Get(id)
	if !ok {
		return nil
	}
	return e.holding(mirror.TriggerOf(fp.Chain), flow.SubjectRef(fp.Subject))
}

// SubjectOf returns the subject a live task is about, or "" if the engine does not know it.
func (e *Engine) SubjectOf(id string) string { return e.flow.SubjectOf(id) }

// Flows lists the distinct subjects with in-flight tasks.
func (e *Engine) Flows() []string { return e.flow.Flows() }

// Live is one live task by id, when this engine tracks it.
func (e *Engine) Live(id string) (flow.LiveTask, bool) { return e.flow.Live(id) }

// Handle is the handle one live task is controlled through, when this engine tracks it.
func (e *Engine) Handle(id string) (task.Handle, bool) { return e.flow.Handle(id) }

// HeldBy is who holds a live task, empty when nothing does or the task is not live here.
func (e *Engine) HeldBy(id string) []string { return e.flow.HeldBy(id) }

// CancelLive cancels every live task this engine tracks, and every one tracked after it. No
// completion hook runs for them. It answers the ids it cancelled.
func (e *Engine) CancelLive(reason string) []string { return e.flow.CancelLive(reason) }

// Busy says whether a task is live or an end is owed.
func (e *Engine) Busy() bool { return e.flow.Busy() }

// Running is the live tasks, by id.
func (e *Engine) Running() []flow.Running { return e.flow.Running() }

// Stopped says whether the engine was stopped (Stop).
func (e *Engine) Stopped() bool { return e.flow.Stopped() }

// AdoptChain is Adopt for a task that came from the charter: chain is the kpath of the action that
// spawned it, which its end is looked up by. It answers whether the engine took the task.
func (e *Engine) AdoptChain(subject, id, chain string, h task.Handle) bool {
	return e.tasks.AdoptChain(subject, id, chain, h)
}

// HoldTask takes or lifts an operator's hold on one live task. False when the task is not live here.
func (e *Engine) HoldTask(id string, hold bool) (flow.LiveTask, bool) {
	return e.tasks.HoldTask(id, hold)
}
