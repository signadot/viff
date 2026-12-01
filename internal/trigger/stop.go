package trigger

import (
	"errors"

	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/pkg/task"
)

// ErrClosing is why a launch, or a change to the charter, is refused in an engine whose charter
// is being taken down (Close).
var ErrClosing = errors.New("the charter package is being uninstalled")

// TAKING A CHARTER DOWN is two steps, the host's to drive.
//
// Close locks it: from then nothing is launched and the charter is not changed, while the ends
// of the tasks that are running are still taken, each with its hook. The host cancels those
// tasks and waits until the engine is not Busy: every task has ended, and every end is taken.
// Then the charter's records are removed and Stop ends what is left.
//
// WORK IS ASKED FOR BEFORE IT BEGINS, under the lock the closing and the stop are set under,
// and counted until it returns. What may launch asks begin: a firing (fireOne), an action that
// spawns or carries a sequence (Action.apply), the steps a sequence runs off an element's end
// (resumeSeq), the start of what a suspension parked (releaseLaunches), and the settling of
// what the last viff left (open). The end of a task
// asks beginHook (applyHook). So a close waits for a launch that began and refuses one that
// asks later, and a stop does the same for the ends.

// Close locks the engine for its charter to be taken down. When it returns nothing is being
// launched and nothing will be: a firing waiting on a gate has ended, its question off the
// docket, and the launches a suspension parked are dropped, each ended as cancelled. A hook
// still runs when a task ends, unless it would launch: an action that spawns or carries a
// sequence is refused whole, its write too (ErrClosing), with nothing recorded against it, and
// a sequence whose element ends is ended there, cancelled; one whose steps are running is
// waited for. The charter takes no rule and no level, and loses no rule but by its host
// (ErrClosing: RemoveTriggerAs).
func (e *Engine) Close() {
	e.flow.Shut()

	for _, l := range e.takeParked() {
		e.forgetParked(l.id(e))
		// What the launch held is given back as a task of it ending cancelled would: the
		// claim a hooked spawn took, and the run of a sequence it was an element of.
		if l.a.Hooked() {
			e.claims.Release(l.chain, l.subj)
		}
		e.apply.stopSeq(l.chain, l.subj, task.Cancelled)
	}
}

// Reopen undoes Close, for a host whose taking down of the charter failed: the rules that stand
// are armed again, as after a lift, so each sees the world as it stands and fires about what it
// let pass while the engine was closed.
func (e *Engine) Reopen() {
	e.flow.Reopen()
	e.reArm(func(string) bool { return true })
}

// Stop ends this engine's part in its work, and answers the tasks it tracked. The host cancels
// the context the engine observes under first.
//
// When it returns nothing of the engine's is in progress, and nothing starts: no launch, and no
// end of a task. A task something started while this waited is tracked, and is among the tasks
// answered.
//
// The tasks are answered and not cancelled: stopping each, and what it holds until it has
// ended, is the host's, which outlives the engine. No hook runs for them. The launches a
// suspension parked are dropped, and their records with them. A task tracked after this is
// cancelled as it is tracked, as after CancelLive.
func (e *Engine) Stop(why string) []flow.Running {
	live := e.flow.Halt(why)

	for _, l := range e.takeParked() {
		e.forgetParked(l.id(e))
	}
	return live
}

// takeParked takes every launch a suspension parked.
func (e *Engine) takeParked() []parkedLaunch {
	e.parkMu.Lock()
	defer e.parkMu.Unlock()
	parked := e.parked
	e.parked = nil
	return parked
}

// Closing reports whether the engine's charter is being taken down (Close).
func (e *Engine) Closing() bool { return e.flow.IsClosing() }
