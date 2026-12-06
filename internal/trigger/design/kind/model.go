// Package kind is the firing model (design/firing) with the rule's shape taken
// out. A record is at its gate or at an action; what the model knows of an
// action is its kind: whether it is in a hook, and whether it is an
// onCancelled. What comes next, and whether the action has an onCancelled, are
// the rule's shape, which is supposed here and held on its own: the engine
// reads it in one place, Shape.Next (obligation/walk.go).
//
// So the model is of one position of any rule, not of every position of one
// rule. Counts of writes and tasks are of the position the record is at.
package kind

import (
	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/trigger/design/firing"
)

// Pos is where the record is.
type Pos uint8

const (
	Gate Pos = iota
	Action
)

// Gates is how many asks the rule's gate poses.
type Gates uint8

const (
	NoAsk Gates = iota
	OneAsk
	ManyAsks
)

// Nxt is what the rule's shape says follows the action the record is at, when
// that ends done.
type Nxt uint8

const (
	NoNext   Nxt = iota
	NextElem     // the next element of the sequence it is in
	NextHook     // an onDone or onFailed hook
)

// Out is the task or ask the record started where it is.
type Out uint8

const (
	None     Out = iota
	ToCreate     // the record names it; its own record is not yet made
	Created      // a task: status created, given to a runner or not. An ask: to be put
	InHand
	Held // an ask a suspension withdrew, marked to be put again at the lift
	EndedOK
	EndedBad
	EndedCancelled // a task cancelled. An ask withdrawn for good: it could be put to nobody
)

// Key names a firing, as in the firing model.
type Key = firing.Key

// Firing is everything the design keeps about one rule and one subject.
type Firing struct {
	Up bool // the engine is running

	Behind  bool // the cursor is behind a commit at which the rule matches
	Matches bool // the subject matches the rule as it stands

	Rec     bool // the firing obligation record stands
	At      Pos
	InHook  bool // the action it is at is in a hook
	Next    Nxt  // the shape: what follows where it is
	HasCanc bool // the shape: where it is has an onCancelled
	Spawns  bool // the shape: where it is starts a task
	Bare    bool // the shape: where it is derives nothing
	Out     Out
	// The gate's other asks, however many: whether some one of them is in each state. The
	// model follows one ask of the gate, any one, as Out; of the others it keeps this much
	// and no count. None anywhere but at the gate.
	RNew      bool // to create
	ROpen     bool // created, put or not
	RHeld     bool
	ROK       bool
	RBad      bool
	RCanc     bool
	Asks      Gates // the shape: how many asks its gate poses
	HasDenied bool  // the shape: the rule has an onDenied
	Runner    bool  // the task's record names the runner it was given to
	Holding   bool  // the record has the hold
	Pending   bool  // the record carries writes for where it is
	Acked     bool  // the subject carries the mark that those writes were made
	Skipped   bool  // the mark says the patch could not be worked out: trouble, and nothing to derive
	DNow      bool  // engine memory: it has made this position's derives since it started
	Canc      bool  // where it is, is that position's onCancelled

	HoldOther bool // another firing of this rule about this subject has it
	Owed      bool // a match was turned away by a hold

	Susp      bool // a suspension covers it
	Cancelled bool // its rule revision is cancelled
	Refused   bool // the store will not take the rule's writes

	// Ghosts, of the record that stands or last stood: how often each
	// position's writes were made and its task or ask created.
	W, S      uint8 // of the action it is at: its writes made, its task created
	K         uint8 // of the action it is at: its patch was skipped, it could not be worked out
	S0        uint8 // the gate's first ask created
	Asked     bool  // the gate's first ask was created
	Through   bool  // a hook's writes were made and its task created
	Ungated   bool  // it left a gate that asks nothing
	Der       bool  // this position's derives have been made
	NoDer     bool  // a position was started with its derives never made
	Unallowed bool  // the action was begun with an ask not allowed
	Dangling  bool  // an ask was left open with no record waiting on it
	TwoRuns   bool  // one task was started on a runner twice

	Turned bool // ghost: a match was turned away and has not been taken since
	Stale  bool // ghost: the action was begun for a subject that no longer matched, with nothing asked
	Late   bool // ghost: something was written or started after the revision was cancelled
}

// Wrong is a way the design could have been written and was, in an earlier
// revision. Setting one must break a statement: that is how the search is
// known to look (model_test.go).
type Wrong struct {
	SuspensionBeforeCancel bool // a suspended record is not touched, cancelled or not
	NoRecheckAtGate        bool // a record leaves its gate without asking whether the subject still matches
	OwedDiesWithHold       bool // what a hold turned away is forgotten when the hold is given up
	CancelReadNotRequired  bool // a step is not conditional on its revision not being cancelled
	NoAcknowledgement      bool // the rule's writes are not conditional on their mark being absent
	AckCanBeRemoved        bool // not the design's mistake: somebody who may write the subject removes the mark
	GateLeavesOnFirst      bool // a record leaves its gate when one ask has ended, not all
	StartWithoutDerives    bool // a position is started on its mark alone
	NoRunnerOnRecord       bool // a runner is asked before the task's record names it
	HeldAskOutlivesRecord  bool // an ask a suspension withdrew is left to be put again when its record goes
}

var wrong Wrong

