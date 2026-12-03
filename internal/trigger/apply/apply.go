package apply

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	tony "github.com/signadot/tony-format/go-tony"
	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/claims"
	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/trouble"
	"go.viff.dev/viff/internal/trigger/writes"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// recordHookFailure persists a completion hook's failure onto the task whose completion
// fired it, under a `hook` record:
//
//	hook: { chain: review.onDone, status: failed, err: ".[data.severity]: …" }
//
// A hook is where an unverifiable claim turns into a state transition, so its failure is the
// one an operator most needs to see — and a trace line is invisible to everything that reads
// the viff.
//
// AND ONTO THE SUBJECT, in the rule's own bookkeeping (recordHookTrouble), because the subject is
// where somebody looks when it does not advance, and a failure only the task's record shows left
// one standing at the stage the rule set with nothing on it saying why. Not in a field the author
// owns: `stage` and the rest are untouched, so `value: {stage: X}` matches as it did.
//
// Writing to the task entity is safe despite the mirror owning that payload: the hook runs on
// the record's end, which is the last thing the mirror writes there, and this write merges
// `hook` into it.
//
// `hook` is one reserved name on an entity the engine and the mirror already co-own, the way
// `viff` is one reserved root on a subject. status is the mirror's field and is left alone.
func (ap *Applier) RecordHookFailure(ref, subj entity.Ref, chain string, occurrence int64, err error) {
	ap.RecordHookTrouble(subj, chain, ref.Name(), occurrence, err)
	ap.recordTaskHookFailure(ref, chain, err)
}

// recordTaskHookFailure is the task's half of recordHookFailure.
func (ap *Applier) recordTaskHookFailure(ref entity.Ref, chain string, err error) {
	// AND SAID OUT LOUD. It was traced, which is off by default — so the paragraph above,
	// about this being the failure an operator most needs to see, was true of the RECORD and
	// not of the log. An operator who does not already suspect a hook has nothing to go on:
	// the subject simply did not advance (git-issue 91jktrr3h12ksa8fgsn0).
	ap.Logger.Warn("completion hook failed: the firing wrote nothing",
		"chain", chain, "task", ref.String(), "err", err.Error())
	ap.Writer.Modify(ref, func(cur entity.Payload) entity.Payload {
		p := clonePayload(cur)
		p["hook"] = entity.Obj{"chain": chain, "status": "failed", "err": err.Error()}
		return p.Payload()
	})
}

// recordHookTrouble writes a completion hook's failure onto the SUBJECT, under the rule's own
// bookkeeping:
//
//	@sys:
//	  charter:
//	    fix:
//	      hook: {chain: fix.onDone, task: fix@…, occurrence: 4480, err: "…"}
//
// occurrence is the commit the rule fired at, off the task's record: which firing's hook this
// was, and not where the hook read, which is the head.
//
// One per rule, so two rules whose hooks fail about one subject do not overwrite each other, and
// a charter can match on its own rule's trouble — "when fix's hook is lost, ask a person" — as it
// matches on a sequence's progress beside it (seq.go). It stands until a hook of the same rule
// about the subject runs cleanly (clearHookFailure).
//
// Written as the hook's own writes are (patchEntity), so it is the rule's to write where the
// hook's patch would have been, and it is no progress: a completion's write is not held by a
// suspension, and begins no causal chain. task is "" where no task's completion ran the hook.
func (ap *Applier) RecordHookTrouble(subj entity.Ref, chain, taskID string, occurrence int64, err error) {
	rec := entity.Obj{"chain": chain, "task": taskID, "occurrence": occurrence, "err": err.Error()}
	patch := entity.Obj{ViffRoot: entity.Obj{CharterKey: entity.Obj{
		mirror.TriggerOf(chain): entity.Obj{HookTrouble: rec}}}}.Payload()
	if werr := ap.Writer.PatchSubject(chain, 0, subj, subj, patch); werr != nil {
		ap.Logger.Warn("a completion hook's failure could not be recorded on its subject",
			"chain", chain, "subject", subj.String(), "err", werr.Error())
	}
}

// clearHookFailure removes the rule's hook trouble from the subject once a hook of the same rule
// about it has run cleanly: what it said is no longer why the subject stands where it does. It
// writes only where there is something to remove, so a clean hook costs one read.
func (ap *Applier) ClearHookFailure(subj entity.Ref, chain string) {
	trig := mirror.TriggerOf(chain)
	ent, ok, err := ap.Reader(trig).Get(subj)
	if err != nil || !ok {
		return
	}
	if entity.Get(entity.Get(entity.Get(entity.Get(ent.Payload, ViffRoot), CharterKey), trig), HookTrouble) == nil {
		return
	}
	// A REMOVAL AT ITS PATH, rather than a `!delete` patched into the subject: a patch is written
	// back whole through Modify, which drops a field only at the top of the payload, so a removal
	// three levels down would merge away to nothing. As the rule, like the write it undoes.
	at := subj.At(ViffRoot, CharterKey, trig, HookTrouble)
	if _, _, werr := ap.Writer.Caused(chain, 0).Write(entity.Write{At: at}); werr != nil {
		ap.Logger.Warn("a completion hook's old failure could not be cleared from its subject",
			"chain", chain, "subject", subj.String(), "err", werr.Error())
	}
}

// startSeq begins carrier's sequence about subj, unless one is already running for it.
func (ap *Applier) startSeq(chain string, carrier action.Action, oc firing.Occasion, subj entity.Ref, src refs.RefSource) {
	// CLAIM FIRST, then decide — not the other way round, and not because it reads better.
	// Checking `done` before claiming leaves a window: a firing reads "not done", the run
	// already in progress finishes and RELEASES, and the reader then wins a free claim and
	// starts a second run. That interleaving is not hypothetical; it reproduced about one run
	// in three.
	//
	// The rule it teaches: every predicate guarding a decision must be evaluated UNDER the
	// exclusive thing, or the exclusion guards nothing.
	if !ap.Claims.Take(chain, subj, entity.Obj{"occurrence": oc.Commit.Rev}) {
		ap.Trace("seq %s: another run holds the claim for %s", chain, subj)
		return
	}
	// From here the decision is exclusive. `done` is a POLICY about repeating; the claim is a
	// MECHANISM for exclusion. They answer different questions, and fusing them is what forced
	// the autonomy to be maximally strict back when the mechanism could not be trusted.
	shape := ap.ShapeOf(chain)
	if ap.SeqConcluded(chain, subj, shape) {
		ap.Trace("seq %s: already ran to a conclusion for %s at this shape; not re-running", chain, subj)
		ap.Claims.Release(chain, subj)
		return
	}
	ap.clearConclusion(chain, subj)
	ap.PublishSeq(chain, oc.Parent, subj, entity.Obj{
		SeqStep:  0,
		SeqSteps: len(carrier.Seq),
		SeqShape: shape,
	})
	ap.advanceSeq(chain, carrier, 0, oc, subj, src, false)
}

// clearConclusion removes what a run before left on the subject of how it concluded. A run
// starts with none: what a run at an earlier shape left says nothing of this one, and read as
// this one's it is a run that has concluded (settleRun). Each is removed at its path, where it
// stands (clearHookFailure says why), so a subject that never ran the sequence is not written.
func (ap *Applier) clearConclusion(chain string, subj entity.Ref) {
	facts := ap.SeqFacts(chain, subj)
	trig := mirror.TriggerOf(chain)
	for _, field := range []string{SeqDone, SeqEnded, SeqReason} {
		if entity.Get(facts, field) == nil {
			continue
		}
		if _, _, err := ap.Writer.Caused(chain, 0).Write(entity.Write{At: subj.At(ViffRoot, CharterKey, trig, field)}); err != nil {
			ap.Logger.Warn("a sequence's earlier conclusion could not be cleared from its subject",
				"chain", chain, "subject", subj.String(), "field", field, "err", err.Error())
		}
	}
}

