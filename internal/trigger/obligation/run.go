package obligation

import (
	"context"
	"errors"
	"fmt"

	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
)

// gapRef is where the record of a gap stands: the commits the engine did not look at because
// history no longer reached its cursor, and the rules that have yet to look once at the state
// standing.
var gapRef = entity.ViffRef(charter.System, "gap")

// Gap is the record of a gap.
type Gap struct {
	From, To int64       // the cursor it found, and the head it moved it to
	Rules    []queue.Rev // the rules that stood at To and have not yet looked
	read     entity.Payload
}

// ReadGap reads the gap's record; ok is false where none stands.
func ReadGap(r entity.Reader) (Gap, bool, error) {
	e, ok, err := r.Get(gapRef)
	if err != nil || !ok {
		return Gap{}, false, err
	}
	o := entity.ToObj(e.Payload)
	g := Gap{From: num(o["from"]), To: num(o["to"]), read: e.Payload}
	for _, p := range entity.Fields(entity.Get(e.Payload, "rules")) {
		g.Rules = append(g.Rules, queue.Rev{At: entity.Str(p, "at"), Rule: entity.Str(p, "name"), N: num(entity.ToObj(p)["n"])})
	}
	return g, true, nil
}

// Skip is what an engine does that finds its cursor older than the history kept: one system
// commit moves the cursor to the head and records the gap, from which commit to which, and the
// rules standing. It is conditional on the cursor as read and on no gap standing. A change that
// came and went inside the gap is not seen, and the record says which commits those are.
func (e *Engine) Skip() (bool, error) {
	cursor, err := Cursor(e.System)
	if err != nil {
		return false, err
	}
	head := e.head()
	snap, err := e.System.AsOf(head, queue.Slices()...)
	if err != nil {
		return false, err
	}
	stood, err := queue.Standing(snap)
	if err != nil {
		return false, err
	}
	rules := entity.Obj{}
	for _, rev := range stood {
		rules[ruleToken(rev)] = entity.Obj{"at": rev.At, "name": rev.Rule, "n": rev.N}
	}
	t := &tx{}
	t.require(entity.Require{At: cursorRef.At(), Pattern: entity.Obj{"at": cursor}.Payload()}, entity.Require{At: gapRef.At(), Absent: true})
	t.put(cursorRef.At(), entity.Obj{"at": head})
	t.put(gapRef.At(), entity.Raw(entity.Obj{"from": cursor, "to": head, "rules": rules}.Payload()))
	return e.commit(t)
}

// TakeStanding is one rule's look at the state standing, after a gap: one system commit that
// takes, as Take does, every subject the revision matches as things stand, and strikes the rule
// from the gap's record; the last strike removes the record. It is conditional on the gap's
// record as read, each hold as read, and the revision not being cancelled. A revision cancelled
// since is struck and takes nothing.
func (e *Engine) TakeStanding(rev queue.Rev) (bool, error) {
	g, ok, err := ReadGap(e.System)
	if err != nil || !ok {
		return false, err
	}
	in := false
	for _, r := range g.Rules {
		in = in || r == rev
	}
	if !in {
		return false, nil
	}
	t := &tx{}
	t.require(entity.Require{At: gapRef.At(), Pattern: entity.Exactly(g.read)})
	gone, err := queue.Cancelled(e.System, rev)
	if err != nil {
		return false, err
	}
	if gone {
		t.require(entity.Require{At: revMark(rev), Pattern: entity.Present()})
	} else {
		t.require(rev.NotCancelled())
		subjects, err := e.Rules.Standing(rev)
		if err != nil {
			return false, err
		}
		for _, subject := range subjects {
			if _, err := e.takeInto(t, rev, subject, g.To); err != nil {
				return false, err
			}
		}
	}
	if len(g.Rules) == 1 {
		t.put(gapRef.At(), entity.Removed())
	} else {
		t.put(gapRef.At(), entity.Obj{"rules": entity.Obj{ruleToken(rev): entity.Removed()}})
	}
	return e.commit(t)
}