var (
	Firings = lp.About[Firing, Key]("a rule about a subject")
	Engine  = lp.NewProcess[Key]("engine", nil)

	Up        = lp.Alive(Firings, Engine, func(s *Firing) *bool { return &s.Up })
	Behind    = lp.Store(Firings, func(s *Firing) *bool { return &s.Behind })
	Matches   = lp.OutsideFact(Firings, func(s *Firing) *bool { return &s.Matches })
	Rec       = lp.Store(Firings, func(s *Firing) *bool { return &s.Rec })
	At        = lp.Store(Firings, func(s *Firing) *Pos { return &s.At })
	Outside   = lp.Store(Firings, func(s *Firing) *Out { return &s.Out })
	RNew      = lp.Store(Firings, func(s *Firing) *bool { return &s.RNew })
	ROpen     = lp.Store(Firings, func(s *Firing) *bool { return &s.ROpen })
	RHeld     = lp.Store(Firings, func(s *Firing) *bool { return &s.RHeld })
	ROK       = lp.Store(Firings, func(s *Firing) *bool { return &s.ROK })
	RBad      = lp.Store(Firings, func(s *Firing) *bool { return &s.RBad })
	RCanc     = lp.Store(Firings, func(s *Firing) *bool { return &s.RCanc })
	Asks      = lp.OutsideFact(Firings, func(s *Firing) *Gates { return &s.Asks })
	HasDenied = lp.OutsideFact(Firings, func(s *Firing) *bool { return &s.HasDenied })
	Ungated   = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Ungated })
	Runner    = lp.Store(Firings, func(s *Firing) *bool { return &s.Runner })
	Skipped   = lp.Store(Firings, func(s *Firing) *bool { return &s.Skipped })
	DNow      = lp.Disposable(Firings, Engine, func(s *Firing) *bool { return &s.DNow })
	Der       = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Der })
	NoDer     = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.NoDer })
	Unallowed = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Unallowed })
	Dangling  = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Dangling })
	TwoRuns   = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.TwoRuns })
	Holding   = lp.Store(Firings, func(s *Firing) *bool { return &s.Holding })
	Pending   = lp.Store(Firings, func(s *Firing) *bool { return &s.Pending })
	Acked     = lp.Store(Firings, func(s *Firing) *bool { return &s.Acked })
	Canc      = lp.Store(Firings, func(s *Firing) *bool { return &s.Canc })
	HoldOther = lp.Store(Firings, func(s *Firing) *bool { return &s.HoldOther })
	Owed      = lp.Store(Firings, func(s *Firing) *bool { return &s.Owed })
	Susp      = lp.Store(Firings, func(s *Firing) *bool { return &s.Susp })
	Cancelled = lp.Store(Firings, func(s *Firing) *bool { return &s.Cancelled })
	Refused   = lp.OutsideFact(Firings, func(s *Firing) *bool { return &s.Refused })
	W         = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.W })
	S         = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.S })
	K         = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.K })
	S0        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.S0 })
	Asked     = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Asked })
	Through   = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Through })
	InHook    = lp.Store(Firings, func(s *Firing) *bool { return &s.InHook })
	Next      = lp.OutsideFact(Firings, func(s *Firing) *Nxt { return &s.Next })
	HasCanc   = lp.OutsideFact(Firings, func(s *Firing) *bool { return &s.HasCanc })
	Spawns    = lp.OutsideFact(Firings, func(s *Firing) *bool { return &s.Spawns })
	Bare      = lp.OutsideFact(Firings, func(s *Firing) *bool { return &s.Bare })
	Turned    = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Turned })
	Stale     = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Stale })
	Late      = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Late })

	// The engine's.
	Take                     = lp.NewStep(Firings, Engine, (*Firing).Take)
	TakeOwed                 = lp.NewStep(Firings, Engine, (*Firing).TakeOwed)
	Step                     = lp.NewStep(Firings, Engine, (*Firing).Step)
	Write                    = lp.NewStep(Firings, Engine, (*Firing).Write)
	Skip                     = lp.NewStep(Firings, Engine, (*Firing).Skip)
	Derive                   = lp.NewStep(Firings, Engine, (*Firing).Derive)
	Place                    = lp.NewStep(Firings, Engine, (*Firing).Place)
	PlaceRefused             = lp.NewStep(Firings, Engine, (*Firing).PlaceRefused)
	AskAgain                 = lp.NewStep(Firings, Engine, (*Firing).AskAgain)
	Repose                   = lp.NewStep(Firings, Engine, (*Firing).Repose)
	CreateRest               = lp.NewStep(Firings, Engine, (*Firing).CreateRest)
	CreateRestLast           = lp.NewStep(Firings, Engine, (*Firing).CreateRestLast)
	HoldRest                 = lp.NewStep(Firings, Engine, (*Firing).HoldRest)
	HoldRestLast             = lp.NewStep(Firings, Engine, (*Firing).HoldRestLast)
	ReposeRest               = lp.NewStep(Firings, Engine, (*Firing).ReposeRest)
	ReposeRestLast           = lp.NewStep(Firings, Engine, (*Firing).ReposeRestLast)
	Hold                     = lp.NewStep(Firings, Engine, (*Firing).Hold)
	Start                    = lp.NewStep(Firings, Engine, (*Firing).Start)
	StartRefused             = lp.NewStep(Firings, Engine, (*Firing).StartRefused)
	Create                   = lp.NewStep(Firings, Engine, (*Firing).Create)
	CreateRefused            = lp.NewStep(Firings, Engine, (*Firing).CreateRefused)
	Ask                      = lp.NewStep(Firings, Engine, (*Firing).Ask)
	AskRest                  = lp.NewStep(Firings, Engine, (*Firing).AskRest)
	EndCancelled             = lp.NewStep(Firings, Engine, (*Firing).EndCancelled)
	EndCancelledRest         = lp.NewStep(Firings, Engine, (*Firing).EndCancelledRest)
	EndCancelledRestLast     = lp.NewStep(Firings, Engine, (*Firing).EndCancelledRestLast)
	EndCancelledRestHeld     = lp.NewStep(Firings, Engine, (*Firing).EndCancelledRestHeld)
	EndCancelledRestHeldLast = lp.NewStep(Firings, Engine, (*Firing).EndCancelledRestHeldLast)
	FinishCancel             = lp.NewStep(Firings, Engine, (*Firing).FinishCancel)
	EngineSteps              = []string{"Take", "TakeOwed", "Step", "Write", "Skip", "Derive", "Start", "StartRefused",
		"Create", "CreateRefused", "CreateRest", "CreateRestLast", "Place", "PlaceRefused", "Ask", "AskRest", "Hold", "HoldRest", "HoldRestLast", "Repose", "ReposeRest", "ReposeRestLast", "EndCancelled", "EndCancelledRest", "EndCancelledRestLast", "EndCancelledRestHeld", "EndCancelledRestHeldLast", "FinishCancel"}
	CancelledSteps = []string{"EndCancelled", "EndCancelledRest", "EndCancelledRestLast", "EndCancelledRestHeld", "EndCancelledRestHeldLast", "FinishCancel", "Write", "Derive", "Start"}

	// Everybody else's.
	Match          = lp.Assumed(Firings, (*Firing).Match)
	Unmatch        = lp.Assumed(Firings, (*Firing).Unmatch)
	Taken          = lp.Assumed(Firings, (*Firing).Taken)
	EndsOK         = lp.Assumed(Firings, (*Firing).EndsOK)
	EndsBad        = lp.Assumed(Firings, (*Firing).EndsBad)
	EndsCancel     = lp.Assumed(Firings, (*Firing).EndsCancel)
	OtherGivesUp   = lp.Assumed(Firings, (*Firing).OtherGivesUp)
	Suspend        = lp.Assumed(Firings, (*Firing).Suspend)
	Lift           = lp.Assumed(Firings, (*Firing).Lift)
	Cancel         = lp.Assumed(Firings, (*Firing).Cancel)
	Refuse         = lp.Assumed(Firings, (*Firing).Refuse)
	Allow          = lp.Assumed(Firings, (*Firing).Allow)
	Unack          = lp.Assumed(Firings, (*Firing).Unack)
	ShapeNext      = lp.Assumed(Firings, (*Firing).ShapeNext)
	ShapeAsks      = lp.Assumed(Firings, (*Firing).ShapeAsks)
	ShapeDenied    = lp.Assumed(Firings, (*Firing).ShapeDenied)
	RestOK         = lp.Assumed(Firings, (*Firing).RestOK)
	RestOKLast     = lp.Assumed(Firings, (*Firing).RestOKLast)
	RestBad        = lp.Assumed(Firings, (*Firing).RestBad)
	RestBadLast    = lp.Assumed(Firings, (*Firing).RestBadLast)
	RestCancel     = lp.Assumed(Firings, (*Firing).RestCancel)
	RestCancelLast = lp.Assumed(Firings, (*Firing).RestCancelLast)
	ShapeCanc      = lp.Assumed(Firings, (*Firing).ShapeCanc)
	ShapeSpawns    = lp.Assumed(Firings, (*Firing).ShapeSpawns)
	ShapeBare      = lp.Assumed(Firings, (*Firing).ShapeBare)
)