// advanceSeq runs elements from i onward until one SPAWNS — at which point the sequence waits
// for that task to complete — or until the sequence ends.
//
// The loop exists because an element need not spawn: `seq: [{patch: …}, {patch: …}]` is two
// ordered writes, and an element that starts no task completes immediately. Without the
// loop such an element would stall the sequence forever, waiting for a completion that no
// task will ever report.
//
// resumed says the elements run off a task's completion (resumeSeq) rather than off a firing
// (startSeq). There an element is a completion hook in all but name — it reads the task's facts,
// and the viff instance as it is when the task ended — and a failure is one too: see failResumed.
func (ap *Applier) advanceSeq(chain string, carrier action.Action, i int, oc firing.Occasion, subj entity.Ref, src refs.RefSource, resumed bool) {
	for ; i < len(carrier.Seq); i++ {
		el := carrier.Seq[i]
		elChain := ids.SeqChain(chain, i)
		h, err := ap.ApplyOne(el, elChain, oc, subj, src)
		if errors.Is(err, errHeld) {
			// The element's own hooked spawn is held — a task of it is still ending about this
			// subject, its onFailed not yet run — which is no failure of the element and no element
			// that ran: this run releases, and the next commit tries again.
			ap.Trace("seq %s: element %d is held (%v); sequence stops", chain, i, err)
			ap.Claims.Release(chain, subj)
			return
		}
		if errors.Is(err, errParked) {
			// A suspension holds what the element would start. Its writes have landed and its
			// launch waits for the lift, so the element is in flight as one whose task is running
			// is: the run keeps its claim, and the task the lift starts resumes it when it ends.
			ap.Trace("seq %s: element %d is parked; the sequence waits for the lift", chain, i)
			if resumed {
				ap.ClearHookFailure(subj, elChain)
			}
			return
		}
		if err != nil && resumed {
			ap.failResumed(chain, elChain, oc, subj, err)
			return
		}
		if err != nil {
			// A failed write ends the sequence where it stands. The step count is left at the
			// last element that really completed, so the facts do not claim progress that did
			// not happen.
			//
			// Deliberately NOT recorded as `ended`, which is the difference between this and an
			// off-ramp (stopSeq): a write that failed started nothing, and the reasons it fails
			// are the transient ones — a reference that did not resolve at this commit, a store
			// that was unavailable. Recording it would make a moment permanent. So this releases
			// and lets the next commit try again, which costs an evaluation and no task.
			ap.Trace("seq %s: element %d failed (%v); sequence stops", chain, i, err)
			ap.Claims.Release(chain, subj)
			return
		}
		if resumed {
			ap.ClearHookFailure(subj, elChain)
		}
		if h != nil {
			return // in flight; its completion resumes us
		}
		ap.PublishSeq(chain, oc.Parent, subj, entity.Obj{SeqStep: i + 1})
	}
	ap.FinishSeq(chain, carrier, oc, subj, src)
}

// failResumed ends a sequence whose element, resumed off a task's completion, failed.
//
// It is the same event as a lost completion hook — the rule could not continue from its firing's
// world — so it is written where one is: @sys.charter.<rule>.hook on the subject, naming the
// element's chain and the task that completed, and `hook` on that task's record
// (recordHookFailure). The next clean hook or element of the rule removes it.
//
// And the run ENDS, with the reason, as an off-ramp ends it (stopSeq). advanceSeq's other
// failure path releases and lets the next commit try again, because off a firing the reasons are
// transient. Off a completion they are not: the element reads the finished task's facts, and a
// missing `data` field does not appear in an answer already given, nor does any commit wake a
// run that is waiting on a completion. Left at its step count the run would be dead and look
// alive. Ended, it is concluded at this shape like any off-ramp (seqConcluded).
//
// The record goes down before the claim comes back, for the reason stopSeq gives.
func (ap *Applier) failResumed(chain, elChain string, oc firing.Occasion, subj entity.Ref, err error) {
	ap.Trace("seq %s: element %s failed off a completion (%v); sequence ends", chain, elChain, err)
	if mirror.IsTask(oc.Event.Ref) {
		ap.RecordHookFailure(oc.Event.Ref, subj, elChain, occurrenceOf(oc), err)
	} else {
		ap.RecordHookTrouble(subj, elChain, "", occurrenceOf(oc), err)
	}
	ap.PublishSeq(chain, 0, subj, entity.Obj{SeqEnded: SeqEndedError, SeqReason: err.Error()})
	ap.Claims.Release(chain, subj)
}

// finishSeq fires the carrier's own onDone — the hook that means "after the whole sequence"
// rather than "after one task" — and latches `done`.
//
// `done` is PUBLISHED rather than derived, because a match compares a value against a pattern
// and never one field of a payload against another: a join written as `step == steps` cannot
// be expressed, and one written as `step: 3` silently stops meaning "finished" the moment the
// sequence gains an element.
//
// THE HOOK, THEN `done`, THEN THE CLAIM. `done` says the sequence and its onDone have run, so a
// run found holding its claim says by its facts what it is owed (settleRun): `step` at `steps`
// and no `done` is a run whose onDone is owed, and `done` is a run that owes nothing but its
// claim. That second is also what a firing leaves that claimed a run already concluded and went
// no further (startSeq), and the two are settled alike.
func (ap *Applier) FinishSeq(chain string, carrier action.Action, oc firing.Occasion, subj entity.Ref, src refs.RefSource) {
	defer ap.Claims.Release(chain, subj)
	defer ap.PublishSeq(chain, oc.Parent, subj, entity.Obj{SeqStep: len(carrier.Seq), SeqDone: true})
	if carrier.OnDone != nil {
		hook := chain + "." + "onDone"
		if err := ap.Apply(*carrier.OnDone, hook, oc, []entity.Ref{subj}, src); err != nil {
			// Record it against the task whose completion got us here. A sequence can also
			// finish without one — every element being a bare patch completes immediately — and
			// then ev is the original triggering change, whose ref is the subject rather than a
			// task. There is no task to hang it on in that case, so only the subject says.
			if mirror.IsTask(oc.Event.Ref) {
				ap.RecordHookFailure(oc.Event.Ref, subj, hook, occurrenceOf(oc), err)
			} else {
				ap.RecordHookTrouble(subj, hook, "", occurrenceOf(oc), err)
			}
			return
		}
		ap.ClearHookFailure(subj, hook)
	}
}

// stopSeq ends the run an OFF-RAMP element belonged to: a sequence element that reached any
// terminal status but `done`. It is a no-op for a chain that addresses no sequence element,
// which is every ordinary completion hook.
//
// The run's conclusion is what stops it running again (seqConcluded), and not its claim: a
// claim left standing would hold the subject, and a repeat policy that turns on whether
// anybody restarted the server is not a policy.
//
// The record goes down BEFORE the claim comes back, for the reason startSeq takes the claim
// before reading `done`: between the two there is a window, and whatever is not yet written in
// it is a decision the next firing gets to make wrong. Ordered this way there is no state in
// which the claim is free and the run's conclusion is unrecorded.
//
// `step` is not touched: advanceSeq advances it only when an element COMPLETES, so it already
// names the last one that did, and the element that failed is `step`+1.
func (ap *Applier) StopSeq(chain string, subj entity.Ref, status task.Status) {
	carrier, idx, ok := ids.SeqIndexOf(chain)
	if !ok {
		return
	}
	// Only while `step` has not passed the element, as an advance is (resumeSeq): an end run a
	// second time is not the run's to stop.
	if step, ok := ap.seqStep(carrier, subj); ok && step > idx {
		return
	}
	// No causing commit — an off-ramp is downstream of a task finishing, which is where a
	// causal chain ends (causal.go), the same parent resumeSeq publishes progress under.
	ap.PublishSeq(carrier, 0, subj, entity.Obj{SeqEnded: string(status)})
	ap.Claims.Release(carrier, subj)
}

