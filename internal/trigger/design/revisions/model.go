// Package revisions is the model of docs/platform/engine.md: a queue of charter
// requests, one head, two revisions of one rule about one subject, what is
// taken for that rule and subject, and the engine's cursor, which may be
// behind a commit at which the rule matched. Nothing here is built;
// the model is what the design says, small enough to search whole
// (model_test.go).
//
// Request 1 applies the rule. Request 2 applies it again, edited, or
// uninstalls the charter, or uninstalls it and cancels what stood.
package revisions

import "go.viff.dev/viff/internal/lp"

// Kind is what request 2 asks.
type Kind uint8

const (
	Apply Kind = iota
	Uninstall
	UninstallCancel
)

// Outcome is what became of a request.
type Outcome uint8

const (
	Unprocessed Outcome = iota
	Applied
	Rejected
)

// Key names a charter.
type Key string

// Charter is everything the design keeps about one rule's revisions.
type Charter struct {
	Up bool // the engine, which is also the processor, is running

	Added     uint8 // requests in the queue: 0, 1, 2
	Processed uint8
	Kind2     Kind
	Out1      Outcome
	Out2      Outcome
	Head      uint8 // the rule revision the head names: 0 is none

	C1, C2 bool // the revision is cancelled
	R1, R2 bool // a firing obligation record carries it

	// Matched is the revision that stood at a commit the engine's cursor is
	// still behind, at which the rule matched: 0 is none.
	Matched uint8
	// Taken says that commit is taken for the rule and subject: a firing was
	// taken at it, and no other can be. It is kept with the firing's record,
	// not with the cursor.
	Taken bool
	// Late is the revision of a take that was under way when the cursor passed
	// its commit: 0 is none. It is only possible written wrong.
	Late uint8

	// Ghosts.
	Ret1, Ret2   bool  // it has been seen retired
	Done1, Done2 bool  // it has been seen done
	N1, N2       uint8 // how often the request was answered
	Under        bool  // a record was taken under a revision that did not stand at the commit matched, or was cancelled
	Twice        bool  // a firing was taken at a commit already taken
}

// Wrong is a way the design could be written wrong; see firing.Wrong.
type Wrong struct {
	TakeIgnoresHead   bool // a firing is taken under a revision whatever stood at the commit matched
	TakeIgnoresCancel bool // a take is not conditional on its revision not being cancelled
	DoneIgnoresCursor bool // a revision is called done while the cursor is behind a commit it matched at
	AnswerNotGuarded  bool // the processor's commit is not conditional on how far it had got
	TakeNotGuarded    bool // a take is not conditional on the commit not being taken already
	PassIgnoresTaken  bool // the cursor passes a commit that is not taken
}

var wrong Wrong

var (
	Charters = lp.About[Charter, Key]("a charter")
	Engine   = lp.NewProcess[Key]("engine", nil)

	Up        = lp.Alive(Charters, Engine, func(s *Charter) *bool { return &s.Up })
	Added     = lp.Store(Charters, func(s *Charter) *uint8 { return &s.Added })
	Processed = lp.Store(Charters, func(s *Charter) *uint8 { return &s.Processed })
	Kind2     = lp.Store(Charters, func(s *Charter) *Kind { return &s.Kind2 })
	Out1      = lp.Store(Charters, func(s *Charter) *Outcome { return &s.Out1 })
	Out2      = lp.Store(Charters, func(s *Charter) *Outcome { return &s.Out2 })
	Head      = lp.Store(Charters, func(s *Charter) *uint8 { return &s.Head })
	C1        = lp.Store(Charters, func(s *Charter) *bool { return &s.C1 })
	C2        = lp.Store(Charters, func(s *Charter) *bool { return &s.C2 })
	R1        = lp.Store(Charters, func(s *Charter) *bool { return &s.R1 })
	R2        = lp.Store(Charters, func(s *Charter) *bool { return &s.R2 })
	Matched   = lp.Store(Charters, func(s *Charter) *uint8 { return &s.Matched })
	Taken     = lp.Store(Charters, func(s *Charter) *bool { return &s.Taken })
	Late      = lp.Store(Charters, func(s *Charter) *uint8 { return &s.Late })
	Ret1      = lp.GhostFact(Charters, func(s *Charter) *bool { return &s.Ret1 })
	Ret2      = lp.GhostFact(Charters, func(s *Charter) *bool { return &s.Ret2 })
	Done1     = lp.GhostFact(Charters, func(s *Charter) *bool { return &s.Done1 })
	Done2     = lp.GhostFact(Charters, func(s *Charter) *bool { return &s.Done2 })
	N1        = lp.GhostFact(Charters, func(s *Charter) *uint8 { return &s.N1 })
	N2        = lp.GhostFact(Charters, func(s *Charter) *uint8 { return &s.N2 })
	Under     = lp.GhostFact(Charters, func(s *Charter) *bool { return &s.Under })
	Twice     = lp.GhostFact(Charters, func(s *Charter) *bool { return &s.Twice })

	// The engine's.
	ApplyNext  = lp.NewStep(Charters, Engine, (*Charter).ApplyNext)
	RejectNext = lp.NewStep(Charters, Engine, (*Charter).RejectNext)
	Reanswer   = lp.NewStep(Charters, Engine, (*Charter).Reanswer)
	Take       = lp.NewStep(Charters, Engine, (*Charter).Take)
	Pass       = lp.NewStep(Charters, Engine, (*Charter).Pass)
	TakeLate   = lp.NewStep(Charters, Engine, (*Charter).TakeLate)
	TakeAny1   = lp.NewStep(Charters, Engine, (*Charter).TakeAny1)
	TakeAny2   = lp.NewStep(Charters, Engine, (*Charter).TakeAny2)
	Processor  = []string{"ApplyNext", "RejectNext"}

	// Everybody else's.
	Add                = lp.Assumed(Charters, (*Charter).Add)
	Match              = lp.Assumed(Charters, (*Charter).Match)
	AddUninstall       = lp.Assumed(Charters, (*Charter).AddUninstall)
	AddUninstallCancel = lp.Assumed(Charters, (*Charter).AddUninstallCancel)
	Cancel1            = lp.Assumed(Charters, (*Charter).Cancel1)
	Cancel2            = lp.Assumed(Charters, (*Charter).Cancel2)
	Ends1              = lp.Assumed(Charters, (*Charter).Ends1)
	Ends2              = lp.Assumed(Charters, (*Charter).Ends2)
	See                = lp.Assumed(Charters, (*Charter).See)
)