func bump(n *uint8) {
	if *n < 2 {
		*n++
	}
}

func (s *Firing) create() {
	s.noRest()
	s.Rec, s.At, s.Out, s.Holding = true, Gate, None, true
	s.InHook, s.W, s.S, s.K, s.S0, s.Asked, s.Through, s.Ungated = false, 0, 0, 0, 0, false, false, false
}

func (s *Firing) remove() {
	if s.Holding {
		s.giveUp()
	}
	s.noRest()
	s.Rec, s.At, s.InHook, s.Out, s.Runner = false, Gate, false, None, false
	s.shapeless()
	s.Pending, s.Acked, s.Canc = false, false, false
	s.Skipped, s.DNow, s.Der = false, false, false
}

func (s *Firing) giveUp() {
	s.Holding = false
	if wrongs().OwedDiesWithHold {
		s.Owed = false
	}
}

func open(o Out) bool { return o == Created || o == InHand }

// live: open, or an ask a suspension withdrew to be put again. What a cancel ends, and what
// the commit that removes a record at its gate withdraws for good: an ask left to be put
// again has nobody to put it, and the next firing of the rule about the subject would join it.
func live(o Out) bool { return open(o) || (o == Held && !wrongs().HeldAskOutlivesRecord) }

// outlived: an ask a suspension withdrew is left standing as its record goes.
func (s *Firing) outlived() bool {
	return wrongs().HeldAskOutlivesRecord && (s.Out == Held || s.RHeld)
}

