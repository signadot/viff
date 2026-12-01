package trigger

import (
	"time"

	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/pkg/entity"
)

// caused returns the store a firing writes through: one that remembers what woke it, and stamps
// the chain onto whatever it commits.
//
// It is a Store rather than an engine method because entity.Modify takes a Store — so every
// compare-and-swap write goes through the stamp without knowing it exists, which is the property
// that keeps this from being a stamp at ten call sites that an eleventh bypasses.
//
// parent is the revision of the commit that woke the firing, and 0 means the firing had no
// engine-caused cause: a person, a task completing, a mirror, a peer. Both are handled by the
// same lookup — an absent parent has depth 0, so its children stamp 1, which is exactly "an
// external write starts a fresh chain".
func (e *Engine) caused(chain string, parent int64) entity.Store {
	return e.causal.Store(e.store, chain, parent, e.Principal(chain))
}

// Principal is who a firing acts as: the rule's own record, as a place acting —
// `via:mirror.trigger.rule.<name>` (`<package>:<name>` in a package). The rule and not its owner, because a firing has
// no launcher — nobody typed it — and a write carrying the installer's name would say they
// acted when they did not. The perms mirror resolves the address to whoever owns the record,
// which is how the charter acts as its owner without the write saying so.
//
// A chain is the trigger name at its root, then the hooks beneath it (review.onDone), and a
// name cannot carry a dot (validTriggerName), so the root is everything before the first one.
func (e *Engine) Principal(chain string) string {
	return entity.Via(charter.RuleRef(e.confine.Stamp(), ids.ChainRule(chain)))
}

// chainCap is the depth bound: the number of installed triggers, floored at 1.
//
// Read LATE — at the check rather than at install — because the charter moves at runtime: a
// rule added or removed changes how long a chain can legitimately be. The count now is the
// count the pigeonhole argument is about.
func (e *Engine) chainCap() int {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	if len(e.triggers) < 1 {
		return 1
	}
	return len(e.triggers)
}

// SetTripPace sets how long a firing waits when its chain has run past the bound: D, the
// interval a tripped chain then runs at. Zero REFUSES the firing instead, which is the harder
// stop and what a test wants when it needs the runaway to end rather than to hum.
//
// Pacing rather than refusing is the forgiving side to err on — a trip then costs latency rather
// than the state transition — and D is what turns a runaway into a steady, dull background rate
// an operator can live with while they read the report. It is not a rate limit for load: see
// DefaultTripPace for what the default is chosen against, and why it is not derived from a
// throughput figure that moves.
//
// D does NOT vary with how far past the bound the chain has gone. The depth is tracked and
// reported, because it says how badly a charter is looping; the pace is what the loop settles
// at, and a settled loop should look the same whether it is two rules or ten.
func (e *Engine) SetTripPace(d time.Duration) { e.tripPace = d }