// resumeSeq continues the sequence a just-completed element belonged to. Returns false if the
// chain does not address a sequence element, in which case the ordinary hook path applies.
func (ap *Applier) ResumeSeq(chain string, subj entity.Ref, oc firing.Occasion) bool {
	// oc is the completion's occasion, built by applyHook: the finished task's event for its
	// references, and the head for reads at a revision — the viff instance as it is now that the task
	// has ended, so an element sees what the elements before it wrote. A resumed element begins
	// a fresh causal chain (oc.parent is 0).
	carrierChain, idx, ok := ids.SeqIndexOf(chain)
	if !ok {
		return false
	}
	// The run's next steps are work that may launch, counted until they have run: a close waits
	// for them, and a run whose element ends once its charter is being taken down ends here,
	// cancelled, and starts nothing.
	if !ap.Flow.Begin() {
		ap.StopSeq(chain, subj, task.Cancelled)
		return true
	}
	defer ap.Flow.Begun()
	oc.Begun = true
	t, ok := ap.Rule(mirror.TriggerOf(chain))
	if !ok {
		ap.Trace("seq %s: trigger gone; sequence cannot continue", chain)
		ap.Claims.Release(carrierChain, subj)
		return true // it WAS a sequence element; there is just nothing left to advance into
	}
	carrier, ok := rules.Navigate(t, carrierChain)
	if !ok {
		ap.Trace("seq %s: carrier %s no longer resolves; sequence stops", chain, carrierChain)
		ap.Claims.Release(carrierChain, subj)
		return true
	}
	// The charter may have moved under a running sequence — an inserted element shifts every
	// index below it, so the successor at seq[idx+1] would be a DIFFERENT action than the one
	// this sequence started under. The shape hash is what notices.
	if want := ap.ShapeOf(carrierChain); !ap.shapeMatches(carrierChain, subj, want) {
		ap.Trace("seq %s: the trigger's sequence changed while it was running; stopping rather "+
			"than running whatever now sits at element %d", carrierChain, idx+1)
		ap.Claims.Release(carrierChain, subj)
		return true
	}
	// AN ELEMENT'S END ADVANCES THE RUN ONLY WHILE `step` HAS NOT PASSED THAT ELEMENT. An end can
	// be run a second time: viff ended after the run had advanced and before the element's own
	// claim was released, and the claim found at the next start is settled by ending its task
	// again (settleClaim). Advancing again would run the next element beside its own live task.
	// So the second end does nothing here, and the element's claim is released by the caller.
	// A `step` that was not written (publishSeq) leaves the run to advance as it would have.
	if step, ok := ap.seqStep(carrierChain, subj); ok && step > idx {
		return true
	}
	ap.PublishSeq(carrierChain, oc.Parent, subj, entity.Obj{SeqStep: idx + 1})
	// A resumed sequence is downstream of the task that just completed, so its elements
	// read that task's facts — result and the rest — exactly as a hook does.
	ap.advanceSeq(carrierChain, *carrier, idx+1, oc, subj, refs.FromCause, true)
	return true
}

// seqStep is how many elements of the run at chain have completed about subj, as the subject
// says it; ok is false where the subject says nothing.
func (ap *Applier) seqStep(chain string, subj entity.Ref) (int, bool) {
	return StepIn(ap.SeqFacts(chain, subj))
}

// seqConcluded reports whether this sequence has ALREADY RUN TO A CONCLUSION for this subject
// at this shape. It is a repeat policy and nothing else: overlap is the claim's job (claimRun),
// and separating the two is what let each shrink to something defensible.
//
// It no longer consults the live registry or the step count, because the claim covers both
// windows — including the one between elements, where nothing is live and the registry had
// nothing to say. What is left is the question the registry could never answer: should a
// sequence that already ran run again?
//
// TWO CONCLUSIONS, one autonomy. A run that finished is `done`; a run that stopped at an off-ramp
// is `ended`. Asking about both here is what lets a stopped run's claim be released (stopSeq),
// which is what keeps the mechanism
// and the autonomy apart — the separation startSeq's own comment names as the thing that let each
// shrink.
//
// Scoped to the shape, so editing the sequence frees it — the same signal that stops a live
// sequence walking into a charter that moved under it, and the one escape hatch a stopped run
// has that does not depend on restarting anything.
func (ap *Applier) SeqConcluded(chain string, subj entity.Ref, shape string) bool {
	p := ap.SeqFacts(chain, subj)
	if p == nil {
		return false
	}
	d := entity.Get(p, SeqDone)
	if (d == nil || !d.Bool) && entity.Str(p, SeqEnded) == "" {
		return false
	}
	if got := entity.Str(p, SeqShape); got != "" && got != shape {
		return false
	}
	return true
}

// seqFacts reads viff.<trigger-of-chain> off the subject, or nil.
func (ap *Applier) SeqFacts(chain string, subj entity.Ref) entity.Payload {
	facts, err := ap.ReadSeqFacts(chain, subj)
	if err != nil {
		// SAID, not folded into "no facts". These facts decide where a sequence has got to, so
		// a read that did not happen looks exactly like a step that has not run.
		ap.Logger.Warn("a sequence's facts could not be read; it will be judged as though the "+
			"subject carries none", "chain", chain, "subject", subj.String(), "err", err)
		return nil
	}
	return facts
}

// readSeqFacts is seqFacts for a caller that tells no facts from facts unread.
func (ap *Applier) ReadSeqFacts(chain string, subj entity.Ref) (entity.Payload, error) {
	ent, ok, err := ap.Reader(mirror.TriggerOf(chain)).Get(subj)
	if err != nil || !ok {
		return nil, err
	}
	return entity.Get(entity.Get(entity.Get(ent.Payload, ViffRoot), CharterKey), mirror.TriggerOf(chain)), nil
}

// shapeMatches reports whether the sequence a subject is partway through is still the one the
// charter declares.
func (ap *Applier) shapeMatches(chain string, subj entity.Ref, want string) bool {
	p := ap.SeqFacts(chain, subj)
	if p == nil {
		return true // nothing recorded: nothing to contradict
	}
	got := entity.Str(p, SeqShape)
	return got == "" || got == want
}

// publishSeq patches progress under the reserved root. It goes through the same patch path an
// action's own write does, which is exactly why `patch` had to replace `set`: a shallow
// overlay here would replace the whole `@sys` key and erase a sibling trigger's progress.
//
// It carries the firing's causal chain for the same reason (see causal.go): progress lands on
// the SUBJECT, under a root a charter can match on — `viff.review.done` is a documented thing
// to write a rule about — so a progress write can wake a rule exactly as an action's own write
// can, and a hop it did not count would be a hop the throttle cannot see. parent is 0 wherever
// the sequence resumed off a task completing, which is the world coming back and the right
// place for a chain to end.
func (ap *Applier) PublishSeq(chain string, parent int64, subj entity.Ref, fields entity.Obj) {
	patch := entity.Obj{ViffRoot: entity.Obj{CharterKey: entity.Obj{mirror.TriggerOf(chain): fields}}}.Payload()
	if err := ap.Writer.Patch(chain, parent, subj, patch); err != nil {
		ap.Trace("seq %s: publishing progress on %s failed: %v", chain, subj, err)
	}
}

