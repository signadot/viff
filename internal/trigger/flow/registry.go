package flow

import (
	"context"
	"sort"
	"sync"

	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// flowTask is one LIVE task: its id (for reap, by its record's ref), the subject it is
// about, and its governing handle (the control target — a *Task locally, a remote handle
// behind a runner URL later). The engine holds handles, not concrete tasks.
type Task struct {
	ID      string
	Subject string // the resolved subject this task is about — a flow is a query over these
	Handle  task.Handle
	// owed is what a rule's firing left owing on this task's end, and nil for a task no firing of
	// this engine started: one run by hand, or one re-attached after a restart. The registry
	// carries it and never reads it; whoever takes the task's end does (applyHook).
	Owed any
	// chain is this spawn's position in its trigger's action tree, as a KPATH: the trigger
	// name at the top, then review.onDone, review.onDone.onFailed, … So it is not a private
	// naming scheme but the address of the spawning Action inside the charter — which is
	// what makes a hook's spawn id distinct and deterministic, and what a reader (or, later,
	// a resume) can navigate back to the action that owns it.
	Chain string
	// occurrence is the commit that caused the firing this task belongs to (launch.Spec's
	// Occurrence), 0 where none did. It names the firing a run was about, on the record and in a
	// hook's trouble (recordHookTrouble). The engine's own copy says which run a record at the
	// task's id is about (reapEnded), and stands in for a record that does not say, because
	// nothing mirrored one before the hook ran — a launch the engine refused, whose task never
	// reached a runner.
	Occurrence int64
	// WHOSE HOLD it is at its boundary, since a pause is one bool in the runtime and two parties
	// take it: an operator's `flow suspend --task` (operator), and the suspensions that paused it
	// (suspended). A lift resumes only what nothing else holds, and `flow resume --task` does not
	// resume what a suspension holds. See heldBy.
	Operator  bool
	Suspended []string
}

// heldBy is who holds the task, the operator first: empty when nothing does.
func (fp Task) HeldBy() []string {
	var out []string
	if fp.Operator {
		out = append(out, HeldByOperator)
	}
	return append(out, fp.Suspended...)
}

// flowRegistry is the live tasks, keyed by task id, and the account of the engine's own work.
//
// A FLOW IS NOT STORED HERE: it is a QUERY over these tasks' subjects (see matchFlow), so "the
// tasks of demo:pr:1" and "…of every demo:pr" are the same operation at two settings —
// relational steering falls out of the selector rather than needing a second index. Keying by
// id also makes reap a delete and spawn-dedupe a lookup.
//
// closing says the engine's charter is being taken down (Close): nothing is launched, and the
// ends of the tasks that are running are still taken. halted says the engine was stopped (Stop):
// nothing of its own begins. work counts what may launch and is in progress (begin), hooks the
// ends being taken (beginHook), and ends the tasks retired whose end is not taken yet. closeCtx
// ends when the engine closes: a firing waits under it. dropped is why the live work was
// cancelled whole (CancelLive, Stop), "" until it is: a task tracked after that is cancelled as
// it arrives rather than run with nothing to own it. All guarded by mu, which work and hooks are
// added to under.
type Registry struct {
	mu       sync.Mutex
	live     map[string]Task
	closing  bool
	halted   bool
	work     sync.WaitGroup
	hooks    sync.WaitGroup
	ends     int
	closeCtx context.Context
	closeNow context.CancelFunc
	dropped  string
}

// add registers a live task, unless the work was dropped: then it answers why, and false.
func (r *Registry) Add(fp Task) (why string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dropped != "" {
		return r.dropped, false
	}
	r.live[fp.ID] = fp
	return "", true
}

// put registers a live task whatever the registry's state, and get reads one: for a caller
// standing a registry up by hand.
func (r *Registry) Put(fp Task) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.live[fp.ID] = fp
}

func (r *Registry) Get(id string) (Task, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fp, ok := r.live[id]
	return fp, ok
}

// isDropped says whether the live work was cancelled whole.
func (r *Registry) IsDropped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropped != ""
}

// owed is how many tasks were retired whose end is not taken yet.
func (r *Registry) EndsOwed() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ends
}

// HeldByOperator is how a task's `heldBy` names an operator's `flow suspend --task`.
const HeldByOperator = "operator"