// takeInto adds to a commit the take of one subject under one revision, at a commit: a record
// at the gate and the hold where nobody has it, `owed` on the hold where somebody does, and on
// the hold that the commit is taken; conditional on the hold as read. Where the hold says the
// commit is taken already it adds nothing, and says so.
func (e *Engine) takeInto(t *tx, rev queue.Rev, subject entity.Ref, commit int64) (bool, error) {
	ref := holdRef(rev, subject)
	h, err := readHold(e.System, ref)
	if err != nil {
		return false, err
	}
	if h.Taken >= commit {
		return false, nil
	}
	t.require(h.asRead(ref))
	h.Rev, h.Subject, h.Taken = queue.Rev{At: rev.At, Rule: rev.Rule}, subject, commit
	if h.Firing == "" {
		r := Record{Rev: rev, Subject: subject, Matched: commit, At: Gate, Holding: true}
		t.put(r.Ref().At(), entity.Raw(r.payload()))
		h.Firing = r.ID()
	} else {
		h.Owed, h.OwedN = commit, rev.N
	}
	t.put(ref.At(), h.value())
	return true, nil
}

func (e *Engine) head() int64 { return e.System.(interface{ Rev() int64 }).Rev() }

// passEvery is how far the commits looked at may run ahead of the cursor before it is moved.
const passEvery = 64

// saidOfARound is how many firings that went wrong a round's error says one by one. With the
// store down every firing does, and the round's error is not to be one line for each.
const saidOfARound = 3

// StuckError is a round that could not look at a commit: the walk stops there, and so does the
// round, so nothing after the commit is taken and no firing is stepped until a round gets past
// it. What could not be read is Err.
//
// It is its own type because what it calls for is not what a firing that went wrong calls for.
// A round in which a firing went wrong went on past it; a round that stopped here did nothing,
// and the next one starts from the same commit, so asking again at once asks the store the same
// question again (firings.run waits longer each time).
type StuckError struct {
	Commit int64
	Err    error
}

func (e *StuckError) Error() string { return fmt.Sprintf("looking at commit %d: %v", e.Commit, e.Err) }
func (e *StuckError) Unwrap() error { return e.Err }

