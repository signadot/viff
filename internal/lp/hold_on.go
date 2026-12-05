//go:build proof

package lp

import (
	"fmt"
	"runtime"
	"sort"
	"sync"
)

// Whether code has done all it will is not something to be guessed from
// outside it by how long it has said nothing. The code says: it holds while
// it has work in hand, and what is on its way to it is counted from where it
// was sent to where it was handled. The code is idle when nothing is held
// and nothing is on its way.
//
// Three things are said:
//
//	h := lp.Hold(); defer h.Done()      work in hand, on no line: a goroutine
//	t := line.Put() ... t.Done()        one thing sent on a line, and handled
//	back := lp.Outside(); ...; back()   work in hand that waits on the world
//
// A Ticket travels with what was sent: in the message, so that whoever
// handles it at last is the one to say so, however many hands it passed
// through.

var (
	holdMu  sync.Mutex
	holdGen uint64            // how many times anything was taken
	holdOut = map[*Line]int{} // what is out, by line; open lines only
	work    = &Line{what: "work in hand"}
	heldAt  = map[string]int{} // for work: where it was taken, and how many
	holders = map[int64]int{}  // goroutines started by Go, and still running
	holdAge int                // how many worlds there have been (forget)
)

func init() { holdOut[work] = 0 }

// A Line is one way work reaches code: a channel, a queue, a subscription.
type Line struct {
	what   string
	closed bool
}

// NewLine opens a line. what says what travels on it, for a person.
func NewLine(what string) *Line {
	l := &Line{what: what}
	holdMu.Lock()
	holdOut[l] = 0
	holdMu.Unlock()
	return l
}

// Put says one more thing is on the line. The ticket goes with it.
func (l *Line) Put() Ticket {
	if l == nil {
		return Ticket{}
	}
	holdMu.Lock()
	defer holdMu.Unlock()
	holdGen++
	if !l.closed {
		holdOut[l]++
	}
	return Ticket{l: l, age: holdAge}
}

// One is the ticket of one thing already on the line, for what is sent
// with nowhere to carry a ticket: a wake-up on a channel of nothing.
func (l *Line) One() Ticket {
	holdMu.Lock()
	defer holdMu.Unlock()
	return Ticket{l: l, age: holdAge}
}

// Close says nobody reads the line any more: what is on it will not be
// handled, and is not waited for.
func (l *Line) Close() {
	if l == nil {
		return
	}
	holdMu.Lock()
	l.closed = true
	delete(holdOut, l)
	holdMu.Unlock()
}

// A Ticket is one thing taken: work in hand, or something on a line.
type Ticket struct {
	l   *Line
	at  string
	age int
}

// Done says the thing was handled, or the work is over. Once.
func (t Ticket) Done() {
	if t.l == nil {
		return
	}
	holdMu.Lock()
	defer holdMu.Unlock()
	if t.age != holdAge {
		return // taken in a world that is over
	}
	if !t.l.closed {
		holdOut[t.l]--
	}
	if t.at != "" {
		if heldAt[t.at]--; heldAt[t.at] == 0 {
			delete(heldAt, t.at)
		}
	}
}

// Hold says the caller has work in hand that is on no line.
func Hold() Ticket { return holdAt(3) }

// holdAt is Hold, said to be at the caller skip frames up.
func holdAt(skip int) Ticket {
	at := callerAt(skip)
	holdMu.Lock()
	defer holdMu.Unlock()
	holdGen++
	holdOut[work]++
	heldAt[at]++
	return Ticket{l: work, at: at, age: holdAge}
}

// Go runs f beside the caller, as work in hand from this moment until f
// returns: there is no moment between the caller's deciding and f's
// starting at which nothing is held.
func Go(f func()) {
	h := holdAt(3)
	go func() {
		id := goid()
		holdMu.Lock()
		if h.age == holdAge {
			holders[id]++
		}
		holdMu.Unlock()
		defer func() {
			holdMu.Lock()
			if h.age == holdAge {
				if holders[id]--; holders[id] <= 0 {
					delete(holders, id)
				}
			}
			holdMu.Unlock()
			h.Done()
		}()
		f()
	}()
}