// verdict: what the gates have come to. It is decided when every ask has
// settled or been withdrawn for good, and is yes if every one settled on
// proceed; or when the subject no longer matches, and is then no. One refusal
// does not decide it while another ask is open, and an ask a suspension
// withdrew decides nothing.
func (s *Firing) verdict() (yes, decided bool) {
	switch {
	case !s.Matches && !wrongs().NoRecheckAtGate:
		return false, true
	case wrongs().GateLeavesOnFirst && (s.Out == EndedOK || s.ROK):
		return true, true
	}
	return s.Out == EndedOK && s.restOK(), s.Out >= EndedOK && s.restEnded()
}

// denied: some ask of the gate was refused.
func (s *Firing) denied() bool { return s.Out == EndedBad || s.RBad }

// rest: one of the other asks goes from one state to another; last says it
// was the only one in the state it leaves.
func (s *Firing) rest(from, to *bool, last bool) bool {
	if !s.Rec || !*from {
		return false
	}
	if last {
		*from = false
	}
	*to = true
	return true
}

func (s *Firing) noRest() {
	s.RNew, s.ROpen, s.RHeld, s.ROK, s.RBad, s.RCanc = false, false, false, false, false, false
}

// others: the gate has other asks. restEnded: every one has ended. restOK: every one was allowed.
func (s *Firing) others() bool    { return s.RNew || s.ROpen || s.RHeld || s.ROK || s.RBad || s.RCanc }
func (s *Firing) restEnded() bool { return !s.RNew && !s.ROpen && !s.RHeld }
func (s *Firing) restOK() bool    { return s.restEnded() && !s.RBad && !s.RCanc }

// ended: what the record waits on where it is has ended. At the gate that is
// the verdict being decided.
func (s *Firing) ended() bool {
	if s.At == Gate {
		_, decided := s.verdict()
		return decided
	}
	return s.Out >= EndedOK
}
func (s *Firing) due() bool {
	return s.Rec && !s.Pending && ((s.Out == None && !s.others()) || s.ended())
}

// held: a suspension holds it. A record at an onCancelled, under a cancelled
// revision, is not held by one.
func (s *Firing) held() bool { return s.Susp && !(s.Cancelled && s.Canc) }

// stopped: its revision is cancelled, and it is not at an onCancelled.
func (s *Firing) stopped() bool { return s.Cancelled && !s.Canc }

// shapeless: what was supposed of the rule's shape where the record was says
// nothing of where it is now.
func (s *Firing) shapeless() {
	s.Asks, s.HasDenied, s.Next, s.HasCanc, s.Spawns, s.Bare = NoAsk, false, NoNext, false, false, false
}

// move puts the record at an action: a position of its own, with nothing yet
// written or started there.
func (s *Firing) move(p Pos, canc bool) {
	s.W, s.S, s.K = 0, 0, 0
	s.shapeless()
	s.noRest()
	s.At, s.Canc, s.Out, s.Runner, s.Pending, s.Acked = p, canc, None, false, true, false
	s.InHook = s.InHook || canc // an onCancelled is a hook
	s.Skipped, s.DNow, s.Der = false, false, false
}

// Take: the cursor passes a commit at which the rule matches. One system
// commit: a record and the hold where nobody has it, owed where somebody
// does, nothing under a cancelled revision; the cursor moved either way.
func (s *Firing) Take() bool {
	if !s.Behind {
		return false
	}
	s.Behind = false
	switch {
	case s.Cancelled:
	case s.Holding || s.HoldOther:
		s.Owed, s.Turned = true, true
	case s.Rec: // the earlier firing is down in its hook; this is another record
		s.HoldOther = true
	default:
		s.create()
	}
	return true
}

// TakeOwed: the hold was given up with a match owed. The firing turned away
// is taken, at the commit it was turned away at.
func (s *Firing) TakeOwed() bool {
	if !s.Owed || s.Holding || s.HoldOther {
		return false
	}
	s.Owed, s.Turned = false, false
	switch {
	case s.Cancelled:
	case s.Rec:
		s.HoldOther = true
	default:
		s.create()
	}
	return true
}

// ShapeNext, ShapeCanc: the rule's shape is whatever it is. Supposed of the
// rule, and held of the walk on its own.
func (s *Firing) ShapeNext() bool {
	if !s.Rec || s.At != Action || s.Canc {
		return false
	}
	switch s.Next {
	case NoNext:
		s.Next = NextElem
	case NextElem:
		s.Next = NextHook
	default:
		s.Next = NoNext
	}
	return true
}

// ShapeAsks, ShapeDenied: how many asks the gate poses, and whether a refusal
// runs anything.
func (s *Firing) ShapeAsks() bool {
	if !s.Rec || s.At != Gate || s.Out != None {
		return false
	}
	switch s.Asks {
	case NoAsk:
		s.Asks = OneAsk
	case OneAsk:
		s.Asks = ManyAsks
	default:
		s.Asks = NoAsk
	}
	return true
}

func (s *Firing) ShapeDenied() bool {
	if !s.Rec || s.At != Gate {
		return false
	}
	s.HasDenied = !s.HasDenied
	return true
}