// engineActor is the name the engine acts under on a task's handle: who paused, resumed or
// cancelled it, for the record. The engine is viff's own, so it is the system's.
const Actor = "system:trigger"

// retire atomically removes a live task by id, returning its flowTask. Whoever retires it
// (reap, or reapEnded for a record terminal before the task was tracked) is the one that
// applies its completion hook — the once-guard for it.
//
// ONLY FOR THE RUN THE RECORD IS ABOUT. occurrence is the firing the terminal record names
// (mirror.OccurrenceOf), and a task tracked with one is taken only by a record naming the same:
// an id names the work, so the run before left its terminal record at this address, and its
// event can reach reap after the next run took the id — a refused launch's mirror writing
// `failed` after track has already paid its hook and released the claim, or a terminal replayed
// from the watch's opening state after the engine opened and fired again. Checked here, under
// liveMu, and not before: a check made before the lock would let the entry change under it.
// A task tracked with none (adopted, or a firing no commit caused) has only its id to go by.
func (r *Registry) Retire(id string, occurrence int64) (Task, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fp, ok := r.live[id]
	if !ok || (fp.Occurrence != 0 && fp.Occurrence != occurrence) {
		return Task{}, false
	}
	delete(r.live, id)
	r.ends++ // owed from here, until applyHook has taken it (Busy)
	return fp, true
}

// retireHandle is retire scoped to a specific handle: it removes the entry only if the tracked
// handle still matches, and not a successor that took the id.
func (r *Registry) RetireHandle(id string, h task.Handle) (Task, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if fp, ok := r.live[id]; ok && fp.Handle == h {
		delete(r.live, id)
		r.ends++ // as retire
		return fp, true
	}
	return Task{}, false
}

// SubjectOf returns the subject a live task is about, or "" if the engine does not know
// it — a task spawned directly by `task run` genuinely has none, and one that has
// already been reaped is no longer live. A flow is a query over these subjects, so this is
// that query at its narrowest setting: one task.
func (r *Registry) SubjectOf(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live[id].Subject
}

// Flows lists the distinct subjects with in-flight tasks — a QUERY over the live
// registry, not a maintained index. Terminal tasks are reaped, so a subject drops off
// once its work finishes; the handles behind it are this engine's live tasks (control
// targets), not a durable membership view.
func (r *Registry) Flows() []string {
	r.mu.Lock()
	seen := make(map[string]bool, len(r.live))
	for _, fp := range r.live {
		seen[fp.Subject] = true
	}
	r.mu.Unlock()
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out) // deterministic for a CLI listing
	return out
}

// LiveTask is one live task as a flow listing reads it: its id, the rule of this engine that
// spawned it ("" for a task run by hand), the subject it is about, and who holds it.
type LiveTask struct {
	ID      string
	Rule    string
	Subject string
	HeldBy  []string
}

func (fp Task) Listing() LiveTask {
	return LiveTask{ID: fp.ID, Rule: mirror.TriggerOf(fp.Chain), Subject: fp.Subject, HeldBy: fp.HeldBy()}
}

// Live is one live task by id, when this engine tracks it.
func (r *Registry) Live(id string) (LiveTask, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fp, ok := r.live[id]
	return fp.Listing(), ok
}

// Handle is the handle one live task is controlled through, when this engine tracks it.
func (r *Registry) Handle(id string) (task.Handle, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fp, ok := r.live[id]
	return fp.Handle, ok
}

// CancelLive cancels every live task this engine tracks, and every one tracked after it, for
// the owner of an engine whose program is going away with the store it runs over — a scope
// being deleted. It answers the ids it cancelled.
//
// NO COMPLETION HOOK RUNS for them. Each is forgotten before its handle is cancelled, so the
// reaper that would apply its onCancelled finds nothing to retire: a hook is part of the program
// being deleted, and one run now would write into, or spawn work into, a scope that is gone.
func (r *Registry) CancelLive(reason string) []string {
	r.mu.Lock()
	live := r.live
	r.live = map[string]Task{}
	r.dropped = reason
	r.mu.Unlock()
	ids := make([]string, 0, len(live))
	for id, fp := range live {
		fp.Handle.Cancel(reason, Actor)
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// HeldBy is who holds a live task, empty when nothing does or the task is not live here.
func (r *Registry) HeldBy(id string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live[id].HeldBy()
}

// setHold changes a live task's hold under the registry lock and hands back the task as it now
// stands; false when the task is no longer live.
func (r *Registry) SetHold(id string, fn func(*Task)) (Task, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fp, ok := r.live[id]
	if !ok {
		return Task{}, false
	}
	fn(&fp)
	r.live[id] = fp
	return fp, true
}

// liveTasks is every live task, copied out of the registry.
func (r *Registry) Tasks() []Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Task, 0, len(r.live))
	for _, fp := range r.live {
		out = append(out, fp)
	}
	return out
}

