package parking

// A PARKED LAUNCH IS RECORDED, so that it outlives the viff instance that parked it as the suspension
// holding it does. The record stands in scratch (entity.Scratch), at mirror.task.parked.<id> for
// the task the launch would start: nothing watches it, it has no history worth keeping, and one
// engine writes it. It is written when the launch parks and removed when the lift starts it. An
// engine reads its own before it settles the claims the last viff left, so a claim waiting on a
// parked launch is found in flight.
//
// Scratch is the store's to keep, and is flushed behind the write: a store that goes down before
// the flush may not have the record when it is back. A claim that waited on a launch whose record
// is not there is settled as a task that was lost.

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/apply"
	"go.viff.dev/viff/internal/trigger/claims"
	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
)

// lot holds the launches a suspension stopped: a hook's or a sequence step's spawn about
// suspended work, in the order they arrived. Each is recorded as it is parked, so the next viff
// parks it again (restoreParked), and each is started when nothing holds it (releaseLaunches).
// A parked launch stands for its task: the claim its spawn took is not settled as lost while it
// is here (parkedAt, parkedIn).
type Lot struct {
	Store  entity.Store
	Flow   *flow.Registry
	Apply  *apply.Applier
	Claims *claims.Book
	Logger *slog.Logger
	Trace  func(format string, a ...any)

	mu     sync.Mutex
	parked []apply.Parked

	Owner   func() string                               // the engine's id owner
	Rule    func(name string) (rules.Trigger, bool)     // the rule armed or pending
	Settled func(rule string, subj entity.Ref) []string // the suspensions holding a subject's work
	IsOpen  func() bool                                 // is the engine open: a shut one starts nothing
}

// all is the parked launches as they stand.
func (lt *Lot) All() []apply.Parked {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return append([]apply.Parked(nil), lt.parked...)
}

// parkedKind is where the records stand: mirror.task.parked.<id>, in scratch.
const ParkedKind = "parked"

func parkedRef(id string) entity.Ref { return entity.ViffRef(mirror.System, ParkedKind, id) }

// id is the task the launch would start.
func (lt *Lot) ID(l apply.Parked) string {
	return ids.SpawnID(lt.Owner(), ids.ChainID(l.Chain), l.Subject)
}

// recordParked writes a parked launch's record. A store with no scratch, or one that refuses the
// write, leaves the launch parked in this viff instance alone.
func (lt *Lot) RecordParked(l apply.Parked) {
	sc, ok := entity.ScratchOf(lt.Store)
	if !ok {
		return
	}
	passed := make([]*ir.Node, 0, len(l.Passed))
	for i := range l.Passed {
		n, err := l.Passed[i].ToTonyIR()
		if err != nil {
			lt.Logger.Warn("a parked launch was not recorded, and will not outlive this viff instance", "chain", l.Chain, "subject", l.Subject.String(), "err", err)
			return
		}
		passed = append(passed, n)
	}
	rec := entity.Obj{
		"flow":       l.Subject.String(),
		"chain":      l.Chain,
		"occurrence": l.Occurrence,
		"binding":    entity.Obj(l.Binding).Payload(),
		"passed":     ir.FromSlice(passed),
	}
	if err := sc.ScratchWrite(parkedRef(lt.ID(l)), rec.Payload()); err != nil && !errors.Is(err, entity.ErrNoScratch) {
		lt.Logger.Warn("a parked launch was not recorded, and will not outlive this viff instance", "chain", l.Chain, "subject", l.Subject.String(), "err", err)
	}
}

// forgetParked removes the record of a launch that is parked no longer.
func (lt *Lot) Forget(id string) {
	sc, ok := entity.ScratchOf(lt.Store)
	if !ok {
		return
	}
	if err := sc.ScratchWrite(parkedRef(id), nil); err != nil && !errors.Is(err, entity.ErrNoScratch) {
		lt.Logger.Warn("the record of a launch that is parked no longer was not removed", "task", id, "err", err)
	}
}

