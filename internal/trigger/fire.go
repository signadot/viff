package trigger

import (
	"context"
	"fmt"
	"strings"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/schedule"
	"go.viff.dev/viff/pkg/task"
)

// countFire records that one entity was acted on. It is a counter and nothing more: what
// bounds a runaway is the cycle throttle (causal.go), which recognizes the loop rather than
// running out of a number.
//
// There WAS a budget here — maxFires, engine-wide, cumulative, never reset — and it was the
// only thing standing between a rule soup and a store filling up. It is gone, for two reasons
// beyond redundancy. It bounded an engine's LIFETIME rather than any loop, so one looping rule
// exhausted the allowance for every other rule and the engine then stopped firing everything,
// permanently. And a paced cycle is now a legitimate thing to write — a control loop through a
// gate or a ticker — which burns such a budget every lap, so any finite setting was a timer on
// the charter's death rather than a safety limit.
//
// What it also bounded, and nothing does now, is fan-out WIDTH: one firing over 200 members is
// 200 actions, and depth correctly sees that as width. If that wants bounding it belongs per
// firing, refused loudly, because width is a property of a firing and not of an engine's
// lifetime. Nothing in the tree ever set the budget (it defaulted to unbounded and no server
// configured it), so removing it changes no deployed behaviour.
func (e *Engine) countFire() {
	e.mu.Lock()
	e.fired++
	e.mu.Unlock()
}

// fireSubjects starts one firing per selected member, settling first what each one's causal
// chain is and whether it may run at all (see causeFor and throttled — the throttle is asked
// per SUBJECT, because a chain is per subject).
func (e *Engine) fireSubjects(ctx context.Context, t rules.Trigger, c entity.Commit, subjects []entity.Ref) {
	// Worked out once for the rule rather than per subject: it walks the rule's document, and
	// the answer is the same for every member of a fan-out.
	within := rules.FiringWithin(t)
	// ONE SNAPSHOT FOR THE FAN-OUT. Every member reads the same places (within), at the same
	// commit (c), as the same rule (reader), so its snapshot is the same world, and one each
	// was that one read N times over, all at once. On staging, a rule over every open pull
	// request took sixty-three snapshots of the whole github subtree for one commit, and the
	// store's session budget ran out under them. Shared, it is taken by whichever member asks
	// first and read by the rest. A member that is paced (below) reads it later, still at c.
	snap := &firing.SnapCache{}
	reader := e.reader(t.Name)
	for _, subj := range subjects {
		parent := e.causal.CauseFor(t, c, subj)
		// The causing commit rides ALONGSIDE the causal parent rather than replacing it: parent
		// is zeroed when this firing begins a fresh chain, and c is the commit that caused it
		// either way. See occasion.
		oc := firing.Occasion{Commit: c, Parent: parent, Snap: snap, Within: within, Reader: reader}
		// Before the throttle, which counts the trip and marks the chain reported: a firing a
		// suspension holds is not one the throttle should have seen.
		if held := e.holding(t.Name, subj); len(held) > 0 {
			e.tracef("%s: %s is suspended (%s); not firing", t.Name, subj, strings.Join(held, ", "))
			continue
		}
		if e.causal.Throttled(t, subj, parent) {
			if e.tripPace <= 0 {
				continue // no pace configured: refuse outright, and the chain ends here
			}
			// Pace it: hold the firing for D and then let it through, so a tripped chain
			// runs at a dull steady rate rather than at the speed of the store. The wait is
			// in this goroutine, not on the dispatch path — see pauseFor.
			go func(subj entity.Ref, oc firing.Occasion) {
				if !e.causal.PauseFor(ctx, subj, e.tripPace) {
					return
				}
				e.fireOne(ctx, t, oc, subj)
			}(subj, oc)
			continue
		}
		go e.fireOne(ctx, t, oc, subj)
	}
}

