package trigger

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// SetSuspensions gives the engine its scope's table, which it asks wherever work would make
// progress. An engine with none suspends nothing.
func (e *Engine) SetSuspensions(t *suspend.Table) {
	e.susp = t
	if t == nil {
		return
	}
	t.Attach(e)
}

func (e *Engine) SuspensionsLoaded() {
	e.releaseTasks()
	e.releaseLaunches()
	e.signalLift()
	e.reArm(func(string) bool { return true })
}

func (e *Engine) Suspended() {
	e.withdrawHeld()
	e.holdTasks()
}

func (e *Engine) Lifting() {
	e.releaseTasks()
	e.releaseLaunches()
	e.signalLift()
}

func (e *Engine) Lifted(s suspend.Suspension) {
	at := e.atSegs()
	e.reArm(func(rule string) bool { return s.CoversCharter(at, rule) })
}

// holding is the ids of the suspensions holding the work a rule does about a subject in this
// engine now — rule "" for work no rule started, a zero subject for work about none. Empty is
// "not suspended". Asked wherever work would make progress; never in subject selection, which is
// what decides a question has gone moot, so a suspension there would moot work rather than hold it.
//
// A suspension being lifted still counts here: until the lift has released what it held, a new
// firing about its work would run beside the launch a hook parked rather than after it.
func (e *Engine) holding(rule string, subj entity.Ref) []string {
	return e.held(rule, subj, false, false)
}

// holdingRule is holding for the rule about every subject: what the top of evaluate asks, before
// firstSight records the commit, since no subject has been selected there to ask about.
func (e *Engine) holdingRule(rule string) []string {
	return e.held(rule, entity.Ref{}, true, false)
}

// settled is holding without the suspensions being lifted: what the paths a lift releases ask —
// a paused task resuming, a parked launch starting, a withdrawn question asked again — so they
// go ahead while new firings are still refused.
func (e *Engine) settled(rule string, subj entity.Ref) []string {
	return e.held(rule, subj, false, true)
}

func (e *Engine) held(rule string, subj entity.Ref, whole, settled bool) []string {
	if e.susp == nil {
		return nil
	}
	loaded, cands := e.susp.Covering(e.atSegs(), rule, subj, whole, settled)
	if !loaded {
		return []string{suspend.NotLoaded}
	}
	var out []string
	for _, s := range cands {
		for _, who := range s.Holders() {
			if e.mayHold(who, rule, subj) {
				out = append(out, s.ID())
				break
			}
		}
	}
	sort.Strings(out) // one order, so a task's holders compare and its record does not churn
	return out
}

// mayHold reports whether a holder's suspension covers this work, asked NOW rather than when the
// suspension was written, so a wildcard's reach does not grow as owners appear beneath it: from
// the charter side, control over the charter; from the subject side, control at the subject. A
// rule the system installed is the system's to suspend, from either side. A check the mirror
// cannot answer covers, as a perms check that cannot be answered refuses: the work stays held.
func (e *Engine) mayHold(holder, rule string, subj entity.Ref) bool {
	if entity.IsSystem(holder) {
		return true
	}
	if rule != "" && entity.IsSystem(e.OwnerOf(rule)) {
		return false
	}
	if entity.PolicyOf(e.store) == nil {
		return true // a store that attributes nothing has nobody to refuse
	}
	holds := func(ref entity.Ref) bool {
		ok, err := entity.Holds(e.store, holder, entity.Control, ref)
		return err != nil || ok
	}
	if rule != "" && holds(e.charterPlace(rule)) {
		return true
	}
	return subj != (entity.Ref{}) && holds(subj)
}

// charterPlace is the node control over a rule's charter is held at: a package's address, or a
// baseline or scope rule's own record.
func (e *Engine) charterPlace(rule string) entity.Ref {
	if e.confine.Confined() {
		return entity.RefAt(e.confine.Path()...)
	}
	return charter.RuleRef("", rule)
}

// atSegs is this engine's charter address as segments, none for an unaddressed charter.
func (e *Engine) atSegs() []string {
	if !e.confine.Confined() {
		return nil
	}
	return e.confine.Path()
}

