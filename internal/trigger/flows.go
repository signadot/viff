package trigger

import (
	"context"
	"errors"
	"sort"
	"time"

	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// tracker registers live tasks and takes their ends. A task's record ends it: when the record
// reaches a terminal status the task is retired, by whoever sees it first, and that one caller
// pays its end (pay). Nothing here knows what is owed on an end, or whether anything is.
type tracker struct {
	flow  *flow.Registry
	store entity.Store

	pay        func(t flow.Task, status task.Status, ev entity.Event) // take a retired task's end
	settled    func(rule string, subj entity.Ref) []string            // the suspensions holding a subject's work
	recordHold func(t flow.Task)                                      // write who holds a task on its record
	isOpen     func() bool                                            // are ends being taken yet
	awaitOpen  func() bool                                            // wait until they are; false if never
	ctx        func() context.Context                                 // ends when the engine does; nil before it starts
}

func (e *Engine) Spawn(id string, spec launch.Spec) task.Handle {
	return e.spawnHooked(id, spec, nil, "")
}

// track registers a live task. Its record ends it: reap retires it and runs its completion hook
// when the record reaches a terminal status, and nothing else does. A task a suspension covers
// is held as it is tracked — a task re-attached after a restart, or one run by hand about a
// suspended subject — since nothing else will pause it.
//
// WORK THAT NEVER STARTED IS NOT TRACKED. A launch refused before anything ran (task.NeverStarted)
// has already ended, and it may have no record for reap to see: a spawn refused because its id
// stands as another party's is deliberately not mirrored. So its end is taken here, as `failed`
// with the refusal for its reason, and its hook runs as a started task's would.
//
// It answers false for a task tracked after the engine's work was dropped (Stop, CancelLive),
// which is cancelled and is not the engine's.
func (tk *tracker) track(fp flow.Task) bool {
	if why, never := task.NeverStarted(fp.Handle); never {
		if !tk.flow.IsDropped() { // dropped work runs no hooks (CancelLive)
			tk.flow.Owe()
			go tk.pay(fp, task.Failed, tk.neverStarted(fp, why))
		}
		return true
	}
	held := tk.settled(mirror.TriggerOf(fp.Chain), subjectOf(fp.Subject))
	fp.Suspended = held
	if why, ok := tk.flow.Add(fp); !ok {
		// A firing that was already past its gate when the work was dropped: what it started
		// has no program left to belong to.
		fp.Handle.Cancel(why, flow.Actor)
		return false
	}
	if len(held) > 0 {
		fp.Handle.Pause(flow.Actor)
		tk.recordHold(fp)
	}
	go tk.reapEnded(fp)
	return true
}

// reapEnded takes the end of a task whose record was terminal before the task was tracked. The
// task's mirror is attached before the task is handed to track, so a task that ends at once can
// have its terminal record pass reap ahead of the registration reap looks for, and nothing
// would write that record again. One read of the record, after the registration, closes that.
//
// The record must be this run's: an id names the work, and the run before left its terminal
// record at the same address. A run's mirror replaces that record before the task is tracked
// (mirror.Reflect), and where the firing's commit is known the record has to name it too. A task
// tracked with no firing behind it has only the first of the two, and a mirror whose opening
// write did not land leaves the earlier run's record to be taken for this one's.
//
// A read the store did not answer is asked again, for as long as the engine runs.
func (tk *tracker) reapEnded(fp flow.Task) {
	// Once the engine is open, and no sooner: this is the read that takes an end reap let pass
	// while it was not.
	if !tk.awaitOpen() {
		return
	}
	ref := mirror.Ref(fp.ID)
	var ent entity.Entity
	for wait := 250 * time.Millisecond; ; wait = min(2*wait, 8*time.Second) {
		got, ok, err := tk.store.Get(ref)
		if err == nil {
			if !ok {
				return
			}
			ent = got
			break
		}
		if errors.Is(err, context.Canceled) {
			return
		}
		ctx := tk.ctx()
		if ctx == nil {
			ctx = context.Background()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
	status := entity.Str(ent.Payload, "status")
	if !task.TerminalStatus(status) {
		return
	}
	if fp.Occurrence != 0 && mirror.OccurrenceOf(ent.Payload) != fp.Occurrence {
		return
	}
	if got, ok := tk.flow.RetireHandle(fp.ID, fp.Handle); ok {
		tk.pay(got, task.Status(status), entity.Event{Ref: ref, To: ent.Payload})
	}
}

// Adopt registers an already-running task (id + governing handle) under a flow — the
// resume path on restart, when a remote-hosted task outlived viff. It re-tracks it
// exactly as Spawn does a fresh one, so the resumed task is steerable (`viff flow` say,
// cancel, suspend) and reaped from the flow when it ends — not merely observed. subject
// "" is a no-op.
func (e *Engine) Adopt(subject, id string, h task.Handle) {
	e.tasks.AdoptChain(subject, id, "", h)
}

// AdoptChain is Adopt for a task that came from the charter: chain is the kpath of the
// action that spawned it, read back off its task entity. It is what the task's end is looked up
// by: when the record ends, the engine navigates the chain to its action and runs what the status
// calls for, so a resumed task finishes the way it would have — its onDone fires, and a sequence
// it belongs to advances (applyHook).
//
// The lookup is made when the task ends and not here, because a task is re-attached at start
// ahead of the charter that holds its rule.
//
// It answers whether the engine took the task: an engine that was stopped takes none (Stop).
func (tk *tracker) AdoptChain(subject, id, chain string, h task.Handle) bool {
	if h == nil || subject == "" {
		return false
	}
	return tk.track(flow.Task{ID: id, Subject: subject, Handle: h, Chain: chain})
}

// neverStarted is the event a completion hook reads for work that never started (track): the
// facts the engine holds itself, over whatever record stands at the task's id. A refused launch
// may have no record, or one its mirror has not written yet, and a hook must bind `status`,
// `err`, `flow` and `chain` either way.
func (tk *tracker) neverStarted(fp flow.Task, why string) entity.Event {
	ref := mirror.Ref(fp.ID)
	st := entity.Obj{}
	if ent, ok, _ := tk.store.Get(ref); ok {
		if o := entity.ToObj(ent.Payload); o != nil {
			st = o
		}
	}
	st["status"] = string(task.Failed)
	delete(st, mirror.OrphanedField) // the run before may have ended so; this one was refused
	if why != "" {
		st["err"] = why
	}
	if fp.Subject != "" {
		st["flow"] = fp.Subject
	}
	if fp.Chain != "" {
		st["chain"] = fp.Chain
	}
	// And the commit the firing was about, where the record does not say it: applyHook names the
	// firing by it, and a launch the engine refused fails before anything has mirrored its task.
	if _, ok := st["occurrence"]; !ok && fp.Occurrence != 0 {
		st["occurrence"] = fp.Occurrence
	}
	return entity.Event{Ref: ref, To: st.Payload()}
}

// matchFlow selects the live tasks a subject-Match addresses. This IS the flow
// primitive: a flow is not a stored key but the answer to "which live tasks are about
// entities matching this". A payload predicate (`value`) is applied by reading the subject
// entity.
func (tk *tracker) matchFlow(m match.Match) []flow.Task {
	all := tk.flow.Tasks()

	hasPredicate := m.HasPredicate()
	out := make([]flow.Task, 0, len(all))
	for _, fp := range all {
		ref, err := entity.ParseAddr(fp.Subject)
		if err != nil || !m.MatchRef(ref) {
			continue
		}
		if hasPredicate {
			// Unreadable is treated as non-matching: a field predicate that cannot be
			// evaluated must not select the flow. Skipping is the conservative answer.
			ent, ok, _ := tk.store.Get(ref)
			if !ok || !m.MatchEvent(entity.Event{Ref: ref, To: ent.Payload}) {
				continue
			}
		}
		out = append(out, fp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SelectFlow is the live tasks a selection names, sorted by id, signalling none of them. A
// selection is spelled as a suspension is — a charter, a rule of it, a subject — so what a
// listing shows is exactly what a suspension in the same words would hold now.
func (e *Engine) SelectFlow(sel suspend.Suspension) []flow.LiveTask {
	at := e.atSegs()
	var out []flow.LiveTask
	for _, fp := range e.flow.Tasks() {
		lt := fp.Listing()
		if sel.CoversCharter(at, lt.Rule) && sel.CoversSubject(subjectOf(fp.Subject)) {
			out = append(out, lt)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// HoldTask takes or lifts an operator's hold on one live task — an ad-hoc stop of that run,
// distinct from cancel, which is destructive, and from a suspension, which is durable. Taken, the
// task holds at its next boundary and says the hold is the operator's (heldBy), so a
// suspension's lift leaves it held. Lifted, the task runs from its boundary — unless a suspension
// holds it too, when the operator's hold is lifted and the task stays held; the route refuses that
// case before it gets here (TaskSuspended). Out-of-band control, honored at the boundary. False
// when the task is not live here.
func (tk *tracker) HoldTask(id string, hold bool) (flow.LiveTask, bool) {
	var held []string
	if !hold {
		fp, ok := tk.flow.Live(id)
		if !ok {
			return flow.LiveTask{}, false
		}
		held = tk.settled(fp.Rule, subjectOf(fp.Subject))
	}
	fp, ok := tk.flow.SetHold(id, func(fp *flow.Task) {
		fp.Operator = hold
		if !hold {
			fp.Suspended = held
		}
	})
	if !ok {
		return flow.LiveTask{}, false
	}
	switch {
	case hold:
		fp.Handle.Pause(flow.Actor)
	case len(held) == 0:
		fp.Handle.Resume(flow.Actor)
	}
	tk.recordHold(fp)
	return fp.Listing(), true
}

// TaskSuspended is what suspends one live task by id: what resuming it is refused naming, since
// resuming it would run covered work.
func (e *Engine) TaskSuspended(id string) []string {
	fp, ok := e.flow.Get(id)
	if !ok {
		return nil
	}
	return e.holding(mirror.TriggerOf(fp.Chain), subjectOf(fp.Subject))
}

// reap retires a task when its reflected entity reaches a terminal status, so
// Flows()/matchFlow see only in-flight work — no lingering completed handles. The same
// task:instance change a completion trigger reacts to also releases the handle. Keyed by task
// id, so this is one delete, with no scan of subjects.
func (tk *tracker) reap(ev entity.Event) {
	if !mirror.IsTaskish(ev.Ref) {
		return
	}
	status := entity.Str(ev.To, "status")
	if !task.TerminalStatus(status) {
		return
	}
	if !tk.isOpen() {
		return // taken once the engine is open (reapEnded)
	}
	// Retired here, in the order the records ended; the hook runs beside the loop, since a hook
	// can launch a task and one task's launch should not hold up another task's end.
	if fp, ok := tk.flow.Retire(ev.Ref.Name(), mirror.OccurrenceOf(ev.To)); ok {
		go tk.pay(fp, task.Status(status), ev)
	}
}

// reapLoop is the completion path: it watches the task records and, on each terminal status,
// retires the task and fires its completion hook. A task ends when its record says so and only
// then, so a task whose event stream drops stays live until its mirror has written how it
// ended. Replayed old terminals are harmless: retire finds no live entry for a task this engine
// never tracked, and leaves the entry of a later run that took the id (retire's occurrence).
func (tk *tracker) reapLoop(ctx context.Context, ch <-chan entity.Commit, unsub func()) {
	defer unsub()
	for {
		select {
		case <-ctx.Done():
			return
		case c, ok := <-ch:
			if !ok {
				return
			}
			for _, ev := range c.Changes {
				tk.reap(ev)
			}
		}
	}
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
