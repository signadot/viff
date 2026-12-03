// Package shop calls the till. What the reader should say of each function
// is in its name and its comment, and in prove/owed_test.go.
package shop

import "go.viff.dev/viff/internal/lp/static/prove/internal/owedfix/till"

// SwapHeld holds the drawer, swaps, and gives back what it may hold: owes
// nothing.
func SwapHeld(t *till.Till) {
	if !t.Take() {
		return
	}
	if t.Swap() {
		t.Give()
	}
}

// SwapUnheld swaps a drawer it does not hold: Swap's Give is entered where
// Holds may not hold.
func SwapUnheld(t *till.Till) {
	if t.Swap() {
		t.Give()
	}
}

// SwapKept swaps and forgets what Swap took: it may return holding.
func SwapKept(t *till.Till) {
	if !t.Take() {
		return
	}
	t.Swap()
}

// SwapTwice gives after a swap that did not take: Give is entered where
// Holds may not hold. Only the order of Swap's steps shows it: Take then
// Give would leave nothing held either way.
func SwapTwice(t *till.Till) {
	if !t.Take() {
		return
	}
	if !t.Swap() {
		t.Give()
	}
}

// EitherFirst holds, gives first and may take: it may return holding.
func EitherFirst(t *till.Till) {
	if !t.Take() {
		return
	}
	t.Either(true)
}

// EitherLast holds nothing, takes and gives: owes nothing.
func EitherLast(t *till.Till) {
	t.Either(false)
}

// EitherLastHeld holds, and Either's Take is entered holding.
func EitherLastHeld(t *till.Till) {
	if !t.Take() {
		return
	}
	t.Either(false)
	t.Give()
}

// TwiceHeld holds, and Twice leaves nothing held: owes nothing.
func TwiceHeld(t *till.Till) {
	if !t.Take() {
		return
	}
	t.Twice()
}

// DrainHeld and DeepHeld call what has no summary: it is gone into whole.
func DrainHeld(t *till.Till) {
	if !t.Take() {
		return
	}
	t.Drain(1)
}

func DeepHeld(t *till.Till) {
	if !t.Take() {
		return
	}
	t.Deep(1)
}
