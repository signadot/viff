package trigger

import (
	"context"

	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
)

// evaluate is one rule at one commit: where its condition rises, it fires about the subjects the
// condition names.
func (e *Engine) evaluate(ctx context.Context, t rules.Trigger, c entity.Commit) {
	if subjects := e.edge.Rises(t, c); len(subjects) > 0 {
		e.fireSubjects(ctx, t, c, subjects)
	}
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
func (hp *payer) working(t rules.Trigger, subj entity.Ref) bool {
	if t.Action.Spawn == nil {
		return false // nothing it starts could still be running
	}
	id := ids.SpawnID(hp.owner(), ids.ChainID(t.Name), subj)
	_, live := hp.flow.Get(id)
	return live
}

// heldForHook is working as the store knows it: whether a task of the top-level action's spawn
// about subj holds the subject until its completion hook has run — the claim applyOne takes and
// applyHook releases. Asked where working is, before the gates, and answered from the store
// rather than the live registry, so it holds across a restart and through the moment between a
// task ending and its hook writing, where the registry has already let the id go. The claim
// itself settles a race; this spares a question on the docket for a firing it would refuse.
func (hp *payer) heldForHook(t rules.Trigger, subj entity.Ref) bool {
	if !t.Action.Hooked() {
		return false
	}
	_, held, err := hp.store.Get(mirror.ClaimRef(ids.SpawnID(hp.owner(), ids.ChainID(t.Name), subj)))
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
func (hp *payer) heldOff(t rules.Trigger, subj entity.Ref) bool {
	hp.refusedMu.Lock()
	defer hp.refusedMu.Unlock()
	held := false
	if hp.working(t, subj) {
		hp.trace("%s: %s already has work running; not firing again", t.Name, subj)
		held = true
	} else if hp.heldForHook(t, subj) {
		hp.trace("%s: a task of its spawn holds %s until its hook has run; not firing", t.Name, subj)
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
func (hp *payer) released(chain string, subj entity.Ref, own bool) bool {
	hp.refusedMu.Lock()
	defer hp.refusedMu.Unlock()
	take := func() bool { // under refusedMu
		key := chain + "\x00" + subj.String()
		was := hp.refused[key]
		delete(hp.refused, key)
		return own && was
	}
	landed := hp.claims.Release(chain, subj, func() {
		hp.refusedMu.Lock()
		was := take()
		hp.refusedMu.Unlock()
		if was {
			hp.reconsider(chain, subj)
		}
	})
	return landed && take()
}

// reconsider fires a rule about a subject it still selects, at the head: what a hold owes the
// subject once it is off, for the firings it refused (heldOff). Nothing where the rule
// no longer selects it — the hook's own patch is usually what took it out — and nothing where
// no firing was refused, so a hook that writes nothing does not fire its rule again by itself:
// a rule whose done path does not latch would otherwise run without end.
func (e *Engine) reconsider(name string, subj entity.Ref) {
	t, ok := e.triggerNamed(name)
	if !ok || !e.edge.SelectsNow(t, subj) {
		return
	}
	ctx := e.bgctx
	if ctx == nil {
		ctx = context.Background()
	}
	oc := firing.Occasion{Commit: entity.Commit{Rev: e.store.Head()}, Snap: &firing.SnapCache{},
		Within: rules.FiringWithin(t), Reader: e.reader(t.Name)}
	e.tracef("%s: %s was held and has changed; firing at rev %d", t.Name, subj, oc.Commit.Rev)
	go e.fireOne(ctx, t, oc, subj)
}

// endFlight releases a firing and fires what arrived during it (claimOrDefer), with the rule as
// it now stands and only if it still selects the subject — checked against the store as it is
// now, so a firing whose own write moved the subject out of the selection is not followed by one
// about the world before it.
func (e *Engine) endFlight(ctx context.Context, name string, subj entity.Ref) {
	again := e.inflight.Release(name, subj)
	if again == nil || ctx.Err() != nil {
		return
	}
	t, ok := e.triggerNamed(name)
	if !ok || !e.edge.SelectsNow(t, subj) {
		return
	}
	go e.fireOne(ctx, t, *again, subj)
}