// ask poses a firing's gate question and waits for its answer, for as long as the work it is
// about is not suspended. Each pose has a context of its own under the mootness context, so a
// suspension withdraws the question — the record goes orphaned with the suspension as its `why`
// and keeps its ballots and its deadline stamp — while the firing keeps its flight and waits for
// the lift. Then, if the rule still selects the subject, it asks the same question again under
// the same id, joining what was cast, with the time it had left on its clock. Mootness still ends
// a suspended firing, since the pose sits under it.
func (e *Engine) ask(wctx context.Context, fl *flight, t rules.Trigger, subj entity.Ref, d task.GateQuestion) (task.Resolution, error) {
	tool := task.ToolUse{Name: "viff:trigger:" + t.Name}
	for withdrawn := false; ; {
		if !e.awaitLift(wctx, t.Name, subj) {
			return task.Resolution{By: task.ByCancelled, Question: d}, context.Cause(wctx)
		}
		if withdrawn {
			if !e.stillSelects(t, subj) {
				err := fmt.Errorf("%s no longer selects %s, so the question it asked is moot", t.Name, subj)
				return task.Resolution{By: task.ByCancelled, Question: d}, err
			}
			e.resumeClock(d.ID)
		}
		pctx, cancel := context.WithCancelCause(wctx)
		done := fl.posing(cancel)
		// Asked again once the pose is registered: a suspension landing between the wait above and
		// here has already walked the flights, and would otherwise be missed.
		if held := e.settled(t.Name, subj); len(held) > 0 {
			cancel(suspend.Error{IDs: held})
		}
		res, err := e.resolver.Resolve(pctx, d, tool)
		done()
		var susp suspend.Error
		if err != nil && wctx.Err() == nil && errors.As(context.Cause(pctx), &susp) {
			cancel(nil)
			e.tracef("gate %s on %s: %v", d.ID, subj, susp)
			fl.setWithdrawn(susp.IDs)
			withdrawn = true
			continue
		}
		fl.setWithdrawn(nil)
		cancel(nil)
		return res, err
	}
}

// awaitLift waits until the work is not suspended, or ctx ends; false means it ended.
func (e *Engine) awaitLift(ctx context.Context, rule string, subj entity.Ref) bool {
	for {
		lifted := e.liftSignal() // before the question, so a lift in between still wakes it
		if len(e.settled(rule, subj)) == 0 {
			return true
		}
		select {
		case <-lifted:
		case <-ctx.Done():
			return false
		}
	}
}

// liftSignal is closed at the next lift.
func (e *Engine) liftSignal() <-chan struct{} {
	e.liftMu.Lock()
	defer e.liftMu.Unlock()
	if e.lifted == nil {
		e.lifted = make(chan struct{})
	}
	return e.lifted
}

// signalLift wakes everything waiting on a lift.
func (e *Engine) signalLift() {
	e.liftMu.Lock()
	defer e.liftMu.Unlock()
	if e.lifted != nil {
		close(e.lifted)
	}
	e.lifted = make(chan struct{})
}

// withdrawHeld withdraws every question a firing of this engine is asking about work now held.
func (e *Engine) withdrawHeld() {
	for _, f := range e.flights() {
		if held := e.settled(f.rule, f.subj); len(held) > 0 {
			f.withdraw(suspend.Error{IDs: held})
		}
	}
}

// resumeClock gives a withdrawn question the time it had left, from now.
func (e *Engine) resumeClock(id string) {
	if err := mirror.ResumeDeadline(e.store, id, time.Now()); err != nil {
		e.logger.Warn("a withdrawn question's deadline could not be moved to its lift",
			"question", id, "err", err)
	}
}

// setHold changes a live task's hold under the registry lock and hands back the task as it now
// stands; false when the task is no longer live.
func (e *Engine) setHold(id string, fn func(*flowTask)) (flowTask, bool) {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	fp, ok := e.live[id]
	if !ok {
		return flowTask{}, false
	}
	fn(&fp)
	e.live[id] = fp
	return fp, true
}

// recordHold writes who holds a task onto its record, and removes it when nothing does. Only onto
// a record that exists: a task this engine adopted with no record gets none invented for it.
func (e *Engine) recordHold(fp flowTask) {
	ref := mirror.Ref(fp.id)
	var v entity.Payload
	if by := fp.heldBy(); len(by) > 0 {
		v = entity.Val(by)
	}
	_, _, _ = e.store.Write(entity.Write{
		At:    ref.At(mirror.HeldByField),
		Value: v,
		When:  []entity.Require{{At: ref.At(), Pattern: entity.Present()}},
	})
}

// holdTasks has every live task say which suspensions hold it now, and holds at its next boundary
// the ones nothing held before. A task already held — by the operator, or by another suspension —
// is not paused again, but a suspension that also covers it is named on it, so its record and a
// listing count what each suspension holds.
func (e *Engine) holdTasks() {
	for _, fp := range e.liveTasks() {
		held := e.settled(mirror.TriggerOf(fp.chain), subjectOf(fp.subject))
		if len(held) == 0 || slices.Equal(held, fp.suspended) {
			continue
		}
		var was bool
		fp, ok := e.setHold(fp.id, func(fp *flowTask) {
			was = fp.operator || len(fp.suspended) > 0
			fp.suspended = held
		})
		if !ok {
			continue
		}
		if !was {
			fp.h.Pause(engineActor)
		}
		e.recordHold(fp)
	}
}