func (s *Charter) out(n uint8) *Outcome {
	if n == 1 {
		return &s.Out1
	}
	return &s.Out2
}

func (s *Charter) cancelled(n uint8) *bool {
	if n == 1 {
		return &s.C1
	}
	return &s.C2
}

func (s *Charter) rec(n uint8) *bool {
	if n == 1 {
		return &s.R1
	}
	return &s.R2
}

// Standing: the head names the revision and it is not cancelled.
func (s Charter) Standing(n uint8) bool { return s.Head == n && !*s.cancelled(n) }

// Ruled: request n carried the rule, and was applied.
func (s Charter) Ruled(n uint8) bool {
	return *s.out(n) == Applied && (n == 1 || s.Kind2 == Apply)
}

func (s *Charter) answer(n uint8, o Outcome) {
	*s.out(n) = o
	c := &s.N1
	if n == 2 {
		c = &s.N2
	}
	if *c < 2 {
		*c++
	}
	if s.Processed < n {
		s.Processed = n
	}
}

func (s *Charter) add(k Kind) bool {
	if s.Added >= 2 {
		return false
	}
	s.Added++
	if s.Added == 2 {
		s.Kind2 = k
	}
	return true
}

// Add: a caller's commit puts a request in the queue.
func (s *Charter) Add() bool { return s.add(Apply) }

func (s *Charter) AddUninstall() bool       { return s.Added == 1 && s.add(Uninstall) }
func (s *Charter) AddUninstallCancel() bool { return s.Added == 1 && s.add(UninstallCancel) }

// ApplyNext: the next request passes its checks. One commit, conditional on
// how far the processor had got: the head, and the request answered.
func (s *Charter) ApplyNext() bool {
	n := s.Processed + 1
	if n > s.Added {
		return false
	}
	switch {
	case n == 1 || s.Kind2 == Apply:
		s.Head = n
	case s.Kind2 == Uninstall:
		s.Head = 0
	default:
		if s.Head != 0 {
			*s.cancelled(s.Head) = true
		}
		s.Head = 0
	}
	s.answer(n, Applied)
	return true
}

// RejectNext: the next request fails its checks. No head changes.
func (s *Charter) RejectNext() bool {
	n := s.Processed + 1
	if n > s.Added {
		return false
	}
	s.answer(n, Rejected)
	return true
}

// Reanswer is only possible written wrong: an engine that had read the queue
// before another answered it, answering again.
func (s *Charter) Reanswer() bool {
	if !wrong.AnswerNotGuarded || s.Processed == 0 {
		return false
	}
	n := s.Processed
	if *s.out(n) == Applied {
		s.answer(n, Rejected)
	} else {
		s.answer(n, Applied)
	}
	return true
}

// Match: a commit lands at which the rule matches, under the revision
// standing then. The engine's cursor is now behind it.
func (s *Charter) Match() bool {
	if s.Matched != 0 || s.Head == 0 || !s.Standing(s.Head) {
		return false
	}
	s.Matched = s.Head
	return true
}

// Take: a firing is taken at the commit matched, under the revision that
// stood there. One commit, conditional on the commit not being taken already
// for this rule and subject, and on the revision not being cancelled. The
// cursor does not move, and is no condition of it.
func (s *Charter) Take() bool {
	n := s.Matched
	if n == 0 || (s.Taken && !wrong.TakeNotGuarded) {
		return false
	}
	if *s.cancelled(n) && !wrong.TakeIgnoresCancel {
		return false
	}
	s.Twice = s.Twice || s.Taken
	s.Under = s.Under || *s.cancelled(n)
	*s.rec(n) = true
	s.Taken = true
	return true
}

