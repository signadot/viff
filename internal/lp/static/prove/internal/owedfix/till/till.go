// Package till is the code the promise in owedfix/libproof is of. Each
// exported method is the code of one or more steps; what a call of each
// can be summed up as is said beside it, and checked in
// prove/owed_test.go.
package till

import (
	"sync"

	tilllp "go.viff.dev/viff/internal/lp/static/prove/internal/owedfix/libproof"
)

// Till is one drawer.
type Till struct {
	mu   sync.Mutex
	held bool
}

const key tilllp.Key = ""

// Take takes the drawer if nobody has it. One step, on one of two ways.
func (t *Till) Take() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tilllp.Theirs.Saw(key, t.held) {
		return false
	}
	sp := tilllp.Take.Begin(key)
	t.held = true
	tilllp.Mine.Set(key, true)
	sp.End()
	return true
}

// Give lets the drawer go. One step.
func (t *Till) Give() {
	t.mu.Lock()
	defer t.mu.Unlock()
	sp := tilllp.Give.Begin(key)
	t.held = false
	tilllp.Mine.Set(key, false)
	sp.End()
}

// Swap lets the drawer go and tries to take it again: Give, then Take or
// not. Two steps in one order on every way: it has a summary.
func (t *Till) Swap() bool {
	t.Give()
	return t.Take()
}

// Either gives first where first is so, and tries to take after; else it
// tries to take, and gives where it took. The steps come in two orders,
// each on its own way, from different places in the code: it has a
// summary, and each way's order is its own.
func (t *Till) Either(first bool) {
	if first {
		t.Give()
		t.Take()
		return
	}
	if t.Take() {
		t.Give()
	}
}

// Drain gives n times. A step in a loop: no summary.
func (t *Till) Drain(n int) {
	for i := 0; i < n; i++ {
		t.Give()
	}
}

// Twice gives, takes and gives: one method called from two places is two
// takings, in the order of the calls: it has a summary.
func (t *Till) Twice() {
	t.Give()
	if t.Take() {
		t.Give()
	}
}

// Deep gives until it has given n times, calling itself: no summary.
func (t *Till) Deep(n int) {
	if n == 0 {
		return
	}
	t.Give()
	t.Deep(n - 1)
}
