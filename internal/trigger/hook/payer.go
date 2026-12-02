package hook

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/apply"
	"go.viff.dev/viff/internal/trigger/claims"
	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/writes"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// payer pays what a rule's firing owes on a task's end, once: the completion hook of the action
// that spawned the task, the advance of a sequence the task was an element of, and the release
// of the claim the spawn took on its subject (applyHook).
//
// THE PROMISE, and where it holds. Within one process an end is paid exactly once: only the
// caller that retired the task from the registry pays it (flow.Registry.Retire), and a task that
// never started is paid by the one call that tracked it. Across a restart the registry is gone,
// and what stands for an end not yet paid is the claim in the store: the spawn took it before the
// firing wrote anything (apply), and the pay releases it after the hook's own writes. So a
// restart finds a claim for every end still owed, and Settle pays those whose task is neither
// live nor parked. An end whose claim was released is never paid again. An end whose hook wrote
// and whose release had not landed when the viff went down is paid again by Settle: across a
// crash in that window the pay is at least once, and it is the hook's writes being repeatable
// that makes it harmless.
//
// It also holds what a hold refused (refused): a firing refused while a hooked task ran or stood
// between its end and its hook, which the release owes the subject as one evaluation.
type Payer struct {
	Store  entity.Store
	Writer *writes.Writer
	Claims *claims.Book
	Flow   *flow.Registry
	Apply  *apply.Applier
	Logger *slog.Logger
	Trace  func(format string, a ...any)

	// refused holds the (rule, subject) pairs a HOLD refused a firing of: a hooked task running
	// (working), or standing between its end and its hook's write (heldForHook). The subject is
	// owed one evaluation at the head once the hold is off (reconsider), so a change made while it
	// was held is not lost. refusedMu covers the check that records (heldOff) and the release
	// that takes (released), so neither slips between the other's two halves.
	refusedMu sync.Mutex
	refused   map[string]bool

	// settleUnread says a claim was left unsettled because the store did not answer: the
	// settle's own, read and written by its one goroutine (settleLeft).
	settleUnread bool

	Owner      func() string                            // the engine's id owner
	Rule       func(name string) (rules.Trigger, bool)  // the rule armed or pending
	Reader     func(rule string) entity.Store           // the store as the rule reads it
	Reconsider func(rule string, subj entity.Ref)       // fire the rule about the subject again, at the head
	ParkedAt   func(chain string, subj entity.Ref) bool // a suspension holds this launch
	ParkedIn   func(chain string, subj entity.Ref) bool // a suspension holds a launch of this sequence
}

// Opening an engine, and settling what the last viff left it.
//
// AN ENGINE FIRES NOTHING AND TAKES NO TASK'S END UNTIL IT IS OPEN. It opens once its charter is
// restored, the tasks the last viff left it have been handed over, and the claims that viff
// left it are settled. Until then its rules stand pending and its tasks stand live, whatever
// their records say. So while it settles, nothing else of the engine runs: every claim it finds
// under its owner prefix is the last viff's, a task that is live is one that viff left
// running, and a rule is in the charter or it is not.
//
// A CLAIM MEANS VIFF OWES SOMETHING: a hook to run when a task ends, or a sequence to carry on.
// While viff runs, the debt is paid when the task's record ends (reap). A claim the last viff
// left with no task behind it — it ended between a task's end and what was owed for it, or the
// task ended with it — is paid here.
//
// It is paid by ending the task again, from its record, through the path a live task's end
// takes (applyHook): the rule's hook runs, a sequence advances or stops, and the claim is
// released. So a hook may run a second time, where viff ended after it ran and before the
// claim came off. A sequence's element is not started a second time by a second end of the
// element before it, since an end advances a run only while `step` has not passed its element
// (resumeSeq).

