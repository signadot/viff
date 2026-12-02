//go:build !proof

package lp

// See hold_on.go. Without the proof tag none of this does anything, and a
// Ticket takes no room in what carries it.

type Line struct{}

func NewLine(what string) *Line { return nil }
func (l *Line) Put() Ticket     { return Ticket{} }
func (l *Line) One() Ticket     { return Ticket{} }
func (l *Line) Close()          {}

type Ticket struct{}

func (t Ticket) Done() {}

func Hold() Ticket           { return Ticket{} }
func Outside() (back func()) { return func() {} }

func Idle() (idle bool, gen uint64, out []string) { return true, 0, nil }

// Go runs f beside the caller.
func Go(f func()) { go f() }

type Signal struct{}

func NewSignal() *Signal                 { return nil }
func (s *Signal) Await() (back func())   { return func() {} }
func (s *Signal) Listen() (heard func()) { return func() {} }
func (s *Signal) Fire()                  {}
