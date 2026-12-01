package trigger

import (
	"context"
)

// AwaitTasks says the engine's host will hand it the tasks the last viff left (AdoptChain,
// Adopt) and say when they are in (TasksIn): the engine does not open before. Called ahead of
// ObserveScoped, and ahead of anything that could hand the engine a task; asked again, it changes
// nothing. An engine whose host says nothing is handed none.
func (e *Engine) AwaitTasks() {
	if e.tasksIn != nil {
		return
	}
	e.tasksIn = make(chan struct{})
	e.opened = make(chan struct{}) // shut from here on, for a task handed over ahead of the start
	e.started = make(chan struct{})
}

// sayStarted says the engine has its context.
func (e *Engine) sayStarted() {
	if e.started != nil {
		e.startedOnce.Do(func() { close(e.started) })
	}
}

// TasksIn says the tasks the last viff left this engine are all in.
func (e *Engine) TasksIn() {
	if e.tasksIn != nil {
		e.tasksInOnce.Do(func() { close(e.tasksIn) })
	}
}

// Opened is closed once the engine is open. nil for an engine nobody started.
func (e *Engine) Opened() <-chan struct{} { return e.opened }

// isOpen reports whether the engine is open: one nobody started is.
func (e *Engine) isOpen() bool {
	if e.opened == nil {
		return true
	}
	select {
	case <-e.opened:
		return true
	default:
		return false
	}
}

// awaitOpen waits until the engine is open, answering false where it stops first.
func (e *Engine) awaitOpen() bool {
	if e.opened == nil {
		return true
	}
	if e.started != nil {
		<-e.started // the context is the start's to set
	}
	ctx := e.bgctx
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-e.opened:
		return true
	case <-ctx.Done():
		return false
	}
}

// open opens the engine: after its charter and its tasks are in, it settles the claims the last
// viff left, and then lets the rules arm and the ends be taken.
func (e *Engine) open(ctx context.Context) {
	for _, in := range []<-chan struct{}{e.Restored(), e.tasksIn} {
		if in == nil {
			continue
		}
		select {
		case <-in:
		case <-ctx.Done():
			return
		}
	}
	// The launches left parked first: a claim waiting on one is in flight, and not a debt.
	if !e.flow.Begin() {
		return // the engine was stopped before it opened
	}
	settled := e.lot.restoreParked(ctx) && e.pay.Settle(ctx)
	e.flow.Begun()
	if !settled {
		return
	}
	close(e.opened)
	// An end that was let pass is taken now, by the read each tracked task waits to make
	// (reapEnded), and a pass arms the rules. A launch left parked that nothing holds now starts.
	e.lot.releaseLaunches()
	e.kick()
}

// Owner is the prefix on every id this engine's rules mint: empty for the root package's.
func (e *Engine) Owner() string { return e.idOwner() }
