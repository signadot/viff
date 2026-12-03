// Package libproof is the promise of a till: a drawer one caller at a time
// holds. It is small enough to know by heart, so that what the reader
// should say of the callers in package shop is known before it is run
// (prove/owed_test.go).
package libproof

import "go.viff.dev/viff/internal/lp"

// Key names a till.
type Key string

// Till is the state of one till, from one caller's standpoint.
type Till struct {
	Up     bool // the shop is running
	Mine   bool // this caller holds the drawer
	Theirs bool // another caller holds it
}

var (
	Tills = lp.About[Till, Key]("a till")
	Shop  = lp.NewProcess[Key]("shop", nil)

	Up     = lp.Alive(Tills, Shop, func(s *Till) *bool { return &s.Up })
	Mine   = lp.Disposable(Tills, Shop, func(s *Till) *bool { return &s.Mine })
	Theirs = lp.Disposable(Tills, Shop, func(s *Till) *bool { return &s.Theirs })

	Take = lp.NewStep(Tills, Shop, (*Till).Take)
	Give = lp.NewStep(Tills, Shop, (*Till).Give)

	OtherTakes = lp.Assumed(Tills, (*Till).OtherTakes)
	OtherGives = lp.Assumed(Tills, (*Till).OtherGives)
)

// Take: nobody holds the drawer. This caller does now.
func (s *Till) Take() bool {
	when := !s.Mine && !s.Theirs
	s.Mine = true
	return when
}

// Give: this caller lets the drawer go.
func (s *Till) Give() bool {
	when := s.Mine
	s.Mine = false
	return when
}

// OtherTakes, OtherGives: the same, of another caller.
func (s *Till) OtherTakes() bool {
	when := !s.Mine && !s.Theirs
	s.Theirs = true
	return when
}

func (s *Till) OtherGives() bool {
	when := s.Theirs
	s.Theirs = false
	return when
}

// HoldsNone, Holds: what a caller owes where it enters Take, and Give.
func (s Till) HoldsNone() bool { return !s.Mine }
func (s Till) Holds() bool     { return s.Mine }

// Model is the promise.
func Model() lp.Model[Till] {
	return lp.Model[Till]{
		Name:    "a till, as it shows itself to one caller",
		Init:    Till{Up: true},
		Facts:   []lp.AnyFact[Till]{Up, Mine, Theirs},
		Steps:   lp.Steps(Take, Give),
		Assumes: lp.Steps(OtherTakes, OtherGives),
		Requires: map[string]lp.Statement[Till]{
			"Take": {Name: "HoldsNone", Holds: Till.HoldsNone},
			"Give": {Name: "Holds", Holds: Till.Holds},
		},
	}
}