func (s *Firing) ShapeSpawns() bool {
	if !s.Rec || s.At != Action || s.Canc || !s.Pending {
		return false
	}
	s.Spawns = !s.Spawns
	return true
}

// ShapeBare: whether the position derives anything is the rule's, and is settled before its
// writes are made.
func (s *Firing) ShapeBare() bool {
	if !s.Rec || s.At != Action || !s.Pending || s.Acked {
		return false
	}
	s.Bare = !s.Bare
	return true
}

func (s *Firing) ShapeCanc() bool {
	if !s.Rec || s.At != Action || s.Canc {
		return false
	}
	s.HasCanc = !s.HasCanc
	return true
}

// Step: the record is due, not suspended, its revision not cancelled. One
// system commit moves it to its next position, with that position's writes
// owed; or removes it. It leaves the gate for the action only if every ask
// was allowed and the subject still matches; the same commit withdraws the
// asks still open.
func (s *Firing) Step() bool {
	if !s.due() || s.Susp || s.Canc || (s.Cancelled && !wrongs().CancelReadNotRequired) {
		return false
	}
	if s.At == Gate && s.Out != None {
		yes, _ := s.verdict()
		if !yes {
			// A refusal runs the rule's onDenied, where it has one and the subject still matches.
			if s.Matches && s.denied() && s.HasDenied {
				s.InHook = true
				s.move(Action, false)
				return true
			}
			s.Dangling = s.Dangling || s.outlived()
			s.remove()
			return true
		}
		s.Stale = s.Stale || !s.Matches
		s.Unallowed = s.Out != EndedOK || !s.restOK()
		s.Dangling = s.Dangling || open(s.Out) || s.ROpen
		s.move(Action, false)
		return true
	}
	if s.At == Action {
		// What follows is the rule's shape: for an end done or failed, the next element or
		// a hook; for a task cancelled, the action's onCancelled. An action that started
		// nothing has ended done.
		switch {
		case s.Out == EndedCancelled && s.HasCanc:
			s.move(Action, true)
		case s.Out == EndedCancelled || s.Next == NoNext:
			s.remove()
		default:
			s.InHook = s.Next == NextHook
			s.move(Action, false)
		}
		return true
	}
	// At the gate, just taken.
	if !s.Matches {
		if wrongs().NoRecheckAtGate {
			s.Stale = true
			s.move(Action, false)
			return true
		}
		s.remove()
		return true
	}
	switch s.Asks {
	case NoAsk:
		s.Ungated = true
		s.move(Action, false)
	case OneAsk:
		s.Out = ToCreate
	default:
		s.Out, s.RNew = ToCreate, true
	}
	return true
}

// Write: the rule works out the position's patch and its derives, and writes
// the patch with the mark on the subject that it was made; the mark carries
// the derives. One commit, as the rule, conditional on the mark being absent
// and on the record still owing this position's writes.
func (s *Firing) Write() bool {
	if !s.Rec || !s.Pending || s.Refused || s.held() {
		return false
	}
	if s.Acked && !wrongs().NoAcknowledgement {
		return false
	}
	if s.stopped() && !wrongs().CancelReadNotRequired {
		return false
	}
	s.Late = s.Late || s.stopped()
	bump(&s.W)
	s.Acked = true
	return true
}

// Skip: the hook's patch could not be worked out: it reads something the
// subject does not have. The rule writes the mark and the trouble, and no
// patch. One commit, as the rule, on the same conditions as Write.
func (s *Firing) Skip() bool {
	if !s.Rec || !s.Pending || s.Acked || s.Refused || s.held() || s.stopped() || s.At != Action {
		return false
	}
	bump(&s.K)
	s.Acked, s.Skipped = true, true
	return true
}

// Derive: the rule makes the derives the mark carries. They may be made
// again: an engine that has just started cannot tell that they were.
func (s *Firing) Derive() bool {
	if !s.Rec || !s.Pending || !s.Acked || s.Skipped || s.Bare || s.DNow || s.Refused || s.held() {
		return false
	}
	if s.stopped() && !wrongs().CancelReadNotRequired {
		return false
	}
	s.Late = s.Late || s.stopped()
	s.Der, s.DNow = true, true
	return true
}

func (s *Firing) startable() bool {
	return s.Rec && s.Pending && s.Acked && (s.DNow || s.Skipped || s.Bare || wrongs().StartWithoutDerives) && !s.held() && !s.stopped()
}

// Start: the patch is marked made and the derives are made. One system
// commit, conditional on the mark: the record owes the writes no longer, and
// names the task it is owed.
// After a hook's writes the hold is given up; after an onCancelled's the
// record is removed.
func (s *Firing) Start() bool {
	if !s.startable() {
		return false
	}
	s.NoDer = s.NoDer || (!s.Der && !s.Skipped && !s.Bare)
	s.Pending, s.Acked, s.Skipped, s.DNow, s.Der = false, false, false, false, false
	if s.Canc {
		s.remove()
		return true
	}
	if s.InHook {
		s.giveUp()
	}
	if s.Spawns {
		s.Out = ToCreate
		return true
	}
	// An action that starts nothing has ended done: the same commit is the move.
	s.follow()
	return true
}

// follow moves the record to what the rule's shape says follows where it is, or removes it.
func (s *Firing) follow() {
	if s.Next == NoNext {
		s.remove()
		return
	}
	s.InHook = s.Next == NextHook
	s.move(Action, false)
}

