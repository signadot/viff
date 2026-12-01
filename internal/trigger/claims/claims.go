package claims

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
)

// claimBook is the claims this engine takes in the store: one per (chain, subject), at an
// address its own ids name, so that exactly one of two firings that race takes the work and a
// restart finds what was held when the viff went down.
//
// It is the durable half of what a firing owes. The live registry (flow) says a task is running,
// in memory; a claim says a subject is held until an end has been taken, in the store.
type Book struct {
	Store  entity.Store
	Owner  func() string          // the engine's id owner: whose claims these are
	Ctx    func() context.Context // ends when the engine does; nil before it starts
	Logger *slog.Logger
	Trace  func(format string, a ...any)
}

// claimRun takes the exclusive claim on a sequence for a subject, atomically. It reports
// whether this caller won it.
//
// The claim is what makes overlap impossible rather than unlikely. Engine.dispatch ends in
// `go e.fire(...)`, so two firings genuinely race, and the check they used to race on lived in
// a Go map — which settles nothing across two goroutines that both read "absent", and which a
// restart forgets entirely. A create-only CommitIf settles it in the store: exactly one create
// wins, and the loser does nothing.
//
// It is held for the WHOLE sequence, not per element, which is what closes the gap between
// elements where no task is live and the registry therefore had nothing to say.
//
// A hooked spawn's hold on its subject is the same claim (applyOne), marked on its payload,
// since a restart settles the two by different rules (Settle): more is what the mark adds.
func (cb *Book) Take(chain string, subj entity.Ref, more entity.Obj) bool {
	ref := mirror.ClaimRef(ids.SpawnID(cb.Owner(), ids.ChainID(chain), subj))
	// `taken` is which claim this is: a claim's address is the same from one run to the next, and
	// a release is of the claim it read (releaseRun).
	payload := entity.Obj{"flow": subj.String(), "chain": chain, TakenField: time.Now().UTC().Format(time.RFC3339Nano)}
	for k, v := range more {
		payload[k] = v
	}
	won, _, err := cb.Store.Write(entity.Write{At: ref.At(), Value: payload.Payload(), When: []entity.Require{entity.Created()}})
	if err != nil {
		cb.Trace("seq %s: claiming %s failed: %v", chain, ref, err)
		return false
	}
	return won
}

// releaseRun drops the claim when a sequence ends, however it ends. A claim that outlives its
// run would block the next one forever, so every exit path releases.
//
// THE RELEASE ALWAYS LANDS, AND TAKES ONLY THE CLAIM IT READ. The claim is read first and removed
// on the condition that it is still what was read, which `taken` makes this claim and no other. So a release may be asked
// again: where the store did not answer, the removal may or may not have landed, and by the next
// attempt another run may hold a claim at the same address, which the condition leaves alone.
//
// It is tried here, so that a caller finds the claim gone when this returns, which is the
// ordinary case and what the result reports. Where the store did not take it, it is asked again
// in the background for as long as the engine runs, and late runs once it has landed: nothing
// else removes a claim of this viff instance's while it is up, so a release that was dropped is a subject the rule
// never fires about again.
func (cb *Book) Release(chain string, subj entity.Ref, late ...func()) bool {
	ref := mirror.ClaimRef(ids.SpawnID(cb.Owner(), ids.ChainID(chain), subj))
	var when []entity.Require
	read := false
	release := func() error {
		if !read {
			ent, ok, err := cb.Store.Get(ref)
			if err != nil {
				return err
			}
			if !ok {
				return nil // nothing stands there
			}
			when = []entity.Require{{Pattern: entity.Unchanged(ent.Payload)}}
			read = true
		}
		// Not committed is released too: the claim this read is no longer the one standing.
		_, _, err := cb.Store.Write(entity.Write{At: ref.At(), Value: nil, When: when}) // nil removes it
		return err
	}
	err := release()
	if err == nil {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return false // the store is closed
	}
	cb.Logger.Warn("a claim's release did not land; it is being asked again", "at", ref.String(), "err", err)
	go func() {
		ctx := cb.Ctx()
		if ctx == nil {
			ctx = context.Background() // not started (a direct call in a test)
		}
		for wait := 250 * time.Millisecond; ; wait = min(2*wait, 8*time.Second) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			err := release()
			if errors.Is(err, context.Canceled) {
				return
			}
			if err == nil {
				for _, f := range late {
					f()
				}
				return
			}
		}
	}()
	return false
}

// takenField is the field of a claim that says when it was taken.
const TakenField = "taken"
