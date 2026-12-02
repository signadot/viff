// Package lp is what every package's libproof is written with. It says, in Go,
// what a fact, a place and a step are.
//
// A package declares its facts once, each with its type, where it lives, and,
// for a fact in memory, what losing it means:
//
//	var Claim = lp.Store(func(s *Task) *bool { return &s.Claim })
//	var Live  = lp.Owed(Viffd, func(s *Task) *Live { return &s.Live }, Claim)
//
// That declaration is what everything refers to. The model's state is the
// struct the accessor reaches into. The code changes the fact through it,
//
//	tasklp.Live.Set(id, tasklp.LiveHooks)
//
// and says which step of the model it is taking, the way it would hold a mutex
// or open a span:
//
//	defer tasklp.TakeEnd.Begin(id).End()
//
// Built without the proof tag, Set, Begin and End do nothing.
package lp