// Outside says the caller now waits on something that is not the code's to
// do: a runner, a person, an engine being told its tasks are in. If the
// caller has work in hand (it was started by Go), that work is not waited
// for until back is called. Otherwise it says nothing.
func Outside() (back func()) {
	id := goid()
	holdMu.Lock()
	if holders[id] == 0 {
		holdMu.Unlock()
		return func() {}
	}
	holdOut[work]--
	age := holdAge
	holdMu.Unlock()
	return func() {
		holdMu.Lock()
		if age == holdAge {
			holdGen++
			holdOut[work]++
		}
		holdMu.Unlock()
	}
}

// A Signal is something code waits for that is somebody else's to say: an
// engine being opened, a restore being in. Whoever says it takes up, for
// each waiter, the work that waiter had in hand, so that there is no moment
// between the saying and the waiter's going on at which nothing is held.
type Signal struct{ waiting []*waiter }

type waiter struct {
	back    bool // its work was taken up again, by Fire or by itself
	age     int
	listens bool // it had nothing in hand (Listen)
	fired   bool // and has had since Fire
}

// NewSignal makes one.
func NewSignal() *Signal { return &Signal{} }

// Await is Outside, for a wait that Fire ends.
func (s *Signal) Await() (back func()) {
	if s == nil {
		return Outside()
	}
	id := goid()
	holdMu.Lock()
	defer holdMu.Unlock()
	if holders[id] == 0 {
		return func() {}
	}
	holdOut[work]--
	age := holdAge
	w := &waiter{age: age}
	s.waiting = append(s.waiting, w)
	return func() {
		holdMu.Lock()
		defer holdMu.Unlock()
		if age != holdAge {
			return
		}
		if !w.back {
			w.back = true
			holdGen++
			holdOut[work]++
		}
		for i, x := range s.waiting {
			if x == w {
				s.waiting = append(s.waiting[:i], s.waiting[i+1:]...)
				break
			}
		}
	}
}

// Listen is for code with nothing in hand that will have something to do
// when the signal is said: a follower that winds up when its host goes.
// From Fire until heard is called, that is work in hand.
func (s *Signal) Listen() (heard func()) {
	if s == nil {
		return func() {}
	}
	holdMu.Lock()
	defer holdMu.Unlock()
	w := &waiter{age: holdAge, back: true, listens: true}
	s.waiting = append(s.waiting, w)
	return func() {
		holdMu.Lock()
		defer holdMu.Unlock()
		for i, x := range s.waiting {
			if x == w {
				s.waiting = append(s.waiting[:i], s.waiting[i+1:]...)
				break
			}
		}
		if w.fired && w.age == holdAge {
			w.fired = false
			holdOut[work]--
		}
	}
}

// Fire is said just before the waiters are let go.
func (s *Signal) Fire() {
	if s == nil {
		return
	}
	holdMu.Lock()
	defer holdMu.Unlock()
	for _, w := range s.waiting {
		if w.listens && !w.fired && w.age == holdAge {
			w.fired = true
			holdGen++
			holdOut[work]++
		}
		if !w.back && w.age == holdAge {
			w.back = true
			holdGen++
			holdOut[work]++
		}
	}
}

// forget starts a new world: what was taken in the last one is not waited
// for, and its lines are closed. Code a test started can outlive it; what
// it still holds is nothing to the next.
func forget() {
	holdMu.Lock()
	defer holdMu.Unlock()
	holdAge++
	holdGen++
	for l := range holdOut {
		if l != work {
			l.closed = true
			delete(holdOut, l)
		}
	}
	holdOut[work] = 0
	clear(heldAt)
	clear(holders)
}

// Idle is whether nothing is held and nothing is on a line; gen changes
// whenever anything is taken, so that two looks with the same gen and
// nothing out had nothing happen between them; out is what is out, for a
// person.
func Idle() (idle bool, gen uint64, out []string) {
	holdMu.Lock()
	defer holdMu.Unlock()
	idle = true
	for l, n := range holdOut {
		if n == 0 {
			continue
		}
		idle = false
		if l != work {
			out = append(out, fmt.Sprintf("%d on the line of %s", n, l.what))
		}
	}
	for at, n := range heldAt {
		if n != 0 {
			out = append(out, fmt.Sprintf("%d held at %s", n, at))
		}
	}
	sort.Strings(out)
	return idle, holdGen, out
}

func callerAt(skip int) string {
	_, file, line, ok := runtime.Caller(skip)
	if !ok {
		return "?"
	}
	for i := len(file) - 1; i >= 0; i-- {
		if file[i] == '/' {
			file = file[i+1:]
			break
		}
	}
	return fmt.Sprintf("%s:%d", file, line)
}