// releaseTasks resumes every live task a suspension held that none holds now, unless an operator
// holds it too: a lift resumes only what the suspension paused.
func (e *Engine) releaseTasks() {
	for _, fp := range e.liveTasks() {
		if len(fp.suspended) == 0 {
			continue
		}
		held := e.settled(mirror.TriggerOf(fp.chain), subjectOf(fp.subject))
		fp, ok := e.setHold(fp.id, func(fp *flowTask) { fp.suspended = held })
		if !ok || len(held) > 0 {
			continue
		}
		if !fp.operator {
			fp.h.Resume(engineActor)
		}
		e.recordHold(fp)
	}
}

// liveTasks is every live task, copied out of the registry.
func (e *Engine) liveTasks() []flowTask {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	out := make([]flowTask, 0, len(e.live))
	for _, fp := range e.live {
		out = append(out, fp)
	}
	return out
}

// parkedLaunch is launchSpawn's arguments, held until the work they are about is released.
type parkedLaunch struct {
	a          action.Action
	chain      string
	subj       entity.Ref
	binding    launch.Binding
	occurrence int64
	passed     []launch.Passed
	within     [][]string // the firing's narrowing (launch); none on one read back from its record
}

// park holds a launch, and records it (recordParked).
func (e *Engine) park(l parkedLaunch) {
	e.parkMu.Lock()
	e.parked = append(e.parked, l)
	e.parkMu.Unlock()
	e.recordParked(l)
}

// parkedIn reports whether an element of the sequence at chain has its launch parked about subj:
// the run is in flight there, and the task the lift starts carries it on.
func (e *Engine) parkedIn(chain string, subj entity.Ref) bool {
	e.parkMu.Lock()
	defer e.parkMu.Unlock()
	for _, l := range e.parked {
		if c, _, ok := ids.SeqIndexOf(l.chain); ok && c == chain && l.subj == subj {
			return true
		}
	}
	return false
}

// Parked is how many launches this engine is holding.
func (e *Engine) Parked() int {
	e.parkMu.Lock()
	defer e.parkMu.Unlock()
	return len(e.parked)
}

// releaseLaunches starts, in the order they were parked, every launch nothing holds now, and keeps
// the rest.
func (e *Engine) releaseLaunches() {
	// A SHUT ENGINE STARTS NOTHING. Until it is open its parked launches stand where a settle
	// finds them (parkedAt, parkedIn), and a lift that comes meanwhile is caught up with as the
	// engine opens (open): a launch taken up here would be neither parked nor live while it
	// starts, and the claim waiting on it would be settled as a task that was lost.
	if !e.isOpen() {
		return
	}
	if !e.begin() {
		return // the engine was stopped, and its parked launches dropped (Stop)
	}
	defer e.work.Done()
	e.parkMu.Lock()
	all := e.parked
	e.parked = nil
	e.parkMu.Unlock()
	var kept []parkedLaunch
	for _, l := range all {
		if len(e.settled(mirror.TriggerOf(l.chain), l.subj)) > 0 {
			kept = append(kept, l)
			continue
		}
		h, err := e.launch(l.a, l.chain, l.subj, l.binding, l.occurrence, l.passed, l.within)
		if h == nil && err == nil && len(e.settled(mirror.TriggerOf(l.chain), l.subj)) > 0 {
			// A suspension landed between the check above and the start, which refuses under
			// one (startHooked): the launch is held again, and not one that started nothing.
			kept = append(kept, l)
			continue
		}
		e.forgetParked(l.id(e))
		if err != nil {
			e.logger.Warn("a parked launch did not start", "chain", l.chain, "subject", l.subj.String(), "err", err)
		}
		// The claim a hooked spawn took rode with the parked launch (applyOne); a launch that
		// started nothing leaves no task to release it.
		if l.a.Hooked() && h == nil {
			e.releaseRun(l.chain, l.subj)
		}
		// And a sequence's element that started nothing leaves no task to carry its run on: the
		// run ends here, with the reason, as one whose element failed off a completion does
		// (failResumed).
		if carrier, _, ok := ids.SeqIndexOf(l.chain); ok && h == nil {
			if err == nil {
				err = errNotStarted
			}
			e.recordHookTrouble(l.subj, l.chain, "", l.occurrence, err)
			e.publishSeq(carrier, 0, l.subj, entity.Obj{seqEnded: seqEndedError, seqReason: err.Error()})
			e.releaseRun(carrier, l.subj)
		}
	}
	if len(kept) > 0 {
		e.parkMu.Lock()
		e.parked = append(kept, e.parked...)
		e.parkMu.Unlock()
	}
}