// Running is a task an engine tracked when it was stopped (Stop): its id, the commit its firing
// was caused by (0 where none was), and the handle it is cancelled through.
type Running struct {
	ID         string
	Occurrence int64
	Handle     task.Handle
}

// Busy reports whether a task of the engine is running, or the end of one is still being taken.
func (r *Registry) Busy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.live) > 0 || r.ends > 0
}

// Running is the tasks the engine tracks.
func (r *Registry) Running() []Running {
	r.mu.Lock()
	defer r.mu.Unlock()
	return running(r.live)
}

func running(live map[string]Task) []Running {
	out := make([]Running, 0, len(live))
	for id, fp := range live {
		out = append(out, Running{ID: id, Occurrence: fp.Occurrence, Handle: fp.Handle})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Stopped reports whether the engine was stopped (Stop).
func (r *Registry) Stopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.halted
}

// begin counts a piece of work that may launch as in progress, and answers false where the
// engine is closing or was stopped: the work is then not done. The caller says when it is over
// (e.work.Done).
func (r *Registry) Begin() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing || r.halted {
		return false
	}
	r.work.Add(1)
	return true
}

// beginHook counts the taking of a task's end as in progress, and answers false where the engine
// was stopped: the end is then not taken here. The end was owed (retire, owe), and hookDone
// says it is taken.
func (r *Registry) BeginHook() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.halted {
		r.ends--
		return false
	}
	r.hooks.Add(1)
	return true
}

func (r *Registry) HookDone() {
	r.hooks.Done()
	r.mu.Lock()
	r.ends--
	r.mu.Unlock()
}

// owe counts the end of a task that was never live as owed, for a caller about to take it
// (applyHook): retire does it for one that was.
func (r *Registry) Owe() {
	r.mu.Lock()
	r.ends++
	r.mu.Unlock()
}

// isClosing reports whether the engine's charter is being taken down.
func (r *Registry) IsClosing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closing
}

// closeContext is the context that ends when the engine closes.
func (r *Registry) CloseContext() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeContextLocked()
	return r.closeCtx
}

func (r *Registry) closeContextLocked() {
	if r.closeCtx == nil {
		r.closeCtx, r.closeNow = context.WithCancel(context.Background())
	}
}

// shut closes the registry to new work and waits for what was in progress: nothing launches
// after it, and the ends of the tasks that are running are still taken.
func (r *Registry) Shut() {
	r.mu.Lock()
	r.closing = true
	r.closeContextLocked()
	closeNow := r.closeNow
	r.mu.Unlock()
	closeNow()
	r.work.Wait()
}

// reopen undoes shut.
func (r *Registry) Reopen() {
	r.mu.Lock()
	r.closing = false
	r.closeCtx, r.closeNow = nil, nil
	r.mu.Unlock()
}

// halt stops the registry for good: nothing begins, the work and the ends in progress are waited
// for, and the tasks that were live are handed back, dropped for why.
func (r *Registry) Halt(why string) []Running {
	r.mu.Lock()
	r.closing, r.halted = true, true
	r.closeContextLocked()
	closeNow := r.closeNow
	r.mu.Unlock()
	closeNow()
	r.work.Wait()
	r.hooks.Wait()

	r.mu.Lock()
	live := r.live
	r.live = map[string]Task{}
	r.dropped = why
	r.mu.Unlock()
	return running(live)
}

// newFlowRegistry is an empty registry, open.
func NewRegistry() *Registry { return &Registry{live: map[string]Task{}} }

// begun marks work begun with begin as over.
func (r *Registry) Begun() { r.work.Done() }
