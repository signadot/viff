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

	"github.com/signadot/tony-format/go-tony/ir/kpath"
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
	// The loop that runs now, if one does (start).
	runMu   sync.Mutex
	stop    context.CancelFunc
	stopped chan struct{}
	system  entity.Store
	queue   *queue.Queue
	engine  *obligation.Engine
	rules   *bind.Rules
	tasks   *firingTasks // the runners, asked by a task's id
	chains  *bind.Chains // the cycle throttle, in memory
	checks  bind.Checks  // the queue's check of a request

	// troubles is what went wrong at the rules' firings, the latest of each kind for each rule
	// revision, since this server started: what the old engine keeps for each rule
	// (internal/trigger/trouble), and in memory as there. A rule installed again with its
	// mistake corrected is a new revision and reads clean.
	troubleMu sync.Mutex
	troubles  map[queue.Rev]*trouble.Log
}

// troubled keeps what the reconciler says went wrong at a firing's position.
func (f *firings) troubled(r obligation.Record, why string) {
	f.troubleLog(r.Rev).Failed(bind.Chain(r.Rev.Rule, r.At), r.Subject, errors.New(why))
}

// unread keeps a commit at which a rule's condition read a place where nothing stands
// (bind.Rules.Unread): the rule named nobody there.
func (f *firings) unread(rev queue.Rev, commit int64, err error) {
	f.troubleLog(rev).Unread(rev.Rule, commit, err)
}