// StartRefused: the position's task is refused (no runner offers it). The
// writes stand, and the record moves as if the position had ended failed;
// the rule modelled has no onFailed, so it is removed.
func (s *Firing) StartRefused() bool {
	if !s.startable() || s.Canc || !s.Spawns {
		return false
	}
	if s.InHook {
		s.giveUp()
	}
	s.follow()
	return true
}

// Create: the task's or the ask's own record is made, by its id, if it does
// not stand.
func (s *Firing) Create() bool {
	if !s.Rec || s.Out != ToCreate || s.Susp || s.Cancelled {
		return false
	}
	if s.At == Gate {
		bump(&s.S0)
		s.Asked = true
	} else {
		bump(&s.S)
		s.Through = s.Through || (s.InHook && s.W == 1)
	}
	s.Out = Created
	return true
}

// CreateRefused: the task cannot be started now, though it could when the
// record came to name it. Its record is made ended failed, with the reason.
func (s *Firing) CreateRefused() bool {
	if !s.Rec || s.At == Gate || s.Out != ToCreate || s.Susp || s.Cancelled {
		return false
	}
	bump(&s.S)
	s.Through = s.Through || (s.InHook && s.W == 1)
	s.Out = EndedBad
	return true
}

// CreateRest: another of the gate's asks is made.
func (s *Firing) CreateRest() bool {
	return !s.Susp && !s.Cancelled && s.rest(&s.RNew, &s.ROpen, false)
}
func (s *Firing) CreateRestLast() bool {
	return !s.Susp && !s.Cancelled && s.rest(&s.RNew, &s.ROpen, true)
}

// HoldRest, ReposeRest: Hold and Repose, of another of the gate's asks.
func (s *Firing) HoldRest() bool { return s.Susp && !s.Cancelled && s.rest(&s.ROpen, &s.RHeld, false) }
func (s *Firing) HoldRestLast() bool {
	return s.Susp && !s.Cancelled && s.rest(&s.ROpen, &s.RHeld, true)
}
func (s *Firing) ReposeRest() bool {
	return !s.Susp && !s.Cancelled && s.Matches && s.rest(&s.RHeld, &s.ROpen, false)
}
func (s *Firing) ReposeRestLast() bool {
	return !s.Susp && !s.Cancelled && s.Matches && s.rest(&s.RHeld, &s.ROpen, true)
}

// The others' ends, as the world makes them.
func (s *Firing) RestOK() bool         { return !s.Susp && s.rest(&s.ROpen, &s.ROK, false) }
func (s *Firing) RestOKLast() bool     { return !s.Susp && s.rest(&s.ROpen, &s.ROK, true) }
func (s *Firing) RestBad() bool        { return s.rest(&s.ROpen, &s.RBad, false) }
func (s *Firing) RestBadLast() bool    { return s.rest(&s.ROpen, &s.RBad, true) }
func (s *Firing) RestCancel() bool     { return s.rest(&s.ROpen, &s.RCanc, false) }
func (s *Firing) RestCancelLast() bool { return s.rest(&s.ROpen, &s.RCanc, true) }

// Place: the runner the task is given to is written on the task's record,
// before it is asked. A record that says running and names no runner is a
// task nobody has yet.
func (s *Firing) Place() bool {
	if !s.Rec || s.At == Gate || s.Out != Created || s.Runner || s.Susp || s.Cancelled {
		return false
	}
	s.Runner = true
	return true
}

// PlaceRefused: no runner will take the task. Its record is ended failed with
// the reason: left created it had no step, and no runner to cancel it on.
func (s *Firing) PlaceRefused() bool {
	if !s.Rec || s.At == Gate || s.Out != Created || s.Runner || s.Susp || s.Cancelled {
		return false
	}
	s.Out = EndedBad
	return true
}

// Ask: the runner the record names is asked to work the task, or the ask is
// asked to be put. It changes no record and is repeatable: a runner that has
// the task is attached to. That the task or ask is in hand is written by the
// runner or the ask system (Taken), not by the engine.
func (s *Firing) Ask() bool {
	if !s.Rec || !open(s.Out) || s.Susp || s.Cancelled {
		return false
	}
	if s.At != Gate && !s.Runner && !wrongs().NoRunnerOnRecord {
		return false
	}
	return true
}

// AskRest: Ask, of another of the gate's asks.
func (s *Firing) AskRest() bool {
	return s.Rec && s.At == Gate && s.ROpen && !s.Susp && !s.Cancelled
}

// Taken: the task's record says a runner has it, or the ask's that it is put.
// A runner takes a task it was asked to work, and is asked only once the
// record names it.
func (s *Firing) Taken() bool {
	if !s.Rec || s.Out != Created {
		return false
	}
	if s.At != Gate && !s.Runner && !wrongs().NoRunnerOnRecord {
		return false
	}
	s.Out = InHand
	return true
}

// AskAgain: asking is repeatable. A runner the record names joins what it
// has; with no runner named, a second asking may start the task elsewhere.
func (s *Firing) AskAgain() bool {
	if !s.Rec || s.At == Gate || s.Out != InHand || s.Runner || s.TwoRuns {
		return false
	}
	s.TwoRuns = true
	return true
}

