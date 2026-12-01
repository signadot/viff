package trigger

import (
	"context"

	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
)

// evaluate is one rule at one commit: where its condition rises, it fires about the subjects the
// condition names.
func (e *Engine) evaluate(ctx context.Context, t rules.Trigger, c entity.Commit) {
	if subjects := e.edge.Rises(t, c); len(subjects) > 0 {
		e.fireSubjects(ctx, t, c, subjects)
	}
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