// recordShapes fingerprints every sequence in a trigger, ONCE, at install — keyed by the
// chain of the action carrying it.
//
// Computed here rather than on each completion for two reasons. The shape is a constant of the
// charter, so recomputing it per step is work for nothing; and — the reason it is not merely
// tidy — the generated ToTonyIR runs the action's nodes through ir.FromMap, which RE-PARENTS
// them. Hashing an installed trigger from the completion path therefore mutates nodes another
// goroutine may be reading, which the race detector duly caught. At install the trigger is not
// yet live and nothing else holds it.
func (ap *Applier) RecordShapes(t rules.Trigger) {
	shapes := map[string]string{}
	collectShapes(t.Name, &t.Action, shapes)
	if len(shapes) == 0 {
		return
	}
	ap.shapeMu.Lock()
	for k, v := range shapes {
		ap.Shapes[k] = v
	}
	ap.shapeMu.Unlock()
}

// forgetShapes drops a removed trigger's fingerprints.
func (ap *Applier) ForgetShapes(name string) {
	ap.shapeMu.Lock()
	for k := range ap.Shapes {
		if mirror.TriggerOf(k) == name {
			delete(ap.Shapes, k)
		}
	}
	ap.shapeMu.Unlock()
}

// shapeOf returns the fingerprint recorded for a sequence carrier, or "" if it holds none.
func (ap *Applier) ShapeOf(chain string) string {
	ap.shapeMu.Lock()
	defer ap.shapeMu.Unlock()
	return ap.Shapes[chain]
}

// eachElements resolves a fan-out's `over` and yields the elements to derive from.
//
// `over` must name a LIST. That is narrower than it could be — a kpath can select across
// structure — and the narrowness is the point: a fan-out over something that is not a list
// would derive it as a single element whose `key` cannot resolve, and a fan-out that quietly
// derives one entity is the failure this whole construct exists to stop being possible. A
// charter that wants a nested answer flattened says so in its answer contract, where the shape is
// already declared, or in the expression: `.[data.groups | flatten()]`.
func (ap *Applier) eachElements(spec *action.EachSpec, env launch.Binding) ([]entity.Payload, error) {
	over, _ := action.WholeExpr(spec.Over) // install-checked
	node, err := launch.ExpandValue(over, env)
	if err != nil {
		return nil, fmt.Errorf("!each over %s: %w", over, err)
	}
	if node.Type != ir.ArrayType {
		return nil, fmt.Errorf("!each over %s is %s, and a fan-out walks a LIST: ask for one in "+
			"the answer contract (`findings: !irtype []`) rather than deriving from a shape "+
			"nobody declared", over, node.Type)
	}
	return node.Values, nil
}

// deriveContent resolves what a derive writes: its expressions evaluated against `subject` alone,
// then the engine's linkage merged in.
func (ap *Applier) deriveContent(payload entity.Payload, chain string, oc firing.Occasion, subj entity.Ref, projection bool) (entity.Payload, error) {
	sn, err := ap.deriveSubject(oc, subj, payload)
	if err != nil {
		return nil, err
	}
	// Against an environment holding ONLY the subject, not the payload that fired the action: a
	// derive reaches its own subject and nothing else, and that is structural here rather than a
	// rule enforced only at install.
	expanded, err := refs.ExpandPatch(payload, launch.Binding{refs.RefSubject: sn}, firing.ReaderFor(ap.Store, oc))
	if err != nil {
		return nil, err
	}
	return deriveLinkage(expanded, chain, subj, projection)
}

// deriveSubject is the subject a derive's content reads: the parts its expressions ask for
// (wantsOf), with `commit` cleared whatever they asked for. Install refuses subject.commit in a
// derive, and clearing it here means the expression cannot resolve either: two ends saying the
// same thing, so relaxing one alone cannot open the other. A derive that wrote something new on
// every lap would wake the level above, which wakes the rule again.
func (ap *Applier) deriveSubject(oc firing.Occasion, subj entity.Ref, content entity.Payload) (map[string]any, error) {
	w := refs.WantsOf(content)
	w.Commit = false
	return firing.SubjectFor(ap.Store, oc, subj, w)
}

// eachContent resolves what ONE element derives: its `value` with `item` and the subject sn
// evaluated, then the engine's linkage. deriveContent's twin. sn is deriveSubject's for
// spec.Value, asked once per firing by the caller: it is the same for every element.
func (ap *Applier) eachContent(spec *action.EachSpec, chain string, oc firing.Occasion, subj entity.Ref, sn map[string]any, item entity.Payload) (entity.Payload, error) {
	expanded, err := refs.ExpandPatch(spec.Value, eachEnvFor(sn, item), firing.ReaderFor(ap.Store, oc))
	if err != nil {
		return nil, err
	}
	return deriveLinkage(expanded, chain, subj, false)
}

// applier applies a rule's action about a subject: its patch, its derives, its spawn and the
// sequence it may carry. It is where the claim is taken BEFORE the firing writes (applyOne),
// which is the order everything about a firing's end leans on.
//
// What it holds itself is the fingerprints of the installed sequences (shapes). The rest it is
// given: the store and the components that write to it, and of the engine only what the fields
// below name — how a task is started, where a launch waits out a suspension, who holds a
// subject, and the rule a chain belongs to.
type Applier struct {
	Store    entity.Store
	Writer   *writes.Writer
	Claims   *claims.Book
	Flow     *flow.Registry
	Troubles *trouble.Log
	Logger   *slog.Logger
	Trace    func(format string, a ...any)

	// shapes fingerprints each installed sequence by its carrier's chain, so a running
	// sequence can tell that the charter changed under it (recordShapes).
	shapeMu sync.Mutex
	Shapes  map[string]string

	Owner   func() string                                 // the engine's id owner
	Rule    func(name string) (rules.Trigger, bool)       // the rule armed or pending
	Reader  func(rule string) entity.Store                // the store as the rule reads it
	Settled func(rule string, subj entity.Ref) []string   // the suspensions holding a subject's work
	Park    func(l Parked)                                // keep a launch until a suspension lifts
	Spawn   func(id string, spec launch.Spec) task.Handle // the engine's spawner
	// startHooked starts a task through start and has its end run hooks.
	StartHooked func(id string, spec launch.Spec, hooks *action.Action, chain string, within [][]string,
		start func(id string, spec launch.Spec) task.Handle) task.Handle
}

