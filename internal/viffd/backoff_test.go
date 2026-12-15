package viffd

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/obligation"
)

func stuckAt(c int64) error {
	return fmt.Errorf("a round: %w", &obligation.StuckError{Commit: c, Err: errors.New("deadline")})
}

// Rounds stopped at one commit: the first is not held off after, since it may have met a blip;
// each one after is held off longer than the last, up to stuckMost.
func TestTheLoopHoldsOffLongerAfterEachRoundStuckAtOneCommit(t *testing.T) {
	t0 := time.Unix(0, 0)
	var b backoff
	var got []time.Duration
	for range 8 {
		got = append(got, b.after(0, stuckAt(7), time.Millisecond, t0))
	}
	want := []time.Duration{time.Millisecond, stuckFirst, 2 * stuckFirst, 4 * stuckFirst, 8 * stuckFirst, 16 * stuckFirst, stuckMost, stuckMost}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("holding off after rounds stuck at one commit: %v, want %v", got, want)
	}
	if !b.holds(t0.Add(stuckMost-time.Second)) || b.holds(t0.Add(stuckMost)) {
		t.Errorf("held until %v: should hold for %v after the last round and no longer", b.until, stuckMost)
	}
}

// A round that ran its window out of time is held off after for as long as it took, the first
// time too: asked again at once, the store starts the same replay over.
func TestTheLoopHoldsOffAsLongAsTheStuckRoundTook(t *testing.T) {
	t0 := time.Unix(0, 0)
	var b backoff
	if got := b.after(0, stuckAt(7), 5*time.Minute, t0); got != 5*time.Minute {
		t.Errorf("after a five-minute round stuck at a new commit: holds off %v, want 5m", got)
	}
	if got := b.after(0, stuckAt(7), 5*time.Minute, t0); got != 5*time.Minute {
		t.Errorf("after a second: holds off %v, want 5m (more than stuckFirst)", got)
	}
}

// A round that gets anywhere ends the escalation: one that stopped at another commit, whatever
// it stepped, holds off only as long as it took; one that stepped something, the same; and one
// that went wrong some other way, or right, does not hold off at all.
func TestARoundThatGetsAnywhereEndsTheHoldingOff(t *testing.T) {
	t0 := time.Unix(0, 0)
	for _, c := range []struct {
		name string
		did  int
		err  error
		want time.Duration
	}{
		{"a round that passed commits stepping nothing and stopped at a later one", 0, stuckAt(9), time.Millisecond},
		{"a round that stepped something and stopped at the same commit", 2, stuckAt(7), time.Millisecond},
		{"a round in which a firing went wrong", 0, errors.New("firing demo:note went wrong"), 0},
		{"a round that went right", 0, nil, 0},
	} {
		var b backoff
		for range 4 {
			b.after(0, stuckAt(7), time.Millisecond, t0)
		}
		if got := b.after(c.did, c.err, time.Millisecond, t0); got != c.want {
			t.Errorf("%s: holds off %v, want %v", c.name, got, c.want)
		}
	}
}
