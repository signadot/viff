package bind

import (
	"log/slog"
	"time"

	"go.viff.dev/viff/internal/trigger/causal"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
)

// Chains is the cycle throttle (docs/cycle-throttle.md) for rules that run as records: the
// chain of causes behind the rules' writes, in memory, and the trip of a firing whose chain
// has run past the number of rules standing.
//
// A firing's chain goes on from the commit it matched at where that commit changed its
// subject, its rule has no gate that waits, and no task of its own has ended before the
// write. A firing that trips waits Pace before its first step and then runs; where Pace is
// zero it does not run.
type Chains struct {
	Rules   *Rules
	Tracker *causal.Tracker
	Pace    func() time.Duration
}

// NewChains is a throttle over the rules, whose bound is how many rule revisions stand.
func NewChains(rs *Rules, pace func() time.Duration) *Chains {
	c := &Chains{Rules: rs, Pace: pace, Tracker: &causal.Tracker{Logger: slog.Default()}}
	c.Tracker.Trace = func(format string, a ...any) {}
	c.Tracker.Cap = func() int {
		stood, err := queue.Standing(rs.System)
		if err != nil || len(stood) < 1 {
			return 1
		}
		return len(stood)
	}
	return c
}

// cause is the commit the firing's chain goes on from, 0 where it begins one.
func (c *Chains) cause(r obligation.Record) int64 {
	t, err := c.Rules.Trigger(r.Rev)
	if err != nil || t.Blocks() {
		return 0
	}
	// A commit no firing wrote is at no depth, and a chain goes on from it as it would begin:
	// the tracker says the same of both, so what the commit changed is not asked.
	if c.Tracker.DepthOf(r.Matched) == 0 {
		return 0
	}
	if changed, err := c.Rules.changed(r.Matched, r.Subject); err != nil || !changed {
		return 0
	}
	return r.Matched
}

func (c *Chains) Taken(r obligation.Record) (wait time.Duration, refuse bool) {
	t, err := c.Rules.Trigger(r.Rev)
	if err != nil {
		return 0, false
	}
	if !c.Tracker.Throttled(t, r.Subject, c.cause(r)) {
		return 0, false
	}
	d := c.Pace()
	return d, d <= 0
}

func (c *Chains) Wrote(r obligation.Record, commit int64, timed bool) {
	t, err := c.Rules.Trigger(r.Rev)
	if err != nil {
		return
	}
	var parent int64
	if !timed {
		parent = c.cause(r)
	}
	c.Tracker.Record(commit, Chain(t.Name, r.At), parent)
}