// apply runs the action once per resolved subject: apply the Set (a state transition on
// that subject) then spawn (if any). chain is this action's kpath inside its trigger (the
// trigger name at the top, `review.onDone` for a hook), used to derive the spawned task
// id. Writing entities advances state — which wakes the next trigger, closing the loop.
// It returns the first subject's failure, if any. A fan-out still attempts every subject —
// one member's bad reference must not stop the others — but the error is reported rather
// than only traced, so a caller that has somewhere to record it (a completion hook, which
// knows the task it belongs to) can persist it instead of dropping it into the log.
func (ap *Applier) Apply(a action.Action, chain string, oc firing.Occasion, subjects []entity.Ref, src refs.RefSource) error {
	// AN ACTION THAT WOULD LAUNCH IS REFUSED WHOLE WHILE ITS CHARTER IS BEING TAKEN DOWN, its
	// write with its launch: a hook's as a firing's. Asked under the lock the closing is set
	// under and counted until this returns, so a close waits for a launch that began (Close),
	// and for the steps of a sequence that run off it here.
	if (a.Spawn != nil || len(a.Seq) > 0) && !oc.Begun {
		if !ap.Flow.Begin() {
			return ErrClosing
		}
		defer ap.Flow.Begun()
		oc.Begun = true
	}
	var first error
	for _, subj := range subjects {
		h, err := ap.ApplyOne(a, chain, oc, subj, src)
		if errors.Is(err, errHeld) {
			continue // held, not failed: the hold's end owes the subject its evaluation (reconsider)
		}
		if errors.Is(err, errParked) {
			continue // written, and its launch waits for a suspension to lift
		}
		if err != nil {
			if first == nil {
				first = err
			}
			// Kept on the rule, for its author: this is the one place every action passes
			// through, a rule's own and a hook's and a gate's onDenied alike.
			ap.Troubles.Failed(chain, subj, err)
			continue // this subject does not advance
		}
		// A sequence starts once the carrier's own write has landed. It cannot also have
		// spawned (validate rejects spawn+seq), so there is nothing in flight to race.
		if len(a.Seq) > 0 && h == nil {
			// The steps start as the ones before them finish, which may be long after the gate
			// was answered: what it passed is the rule's own spawn's to carry, and not theirs.
			steps := oc
			steps.Passed = nil
			steps.Denied = nil // as passed: the first step would have it and the rest would not
			ap.startSeq(chain, a, steps, subj, src)
		}
	}
	return first
}

// applyOne is apply for exactly one subject: the write, then the spawn. It returns the
// spawned task (nil when the action starts none) and the write's error, which is what lets
// a sequence tell "this element is running" from "this element is already finished" — the
// distinction advanceSeq turns on.
func (ap *Applier) ApplyOne(a action.Action, chain string, oc firing.Occasion, subj entity.Ref, src refs.RefSource) (task.Handle, error) {
	// A HOOKED SPAWN HOLDS ITS SUBJECT. An action whose spawn carries a completion hook takes a
	// claim on (action, subject) before it writes anything, and the rule does not fire about
	// the subject again until the hook has run: applyHook releases the claim on every path out,
	// and nothing else does. The hook reads the subject as it is when the task ends, so what the
	// firing wrote beside its spawn is what the hook finds — a firing in between would have
	// written over it. The repo-charters `propose` rule writes the `seen` it asked about; fired
	// again while the question stood, it would move that to a `seen` nobody was asked about.
	//
	// It is a sequence's run claim (claimRun), at this action's own chain: create-only in the
	// store, so two firings that race settle there, and durable, so a restart finds it and
	// pays what it is owed where no task is left to (Settle). fireOne asks the
	// same question before the gates (heldForHook); this is the answer that cannot be raced.
	hooked := a.Hooked()
	if hooked && !ap.Claims.Take(chain, subj, entity.Obj{mirror.ClaimOfField: mirror.ClaimOfSpawn, "occurrence": oc.Commit.Rev}) {
		ap.Trace("trigger %s: a task of this action holds %s until its hook has run; not firing", chain, subj)
		return nil, errHeld
	}
	h, err := ap.applyClaimed(a, chain, oc, subj, src)
	// A claim outlives this call only on a task that will end: one started, or parked for a
	// suspension to lift (launchSpawn), which starts then. Anything else — a reference that did
	// not resolve, a write refused, no spawner — leaves no task to release it.
	if hooked && h == nil && !errors.Is(err, errParked) {
		ap.Claims.Release(chain, subj)
	}
	return h, err
}

// Resolve works out an action's writes about one subject and makes none of them: root, what its
// expressions read by name; its patch to the subject, expanded, nil where it has none; and every
// entity it derives, in the order the action declares them. It reads the store (Store, or the
// occasion's reader) and asks nothing else of the applier but Trace.
func (ap *Applier) Resolve(a action.Action, chain string, oc firing.Occasion, subj entity.Ref, src refs.RefSource) (root, patch entity.Payload, derived []Derived, err error) {
	// What expressions read by name: the cause's payload for a hook, the subject's own otherwise.
	// Resolved once, so a patch and a spawn in one action cannot disagree about what `x` means.
	root = firing.RefPayload(ap.Store, oc.Event, subj, src)

	// EVERYTHING IS RESOLVED BEFORE ANYTHING IS WRITTEN. The patch is what takes the subject
	// out of the rule's selection, so a patch that lands ahead of a derive that then fails is
	// a subject latched over a write that never happened: the rule does not fire again to
	// try, and the viff instance says the work finished and holds no record of it. What can fail at a
	// firing in the ordinary way — a reference the answer did not carry, a read of an entity
	// that is not there — is known before any write, from the firing's own snapshot, so it is
	// found here and the firing writes nothing.
	//
	// The writes themselves are still one commit each, with no transaction between them: a
	// store that fails partway leaves what landed. Resolving first is what makes that the
	// store's failure and not the charter's.
	if a.Patch != nil {
		// Evaluate expressions against the payload that fired this action, so a patch can
		// write a value it read (a completed task's `.[result]`, a nested
		// `.[viff.review.done]`) rather than only a constant. An absent plain path fails the
		// firing for the same reason a failed write does — and specifically must not be
		// dropped: the store distinguishes an absent key from a null one, so omitting it would
		// launder "the task never said" into "the task said nothing", which a match reads as a
		// different fact. `?.` and `??` are how a charter says what absence means.
		sn, err := firing.SubjectFor(ap.Store, oc, subj, refs.WantsOf(a.Patch))
		if err != nil {
			ap.Trace("trigger %s: %v; not spawning", chain, err)
			return nil, nil, nil, err
		}
		patch, err = refs.ExpandPatch(a.Patch, oc.BindDenied(refs.RefEnv(root, sn, src)), firing.ReaderFor(ap.Store, oc))
		if err != nil {
			ap.Trace("trigger %s: patch on %s could not be resolved (%v); not spawning", chain, subj, err)
			return nil, nil, nil, err
		}
	}
	derived, err = ap.resolveDerives(a, chain, oc, subj, root, src)
	if err != nil {
		return nil, nil, nil, err
	}
	return root, patch, derived, nil
}