// fireOne is one firing: hold the subject, resolve the gates conjunctively, and act if they
// all proceed.
//
// The subject is settled before any gate — selected from the snapshot the rule was evaluated
// against — which is what lets a gate say what it is deciding about, and stops a long approval
// sliding the answer underneath itself.
func (e *Engine) fireOne(ctx context.Context, t rules.Trigger, oc firing.Occasion, subj entity.Ref) {
	// One firing at a time per subject, for as long as the WORK lasts — which is two things,
	// because a firing can outlive its own function call:
	//
	//   claimFlight  covers the firing itself: the gates being answered, the action applied.
	//   working      covers what it started: a spawned task still running.
	//
	// Every commit meanwhile re-selects the subject, since the write that would release it is
	// exactly what has not happened yet. Neither check changes what RUNS — spawnHooked already
	// refuses a second task under a live id — but together they stop a firing for work
	// already under way from posing a question and spending budget before being told so.
	// And again here, because a paced firing waits out the throttle before it arrives.
	if !e.flow.Begin() {
		return // the engine is closing, or was stopped
	}
	defer e.flow.Begun()
	// A firing waits on its gates only while the engine is not closing (Close): its own context,
	// which ends with the firing. What it starts as it ends outlives it, and runs under the
	// context the firing was given (endFlight).
	given := ctx
	ctx, cancel := context.WithCancel(given)
	defer cancel()
	defer context.AfterFunc(e.flow.CloseContext(), cancel)()
	if held := e.holding(t.Name, subj); len(held) > 0 {
		e.tracef("%s: %s is suspended (%s); not firing", t.Name, subj, strings.Join(held, ", "))
		return
	}
	if e.heldOff(t, subj) {
		return
	}
	fl, ok := e.inflight.ClaimOrDefer(t.Name, subj, &oc)
	if !ok {
		return
	}
	defer e.endFlight(given, t.Name, subj)

	subjects := []entity.Ref{subj} // the gate and motion identities are over the firing's set
	// THE RULE'S THREE PARTS, IN ORDER. The condition has already named subj (evaluate). The gates
	// give one verdict of the firing (askGates). And the verdict picks what runs: `action` where
	// they passed, `onDenied` where one refused, nothing where the question went moot.
	v := e.gates.Ask(ctx, fl, t, oc, subj, subjects)
	if !v.Asked {
		return
	}

	if !v.Proceed {
		// A no is a decision, and until this it was a decision with no consequence in the
		// store: nothing was written, so the subject stayed in the state that asked the
		// question, and the next commit to touch it for any reason re-fired the rule and
		// asked again what somebody had already answered. The
		// latch a well-formed rule carries could not help — it lives in the action, and on
		// a deny the action never runs.
		//
		// So the charter says what a no means, and the engine writes nothing of its own
		// invention. A rule with no onDenied behaves exactly as it did (advise names it at
		// install), which is what keeps this additive.
		//
		// ONCE, however many gates refused: the consequence is the rule's, and two refusals of
		// one firing are one no. It is told of the first by the gates' order in the rule
		// (`denied`), which is the same on every run.
		act := t.DeniedAction()
		if act == nil || v.Denied == nil {
			return // nobody refused, or the rule says nothing about a no — no budget consumed
		}
		oc.Denied = v.Denied
		// Addressed as its place in the charter, like a completion hook's chain: the id it
		// writes or spawns under is where a reader can go and find the words. What fails in
		// it is kept on the rule by apply, per subject.
		chain := t.Name + "." + rules.DeniedField
		if err := e.apply.Apply(*act, chain, oc, subjects, refs.FromSubject); err != nil {
			e.tracef("%s on %s (gate %v): %v", chain, subj, oc.Denied[firing.DeniedPartGate], err)
		}
		return // some gate denied — no budget consumed
	}
	// Counted only for a firing that proceeds, so a denied gate leaves no trace of a firing
	// that did not happen. One firing, one entity acted on.
	e.countFire()
	e.tracef("fire %s on %s", t.Name, subj)
	// ev.Rev is this firing's place in its causal chain, settled by causeFor before the firing
	// started — including whether a gate paces it. Nothing here needs to revisit that.
	//
	// A trigger firing has no privileged cause: the change that dispatched it is a doorbell,
	// so the action's references read the subject (see refSource).
	//
	// What fails in it is kept on the rule by apply, per subject (trouble.go): the firing has no
	// task to write a failure on, and its author is who can mend it.
	oc.Passed = append(oc.Passed, v.Passed...)
	_ = e.apply.Apply(t.Action, t.Name, oc, subjects, refs.FromSubject)
}