// Hold: a suspension covers the record, and an ask of its gate stands. The
// system withdraws it, marked as the suspension's: it keeps its ballots and
// what is left of its clock.
func (s *Firing) Hold() bool {
	if !s.Rec || s.At != Gate || !s.Susp || s.Cancelled {
		return false
	}
	if !open(s.Out) {
		return false
	}
	s.Out = Held
	return true
}

// Repose: the suspension has lifted and the subject still matches. An ask it
// withdrew is put again; the record of it is the one that stands.
func (s *Firing) Repose() bool {
	if !s.Rec || s.At != Gate || s.Susp || s.Cancelled || !s.Matches {
		return false
	}
	if s.Out != Held {
		return false
	}
	s.Out = Created
	return true
}

// EndCancelled: under a cancelled revision, what the record waits on is
// ended cancelled by the system: an open ask is withdrawn for good, and a
// task never taken, or one that did not obey the ask to cancel within the
// time limit, has its end written. One commit for each: this is the one for
// the task, or the gate's first ask. A task that obeys is the world's
// (EndsCancel).
func (s *Firing) EndCancelled() bool {
	if !s.Rec || !s.Cancelled || !live(s.Out) {
		return false
	}
	if wrongs().SuspensionBeforeCancel && s.Susp {
		return false
	}
	s.Out = EndedCancelled
	return true
}

// EndCancelledRest: EndCancelled, of another of the gate's asks.
func (s *Firing) EndCancelledRest() bool {
	if !s.Cancelled || (wrongs().SuspensionBeforeCancel && s.Susp) {
		return false
	}
	return s.rest(&s.ROpen, &s.RCanc, false)
}
func (s *Firing) EndCancelledRestLast() bool {
	if !s.Cancelled || (wrongs().SuspensionBeforeCancel && s.Susp) {
		return false
	}
	return s.rest(&s.ROpen, &s.RCanc, true)
}

// EndCancelledRestHeld: the same of one a suspension withdrew, which is ended with the rest:
// a cancel is not held by a suspension.
func (s *Firing) EndCancelledRestHeld() bool {
	if !s.Cancelled || (wrongs().SuspensionBeforeCancel && s.Susp) || wrongs().HeldAskOutlivesRecord {
		return false
	}
	return s.rest(&s.RHeld, &s.RCanc, false)
}
func (s *Firing) EndCancelledRestHeldLast() bool {
	if !s.Cancelled || (wrongs().SuspensionBeforeCancel && s.Susp) || wrongs().HeldAskOutlivesRecord {
		return false
	}
	return s.rest(&s.RHeld, &s.RCanc, true)
}

// FinishCancel: under a cancelled revision, the record waits on nothing
// still running. One system commit drops what it carried and moves it to the
// position's onCancelled, where it has one and nothing ended some other way;
// else removes it.
func (s *Firing) FinishCancel() bool {
	if !s.Rec || !s.stopped() || open(s.Out) || s.ROpen {
		return false
	}
	if wrongs().SuspensionBeforeCancel && s.Susp {
		return false
	}
	if (s.Out == Held || s.RHeld) && !wrongs().HeldAskOutlivesRecord {
		return false // EndCancelled ends it first
	}
	s.Dangling = s.Dangling || s.outlived()
	if (s.Out == None || s.Out == ToCreate || s.Out == EndedCancelled) && s.At == Action && s.HasCanc {
		s.move(Action, true)
		return true
	}
	s.remove()
	return true
}

// Match: a commit lands at which the rule matches the subject.
func (s *Firing) Match() bool {
	if s.Behind {
		return false
	}
	s.Behind, s.Matches = true, true
	return true
}

// Unmatch: the subject stops matching while the firing is at its gate.
func (s *Firing) Unmatch() bool {
	if !s.Rec || s.At != Gate || !s.Matches {
		return false
	}
	s.Matches = false
	return true
}

func (s *Firing) EndsOK() bool {
	if s.Out != InHand || s.Susp {
		return false
	}
	s.Out = EndedOK
	return true
}

// EndsBad: it failed or was denied, or its runner was lost for good and the
// system wrote the end. (Where no runner will take it the end is the
// engine's: CreateRefused, PlaceRefused.)
func (s *Firing) EndsBad() bool {
	if !open(s.Out) {
		return false
	}
	s.Out = EndedBad
	return true
}

// EndsCancel: the task was cancelled by its id, or the ask withdrawn for
// good: it could be put to nobody.
func (s *Firing) EndsCancel() bool {
	if !open(s.Out) {
		return false
	}
	s.Out = EndedCancelled
	return true
}

func (s *Firing) OtherGivesUp() bool {
	if !s.HoldOther {
		return false
	}
	s.HoldOther = false
	return true
}

func (s *Firing) Suspend() bool { was := s.Susp; s.Susp = true; return !was }
func (s *Firing) Lift() bool    { was := s.Susp; s.Susp = false; return was }
func (s *Firing) Cancel() bool  { was := s.Cancelled; s.Cancelled = true; return !was }
func (s *Firing) Refuse() bool  { was := s.Refused; s.Refused = true; return !was }
func (s *Firing) Allow() bool   { was := s.Refused; s.Refused = false; return was }