// applyClaimed is applyOne past the claim: the write, then the spawn.
func (ap *Applier) applyClaimed(a action.Action, chain string, oc firing.Occasion, subj entity.Ref, src refs.RefSource) (task.Handle, error) {
	root, patch, derived, err := ap.Resolve(a, chain, oc, subj, src)
	if err != nil {
		return nil, err
	}

	if a.Patch != nil {
		// ev.Rev is the commit that woke this firing, and carrying it into the write is what
		// makes the resulting commit a HOP rather than a fresh cause. It is 0 for a firing with
		// no engine-caused cause — a completion hook, whose event comes off a task finishing —
		// and 0 is exactly right there: the world came back, so the chain starts again. See
		// causal.go.
		if err := ap.Writer.PatchSubject(chain, oc.Parent, subj, subj, patch); err != nil {
			// Fail the firing rather than continuing into the spawn: a task started about
			// a state the trigger FAILED to establish is worse than no task at all, and it
			// would be the harder failure to read afterwards.
			ap.Trace("trigger %s: patch on %s failed (%v); not spawning", chain, subj, err)
			return nil, err
		}
	}
	// DERIVATIONS, after the subject's own write and before the spawn — a derive is state, and
	// a task started about a state the trigger failed to establish is the same failure the
	// patch above already refuses to create.
	for _, d := range derived {
		// ev.Rev as the parent, exactly as the subject patch above: the derived entity is what
		// wakes the higher stratum's rule, so this is where a cascade's causal chain crosses a
		// level. Losing it would not loosen the throttle's bound — a chain never returns to a
		// stratum it has left, so a per-segment count still trips — but it would truncate the
		// report, which names the rules that looped by walking back parents (causal.go).
		if err := ap.Writer.PatchSubject(chain, oc.Parent, subj, d.Ref, d.Payload); err != nil {
			ap.Trace("trigger %s: derive into %s failed (%v); not spawning", chain, d.Ref, err)
			return nil, err
		}
	}
	if a.Spawn == nil {
		return nil, nil
	}
	b, err := ap.SpawnBinding(chain, oc, subj, root, src)
	if err != nil {
		return nil, err
	}
	return ap.launchSpawn(a, chain, subj, b, oc.Commit.Rev, oc.Passed, oc.Within)
}

// SpawnBinding is what a spawn's expressions read: root by name, the subject, and for a hook the
// facts of the task that ended. It reads the store and asks nothing else of the applier but
// Trace.
func (ap *Applier) SpawnBinding(chain string, oc firing.Occasion, subj entity.Ref, root entity.Payload, src refs.RefSource) (launch.Binding, error) {
	value, err := ap.spawnSubjectValue(chain, oc, subj, root, src)
	if err != nil {
		ap.Trace("trigger %s: %v; not spawning", chain, err)
		return nil, err
	}
	b := oc.BindDenied(refs.BindingFor(root, subj, value))
	if src == refs.FromCause {
		refs.TaskFacts(b)
	}
	return b, nil
}

// spawnSubjectValue is what `subject.value` is in a spawn's expressions: the subject's payload,
// as the same action's patch reads it.
//
// For a rule's own firing that is root, the subject's payload. For a COMPLETION HOOK root is the
// finished task's record, which is not the subject: a hook's patch reads the subject as it is
// when the task ends (subjectFor, subjectValueAt, at the head applyHook's occasion names), and
// its spawn reads it there too, so `vars: {ROUND: $[subject.value.round]}` is the subject's
// round. The task's own facts are the binding's top-level names, `status`, `result`, `data` and
// `err`.
//
// A firing with no commit has nothing to read the subject at, so its subject has no value, and an
// expression reading one is refused as any absent path is. A read that fails fails the firing,
// as the hook's patch does.
func (ap *Applier) spawnSubjectValue(chain string, oc firing.Occasion, subj entity.Ref, root entity.Payload,
	src refs.RefSource) (entity.Payload, error) {
	if src != refs.FromCause {
		return root, nil
	}
	if oc.Commit.Rev == 0 {
		ap.Trace("trigger %s: no causing commit to read %s at; the spawn's %s has no %s",
			chain, subj, refs.RefSubject, refs.SubjPartValue)
		return nil, nil
	}
	return firing.SubjectValueAt(ap.Store, oc, subj)
}

// resolveDerives resolves every entity an action derives about one subject, and writes none of
// them: each address and each content, in the order the action declares them.
//
// The only name a derive's expressions may read is subject, checked at install (validateDerive) and
// resolved against a root holding nothing else. What the engine adds beyond that is the
// linkage — which subject this derivation is about — on the precedent the spawn sets for its
// own subject.
func (ap *Applier) resolveDerives(a action.Action, chain string, oc firing.Occasion, subj entity.Ref, root entity.Payload, src refs.RefSource) ([]Derived, error) {
	var out []Derived
	for _, d := range a.Derives() {
		// A FAN-OUT: one derived entity per element of `over`, addressed by `key`.
		//
		// `over` resolves against the payload the action reads — the finished task's in a hook,
		// which is where an answer with twelve findings arrives — while each element's `value`
		// resolves against the subject and `item` alone. Two roots, because they are two
		// different questions: what to walk, and what one element writes.
		if d.Each != nil {
			// The subject parts `over` and `key` reach for: `over: .[subject.value.findings]` is
			// the trigger-side spelling and it costs a read at the causing commit, which is
			// exactly what wantsOf exists to ask for rather than always paying.
			sn, err := firing.SubjectFor(ap.Store, oc, subj, refs.WantsOf(d.Each.Over).Or(refs.WantsOf(d.Each.Key)))
			if err != nil {
				ap.Trace("trigger %s: %v; not spawning", chain, err)
				return nil, err
			}
			elems, err := ap.eachElements(d.Each, refs.RefEnv(root, sn, src))
			if err != nil {
				ap.Trace("trigger %s: derive into %s failed (%v); not spawning", chain, d.Addr(), err)
				return nil, err
			}
			// What each element's `value` reads of the subject is one question, asked once here
			// rather than once per element: the answer is the same for all of them.
			valueSubj, err := ap.deriveSubject(oc, subj, d.Each.Value)
			if err != nil {
				ap.Trace("trigger %s: %v; not spawning", chain, err)
				return nil, err
			}
			for i, item := range elems {
				key, err := eachKey(d.Each, eachEnvFor(sn, item), i)
				if err != nil {
					ap.Trace("trigger %s: derive into %s failed (%v); not spawning", chain, d.Addr(), err)
					return nil, err
				}
				segs := EachSegs(ids.ChainID(chain), subj, key)
				if d.Each.ID != nil {
					segs = namedSegs(key) // author-named: the place plus the value, see deriveTarget.ID
				}
				ref := d.RefFor(segs...)
				payload, err := ap.eachContent(d.Each, chain, oc, subj, valueSubj, item)
				if err != nil {
					ap.Trace("trigger %s: derive into %s failed (%v); not spawning", chain, ref, err)
					return nil, err
				}
				out = append(out, Derived{Ref: ref, Payload: payload})
			}
			continue
		}
		segs := ids.DeriveSegs(ids.ChainID(chain), subj)
		if d.Key != nil {
			// A KEYED derive: one entity per value, addressed the way a fan-out's elements are.
			// The key is read from the same environment the content is, so
			// `key: .[subject.value.sha]` says "one of these per tip".
			sn, err := firing.SubjectFor(ap.Store, oc, subj, refs.WantsOf(d.Key))
			if err != nil {
				ap.Trace("trigger %s: %v; not spawning", chain, err)
				return nil, err
			}
			key, err := keyText(d.Key, launch.Binding{refs.RefSubject: sn})
			if err != nil {
				ap.Trace("trigger %s: derive into %s failed (%v); not spawning", chain, d.Addr(), err)
				return nil, err
			}
			segs = EachSegs(ids.ChainID(chain), subj, key)
		}
		if d.ID != nil {
			// AN AUTHOR-NAMED derive: the same key, addressed by itself. See deriveTarget.ID
			// for what the composition bought and who pays for it now.
			sn, err := firing.SubjectFor(ap.Store, oc, subj, refs.WantsOf(d.ID))
			if err != nil {
				ap.Trace("trigger %s: %v; not spawning", chain, err)
				return nil, err
			}
			key, err := keyText(d.ID, launch.Binding{refs.RefSubject: sn})
			if err != nil {
				ap.Trace("trigger %s: derive into %s failed (%v); not spawning", chain, d.Addr(), err)
				return nil, err
			}
			segs = namedSegs(key)
		}
		ref := d.RefFor(segs...)
		payload, err := ap.deriveContent(d.Payload, chain, oc, subj, action.LiteralKey(d.ID) != "")
		if err != nil {
			ap.Trace("trigger %s: derive into %s failed (%v); not spawning", chain, ref, err)
			return nil, err
		}
		out = append(out, Derived{Ref: ref, Payload: payload})
	}
	return out, nil
}