// restoreParked parks again the launches the last viff left parked under this engine's owner
// prefix, and reports whether it did. The records are read until the store answers, for as long
// as the engine runs. A record is removed, and nothing parked, where what it names is not there
// to launch: its action no longer in the charter, or its task already started, which the task's
// record of that occurrence says.
func (lt *Lot) Restore(ctx context.Context) bool {
	sc, ok := entity.ScratchOf(lt.Store)
	if !ok {
		return true
	}
	var recs *ir.Node
	for wait := 250 * time.Millisecond; ; wait = min(2*wait, 8*time.Second) {
		got, err := sc.ScratchRead(entity.ViffRef(mirror.System, ParkedKind))
		if err == nil {
			recs = got
			break
		}
		if errors.Is(err, entity.ErrNoScratch) {
			return true // a view over a store with none: nothing was recorded, so nothing is left
		}
		lt.Logger.Warn("the launches the last viff left parked could not be read; the engine stays shut and asks again", "err", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
	for id, rec := range entity.Fields(recs) {
		if ids.OwnerOf(id) != lt.Owner() {
			continue
		}
		l, ok := lt.parkedOf(id, rec)
		if !ok {
			lt.Forget(id)
			continue
		}
		lt.mu.Lock()
		lt.parked = append(lt.parked, l)
		lt.mu.Unlock()
	}
	return true
}

// parkedOf reads a record back into the launch it parks, false where there is nothing to launch.
func (lt *Lot) parkedOf(id string, rec entity.Payload) (apply.Parked, bool) {
	chain := entity.Str(rec, "chain")
	subj, err := entity.ParseAddr(entity.Str(rec, "flow"))
	if err != nil || chain == "" || ids.SpawnID(lt.Owner(), ids.ChainID(chain), subj) != id {
		lt.Trace("parked %s: the record does not name its launch; removed", id)
		return apply.Parked{}, false
	}
	l := apply.Parked{Chain: chain, Subject: subj, Occurrence: mirror.OccurrenceOf(rec)}
	t, ok := lt.Rule(mirror.TriggerOf(chain))
	if !ok {
		lt.Trace("parked %s: its rule is not in the charter; removed", id)
		return apply.Parked{}, false
	}
	a, ok := rules.Navigate(t, chain)
	if !ok || a.Spawn == nil {
		lt.Trace("parked %s: no spawn stands at its chain; removed", id)
		return apply.Parked{}, false
	}
	l.Action = *a
	if ent, ok, err := lt.Store.Get(mirror.Ref(id)); err == nil && ok && mirror.OccurrenceOf(ent.Payload) == l.Occurrence {
		lt.Trace("parked %s: its task has a record of this occurrence, so it started; removed", id)
		return apply.Parked{}, false
	}
	if b, ok := refs.AnyOf(entity.Get(rec, "binding")).(map[string]any); ok {
		l.Binding = launch.Binding(b)
	}
	if ps := ir.Uncomment(entity.Get(rec, "passed")); ps != nil && ps.Type == ir.ArrayType {
		for _, n := range ps.Values {
			var p launch.Passed
			if err := p.FromTonyIR(n); err != nil {
				lt.Trace("parked %s: a gate it passed could not be read (%v); removed", id, err)
				return apply.Parked{}, false
			}
			l.Passed = append(l.Passed, p)
		}
	}
	return l, true
}

// parkedAt reports whether the launch of chain about subj is parked: a hooked spawn's claim
// waits on it, and the task the lift starts releases the claim when it ends.
func (lt *Lot) At(chain string, subj entity.Ref) bool {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	for _, l := range lt.parked {
		if l.Chain == chain && l.Subject == subj {
			return true
		}
	}
	return false
}

// park holds a launch, and records it (recordParked).
func (lt *Lot) Park(l apply.Parked) {
	lt.mu.Lock()
	lt.parked = append(lt.parked, l)
	lt.mu.Unlock()
	lt.RecordParked(l)
}

// parkedIn reports whether an element of the sequence at chain has its launch parked about subj:
// the run is in flight there, and the task the lift starts carries it on.
func (lt *Lot) In(chain string, subj entity.Ref) bool {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	for _, l := range lt.parked {
		if c, _, ok := ids.SeqIndexOf(l.Chain); ok && c == chain && l.Subject == subj {
			return true
		}
	}
	return false
}

// Parked is how many launches this engine is holding.
func (lt *Lot) Len() int {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return len(lt.parked)
}

// releaseLaunches starts, in the order they were parked, every launch nothing holds now, and keeps
// the rest.
func (lt *Lot) Release() {
	// A SHUT ENGINE STARTS NOTHING. Until it is open its parked launches stand where a settle
	// finds them (parkedAt, parkedIn), and a lift that comes meanwhile is caught up with as the
	// engine opens (open): a launch taken up here would be neither parked nor live while it
	// starts, and the claim waiting on it would be settled as a task that was lost.
	if !lt.IsOpen() {
		return
	}
	if !lt.Flow.Begin() {
		return // the engine was stopped, and its parked launches dropped (Stop)
	}
	defer lt.Flow.Begun()
	lt.mu.Lock()
	all := lt.parked
	lt.parked = nil
	lt.mu.Unlock()
	var kept []apply.Parked
	for _, l := range all {
		if len(lt.Settled(mirror.TriggerOf(l.Chain), l.Subject)) > 0 {
			kept = append(kept, l)
			continue
		}
		h, err := lt.Apply.Launch(l.Action, l.Chain, l.Subject, l.Binding, l.Occurrence, l.Passed, l.Within)
		if h == nil && err == nil && len(lt.Settled(mirror.TriggerOf(l.Chain), l.Subject)) > 0 {
			// A suspension landed between the check above and the start, which refuses under
			// one (startHooked): the launch is held again, and not one that started nothing.
			kept = append(kept, l)
			continue
		}
		lt.Forget(lt.ID(l))
		if err != nil {
			lt.Logger.Warn("a parked launch did not start", "chain", l.Chain, "subject", l.Subject.String(), "err", err)
		}
		// The claim a hooked spawn took rode with the parked launch (applyOne); a launch that
		// started nothing leaves no task to release it.
		if l.Action.Hooked() && h == nil {
			lt.Claims.Release(l.Chain, l.Subject)
		}
		// And a sequence's element that started nothing leaves no task to carry its run on: the
		// run ends here, with the reason, as one whose element failed off a completion does
		// (failResumed).
		if carrier, _, ok := ids.SeqIndexOf(l.Chain); ok && h == nil {
			if err == nil {
				err = ErrNotStarted
			}
			lt.Apply.RecordHookTrouble(l.Subject, l.Chain, "", l.Occurrence, err)
			lt.Apply.PublishSeq(carrier, 0, l.Subject, entity.Obj{apply.SeqEnded: apply.SeqEndedError, apply.SeqReason: err.Error()})
			lt.Claims.Release(carrier, l.Subject)
		}
	}
	if len(kept) > 0 {
		lt.mu.Lock()
		lt.parked = append(kept, lt.parked...)
		lt.mu.Unlock()
	}
}

// takeParked takes every launch a suspension parked.
func (lt *Lot) Take() []apply.Parked {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	parked := lt.parked
	lt.parked = nil
	return parked
}

// errNotStarted is why a run ends whose parked element the lift could not start.
var ErrNotStarted = errors.New("the launch a suspension held started no task when it lifted")
