// Package libproof is the model of a lease: something a keeper holds, in the
// store and in its own memory. It is small enough to know by heart, so that
// what the static reader should say of the code in package lease is known
// before it is run (static_test.go).
package libproof

import "go.viff.dev/viff/internal/lp"

// Key names a lease.
type Key string

// Lease is the state of one lease.
type Lease struct {
	Held   bool // the store: somebody holds it
	Up     bool // the keeper is running
	Holder bool // the keeper's memory: it is the one holding it
}

var (
	Leases = lp.About[Lease, Key]("a lease")
	Keeper = lp.NewProcess[Key]("keeper", nil)

	Held   = lp.Store(Leases, func(s *Lease) *bool { return &s.Held })
	Up     = lp.Alive(Leases, Keeper, func(s *Lease) *bool { return &s.Up })
	Holder = lp.Owed(Leases, Keeper, func(s *Lease) *bool { return &s.Holder }, Held)

	Take   = lp.NewStep(Leases, Keeper, (*Lease).Take)
	Drop   = lp.NewStep(Leases, Keeper, (*Lease).Drop)
	Renew  = lp.NewStep(Leases, Keeper, (*Lease).Renew)
	Expire = lp.NewStep(Leases, lp.World, (*Lease).Expire)
)

// Take: nobody holds it. Hold it.
func (s *Lease) Take() bool {
	when := !s.Held
	s.Held, s.Holder = true, true
	return when
}

// Drop: the keeper holds it. Let it go.
func (s *Lease) Drop() bool {
	when := s.Holder
	s.Held, s.Holder = false, false
	return when
}

// Renew: the keeper holds it. Hold it for longer.
func (s *Lease) Renew() bool {
	when := s.Holder
	s.Held = true
	return when
}

// Expire: it is held and its time runs out.
func (s *Lease) Expire() bool {
	when := s.Held
	s.Held = false
	return when
}