// troubleLog is the log of a rule revision's troubles, made where there is none.
func (f *firings) troubleLog(rev queue.Rev) *trouble.Log {
	f.troubleMu.Lock()
	defer f.troubleMu.Unlock()
	if f.troubles == nil {
		f.troubles = map[queue.Rev]*trouble.Log{}
	}
	log := f.troubles[rev]
	if log == nil {
		log = &trouble.Log{Logger: slog.Default()}
		f.troubles[rev] = log
	}
	return log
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
func (f *firings) troubleCount() (failed, unread int, err error) {
	stood, err := queue.Standing(f.system)
	if err != nil {
		return 0, 0, err
	}
	f.troubleMu.Lock()
	defer f.troubleMu.Unlock()
	for rev, log := range f.troubles {
		if !slices.Contains(stood, rev) {
			delete(f.troubles, rev)
			continue
		}
		n, u := log.Counts()
		failed, unread = failed+n, unread+u
	}
	return failed, unread, nil
}

// cancelWithin is how long a task asked to cancel is given to end before the reconciler ends
// its record cancelled.
const cancelWithin = 30 * time.Second

// WithReconciler is kept for callers that still pass it: every server runs rules as firing
// obligation records now.
func WithReconciler() Option { return func(*options) {} }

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
	rs.Unread = f.unread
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

// halt stops the loop start began, and waits for it; nothing where none runs. A test that
// takes the reconciler's steps itself calls it.
func (f *firings) halt() {
	f.runMu.Lock()
	defer f.runMu.Unlock()
	if f.stop != nil {
		f.stop()
		<-f.stopped
		f.stop = nil
	}
}

// RunFirings runs the queue of charter requests and the reconciler under ctx, as Start does
// among its phases: for a server that is handed requests and never started, which a test's
// often is. An install waits for the queue, and nothing answers it where no loop runs.
func (s *Server) RunFirings(ctx context.Context) error {
	return s.firings.start(ctx, time.Second)
}

// start makes the places stand and runs the loop under ctx, in place of a loop started before:
// that one is stopped and waited for first, so one queue and one reconciler run at a time.
func (f *firings) start(ctx context.Context, idle time.Duration) error {
	if err := f.init(); err != nil {
		return err
	}
	f.runMu.Lock()
	defer f.runMu.Unlock()
	if f.stop != nil {
		f.stop()
		<-f.stopped
	}
	ctx, f.stop = context.WithCancel(ctx)
	stopped := make(chan struct{})
	f.stopped = stopped
	go func() {
		defer close(stopped)
		f.run(ctx, idle)
	}()
	return nil
}

// run processes the queue and walks the firings until ctx ends. A round of the reconciler runs
// when the store has a commit it has not seen, at once after a round that did something, when
// a firing the cycle throttle held may go, and otherwise every idle, which is what notices
// time passing: a cancel overdue, a task lost.
// loopPause is how long the reconciler's loop waits before it asks the store where it is again.
// Each asking is a read of the store (LogdStore.Rev opens a watch on the root where none
// stands), so the pause is what an idle server costs.
const loopPause = 20 * time.Millisecond

// After rounds that stopped at the same commit, the loop holds off before the next: not at all
// after the first, which may have met a blip, then stuckFirst, doubling up to stuckMost. A
// round that stopped at another commit starts again from the first, and a round that did not
// stop at one ends the holding off.
//
// And it holds off at least as long as the round took. A round that stopped because its window
// of commits ran out of time (bind.WindowBudget) met a store that could not replay it in
// minutes, and asked again at once it starts that replay over; on go-tony before v0.0.257,
// which did not stop a replay given up on, beside the one still running.
//
// It used to look again at the next commit, which on a busy store is a second away. On staging
// a window could not be read for as long as docd compacted the file it was in, and the loop
// asked for it every fifteen seconds for half an hour, each time a new whole-instance replay
// that docd ran to the end beside the ones before (git-issue 8rpr511ph12kr9e545ng).
const (
	stuckFirst = 15 * time.Second
	stuckMost  = 5 * time.Minute
)

// backoff is how long the reconciler's loop holds off after rounds that stopped at a commit.
type backoff struct {
	at    int64         // the commit the last round stopped at
	wait  time.Duration // what the rounds stopped there have earned
	until time.Time
}

// after is told how a round ended, how long it took, and when, and answers how long the loop
// now holds off.
func (b *backoff) after(did int, err error, took time.Duration, now time.Time) time.Duration {
	var stuck *obligation.StuckError
	if !errors.As(err, &stuck) {
		*b = backoff{}
		return 0
	}
	if did > 0 || stuck.Commit != b.at {
		b.at, b.wait = stuck.Commit, 0 // it got somewhere first
	} else {
		b.wait = min(max(2*b.wait, stuckFirst), stuckMost)
	}
	hold := max(b.wait, took)
	b.until = now.Add(hold)
	return hold
}

// holds says whether the loop is still holding off at now.
func (b *backoff) holds(now time.Time) bool { return now.Before(b.until) }

func (f *firings) run(ctx context.Context, idle time.Duration) {
	queueDone := make(chan struct{})
	defer func() { <-queueDone }()
	// The queue is asked for its next step when the store has moved, since a request is a
	// commit (poked, below); every pause while a request waits for the engine, which no commit
	// says is over, or the store did not answer; and a few times a second otherwise, for a
	// commit made while a long round kept the loop from noticing. Asked every pause whatever
	// had happened, it made a quarter of all this process's reads of the store, to find
	// nothing.
	poked := make(chan struct{}, 1)
	go func() {
		defer close(queueDone)
		for ctx.Err() == nil {
			_, did, waiting, err := f.queue.Step()
			if did && err == nil {
				continue // and the next request at once
			}
			wait, quiet := loopPause, waiting == "" && err == nil
			if quiet {
				wait = 250 * time.Millisecond
			}
			select {
			case <-ctx.Done():
			case <-poked:
			case <-time.After(wait):
			}
		}
	}()
	head := func() int64 { return f.system.(interface{ Rev() int64 }).Rev() }
	// The loop keeps a watch standing on the store for as long as it runs. Rev with no watch
	// standing opens one on the root and reads the whole state each time it is asked, and the
	// loop, the rules and the reconciler ask it at every commit they look at: on a store of a
	// few thousand commits that was thirty milliseconds an asking, and most of what a round
	// took. With the watch standing Rev is a field read, and a commit wakes the loop without
	// waiting out the pause.
	woke := make(<-chan entity.Commit)
	if o, ok := f.system.(interface {
		Observe(at ...*kpath.KPath) (<-chan entity.Commit, func())
	}); ok {
		ch, stop := o.Observe()
		defer stop()
		woke = ch
	}
	seen, last := int64(-1), time.Time{}
	var held backoff
	for ctx.Err() == nil {
		due, waits := f.engine.Due() // a firing the cycle throttle held may go
		if now := head(); !held.holds(time.Now()) && (now != seen || time.Since(last) >= idle || (waits && !time.Now().Before(due))) {
			if now != seen {
				select {
				case poked <- struct{}{}:
				default:
				}
			}
			seen, last = now, time.Now()
			did, err := f.engine.Once(0)
			if wait := held.after(did, err, time.Since(last), time.Now()); wait >= time.Second {
				fmt.Fprintf(os.Stderr, "viff: a round of the reconciler: %v (the next in %s)\n", err, wait.Round(time.Second))
			} else if err != nil {
				fmt.Fprintf(os.Stderr, "viff: a round of the reconciler: %v\n", err)
			}
			// A round that stepped something looks again at once, whether or not a firing
			// went wrong in it: the ones it stepped have their next steps. One that stepped
			// nothing and went wrong waits to be woken, and does not spin. One that stopped at
			// a commit waits out the backoff as well, whatever it stepped.
			if did > 0 || (err == nil && f.engine.Stale()) {
				seen = -1 // look again at once
				continue
			}
		}
		select {
		case <-ctx.Done():
		case <-woke:
			for more := true; more; { // every commit that has arrived is one look
				select {
				case _, more = <-woke:
				default:
					more = false
				}
			}
		case <-time.After(loopPause):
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
