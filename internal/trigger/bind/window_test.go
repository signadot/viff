package bind

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir/kpath"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/pkg/entity"
)

// budgets is a store that says what budget each window it was asked for was given, and reads
// the window from the store under it.
type budgets struct {
	entity.Store
	given []time.Duration
}

func (b *budgets) SinceWithin(budget time.Duration, from int64, at ...*kpath.KPath) ([]entity.Commit, error) {
	b.given = append(b.given, budget)
	return entity.SinceWithin(b.Store, budget, from, at...)
}

// The window of commits the walk reads is waited for for minutes, not the store's seconds: a
// replay given up on goes on at docd, so asking again starts a second (git-issue
// 8rpr511ph12kr9e545ng). Window says another.
func TestTheWindowIsWaitedForLongerThanARead(t *testing.T) {
	w := newCharterWorld(t)
	n := w.write(cy, "demo.thing", "a: 1")

	for _, c := range []struct {
		window, want time.Duration
	}{{0, WindowBudget}, {time.Minute, time.Minute}} {
		store := &budgets{Store: w.system}
		r := &Rules{System: store, Window: c.window}
		got, ok, err := r.commit(n)
		if err != nil || !ok || got.Rev != n {
			t.Fatalf("window %v: commit %d: %+v ok=%v err=%v", c.window, n, got, ok, err)
		}
		if len(store.given) != 1 || store.given[0] != c.want {
			t.Errorf("window %v: the replay was given %v, want [%v]", c.window, store.given, c.want)
		}
	}
	if WindowBudget <= 15*time.Second {
		t.Errorf("WindowBudget is %v: no longer than the store's own budget for a read", WindowBudget)
	}
}

// unreadable is a store whose windows of commits cannot be read, as docd's could not while it
// compacted the file they were in.
type unreadable struct{ entity.Store }

func (unreadable) SinceWithin(budget time.Duration, from int64, at ...*kpath.KPath) ([]entity.Commit, error) {
	return nil, fmt.Errorf("replaying viff from %d: %w", from, context.DeadlineExceeded)
}

// A round that cannot read the commit it is at stops there, and says so as a StuckError naming
// that commit, which is what the server's loop waits longer after; a round that reads it does
// not.
func TestARoundThatCannotReadACommitIsStuckThere(t *testing.T) {
	w, e, r := newEngineWorld(t)
	w.applyAs(ana, "demo", map[string]string{"note": `condition:
  subject: {path: "demo.pr.*", value: {stage: new}}
action:
  patch: {stage: seen}
`})
	w.settle(e)
	n := w.write(ana, "demo.pr.1", "{stage: new}")

	r.System = unreadable{w.system}
	did, err := e.Once(0)
	var stuck *obligation.StuckError
	if !errors.As(err, &stuck) || did != 0 {
		t.Fatalf("a round over an unreadable window: did=%d err=%v, want a StuckError and nothing done", did, err)
	}
	if stuck.Commit > n || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("stuck at %d (the write is %d), err %v", stuck.Commit, n, err)
	}

	r.System = w.system
	if did, err := e.Once(0); err != nil || did == 0 {
		t.Fatalf("once the window reads: did=%d err=%v", did, err)
	}
}