// launchSpawn is the spawn half of an action: bind the spec and start the task under its
// deterministic id. Its own function rather than the tail of applyOne, since a parked launch
// (a suspension's) re-enters here when it is released.
//
// b is what the spawn's expressions read (bindingFor): the cause's payload for a hook, the
// subject's own otherwise, and the subject; occurrence is the store
// revision this run is about, 0 when nothing caused it; passed is the gates the firing passed,
// nil for a launch no firing's gates admitted.
func (ap *Applier) launchSpawn(a action.Action, chain string, subj entity.Ref, b launch.Binding,
	occurrence int64, passed []launch.Passed, within [][]string) (task.Handle, error) {
	// A SUSPENDED SUBJECT STARTS NOTHING. A hook's writes and derives have landed by now —
	// recording is not progress — and what it would start is parked here. The lift starts it.
	if held := ap.Settled(mirror.TriggerOf(chain), subj); len(held) > 0 {
		ap.Park(Parked{Action: a, Chain: chain, Subject: subj, Binding: b, Occurrence: occurrence, Passed: passed, Within: within})
		ap.Trace("%s: %s is suspended (%s); its launch is parked", chain, subj, strings.Join(held, ", "))
		return nil, errParked
	}
	return ap.Launch(a, chain, subj, b, occurrence, passed, within)
}

// Spec is what an action's spawn starts about a subject, bound and not started: the launch the
// rule wrote with its expressions read from b, about the subject, for whoever it acts for, at
// its chain and occurrence, carrying the gates it passed. refused is why the binding was
// refused, where it was: the task fails without starting. An error is a spawn `as: subject`
// whose subject's owner could not be found. It reads the store and asks nothing else of the
// applier.
func (ap *Applier) Spec(a action.Action, chain string, subj entity.Ref, b launch.Binding,
	occurrence int64, passed []launch.Passed) (spec launch.Spec, refused error, err error) {
	spec, refused = a.Spawn.Bind(b)
	// What the firing's gates settled, the engine's to say and nobody else's: it is what a
	// credential vouches for, so a value a charter wrote there does not survive to it.
	spec.Passed = append([]launch.Passed(nil), passed...)
	// The subject is the engine's to set, not the charter's: a task is about exactly
	// one subject, and which one is the Condition's answer.
	spec.Subject = subj.String()
	// And whom it acts for, the same way: cleared on every launch, and set only where the rule says
	// `as: subject`, from the subject's owner record — the only account of who wrote it, since
	// an event carries no writer. A subject nobody owns has nobody to act as, and the spawn
	// fails rather than running as the rule alone: `as: subject` asked for the owner's bound,
	// and running without it would lift the one limit the author chose.
	spec.ActsFor = ""
	if spec.As == launch.AsSubject {
		// SETTLED, because this firing may be hearing the write that made the subject before the
		// record saying who made it has landed (entity.SettledOwnerOf).
		owner, err := entity.SettledOwnerOf(ap.Store, subj, ownerSettle)
		if err != nil {
			return spec, nil, fmt.Errorf("spawn as the owner of %s: whose it is could not be read: %w", subj, err)
		}
		if owner == "" {
			return spec, nil, fmt.Errorf("spawn as the owner of %s: no owner is on record for it", subj)
		}
		spec.ActsFor = owner
	}
	// The chain rides the spec so the SPAWNER can mirror it: mirror.Reflect owns the task
	// entity's payload and re-Puts it on every event, so a field the engine wrote afterwards
	// would be clobbered. Engine-owned, like Subject above.
	//
	// The lookup key a resumed task's hooks are found by when it ends (hooksOf).
	spec.Chain = chain
	// And WHICH RUN this is. The id names the work — chain plus subject, so a re-fire is
	// idempotent — and nothing named the occurrence, so a second run overwrote the first
	// record: staging held one that read `ended` fifty minutes before its `started`. The
	// causing commit is in hand here and is what an operator is holding when they ask which
	// run they are looking at. Engine-owned, and it rides to the record only — a DERIVE that
	// referenced its cause is the cycle deriveMayReference exists to refuse.
	spec.Occurrence = occurrence
	// Keyed by the SUBJECT, not the matched entity, so a re-fire about the same subject is
	// idempotent (and, under fan-out, each member gets its own deterministic id). The action
	// carries its own completion hooks (onX): they ride the spawned task's flowTask and
	// fire when it reaches a terminal status. chain is this action's kpath, so a hook's own
	// spawn — or a sequence's next element — gets a distinct, deterministic id.
	return spec, refused, nil
}

// launch is launchSpawn past the suspension: what a parked launch re-enters when it is released.
// within is the firing's narrowing (occasion.within), which the task's hooks read by.
func (ap *Applier) Launch(a action.Action, chain string, subj entity.Ref, b launch.Binding,
	occurrence int64, passed []launch.Passed, within [][]string) (task.Handle, error) {
	spec, refused, err := ap.Spec(a, chain, subj, b, occurrence, passed)
	if err != nil {
		return nil, err
	}
	hooks := a
	id := ids.SpawnID(ap.Owner(), ids.ChainID(chain), subj)
	// AN EXPRESSION THAT WILL NOT EXPAND REFUSES THE LAUNCH, as an absent reference refuses a
	// patch: a `$[subject.value.handoff.summary]` put after the handoff was cleared, a
	// `$[data.summary]` on a result without one, a `$[now()]`. Bind left it as written, and a
	// pull request's body is no place for an expression. A `$` that does not open `$[` is not an
	// expression: `$HOME` stays as written.
	//
	// AS A FAILED TASK, and not as an error from the firing. The firing's own writes have landed —
	// the patch that took the subject out of the rule's selection with them — so a refusal that
	// stopped here would leave the subject latched with nothing saying why. A failed task ends
	// the way a launch the runner refuses ends: the action's onFailed runs, with this as `err`,
	// and can write the subject down as failed. It is kept on the rule as well, for its author.
	//
	// THROUGH THE SPAWNER, with the refusal on the spec (launch.Spec.Refusal), so the task is
	// recorded where every other refusal is: viffd writes a failed record at the task id with
	// the reason, as it does for a launch it refuses itself, and `viff task get` shows it. The
	// Spawner starts nothing for it. One that answers no handle still leaves a failed task here,
	// so the hooks run either way.
	if refused != nil {
		err := fmt.Errorf("spawn refused: %w", refused)
		ap.Trace("trigger %s: %v; the task fails without starting", chain, err)
		ap.Troubles.Failed(chain, subj, err)
		spec.Refusal = err.Error()
		return ap.StartHooked(id, spec, &hooks, chain, within, func(id string, spec launch.Spec) task.Handle {
			if h := ap.Spawn(id, spec); h != nil {
				return h
			}
			return task.FailedHandle(spec.Refusal)
		}), nil
	}
	return ap.StartHooked(id, spec, &hooks, chain, within, ap.Spawn), nil
}

