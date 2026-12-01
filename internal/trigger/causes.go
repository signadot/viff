package trigger

import (
	"time"
)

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

// Principal is who a rule acts as: via the rule's own record, so that what it writes is its
// installer's to have written.
func (e *Engine) Principal(chain string) string { return e.writer.Principal(chain) }