// refIDs renders a witness as its entity ref strings (audit trail on the motion).
func refIDs(refs []entity.Ref) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.String())
	}
	return out
}

// matchText renders a match pattern the way the charter that declared it is written, so
// the operator can compare the message against their own file rather than translate Go's
// map formatting back into tony.
func matchText(m map[string]any) string {
	b, err := codec.Marshal(m, codec.Tony)
	if err != nil {
		return fmt.Sprintf("%v", m)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// spawnHooked is Spawn with completion hooks: hooks is the spawning action (its onX fire when
// this task ends), chain is this spawn's position in a hook chain (for deterministic nested
// ids). Public Spawn passes nil/"" — an ordinary spawn with no chaining.
func (e *Engine) spawnHooked(id string, spec launch.Spec, hooks *action.Action, chain string) task.Handle {
	return e.startHooked(id, spec, hooks, chain, nil, e.spawn)
}

// startHooked is spawnHooked with what starts the task named: the Spawner, or for a launch the
// engine refuses itself, the Spawner given the refusal, which starts nothing and answers a task
// that has already failed — one that passes every check a spawn does and whose end track takes
// at once, so its completion hooks run as a started task's would. within is the narrowing of the
// firing that spawns it, which its hooks read by (flowTask.within).
func (e *Engine) startHooked(id string, spec launch.Spec, hooks *action.Action, chain string, within [][]string,
	start func(id string, spec launch.Spec) task.Handle) task.Handle {
	if e.spawn == nil {
		e.tracef("no spawner configured; cannot spawn %q", id)
		return nil
	}
	// THE BACKSTOP every spawn passes through: a suspended subject starts nothing.
	subj, _ := entity.ParseAddr(spec.Subject)
	if held := e.settled(mirror.TriggerOf(chain), subj); len(held) > 0 {
		e.tracef("spawn %s: suspended (%s); not spawning", id, strings.Join(held, ", "))
		return nil
	}
	// Idempotent per id: spawnID is deterministic per (trigger, subject), so a re-fire about
	// the same subject must not start a second task. A runner answers a launch of a live id
	// with the task that has it, and starts none; the engine, which owns the live registry,
	// says so first, with the handle it tracks and nothing sent.
	if fp, running := e.flow.Get(id); running {
		e.tracef("task %s already live (subject %s); not respawning", id, fp.Subject)
		return fp.Handle
	}
	// ONCE-EVER ABOUT A TICK. A trigger fires on what already matches when it opens, so a
	// restart or a re-install re-fires the tick standing under its schedule, and the dedupe
	// above ends with the task. A tick's address never recurs — the schedule and the instant it
	// was due — so a task record standing for this id, live or done, is the spawn having
	// happened. The general rule for a world subject stays what it was: a subject may come
	// round again, and the latch is the charter's to write.
	if schedule.IsTickSubject(subj.Segs()) {
		if _, ran, err := e.store.Get(mirror.Ref(id)); err == nil && ran {
			e.tracef("task %s already ran (subject %s is a tick, which never recurs); not respawning", id, spec.Subject)
			return nil
		}
	}

	e.tracef("spawn task %s (doer=%s): %s", id, spec.Who(), spec.Prompt)
	h := start(id, spec)
	if h != nil && spec.Subject != "" {
		var owed any
		if hooks != nil {
			owed = &obligation{hooks: hooks, within: within}
		}
		e.track(flow.Task{ID: id, Subject: spec.Subject, Handle: h, Owed: owed, Chain: chain, Occurrence: spec.Occurrence})
	}
	return h
}
