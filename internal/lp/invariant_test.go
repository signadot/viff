//go:build proof

package lp

import "testing"

type thing struct{ Up bool }

var things = About[thing, string]("a thing")
var up = Store(things, func(s *thing) *bool { return &s.Up })

func panics(f func()) (did bool) {
	defer func() { did = recover() != nil }()
	f()
	return
}

func TestInvariant(t *testing.T) {
	if panics(func() { Invariant(Expr(func() bool { return true })) }) {
		t.Error("an invariant that holds panicked")
	}
	if !panics(func() { Invariant(Expr(func() bool { return false })) }) {
		t.Error("an invariant that does not hold went by")
	}
	// With nothing following the model, what a fact is now is not known:
	// the invariant is skipped, and is not a failure.
	if panics(func() { Invariant(Expr(func() bool { return up.Now("a") })) }) {
		t.Error("an invariant about the model, with no model followed, panicked")
	}
	defer func() { ModelNow = nil }()
	ModelNow = func(fact, key string) (any, bool) { return key == "a", fact == "Up" }
	if panics(func() { Invariant(Expr(func() bool { return up.Now("a") })) }) {
		t.Error("an invariant true of the model followed panicked")
	}
	if !panics(func() { Invariant(Expr(func() bool { return up.Now("b") })) }) {
		t.Error("an invariant false of the model followed went by")
	}
}