// Pass: the cursor passes the commit. Only once the commit is taken, or its
// revision is cancelled, and a take under a cancelled revision does not land.
func (s *Charter) Pass() bool {
	n := s.Matched
	if n == 0 {
		return false
	}
	if !s.Taken && !*s.cancelled(n) {
		if !wrong.PassIgnoresTaken {
			return false
		}
		s.Late = n
	}
	s.Matched, s.Taken = 0, false
	return true
}

// TakeLate is only possible written wrong: the take of a commit the cursor
// passed before it was taken.
func (s *Charter) TakeLate() bool {
	n := s.Late
	if n == 0 {
		return false
	}
	s.Late = 0
	if !*s.cancelled(n) {
		*s.rec(n) = true
	}
	return true
}

// takeAny is only possible written wrong: a firing taken under an applied
// revision with no commit matched under it.
func (s *Charter) takeAny(n uint8) bool {
	if !wrong.TakeIgnoresHead || !s.Ruled(n) || *s.rec(n) || *s.cancelled(n) || s.Matched == n {
		return false
	}
	s.Under = s.Under || !s.Standing(n)
	*s.rec(n) = true
	return true
}

func (s *Charter) TakeAny1() bool { return s.takeAny(1) }
func (s *Charter) TakeAny2() bool { return s.takeAny(2) }

func (s *Charter) cancel(n uint8) bool {
	if !s.Ruled(n) || *s.cancelled(n) {
		return false
	}
	*s.cancelled(n) = true
	return true
}

// Cancel: an operator marks an applied revision cancelled.
func (s *Charter) Cancel1() bool { return s.cancel(1) }
func (s *Charter) Cancel2() bool { return s.cancel(2) }

func (s *Charter) ends(n uint8) bool {
	if !*s.rec(n) {
		return false
	}
	*s.rec(n) = false
	return true
}

// Ends: the firing obligation record under the revision is removed.
func (s *Charter) Ends1() bool { return s.ends(1) }
func (s *Charter) Ends2() bool { return s.ends(2) }

// See: somebody looks, and notes what is retired and what is done.
func (s *Charter) See() bool {
	was := *s
	for n := uint8(1); n <= 2; n++ {
		if s.Ruled(n) && !s.Standing(n) {
			// No record carries it, and none can come to: the cursor is not behind a
			// commit it matched at, or it is cancelled, and a take under a cancelled
			// revision does not land.
			done := !*s.rec(n) && (s.Matched != n || *s.cancelled(n) || wrong.DoneIgnoresCursor)
			if n == 1 {
				s.Ret1, s.Done1 = true, s.Done1 || done
			} else {
				s.Ret2, s.Done2 = true, s.Done2 || done
			}
		}
	}
	return *s != was
}

// Model is the design.
func Model() lp.Model[Charter] {
	return lp.Model[Charter]{
		Name: "a charter's requests and one rule's revisions",
		Init: Charter{Up: true},
		Facts: []lp.AnyFact[Charter]{Up, Added, Processed, Kind2, Out1, Out2, Head, C1, C2, R1, R2, Matched, Taken, Late,
			Ret1, Ret2, Done1, Done2, N1, N2, Under, Twice},
		Steps: lp.Steps(ApplyNext, RejectNext, Reanswer, Take, Pass, TakeLate, TakeAny1, TakeAny2),
		Assumes: lp.Steps(Add, Match, AddUninstall, AddUninstallCancel, Cancel1, Cancel2,
			Ends1, Ends2, See),
		Always: []lp.Statement[Charter]{
			{Name: "in order", Holds: func(s Charter) bool {
				return s.Processed <= s.Added &&
					(s.Out1 != Unprocessed) == (s.Processed >= 1) &&
					(s.Out2 != Unprocessed) == (s.Processed >= 2)
			}},
			{Name: "each request is answered once", Holds: func(s Charter) bool {
				return s.N1 <= 1 && s.N2 <= 1
			}},
			{Name: "the head names an applied rule", Holds: func(s Charter) bool {
				return s.Head == 0 || s.Ruled(s.Head)
			}},
			{Name: "retired is for ever", Holds: func(s Charter) bool {
				return lp.Implies(s.Ret1, !s.Standing(1)) && lp.Implies(s.Ret2, !s.Standing(2))
			}},
			{Name: "done stays done", Holds: func(s Charter) bool {
				return lp.Implies(s.Done1, !s.R1) && lp.Implies(s.Done2, !s.R2)
			}},
			{Name: "taken only under what stood at the commit matched, and not cancelled", Holds: func(s Charter) bool { return !s.Under }},
			{Name: "a commit is taken once", Holds: func(s Charter) bool { return !s.Twice }},
			{Name: "taken says of a commit matched", Holds: func(s Charter) bool { return lp.Implies(s.Taken, s.Matched != 0) }},
			{Name: "a commit matched under an applied rule", Holds: func(s Charter) bool {
				return s.Matched == 0 || s.Ruled(s.Matched)
			}},
			{Name: "a record's revision was applied", Holds: func(s Charter) bool {
				return lp.Implies(s.R1, s.Ruled(1)) && lp.Implies(s.R2, s.Ruled(2))
			}},
		},
	}
}