// Once is one round of the engine: it looks at the commits after its cursor, takes what holds
// given up owe, lets one rule look at the state standing where a gap's record asks it and
// nothing else was to do, and takes the next step of each record, at most limit steps in all
// (0 is no limit). It reports how many steps it took. Which records, and how many, is pacing:
// nothing here is remembered that a new engine would need.
func (e *Engine) Once(limit int) (did int, err error) {
	// What the round says of itself for pacing: the firings it stepped, and those it did not
	// reach (-1: it did not get as far as counting them).
	stepped, unreached := 0, -1
	of := map[int64]int{} // by the number of the firing's revision
	var left []Record     // the firings the round did not reach
	var failed error      // what went wrong with single firings, each of which the round went on past
	wrong := 0            // how many did; the first few are said, and the rest counted
	// A firing that could not be stepped is the round's error, and is no reason to say nothing
	// of the round: the pace is said first (the defer below runs before this one).
	defer func() {
		if err != nil {
			return
		}
		if err = failed; wrong > saidOfARound {
			err = fmt.Errorf("%w\nand %d more firings went wrong", failed, wrong-saidOfARound)
		}
	}()
	defer func() {
		if err != nil {
			return
		}
		pace := queue.Pace{Steppable: stepped}
		if unreached < 0 {
			recs, rerr := Records(e.System)
			if rerr != nil {
				return
			}
			unreached, left = len(recs), recs
		}
		pace.Steppable += unreached
		for _, r := range left {
			of[r.Rev.N]++
		}
		g, ok, gerr := ReadGap(e.System)
		cursor, cerr := Cursor(e.System)
		if gerr != nil || cerr != nil {
			return
		}
		if ok {
			pace.Steppable += len(g.Rules)
			for _, rev := range g.Rules {
				of[rev.N]++
			}
		}
		pace.Of = func(n int64) int { return of[n] }
		e.mu.Lock()
		pace.Looked = max(cursor, e.looked)
		e.pace = pace
		e.mu.Unlock()
	}()
	e.mu.Lock()
	e.stale = false
	e.mu.Unlock()
	full := func() bool { return limit > 0 && did >= limit }
	cursor, err := Cursor(e.System)
	if err != nil {
		return 0, err
	}
	e.mu.Lock()
	from := max(cursor, e.looked)
	e.mu.Unlock()
	head := e.head()
	for c := from + 1; c <= head && !full(); c++ {
		took, whole, err := e.take(c)
		if errors.Is(err, entity.ErrReplayTooOld) {
			if _, err := e.Skip(); err != nil {
				return did, err
			}
			return did + 1, nil
		}
		if err != nil {
			return did, &StuckError{Commit: c, Err: err}
		}
		if took {
			did++
		}
		if !whole {
			// A hold changed under the take: the commit is looked at again in the next round.
			return did, nil
		}
		if took {
			// Taken whole: the cursor passes it now, so that what waits on the cursor does not
			// wait on a later commit.
			if _, err := e.Pass(c); err != nil {
				return did, err
			}
			continue
		}
		// Nothing to take: nothing matched there, or it was taken before.
		if now, err := Cursor(e.System); err != nil {
			return did, err
		} else if now >= c {
			continue
		}
		e.mu.Lock()
		e.looked = c
		e.mu.Unlock()
		if c-cursor >= passEvery {
			if _, err := e.Pass(c); err != nil {
				return did, err
			}
			cursor = c
		}
	}
	rules, subjects, err := OwedHolds(e.System)
	if err != nil {
		return did, err
	}
	for i := range rules {
		if full() {
			return did, nil
		}
		if took, err := e.TakeOwed(rules[i], subjects[i]); err != nil {
			return did, err
		} else if took {
			did++
		}
	}
	recs, err := Records(e.System)
	if err != nil {
		return did, err
	}
	unreached, left = len(recs), recs
	e.forget(recs)
	for _, r := range recs {
		if full() {
			return did, nil
		}
		left = left[1:]
		step, err := e.Reconcile(r.ID())
		unreached--
		if err != nil {
			// One firing's trouble is its own: a runner that is gone, a write refused as it
			// stands. The others are stepped all the same, and it is asked again next round.
			// Stopping here left every firing listed after it unstepped for as long as it
			// went wrong, and the pace unsaid, which the queue of charter requests waits on.
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				// The store did not answer in time. That is no firing's own trouble, and
				// the next would wait as long: the round ends here.
				return did, fmt.Errorf("the firing %s: %w", r.ID(), err)
			}
			if wrong++; wrong <= saidOfARound {
				failed = errors.Join(failed, fmt.Errorf("the firing %s: %w", r.ID(), err))
			}
			continue
		}
		if step != "" {
			did++
			stepped++
			of[r.Rev.N]++
		}
	}
	// A gap's rules look one at a time, each when the engine is no longer behind.
	if did == 0 {
		if g, ok, err := ReadGap(e.System); err != nil {
			return did, err
		} else if ok && len(g.Rules) > 0 {
			if took, err := e.TakeStanding(g.Rules[0]); err != nil {
				return did, err
			} else if took {
				did++
			}
		}
	}
	return did, nil
}

// Pace is the engine's side of pacing, which the queue of charter requests asks before it
// applies a request that can make a rule stand: how far the engine had looked at the end of
// its last round, and how many firings it could step then (queue.Pace). An engine that has
// run no round has looked at nothing. A round that failed leaves what the last one said.
func (e *Engine) Pace() queue.Pace {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pace
}