// reArm arms again every installed rule covers names, so each replays the world as it stands:
// a subtree watch opened again replays its opening state as a commit, and a root-loop engine
// evaluates the rule at the head.
//
// What the rule has been evaluated at from the head on is first forgotten. A skip before
// firstSight records nothing for a rule suspended whole, but a rule suspended about some subjects
// goes on evaluating the others, and a sibling's commit landing while a lift drains records the
// head the replay would arrive at — refusing the one evaluation that sees the subject it skipped.
func (e *Engine) reArm(covers func(rule string) bool) {
	e.trigMu.Lock()
	trigs := make([]rules.Trigger, 0, len(e.triggers))
	for _, t := range e.triggers {
		if covers(t.Name) {
			trigs = append(trigs, t)
		}
	}
	e.trigMu.Unlock()
	if len(trigs) == 0 || e.bgctx == nil {
		return // not observing yet: arming the rule is what starting does
	}
	head := e.store.Rev()
	for _, t := range trigs {
		e.seenMu.Lock()
		if s := e.seen[t.Name]; s != nil {
			s.forgetFrom(head)
		}
		e.seenMu.Unlock()
		if e.subtree {
			// Back to pending, its watches stopped, for the reconciler to open again: the
			// opening state they replay is the world as it stands (reconcile.go).
			e.disarm(t.Name, "armed again after a lift")
			continue
		}
		go e.evaluate(e.bgctx, t, entity.Commit{Rev: head})
	}
	if e.subtree {
		e.kick()
	}
}

// disarm takes an armed rule back to pending with its watches stopped, for the reconciler to
// arm again; a rule not armed is left as it is.
func (e *Engine) disarm(name, why string) {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	for i, t := range e.triggers {
		if t.Name != name {
			continue
		}
		e.triggers = slices.Delete(slices.Clone(e.triggers), i, i+1)
		e.stopWatchers(name)
		e.hold(t, cause{causePass, why})
		return
	}
}

// HeldNow is everything this engine holds under suspensions now, each piece once however many
// suspensions cover it: the live tasks a suspension holds, and how many questions are withdrawn
// and launches parked.
func (e *Engine) HeldNow() (tasks []LiveTask, questions, launches int) {
	for _, fp := range e.liveTasks() {
		if len(fp.suspended) > 0 {
			tasks = append(tasks, fp.live())
		}
	}
	for _, f := range e.flights() {
		f.mu.Lock()
		if len(f.withdrawn) > 0 {
			questions++
		}
		f.mu.Unlock()
	}
	return tasks, questions, e.Parked()
}

// Holds is what this engine holds for one suspension now: live tasks it paused, questions it has
// withdrawn, and launches parked that it covers.
func (e *Engine) Holds(id string) (tasks, questions, launches int) {
	for _, fp := range e.liveTasks() {
		if slices.Contains(fp.suspended, id) {
			tasks++
		}
	}
	for _, f := range e.flights() {
		f.mu.Lock()
		if slices.Contains(f.withdrawn, id) {
			questions++
		}
		f.mu.Unlock()
	}
	e.parkMu.Lock()
	parked := append([]parkedLaunch(nil), e.parked...)
	e.parkMu.Unlock()
	for _, l := range parked {
		if slices.Contains(e.settled(mirror.TriggerOf(l.chain), l.subj), id) {
			launches++
		}
	}
	return tasks, questions, launches
}

// Names reports whether a suspension names anything this engine runs: an installed rule of its
// charter, or — for every rule of every charter — the work no rule started too. A suspension that
// names nothing anywhere holds nothing, and its listing says so; a package moved or a rule renamed
// leaves one behind.
func (e *Engine) Names(s suspend.Suspension) bool {
	if s.EveryCharter() && s.Rule == suspend.Every {
		return true
	}
	at := e.atSegs()
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	for _, set := range [][]rules.Trigger{e.triggers, e.pendingTriggers()} {
		for _, t := range set {
			if s.CoversCharter(at, t.Name) {
				return true
			}
		}
	}
	return false
}

// SuspendedWhole is what holds a rule about every subject, when something does: what the charter
// listing marks a rule with.
func (e *Engine) SuspendedWhole(rule string) []string {
	return e.holdingRule(rule)
}

// recordsCompletion reports whether a chain is a completion hook's or a sequence step's: work
// that records what a task did, whose writes land under a suspension while its launches park.
func recordsCompletion(chain string) bool {
	segs := strings.FieldsFunc(chain, func(r rune) bool { return r == '.' || r == '[' || r == ']' })
	for _, seg := range segs[min(1, len(segs)):] { // past the rule's own name
		switch seg {
		case "onDone", "onFailed", "onCancelled", ids.SeqField:
			return true
		}
	}
	return false
}

// subjectOf is a live task's subject as an address; zero for a task about none.
func subjectOf(s string) entity.Ref {
	ref, _ := entity.ParseAddr(s)
	return ref
}

// errNotStarted is why a run ends whose parked element the lift could not start.
var errNotStarted = errors.New("the launch a suspension held started no task when it lifted")