// clonePayload reads p back as a mutable object builder (nil, or a non-object payload →
// empty), so a Modify can extend the current value without mutating the store's copy. The
// caller converts once, with .Payload(), when it returns.
//
// Field by field as NODES, not through entity.ToObj: a map[string]any has nowhere to put a
// tag, so reading a payload back through Go values silently rewrites what it carries — a
// stored rule losing `!glob "hotfix-*"` down to the string, and its
// `tmp: !delete null` down to a null, which the write would then apply as a tombstone. A
// record that holds a document has to survive being extended by one field. Each node is
// cloned because the builder's result is parented into a fresh document, and the copy it came
// from belongs to the store.
//
// What is built from one of these is data on its way back in. Through Modify that is taken
// care of (it escapes what it writes); a builder written STRAIGHT back has to say so itself,
// with entity.AsData — closedMotion is the one that does.
func clonePayload(p entity.Payload) entity.Obj {
	out := entity.Obj{}
	for k, v := range entity.Fields(p) {
		out[k] = v.Clone()
	}
	return out
}

// hookTrouble is the field under @sys.charter.<trigger> on a subject that says the rule's
// completion hook failed about it.
const HookTrouble = "hook"

// parkedLaunch is launchSpawn's arguments, held until the work they are about is released.
type Parked struct {
	Action     action.Action
	Chain      string
	Subject    entity.Ref
	Binding    launch.Binding
	Occurrence int64
	Passed     []launch.Passed
	Within     [][]string // the firing's narrowing (launch); none on one read back from its record
}

// ErrClosing is why a launch, or a change to the charter, is refused in an engine whose charter
// is being taken down (Close).
var ErrClosing = errors.New("the charter package is being uninstalled")

// eachEnvFor builds the environment ONE element resolves against: the subject, and `item`.
//
// The firing's own payload is deliberately not in it. Install already refuses a `value` that
// reads anything else, and this is the same rule said structurally — a derive reaches its
// subject and its element, and a reader of this function does not have to trust a check
// somewhere else to know that.
func eachEnvFor(subject map[string]any, item entity.Payload) launch.Binding {
	return launch.Binding{refs.RefSubject: subject, action.RefItem: refs.AnyOf(item)}
}

// eachSegs addresses one derived element: (rule, subject, key), one segment per part.
//
// THE KEY IS A SEGMENT, so it needs neither flattening nor a hash. Both were an ID's: the keys
// this construct invites are exactly the ones a flattening would rewrite — `source/github.Reflect`
// carries a slash, Go's own spelling of a method carries more — and two DISTINCT keys that
// flattened alike shared one entity, which is a fan-out silently losing a member, invisible
// because the ledger simply reads short. Nothing flattens now, so nothing can collide.
func EachSegs(chain string, ref entity.Ref, key string) []string {
	return append(ids.DeriveSegs(chain, ref), key)
}

// eachKey resolves one element's address suffix.
//
// An empty key FAILS THE FIRING, and this is the residual's open question answered: derive the
// others and record the refusal, or refuse the lot. Refuse. A fan-out that drops a member
// produces a ledger that is quietly short, and short is the one failure a reader cannot see —
// where a refused firing is loud, is about the whole answer, and leaves the previous state
// standing to be re-derived when the answer is fixed.
func eachKey(spec *action.EachSpec, env launch.Binding, at int) (string, error) {
	which, spelling := spec.Key, "key"
	if spec.ID != nil {
		which, spelling = spec.ID, "id"
	}
	s, err := keyText(which, env)
	if err != nil {
		return "", fmt.Errorf("!each %s on element %d: %w", spelling, at, err)
	}
	return s, nil
}

// keyText resolves a key expression — a fan-out element's, or a single derive's — to the text
// that goes in the address.
//
// An EMPTY key is a failure rather than a blank segment, in both spellings and for one reason:
// an address that silently collapses to the unkeyed one is the fan-out deriving a single entity,
// or the keyed derive re-asking a question it has already had answered. Both are the failure the
// key was written to prevent, and neither is visible in what stands afterwards. A NULL key is
// an empty one, and not the segment `null`: two elements that both lack the field would
// otherwise share an entity. A composite is not a name at all.
func keyText(key entity.Payload, env launch.Binding) (string, error) {
	if lit := action.LiteralKey(key); lit != "" {
		return lit, nil // an author-named id: the same address for every subject
	}
	x, _ := action.WholeExpr(key) // install-checked
	n, err := launch.ExpandValue(x, env)
	if err != nil {
		return "", fmt.Errorf("key %s: %w", x, err)
	}
	s, ok := match.ScalarText(n)
	if !ok {
		return "", fmt.Errorf("key %s is %s, which is not a name: an address segment is the "+
			"text of a scalar", x, ir.Uncomment(n).Type)
	}
	if s == "" {
		return "", fmt.Errorf("key %s is empty: an address read from a value only tells two "+
			"of them apart while every one of them carries it", x)
	}
	return s, nil
}

// deriveLinkage merges the engine's record of what this derivation is about into the content the
// charter wrote.
//
// A PROJECTION — a derive with a literal `id`, one entity for every subject — records the rule
// and not the subject. The entity is about whichever subject fired last, and naming it would
// make every firing new bytes: `mirror.schedule.date` would commit at every hourly tick rather
// than once a day, which is the whole point of a fact standing at its own address.
func deriveLinkage(payload entity.Payload, chain string, subj entity.Ref, projection bool) (entity.Payload, error) {
	from := entity.Obj{"rule": ids.ChainKPath(chain)}
	if !projection {
		from["subject"] = subj.String()
	}
	link := entity.Obj{
		entity.ReservedRoot: entity.Obj{
			entity.MetaKey: entity.Obj{
				DeriveFromField: from,
			},
		},
	}.Payload()
	out, err := tony.Patch(payload.DeepCopy(), link)
	if err != nil {
		return nil, fmt.Errorf("recording what the derivation is about: %w", err)
	}
	return out, nil
}

// errParked is applyOne's answer where the action's writes landed and a suspension holds what it
// would start (launchSpawn): the launch is parked, and the lift starts it. Not a failure, and not
// an action that started nothing: a sequence waits at a parked element as at a running one.
var errParked = errors.New("a suspension holds the launch until it lifts")

// errHeld is applyOne's answer where the action's hooked spawn is held: a task of it is still
// running about the subject, or ending with its hook not yet written. Not a failure of the
// firing, which apply keeps off the rule, and not an element that ran, which advanceSeq would
// otherwise take a nil handle for.
var errHeld = errors.New("a task of this action holds the subject until its hook has run")

// Derived is one entity an action derives, resolved: where it goes and what it holds.
type Derived struct {
	Ref     entity.Ref
	Payload entity.Payload
}

// ownerSettle is how long a firing spawning `as: subject` waits for the subject's owner record to
// land, when the subject has none of its own yet.
const ownerSettle = 250 * time.Millisecond

// namedSegs is where an author-NAMED derive writes: the key alone, with none of the
// (rule, subject) composition eachSegs puts in front of it, so the address is one a charter can
// spell.
//
// VERBATIM, with no sanitising and no hash. Those were an ID's, and this is a SEGMENT: a
// segment holds whatever it holds — a slash, a `#`, a dot — because nothing splits it, and the
// quoting is the rendering's problem rather than identity's. That is the whole of what a derived
// address being a path buys, said once.
func namedSegs(key string) []string { return []string{key} }

// deriveFromField is where the engine records what a derived entity is about, under the reserved
// root: @sys.meta.derivedFrom = {rule, subject}.
//
// Engine-owned, on the exact precedent a spawn sets — "the subject is the engine's to set, not
// the charter's" — and for the same reason: a derivation is about exactly one subject, and which
// one is the Condition's answer, not something the charter should be trusted to interpolate.
const DeriveFromField = "derivedFrom"
