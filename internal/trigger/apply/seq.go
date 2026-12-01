package apply

import (
	"fmt"
	"hash/fnv"

	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
)

// Running a sequence.
//
// The facts below are not decoration. A parallel branch is woken by a `when`, and a `when`
// matches facts — so a sequence must PUBLISH its position or the breadth axis (independent
// triggers) cannot observe the depth axis (this) at all. They are also where re-fire
// idempotence stands: between two elements NO task is live, so a registry-only check has a
// hole at exactly every step boundary, which is where a re-fire is most likely to land.
//
// Everything lands under the reserved root on the subject, in its charter half, keyed by
// trigger:
//
//	@sys:
//	  charter:
//	    review:
//	      step:  2         elements completed
//	      steps: 3         len(seq), known at install
//	      shape: "1f2c…"   hash of the declared sequence
//	      done:  true      latched when step reaches steps
//	      ended: failed    the terminal status an off-ramp stopped it at, or `error`
//	      reason: "…"      with `error`: why the element after a completion could not run
//
// `done` and `ended` are the two ways a run CONCLUDES, and a run that concluded either way does
// not run again at this shape (seqConcluded). They are separate fields rather than one, because
// they are separate facts about the subject: `@sys.charter.review.done` is a documented thing
// to write a rule about, and "it finished" must not start meaning "it stopped somewhere".
//
// One reserved name rather than a family of flat keys, because the payload is the AUTHOR's
// document — `flow` on a task entity is the same kind of reservation. The `charter` half
// keeps rule bookkeeping apart from what viff records about the ENTITY (@sys.meta, where the
// lifecycle marker lives): they grow differently — a key per rule against a field per lifecycle
// concern — and flat they collided, since a trigger NAMED `vanishing` would have written its
// progress exactly where the marker goes. See entity.ReservedRoot and docs/trigger-model.md.

// ViffRoot and CharterKey address the engine's own bookkeeping: @sys.charter.<trigger>. The
// reservation is the ENTITY's (entity.ReservedRoot), aliased here because the charter grammar
// is what a reader of this package is looking for.
const (
	ViffRoot   = entity.ReservedRoot
	CharterKey = entity.CharterKey
)

// Progress field names under @sys.charter.<trigger>.
const (
	SeqStep  = "step"
	SeqSteps = "steps"
	SeqShape = "shape"
	SeqDone  = "done"
	SeqEnded = "ended"
	// seqReason says why a run ended at seqEndedError: the error of the element that could not
	// continue off its task's completion (failResumed).
	SeqReason = "reason"
)

// seqEndedError is what `ended` holds when an element resumed off a task's completion failed,
// rather than a task reaching an off-ramp status.
const SeqEndedError = "error"

// occurrenceOf is the firing a hook's or a resumed element's trouble is about: the commit the
// rule fired at, off the task's record where the occasion is a task's completion, and the firing's
// own commit where a sequence of bare patches finished off the firing itself.
func occurrenceOf(oc firing.Occasion) int64 {
	if mirror.IsTask(oc.Event.Ref) {
		return mirror.OccurrenceOf(oc.Event.To)
	}
	return oc.Commit.Rev
}

func StepIn(facts entity.Payload) (int, bool) {
	n := ir.Uncomment(entity.Get(facts, SeqStep))
	if n == nil || n.Type != ir.NumberType || n.Int64 == nil {
		return 0, false
	}
	return int(*n.Int64), true
}

// collectShapes walks an action tree, recording a hash at every chain that carries a sequence.
// A trigger may hold more than one — nesting a seq inside a seq is rejected, but a completion
// hook of the root action may carry its own.
func collectShapes(chain string, a *action.Action, into map[string]string) {
	if len(a.Seq) > 0 {
		into[chain] = SeqShapeHash(a.Seq)
	}
	for i := range a.Seq {
		collectShapes(ids.SeqChain(chain, i), &a.Seq[i], into)
	}
	for _, h := range []struct {
		field string
		act   *action.Action
	}{
		{"onDone", a.OnDone},
		{"onFailed", a.OnFailed},
		{"onCancelled", a.OnCancelled},
	} {
		if h.act != nil {
			collectShapes(chain+"."+h.field, h.act, into)
		}
	}
}

// seqShapeHash fingerprints a declared sequence, so a charter edit under a RUNNING sequence is
// detectable. A hash rather than a stored copy of the actions: these tasks can run for a
// very long time, and a retained snapshot per live sequence would be a retention floor the
// store could never compact past. Detecting that the shape moved is all refusing to continue
// needs — reconstructing the old one is not.
func SeqShapeHash(seq []action.Action) string {
	h := fnv.New32a()
	for i, el := range seq {
		el = match.Detached(el) // an element of an installed rule, encoded here (match.Detached)
		n, err := el.ToTonyIR()
		if err != nil {
			// Unrenderable is its own fingerprint: it must not collide with a real shape.
			fmt.Fprintf(h, "%d:<unrenderable>", i)
			continue
		}
		b, err := codec.Marshal(n, codec.Tony)
		if err != nil {
			fmt.Fprintf(h, "%d:<unmarshalable>", i)
			continue
		}
		fmt.Fprintf(h, "%d:%s", i, b)
	}
	return fmt.Sprintf("%08x", h.Sum32())
}

// ── claiming a run ───────────────────────────────────────────────────────────
