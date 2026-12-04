package viffd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"go.viff.dev/viff/internal/trigger/bind"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/internal/trigger/trouble"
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
	tasks  *firingTasks // the runners, asked by a task's id
	chains *bind.Chains // the cycle throttle, in memory
	checks bind.Checks  // the queue's check of a request

	// troubles is what went wrong at the rules' firings, the latest of each kind for each rule
	// revision, since this server started: what the old engine keeps for each rule
	// (internal/trigger/trouble), and in memory as there. A rule installed again with its
	// mistake corrected is a new revision and reads clean.
	troubleMu sync.Mutex
	troubles  map[queue.Rev]*trouble.Log
}

// troubled keeps what the reconciler says went wrong at a firing's position.
func (f *firings) troubled(r obligation.Record, why string) {
	f.troubleMu.Lock()
	if f.troubles == nil {
		f.troubles = map[queue.Rev]*trouble.Log{}
	}
	log := f.troubles[r.Rev]
	if log == nil {
		log = &trouble.Log{Logger: slog.Default()}
		f.troubles[r.Rev] = log
	}
	f.troubleMu.Unlock()
	log.Failed(bind.Chain(r.Rev.Rule, r.At), r.Subject, errors.New(why))
}

// troublesOf is what has gone wrong at a rule revision's firings, the latest of each kind.
func (f *firings) troublesOf(rev queue.Rev) []trouble.Record {
	f.troubleMu.Lock()
	log := f.troubles[rev]
	f.troubleMu.Unlock()
	if log == nil {
		return nil
	}
	return log.List()
}

// troubleCount is how many firings have failed under the rule revisions that stand, and it
// drops what is kept for those that no longer do.
func (f *firings) troubleCount() (failed int, err error) {
	stood, err := queue.Standing(f.system)
	if err != nil {
		return 0, err
	}
	f.troubleMu.Lock()
	defer f.troubleMu.Unlock()
	for rev, log := range f.troubles {
		if !slices.Contains(stood, rev) {
			delete(f.troubles, rev)
			continue
		}
		n, _ := log.Counts()
		failed += n
	}
	return failed, nil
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
	f.tasks = &firingTasks{s: s, store: system, rules: rs, cancelWithin: cancelWithin}
	f.engine = &obligation.Engine{System: system, Rules: rs, Asks: asks, Tasks: f.tasks}
	f.chains = bind.NewChains(rs, s.tripPaceNow)
	f.engine.Chains = f.chains
	f.engine.Troubled = f.troubled
	checks := bind.Checks{
		Vet: func(store entity.Store, confine match.Subtree, reads []match.Subtree, as string, levels []strata.Stratum,
			rs []rules.Trigger, offer func(runner.Launch) error) (map[string]string, error) {
			return vet.Held(store, confine, reads, as, levels, rs, offer, vet.RunnersChecked)
		},
		Offer: s.offerCheck(),
		Sends: func(to string) bool { _, ok := ioFor(s.Store, to); return ok },
	}
	f.checks = checks
	f.queue = &queue.Queue{System: system, Check: checks.Check, Pace: f.engine.Pace, Beside: s.beside}
	return f
}

// checkRunnersToCome is the queue's check with a spawn no runner offers let by, as the check
// of a charter asks for a server whose runners are not up yet (?runners=to-come): the rules
// let by are put in waits, by their charter's address. Everything else is refused as the
// queue refuses it.
func (f *firings) checkRunnersToCome(waits map[string][]string) func(queue.Checking) error {
	c := f.checks
	c.Vet = func(store entity.Store, confine match.Subtree, reads []match.Subtree, as string, levels []strata.Stratum,
		rs []rules.Trigger, offer func(runner.Launch) error) (map[string]string, error) {
		holds, err := vet.Holds(store, confine, reads, as, levels, rs, offer, vet.RunnersToCome)
		if err != nil {
			return nil, err
		}
		held := map[string]string{}
		for name, h := range holds {
			if h.Kind == vet.Runner {
				waits[confine.Stamp()] = append(waits[confine.Stamp()], name)
				continue
			}
			held[name] = h.Why
		}
		return held, nil
	}
	return c.Check
}

// init makes the queue's and the reconciler's places stand.
func (f *firings) init() error {
	if err := queue.Init(f.system); err != nil {
		return err
	}
	return obligation.Init(f.system)
}

// run processes the queue and walks the firings until ctx ends. A round of the reconciler runs
// when the store has a commit it has not seen, at once after a round that did something, when
// a firing the cycle throttle held may go, and otherwise every idle, which is what notices
// time passing: a cancel overdue, a task lost.
func (f *firings) run(ctx context.Context, idle time.Duration) {
	go func() {
		if err := f.queue.Run(ctx, 20*time.Millisecond); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "viff: the queue of charter requests stopped: %v\n", err)
		}
	}()
	head := func() int64 { return f.system.(interface{ Rev() int64 }).Rev() }
	seen, last := int64(-1), time.Time{}
	for ctx.Err() == nil {
		due, waits := f.engine.Due() // a firing the cycle throttle held may go
		if now := head(); now != seen || time.Since(last) >= idle || (waits && !time.Now().Before(due)) {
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