// settleLeft settles every claim standing under this engine's owner prefix, spawn claims and
// then the run claims that still stand, since an element's own claim settles its run. A claim
// left unsettled because the store did not answer for it, or for what says how to pay it, holds
// its subject for as long as this viff instance runs. So the claims are listed and settled again until
// the store has answered for each, for as long as the engine runs, and the engine stays shut
// meanwhile. A read the store refused is not asked again (unsettled).
func (hp *Payer) Settle(ctx context.Context) bool {
	for wait := 250 * time.Millisecond; ; wait = min(2*wait, 8*time.Second) {
		claims, err := entity.BelowErr(hp.Store, func(r entity.Ref) bool {
			return r.ChildOf(entity.ViffRoot, mirror.System, mirror.ClaimKind)
		}, 1, entity.ViffRoot, mirror.System, mirror.ClaimKind)
		hp.settleUnread = false
		if err != nil {
			hp.Logger.Warn("the claims the last viff left could not be listed", "err", err)
			hp.settleUnread = true
		}
		for _, spawns := range []bool{true, false} {
			for _, claim := range claims {
				if ctx.Err() != nil {
					return false
				}
				if ids.OwnerOf(claim.Ref.Name()) != hp.Owner() {
					continue
				}
				if (entity.Str(claim.Payload, mirror.ClaimOfField) == mirror.ClaimOfSpawn) == spawns {
					hp.SettleClaim(claim)
				}
			}
		}
		if !hp.settleUnread {
			return true
		}
		hp.Logger.Warn("the claims the last viff left could not all be read; the engine stays shut and asks again")
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
}

// unsettled notes a claim left unsettled for a read that failed with err. A read the store did
// not answer is asked again (settleLeft). One it refused is not: asking again gets the same
// answer, and the claim stands with the engine open.
func (hp *Payer) unsettled(err error) {
	if !errors.Is(err, entity.ErrForbidden) {
		hp.settleUnread = true
	}
}

// errRestarted is why a run stops at an element that spawns nothing: it reads the facts of the
// task before it, or of the firing, and a restart has neither to hand.
var ErrRestarted = errors.New("viff restarted before this element ran")

// settleClaim pays what one claim the last viff left is owed, and reports whether there was
// anything to pay. The claim is one this engine's rules took: its id carries the engine's owner
// prefix (Owner).
//
// A hooked spawn's claim is settled by its own task, whose id is the claim's. A sequence's run
// claim is settled by its element in flight, the one at `step`:
//
//	the run is recorded ended, or done   the claim is released, and nothing runs
//	its task's record says done          the run advances, and the next element runs
//	it says anything else terminal       the run stops, and the element's off-ramp hook runs
//	it spawns, and no record says an end as failed, orphaned: the run stops, its onFailed runs
//	it spawns nothing                    the run stops, ended in error, saying why
//	every element has completed, and
//	the run is not recorded done         the sequence's onDone is owed, and runs
//
// THE RECORD IS THE CLAIM'S OWN TASK'S only where its `occurrence` is no earlier than the
// claim's: a task's id is the same from one run to the next, so the record found at it may be
// of the run before, where viff ended between taking the claim and starting the task.
//
// A claim whose rule is in the charter and not armed is settled as any other: its task ran. One
// whose rule is not in the charter is released, and nothing runs.
//
// A claim is paid only while it still stands as it was listed: settling one claim can release
// another, and a hook it runs can take that address again.
func (hp *Payer) SettleClaim(claim entity.Entity) bool {
	id := claim.Ref.Name()
	chain := entity.Str(claim.Payload, "chain")
	subj, err := entity.ParseAddr(entity.Str(claim.Payload, "flow"))
	if err != nil || chain == "" {
		// Nothing says what it is a claim of: nothing is owed that can be found.
		hp.Writer.Write(claim.Ref.At(), nil)
		return true
	}
	if ids.SpawnID(hp.Owner(), ids.ChainID(chain), subj) != id {
		return false // another engine's: this one's rules take no claim at that id
	}
	// Still standing as listed.
	now, ok, err := hp.Store.Get(claim.Ref)
	if err != nil {
		hp.Logger.Warn("a claim could not be settled: it could not be read", "claim", id, "err", err)
		hp.unsettled(err)
		return false
	}
	if !ok || entity.Str(now.Payload, claims.TakenField) != entity.Str(claim.Payload, claims.TakenField) {
		return false
	}
	since := mirror.OccurrenceOf(claim.Payload)
	if entity.Str(claim.Payload, mirror.ClaimOfField) == mirror.ClaimOfSpawn {
		if _, live := hp.Flow.Live(id); live {
			return false // its end pays it
		}
		if hp.ParkedAt(chain, subj) {
			return false // a suspension holds its launch, and the lift starts the task that pays it
		}
		return hp.SettleTask(id, subj, chain, since)
	}
	return hp.settleRun(subj, chain, since)
}

// settleRun settles a sequence's run claim at chain about subj, taken at the commit since.
func (hp *Payer) settleRun(subj entity.Ref, chain string, since int64) bool {
	// A task of the run that is live carries it on when it ends: the element an earlier settle
	// advanced the run to.
	for _, fp := range hp.Flow.Tasks() {
		if c, _, ok := ids.SeqIndexOf(fp.Chain); ok && c == chain && fp.Subject == subj.String() {
			return false
		}
	}
	// And so does one whose launch a suspension holds, when the lift starts it.
	if hp.ParkedIn(chain, subj) {
		return false
	}
	rule := mirror.TriggerOf(chain)
	var carrier *action.Action
	if t, ok := hp.Rule(rule); ok {
		carrier, _ = rules.Navigate(t, chain)
	}
	if carrier == nil || len(carrier.Seq) == 0 {
		hp.Trace("settle %s: no sequence stands at the chain; its claim on %s is released", chain, subj)
		hp.Claims.Release(chain, subj)
		return true
	}
	// Where the run has got to is the subject's to say, and a subject unread says nothing: the
	// claim stands, to be settled again (settleLeft).
	facts, err := hp.Apply.ReadSeqFacts(chain, subj)
	if err != nil {
		hp.Logger.Warn("a run's claim could not be settled: its subject could not be read", "chain", chain, "subject", subj.String(), "err", err)
		hp.unsettled(err)
		return false
	}
	if got := entity.Str(facts, apply.SeqShape); got != "" && got != hp.Apply.ShapeOf(chain) {
		hp.Trace("settle %s: the sequence changed while it was running; its claim on %s is released", chain, subj)
		hp.Claims.Release(chain, subj)
		return true
	}
	if d := entity.Get(facts, apply.SeqDone); entity.Str(facts, apply.SeqEnded) != "" || d != nil && d.Bool {
		// The run's conclusion is on record, written after everything it owed but its claim: a
		// stop ahead of the release (stopSeq), with the off-ramp's hook its element's own
		// claim's to pay, and `done` after the sequence's onDone (finishSeq).
		hp.Claims.Release(chain, subj)
		return true
	}
	step, _ := apply.StepIn(facts)
	last := len(carrier.Seq) - 1
	if step > last {
		// Every element completed: the sequence's own onDone, about what a finish is about: the
		// end of the run's last task, or the subject where it had none.
		ev := entity.Event{Ref: subj}
		if ent, ok, err := hp.Store.Get(subj); err == nil && ok {
			ev.To = ent.Payload
		}
		for i := last; i >= 0; i-- {
			if carrier.Seq[i].Spawn == nil {
				continue
			}
			ref := mirror.Ref(ids.SpawnID(hp.Owner(), ids.ChainID(ids.SeqChain(chain, i)), subj))
			if ent, ok, err := hp.Store.Get(ref); err == nil && ok && mirror.OccurrenceOf(ent.Payload) >= since {
				ev = entity.Event{Ref: ref, To: ent.Payload}
			}
			break
		}
		hp.Apply.FinishSeq(chain, *carrier, hp.hookOccasion(rule, ev), subj, refs.FromCause)
		return true
	}
	el, elChain := carrier.Seq[step], ids.SeqChain(chain, step)
	if el.Spawn == nil {
		hp.Apply.RecordHookTrouble(subj, elChain, "", 0, ErrRestarted)
		hp.Apply.PublishSeq(chain, 0, subj, entity.Obj{apply.SeqEnded: apply.SeqEndedError, apply.SeqReason: ErrRestarted.Error()})
		hp.Claims.Release(chain, subj)
		return true
	}
	return hp.SettleTask(ids.SpawnID(hp.Owner(), ids.ChainID(elChain), subj), subj, elChain, since)
}

// settleTask ends the task at id again, from its record, as the end of a task the engine tracks
// is taken, and reports whether it did. A record that stands with no end is given one, failed
// and orphaned: nothing is running the task and nothing will say how it ended. Where no record
// of this run stands (since), none is written, and the end is handed to the hook as it would
// have read.
func (hp *Payer) SettleTask(id string, subj entity.Ref, chain string, since int64) bool {
	ref := mirror.Ref(id)
	st := entity.Obj{}
	ent, ok, err := hp.Store.Get(ref)
	if err != nil {
		hp.Logger.Warn("a claim could not be settled: its task's record could not be read", "task", id, "err", err)
		hp.unsettled(err)
		return false
	}
	if ok && mirror.OccurrenceOf(ent.Payload) < since {
		ok = false // the run before's
	}
	if ok {
		if o := entity.ToObj(ent.Payload); o != nil {
			st = o
		}
	}
	status, _ := st["status"].(string)
	if !task.TerminalStatus(status) {
		end := mirror.Orphaned(mirror.OrphanedNoAccount)
		if ok {
			// Through the one write of an end: a run that ended meanwhile keeps the end it has,
			// and that end is the one handed on.
			stands, landed, err := mirror.WriteEnd(hp.Store, id, mirror.RunOf(ent.Payload), end.Payload())
			if err != nil {
				hp.Logger.Warn("write failed; the reaction did not land", "at", ref.String(), "err", err)
			}
			if o := entity.ToObj(stands); err == nil && !landed && o != nil && task.TerminalStatus(entity.Str(stands, "status")) &&
				mirror.RunOf(stands) == mirror.RunOf(ent.Payload) {
				hp.Flow.Owe()
				hp.Pay(flow.Task{ID: id, Subject: subj.String(), Chain: chain}, task.Status(entity.Str(stands, "status")), entity.Event{Ref: ref, To: stands})
				return true
			}
		}
		for k, v := range end {
			st[k] = v
		}
		if _, said := st["flow"]; !said {
			st["flow"] = subj.String()
		}
		if _, said := st["chain"]; !said {
			st["chain"] = chain
		}
		status = string(task.Failed)
	}
	hp.Flow.Owe()
	hp.Pay(flow.Task{ID: id, Subject: subj.String(), Chain: chain}, task.Status(status), entity.Event{Ref: ref, To: st.Payload()})
	return true
}

// working reports whether this trigger already has a live task about this subject.
//
// It completes the firing guard, which is otherwise too short-lived: claimFlight is held for
// the duration of the firing FUNCTION, but a firing that spawns hands off work that outlives
// it — the function returns as soon as the task starts. Every commit meanwhile re-selects
// the subject, because the write that would release it is what the task has not finished
// doing yet.
//
// Nothing new is prevented by this: spawnHooked already refuses to start a second task
// under an id that is live, and the id is a pure function of (chain, subject). What changes is
// WHEN the refusal happens — before the gates rather than after them, so a firing for work
// already under way does not put a question on the docket, spend budget, or re-apply a patch
// on the way to being told no.
//
// It asks about the id the top-level action's spawn WOULD use, which is the same id
// spawnLabel publishes on the gate. A sequence is not asked about here: it keeps its own
// durable run claim (startSeq), which is the same idea one level down.
func (hp *Payer) working(t rules.Trigger, subj entity.Ref) bool {
	if t.Action.Spawn == nil {
		return false // nothing it starts could still be running
	}
	id := ids.SpawnID(hp.Owner(), ids.ChainID(t.Name), subj)
	_, live := hp.Flow.Get(id)
	return live
}

// heldForHook is working as the store knows it: whether a task of the top-level action's spawn
// about subj holds the subject until its completion hook has run — the claim applyOne takes and
// applyHook releases. Asked where working is, before the gates, and answered from the store
// rather than the live registry, so it holds across a restart and through the moment between a
// task ending and its hook writing, where the registry has already let the id go. The claim
// itself settles a race; this spares a question on the docket for a firing it would refuse.
func (hp *Payer) heldForHook(t rules.Trigger, subj entity.Ref) bool {
	if !t.Action.Hooked() {
		return false
	}
	_, held, err := hp.Store.Get(mirror.ClaimRef(ids.SpawnID(hp.Owner(), ids.ChainID(t.Name), subj)))
	return err == nil && held
}

// heldOff reports whether a hold refuses a firing of t about subj — a task of the rule's spawn
// running (working), or standing between its end and its hook's write (heldForHook) — and
// records the refusal where the hold's end takes it (released), for reconsider.
//
// A refused firing is a commit that touched what the rule reads while a task of its spawn held
// the subject — a change somebody made meanwhile, or the hook's own write, whose firing can
// arrive before the claim's release has landed. Dropped, that change would wait for the next
// commit to touch the subject, which may never come. In memory only: a restart evaluates every
// rule against what stands when it arms, which covers what a hold refused before it.
//
// CHECKED AND RECORDED UNDER ONE LOCK, the one released holds across its release and its take:
// otherwise a release could land between this check seeing the hold and the record, and the
// record would stand with nobody to take it. Recorded for a hooked spawn only: an unhooked
// spawn's end takes nothing, so a record there would stand for ever and mean nothing.
func (hp *Payer) HeldOff(t rules.Trigger, subj entity.Ref) bool {
	hp.refusedMu.Lock()
	defer hp.refusedMu.Unlock()
	held := false
	if hp.working(t, subj) {
		hp.Trace("%s: %s already has work running; not firing again", t.Name, subj)
		held = true
	} else if hp.heldForHook(t, subj) {
		hp.Trace("%s: a task of its spawn holds %s until its hook has run; not firing", t.Name, subj)
		held = true
	}
	if held && t.Action.Hooked() {
		if hp.refused == nil {
			hp.refused = map[string]bool{}
		}
		hp.refused[t.Name+"\x00"+subj.String()] = true
	}
	return held
}

// released drops a hooked spawn's claim on subj and, where the claim is the rule's own (its
// top-level action's, the one firings are refused for), reports whether the hold refused a firing
// of the rule about subj meanwhile, which the caller then owes the subject (reconsider). Under
// the lock heldOff checks and records under, so no refusal slips between the two.
//
// A hook's own hooked spawn is held at a chain of its own, and its end takes nothing: the record
// is the rule's, and a nested task ending while a second task of the rule runs would otherwise
// wipe what that task's end is to take.
//
// A release that did not land takes nothing yet: the claim still stands and still refuses, so the
// record is left for the release to take when it lands, and the reconsidering is done then.
func (hp *Payer) released(chain string, subj entity.Ref, own bool) bool {
	hp.refusedMu.Lock()
	defer hp.refusedMu.Unlock()
	take := func() bool { // under refusedMu
		key := chain + "\x00" + subj.String()
		was := hp.refused[key]
		delete(hp.refused, key)
		return own && was
	}
	landed := hp.Claims.Release(chain, subj, func() {
		hp.refusedMu.Lock()
		was := take()
		hp.refusedMu.Unlock()
		if was {
			hp.Reconsider(chain, subj)
		}
	})
	return landed && take()
}

// obligation is what a firing owes on the end of a task it spawned: the completion hooks of the
// spawning action, scoped to this task and not to every task about the subject.
type Obligation struct {
	// hooks is the spawning action, whose onDone/onFailed/onCancelled the task's end runs.
	Hooks *action.Action
	// within is what the hooks read by (occasion.within): the narrowing of the firing that
	// spawned the task, worked out from the rule that fired, so that a hook reads what its own
	// rule reads whatever has replaced that rule since. nil reads whole.
	Within [][]string
}

// owedOn is the obligation a task carries, nil when it carries none.
func owedOn(fp flow.Task) *Obligation {
	o, _ := fp.Owed.(*Obligation)
	return o
}

// hooksOf is the action whose completion hooks a task's end runs: the one its firing spawned it
// from, or for a task this engine did not spawn — one re-attached after a restart, or one whose
// end is settled with no task at all (Settle) — the action its chain addresses in the charter as
// it stands. A rule removed while its task ran, or a charter edited so the chain no longer
// resolves, leaves no action to run, which is the correct outcome and not an error.
func (hp *Payer) hooksOf(fp flow.Task) *action.Action {
	if o := owedOn(fp); o != nil {
		return o.Hooks
	}
	if fp.Chain == "" {
		return nil
	}
	t, ok := hp.Rule(mirror.TriggerOf(fp.Chain)) // armed or pending: the task ran, whatever its rule waits on
	if !ok {
		hp.Trace("task %s: rule %s is gone; no hook runs", fp.ID, mirror.TriggerOf(fp.Chain))
		return nil
	}
	act, ok := rules.Navigate(t, fp.Chain)
	if !ok {
		hp.Trace("task %s: chain %s no longer resolves; no hook runs", fp.ID, fp.Chain)
		return nil
	}
	return act
}

// hookOccasion is the occasion a hook of rule runs at: the head, about ev (applyHook). Its reads
// are narrowed by the rule armed or pending, as hooksOf finds it: a hook paid before the engine
// opens, when nothing is armed, reads as narrowly as one paid after. A hook the firing carried
// is narrowed by that firing's rule instead (flowTask.within, in applyHook).
func (hp *Payer) hookOccasion(rule string, ev entity.Event) firing.Occasion {
	var within [][]string
	if t, ok := hp.Rule(rule); ok {
		within = rules.FiringWithin(t)
	}
	return firing.Occasion{Event: ev, Commit: entity.Commit{Rev: hp.Store.Head()},
		Snap: &firing.SnapCache{}, Within: within, Reader: hp.Reader(rule)}
}

// applyHook fires the completion hook for a terminated task's status (if any), scoped to
// exactly that task: the hook (a full Action) runs about the task's own subject. The chain
// name descends by status, so a hook's own spawn gets a distinct deterministic id. ev carries the
// completed task:instance payload, so the hook's expressions can read status, flow and result.
func (hp *Payer) Pay(fp flow.Task, status task.Status, ev entity.Event) {
	if !hp.Flow.BeginHook() {
		return // the engine was stopped: its host takes what the task held (Stop)
	}
	defer hp.Flow.HookDone()
	subject, serr := entity.ParseAddr(fp.Subject)
	// WHAT COMMIT THIS READS AT: the head, the viff instance as it is when the task ends.
	//
	// A hook is woken by a task finishing rather than by a write, so it has no cause of its
	// own — and for a while that was taken to mean it had no revision to read at either, which
	// left `$subject.value`, `$subject.commit`, `!get-path` and `!list-paths` unresolvable in
	// every onDone/onFailed/onCancelled there has ever been (git-issue hjxd56jy).
	// It then read at the commit its rule fired at, off the record's `occurrence`, so that a
	// rule was one statement about one moment. That moment is history, and the store keeps
	// history for its compaction cutoff only: a task that ran past it lost its hook to a read
	// the store rightly refused (entity.ErrReplayTooOld), and a capture of that moment on the
	// task's record (signadot/viff#76) narrowed the loss without removing it, at a copy of
	// the rule's places on every write of every hooked task (git-issue 8mzvx61xha9xres1xdn0).
	//
	// The head is always there to read: no cutoff reaches it and no restart loses it, since
	// nothing but the store is needed. A hook patches the subject as it is now, so the subject
	// as it is now is also what its patch means. A value from the firing's moment is the
	// firing's to write, on the subject beside its spawn, where the hook reads it back
	// (docs/reference/action.md, Bindings); the claim the spawn took keeps the rule from
	// writing over it in between (applyOne). What makes the hook survive a restart is as it
	// was: the chain on the record names the action, which is looked up when the task ends.
	//
	// Head, as every read the engine makes of the viff instance as it stands (selectsNow, a lift's
	// reArm): what this process has been told of, which the task's own terminal write is, with
	// no round trip. A write another process made that the watch has not delivered yet is one the
	// next commit brings, as for any firing.
	//
	// This is the read only. The causal PARENT stays 0 — a hook does begin a fresh chain for
	// the cycle throttle, which is causal.go's argument and a different question from which
	// world the references see.
	// A hook's snapshot is shared and narrowed like a firing's — it is one: the rule is the one
	// whose chain this is, and a hook that reads twice must read one world (see occasion.snap).
	// A rule that has since been removed narrows to nothing and reads whole, which is the same
	// answer it gave before there was a narrowing to work out.
	hookOf := mirror.TriggerOf(fp.Chain)
	oc := hp.hookOccasion(hookOf, ev)
	// THE SUBJECT IS RELEASED ONCE THE HOOK HAS RUN, however it ran: the claim the spawn took on
	// it (applyOne) comes off on every path out of here, and the rule may fire about the subject
	// again. After the hook's own writes, so that there is no moment in which the claim is free
	// and what the hook had to say is unwritten (the order stopSeq keeps, for the same reason).
	// Released whether or not the action still carries a hook: a resumed task's is looked up in
	// the charter as it is now, and a hook removed while its task ran would otherwise leave the
	// claim standing, and the rule refusing the subject once the hook is added back. A claim
	// that is not there deletes as a no-op, and a sequence's run claim lives at the carrier's
	// chain, never at a task's.
	//
	// AND WHAT THE HOLD REFUSED IS OWED: a firing refused while the task ran, or between its end
	// and this release — the hook's own write is one, when its commit is dispatched before the
	// release lands — is one evaluation at the head now (reconsider). For the rule's own action
	// only: a hook's hooked spawn is held at its own chain, which no firing is refused for.
	if serr == nil && fp.Chain != "" {
		defer func() {
			if hp.released(fp.Chain, subject, fp.Chain == hookOf) {
				hp.Reconsider(hookOf, subject)
			}
		}()
	}
	// A completed SEQUENCE ELEMENT advances its sequence instead of firing a hook: the list
	// already says what follows, which is why an element may not carry its own onDone. Only
	// on `done` — any other terminal status is an off-ramp, and takes the hook path below so
	// the element's own onFailed/onCancelled can run and the sequence stops there (fail-stop).
	if status == task.Done && serr == nil {
		if hp.Apply.ResumeSeq(fp.Chain, subject, oc) {
			return
		}
	}
	// An off-ramp ENDS the sequence, so the run ends here and has to be written down as ended.
	// Before the two returns below, because a sequence stops at an off-ramp whether or not the
	// element carries a hook for it — a failure nobody wrote an `onFailed` for is still a
	// failure, and the run behind it is still over.
	if status != task.Done && serr == nil {
		hp.Apply.StopSeq(fp.Chain, subject, status)
	}
	act := hp.hooksOf(fp)
	if act == nil {
		return
	}
	hook := act.HookFor(status)
	if hook == nil {
		return
	}
	if serr != nil {
		return
	}
	subj := subject
	// Descend the chain by the hook's FIELD name, not by the status: `review.onDone` is the
	// kpath of the action that is about to run, so the id it spawns under is its address in
	// the charter. (An empty field cannot happen — hookFor already returned non-nil only for
	// a terminal status — but a chain is a wire-visible id, so do not build a malformed one.)
	seg := action.HookField(status)
	if seg == "" {
		return
	}
	// Appended directly rather than via kpath.Join, which reads its PREFIX as a single
	// segment and so quotes a multi-segment chain: Join("review.onDone", "onFailed") is
	// `"review.onDone".onFailed`, a valid kpath naming one field with a dotted name — and
	// a quote is not legal unescaped in a URL path. A field segment appends with '.'.
	chain := fp.Chain + "." + seg
	if o := owedOn(fp); o != nil {
		// The firing's action, and so the firing's reads (flowTask.within). A sequence's next
		// element above is the rule's as it stands, and reads by it.
		oc.Within = o.Within
	}
	err := hp.Apply.Apply(*hook, chain, oc, []entity.Ref{subj}, refs.FromCause)
	if errors.Is(err, apply.ErrClosing) {
		// Refused whole, as its charter is being taken down: no fault of the hook's, and nothing
		// is written about it on a subject that outlives the charter.
		hp.Trace("%s: %s: not run, its charter is being taken down", chain, subj)
		return
	}
	if err != nil {
		hp.Apply.RecordHookFailure(mirror.Ref(fp.ID), subj, chain, mirror.OccurrenceOf(ev.To), err)
		return
	}
	hp.Apply.ClearHookFailure(subj, chain)
}