// Unack: somebody who may write the subject removes the mark.
func (s *Firing) Unack() bool {
	if !wrongs().AckCanBeRemoved || !s.Acked {
		return false
	}
	s.Acked = false
	return true
}

// Quiet: nothing is owed and nothing is pending.
func (s Firing) Quiet() bool { return !s.Rec && !s.Behind && !s.Owed }

// Model is the design.
func Model() lp.Model[Firing] {
	return lp.Model[Firing]{
		Name: "a firing obligation, as one record",
		Init: Firing{Up: true},
		Facts: []lp.AnyFact[Firing]{Up, Behind, Matches, Rec, At, Outside, RNew, ROpen, RHeld, ROK, RBad, RCanc, Asks, HasDenied, Ungated, Runner, Holding, Pending, Acked,
			Skipped, DNow, Canc, HoldOther, Owed, Susp, Cancelled, Refused, InHook, Next, HasCanc, Spawns, Bare, W, S, K, S0, Asked, Through,
			Der, NoDer, Unallowed, Dangling, TwoRuns, Turned, Stale, Late},
		Steps: lp.Steps(Take, TakeOwed, Step, Write, Skip, Derive, Start, StartRefused, Create, CreateRefused, CreateRest, CreateRestLast,
			Place, PlaceRefused, Ask, AskRest, AskAgain, Hold, HoldRest, HoldRestLast, Repose, ReposeRest, ReposeRestLast, EndCancelled, EndCancelledRest, EndCancelledRestLast, EndCancelledRestHeld, EndCancelledRestHeldLast, FinishCancel),
		Assumes: lp.Steps(Match, Unmatch, Taken, EndsOK, EndsBad, EndsCancel, RestOK, RestOKLast, RestBad, RestBadLast, RestCancel,
			RestCancelLast, OtherGivesUp, Suspend, Lift, Cancel, Refuse, Allow, Unack, ShapeNext, ShapeCanc, ShapeSpawns, ShapeBare,
			ShapeAsks, ShapeDenied),
		Always: []lp.Statement[Firing]{
			{Name: "one holder", Holds: func(s Firing) bool { return !(s.Holding && s.HoldOther) }},
			{Name: "a hold is a standing record's, until its hook has written", Holds: func(s Firing) bool {
				return lp.Implies(s.Holding, s.Rec && (!s.InHook || s.Pending))
			}},
			{Name: "each position's writes at most once", Holds: func(s Firing) bool {
				return s.W <= 1
			}},
			{Name: "one task or ask per position", Holds: func(s Firing) bool {
				return s.S0 <= 1 && s.S <= 1
			}},
			{Name: "a task or ask belongs to a record", Holds: func(s Firing) bool {
				return lp.Implies(s.Out != None, s.Rec) && lp.Implies(s.others(), s.At == Gate && s.Out != None) &&
					lp.Implies(s.Runner, s.Out >= Created && s.At != Gate)
			}},
			{Name: "the action begins only if every ask was allowed, and none is left open", Holds: func(s Firing) bool {
				return !s.Unallowed && !s.Dangling
			}},
			{Name: "a position is started only after its derives", Holds: func(s Firing) bool { return !s.NoDer }},
			{Name: "a task is started on one runner", Holds: func(s Firing) bool { return !s.TwoRuns }},
			{Name: "pending writes and their mark belong to a record", Holds: func(s Firing) bool {
				return lp.Implies(s.Pending, s.Rec) && lp.Implies(s.Acked, s.Pending) && lp.Implies(s.Canc, s.Rec)
			}},
			{Name: "nothing is started while writes are pending", Holds: func(s Firing) bool {
				return lp.Implies(s.Pending, s.Out == None && !s.others())
			}},
			{Name: "an action is come to through the gate", Holds: func(s Firing) bool {
				return lp.Implies(s.Rec && s.At == Action && !s.Canc, s.Asked || s.Ungated)
			}},
			{Name: "a task is created after its position's writes", Holds: func(s Firing) bool {
				return s.S <= s.W+s.K && s.W+s.K <= 1
			}},
			{Name: "a match turned away stays owed until it is taken", Holds: func(s Firing) bool {
				return lp.Implies(s.Turned, s.Owed)
			}},
			{Name: "no action is begun for a subject that stopped matching", Holds: func(s Firing) bool {
				return !s.Stale
			}},
			{Name: "nothing is written or started after a cancel but onCancelled's writes", Holds: func(s Firing) bool {
				return !s.Late
			}},
			{Name: "onCancelled writes at most where the walk had got", Holds: func(s Firing) bool {
				return lp.Implies(s.Rec && s.Canc, s.Asked || s.Ungated)
			}},
		},
	}
}

// AtGate and IsCreated are what the code reads of a position and of an
// outside record where it reads less than the whole value.
func AtGate(p Pos) bool   { return p == Gate }
func HasEnded(o Out) bool { return o >= EndedOK }

func IsNone(o Out) bool           { return o == None }
func IsOpen(o Out) bool           { return o == Created || o == InHand }
func IsHeld(o Out) bool           { return o == Held }
func IsEndedOK(o Out) bool        { return o == EndedOK }
func IsEndedBad(o Out) bool       { return o == EndedBad }
func IsEndedCancelled(o Out) bool { return o == EndedCancelled }
func IsCreated(o Out) bool        { return o == Created }
func IsToCreate(o Out) bool       { return o == ToCreate }
