package viffd

import (
	"context"
	"fmt"
	"os"
	"time"

	"go.viff.dev/viff/internal/trigger/bind"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/internal/trigger/vet"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/runner"
)

// firings is the server's rules as records: one queue of charter requests with its processor
// (internal/trigger/queue), and one reconciler of firing obligation records
// (internal/trigger/obligation), over the whole store, as the system. What a rule says, the
// runners and the asks are this server's (bind.Rules, firingTasks, firingAsks).
//
// It keeps nothing a restart needs: the queue carries on from what it has processed, and the
// reconciler from its cursor and the records.
type firings struct {
	system entity.Store
	queue  *queue.Queue
	engine *obligation.Engine
	rules  *bind.Rules
}

// cancelWithin is how long a task asked to cancel is given to end before the reconciler ends
// its record cancelled.
const cancelWithin = 30 * time.Second

// WithReconciler has the server run rules as firing obligation records: charter requests go
// through the queue, and the reconciler walks the firings. Without it the server runs the
// engines it has run so far.
func WithReconciler() Option { return func(o *options) { o.reconciler = true } }

func (s *Server) newFirings() *firings {
	system := entity.As(s.Store, entity.SystemDefault)
	rs := &bind.Rules{System: system}
	asks := &firingAsks{s: s, store: system, rules: rs}
	rs.Denied, rs.Passed = asks.Denied, asks.Passed
	f := &firings{system: system, rules: rs}
	f.engine = &obligation.Engine{System: system, Rules: rs, Asks: asks,
		Tasks: &firingTasks{s: s, store: system, rules: rs, cancelWithin: cancelWithin}}
	checks := bind.Checks{
		Vet: func(store entity.Store, confine match.Subtree, reads []match.Subtree, as string, levels []strata.Stratum,
			rs []rules.Trigger, offer func(runner.Launch) error) (map[string]string, error) {
			return vet.Held(store, confine, reads, as, levels, rs, offer, vet.RunnersChecked)
		},
		Offer: s.offerCheck(),
		Sends: func(to string) bool { _, ok := ioFor(s.Store, to); return ok },
	}
	f.queue = &queue.Queue{System: system, Check: checks.Check, Pace: f.engine.Pace, Beside: s.beside}
	return f
}

// init makes the queue's and the reconciler's places stand.
func (f *firings) init() error {
	if err := queue.Init(f.system); err != nil {
		return err
	}
	return obligation.Init(f.system)
}

// run processes the queue and walks the firings until ctx ends. A round of the reconciler runs
// when the store has a commit it has not seen, at once after a round that did something, and
// otherwise every idle, which is what notices time passing: a cancel overdue, a task lost.
func (f *firings) run(ctx context.Context, idle time.Duration) {
	go func() {
		if err := f.queue.Run(ctx, 20*time.Millisecond); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "viff: the queue of charter requests stopped: %v\n", err)
		}
	}()
	head := func() int64 { return f.system.(interface{ Rev() int64 }).Rev() }
	seen, last := int64(-1), time.Time{}
	for ctx.Err() == nil {
		if now := head(); now != seen || time.Since(last) >= idle {
			seen, last = now, time.Now()
			did, err := f.engine.Once(0)
			if err != nil {
				fmt.Fprintf(os.Stderr, "viff: a round of the reconciler: %v\n", err)
			} else if did > 0 || f.engine.Stale() {
				seen = -1 // look again at once
				continue
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// firingTasksNow is the tasks firing obligation records name: the reconciler's to work, to
// attach to after a restart and to end, so the start leaves them as they stand.
func firingTasksNow(store entity.Store) (map[string]bool, error) {
	recs, err := obligation.Records(entity.As(store, entity.SystemDefault))
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range recs {
		if r.At == obligation.Gate {
			continue
		}
		for _, id := range r.Outside {
			out[id] = true
		}
	}
	return out, nil
}
