package viffd

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/obligation"
)

// Rounds that stop at a commit and do nothing are each held off longer than the last, up to
// stuckMost; a round that does something, or goes wrong some other way, or goes right, ends
// the holding off.
func TestTheLoopHoldsOffLongerAfterEachStuckRound(t *testing.T) {
	stuck := fmt.Errorf("a round: %w", &obligation.StuckError{Commit: 7, Err: errors.New("deadline")})
	t0 := time.Unix(0, 0)
	var b backoff

	var got []time.Duration
	for range 7 {
		got = append(got, b.after(0, stuck, t0))
	}
	want := []time.Duration{stuckFirst, 2 * stuckFirst, 4 * stuckFirst, 8 * stuckFirst, 16 * stuckFirst, stuckMost, stuckMost}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("holding off after stuck rounds: %v, want %v", got, want)
	}
	if !b.holds(t0.Add(stuckMost-time.Second)) || b.holds(t0.Add(stuckMost)) {
		t.Errorf("held until %v: should hold for %v after the last round and no longer", b.until, stuckMost)
	}

	for _, c := range []struct {
		name string
		did  int
		err  error
	}{
		{"a round that got past some commits before it stopped", 2, stuck},
		{"a round in which a firing went wrong", 0, errors.New("firing demo:note went wrong")},
		{"a round that went right", 0, nil},
	} {
		b.after(0, stuck, t0)
		if wait := b.after(c.did, c.err, t0); wait != 0 || b.holds(t0) {
			t.Errorf("%s: holds off %v", c.name, wait)
		}
		if wait := b.after(0, stuck, t0); wait != stuckFirst {
			t.Errorf("%s, then a stuck round: holds off %v, want %v from the start", c.name, wait, stuckFirst)
		}
	}
}
