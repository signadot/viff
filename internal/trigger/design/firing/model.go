// Package firing is the model of docs/platform/engine.md: one firing of one rule
// about one subject, as a record in the store that the engine reconciles. A
// position's writes are made by the rule in a commit of its own, with a mark
// on the subject that they were made.
// Nothing here is built; the model is what the design says, small enough to
// search whole (model_test.go).
//
// The rule modelled has two gates that ask, both of which must be allowed;
// a sequence of two elements and an onDone hook. Each of the three writes to
// the subject, derives, and spawns a task. The elements have an onCancelled
// that writes. There is no onFailed and no onDenied.
//
// What it leaves out: there is one rule and one subject, so a take that covers
// several rules in one commit is not shown; and "the mark" stands for whatever
// the start requires, which for a patch that removes the subject is the
// subject's absence.
package firing

import "go.viff.dev/viff/internal/lp"

// Pos is where the record is.
type Pos uint8

const (
	Gate Pos = iota
	First
	Last
	Hook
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

// Key names a firing: its rule revision, its subject, and the commit it
// matched at. Where each fact stands in the store is made from these.
type Key struct {
	At, Rule string // the charter's address, and the rule's name
	N        int64  // the rule's revision
	Subject  string // the subject's address
	Matched  int64  // the commit it matched at
}

// Firing is everything the design keeps about one rule and one subject.
type Firing struct {
	Up bool // the engine is running

	Behind  bool // the cursor is behind a commit at which the rule matches
	Matches bool // the subject matches the rule as it stands

	Rec     bool // the firing obligation record stands
	At      Pos
	Out     Out
	Out2    Out  // the gate's second ask; none anywhere else
	Runner  bool // the task's record names the runner it was given to
	Holding bool // the record has the hold
	Pending bool // the record carries writes for where it is
	Acked   bool // the subject carries the mark that those writes were made
	Skipped bool // the mark says the patch could not be worked out: trouble, and nothing to derive
	DNow    bool // engine memory: it has made this position's derives since it started
	Canc    bool // where it is, is that position's onCancelled

	HoldOther bool // another firing of this rule about this subject has it
	Owed      bool // a match was turned away by a hold

	Susp      bool // a suspension covers it
	Cancelled bool // its rule revision is cancelled
	Refused   bool // the store will not take the rule's writes

	// Ghosts, of the record that stands or last stood: how often each
	// position's writes were made and its task or ask created.
	W1, W2, W3, CW uint8
	S0, S1, S2, S3 uint8
	K3             uint8 // the hook's patch was skipped: it could not be worked out
	S0b            uint8 // the gate's second ask created
	Der            bool  // this position's derives have been made
	NoDer          bool  // a position was started with its derives never made
	Unallowed      bool  // the action was begun with an ask not allowed
	Dangling       bool  // an ask was left open with no record waiting on it
	TwoRuns        bool  // one task was started on a runner twice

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
	Outside2  = lp.Store(Firings, func(s *Firing) *Out { return &s.Out2 })
	Runner    = lp.Store(Firings, func(s *Firing) *bool { return &s.Runner })
	Skipped   = lp.Store(Firings, func(s *Firing) *bool { return &s.Skipped })
	DNow      = lp.Disposable(Firings, Engine, func(s *Firing) *bool { return &s.DNow })
	S0b       = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.S0b })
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
	W1        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.W1 })
	W2        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.W2 })
	W3        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.W3 })
	CW        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.CW })
	S0        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.S0 })
	S1        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.S1 })
	S2        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.S2 })
	S3        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.S3 })
	K3        = lp.GhostFact(Firings, func(s *Firing) *uint8 { return &s.K3 })
	Turned    = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Turned })
	Stale     = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Stale })
	Late      = lp.GhostFact(Firings, func(s *Firing) *bool { return &s.Late })

	// The engine's.
	Take         = lp.NewStep(Firings, Engine, (*Firing).Take)
	TakeOwed     = lp.NewStep(Firings, Engine, (*Firing).TakeOwed)
	Step         = lp.NewStep(Firings, Engine, (*Firing).Step)
	Write        = lp.NewStep(Firings, Engine, (*Firing).Write)
	Skip         = lp.NewStep(Firings, Engine, (*Firing).Skip)
	Derive       = lp.NewStep(Firings, Engine, (*Firing).Derive)
	Create2      = lp.NewStep(Firings, Engine, (*Firing).Create2)
	Place        = lp.NewStep(Firings, Engine, (*Firing).Place)
	Ask2         = lp.NewStep(Firings, Engine, (*Firing).Ask2)
	AskAgain     = lp.NewStep(Firings, Engine, (*Firing).AskAgain)
	Repose       = lp.NewStep(Firings, Engine, (*Firing).Repose)
	Hold         = lp.NewStep(Firings, Engine, (*Firing).Hold)
	Start        = lp.NewStep(Firings, Engine, (*Firing).Start)
	StartRefused = lp.NewStep(Firings, Engine, (*Firing).StartRefused)
	Create       = lp.NewStep(Firings, Engine, (*Firing).Create)
	Ask          = lp.NewStep(Firings, Engine, (*Firing).Ask)
	EndCancelled = lp.NewStep(Firings, Engine, (*Firing).EndCancelled)
	FinishCancel = lp.NewStep(Firings, Engine, (*Firing).FinishCancel)
	EngineSteps  = []string{"Take", "TakeOwed", "Step", "Write", "Skip", "Derive", "Start", "StartRefused",
		"Create", "Create2", "Place", "Ask", "Ask2", "Hold", "Repose", "EndCancelled", "FinishCancel"}
	CancelledSteps = []string{"EndCancelled", "FinishCancel", "Write", "Derive", "Start"}

	// Everybody else's.
	Match        = lp.Assumed(Firings, (*Firing).Match)
	Unmatch      = lp.Assumed(Firings, (*Firing).Unmatch)
	EndsOK       = lp.Assumed(Firings, (*Firing).EndsOK)
	EndsBad      = lp.Assumed(Firings, (*Firing).EndsBad)
	EndsCancel   = lp.Assumed(Firings, (*Firing).EndsCancel)
	EndsOK2      = lp.Assumed(Firings, (*Firing).EndsOK2)
	EndsBad2     = lp.Assumed(Firings, (*Firing).EndsBad2)
	EndsCancel2  = lp.Assumed(Firings, (*Firing).EndsCancel2)
	OtherGivesUp = lp.Assumed(Firings, (*Firing).OtherGivesUp)
	Suspend      = lp.Assumed(Firings, (*Firing).Suspend)
	Lift         = lp.Assumed(Firings, (*Firing).Lift)
	Cancel       = lp.Assumed(Firings, (*Firing).Cancel)
	Refuse       = lp.Assumed(Firings, (*Firing).Refuse)
	Allow        = lp.Assumed(Firings, (*Firing).Allow)
	Unack        = lp.Assumed(Firings, (*Firing).Unack)
)

func bump(n *uint8) {
	if *n < 2 {
		*n++
	}
}

func (s *Firing) create() {
	s.Rec, s.At, s.Out, s.Out2, s.Holding = true, Gate, None, None, true
	s.W1, s.W2, s.W3, s.CW, s.S0, s.S1, s.S2, s.S3, s.K3, s.S0b = 0, 0, 0, 0, 0, 0, 0, 0, 0, 0
}

func (s *Firing) remove() {
	// The commit that removes a record at its gate withdraws its asks for good, those a
	// suspension withdrew among them: one left to be put again has nobody to put it, and the
	// next firing of the rule about the subject would join it, ballots and all.
	if wrong.HeldAskOutlivesRecord && (s.Out == Held || s.Out2 == Held) {
		s.Dangling = true
	}
	if s.Holding {
		s.giveUp()
	}
	s.Rec, s.At, s.Out, s.Out2, s.Runner = false, Gate, None, None, false
	s.Pending, s.Acked, s.Canc = false, false, false
	s.Skipped, s.DNow, s.Der = false, false, false
}

func (s *Firing) giveUp() {
	s.Holding = false
	if wrong.OwedDiesWithHold {
		s.Owed = false
	}
}

func open(o Out) bool { return o == Created || o == InHand }

// verdict: what the gates have come to. It is decided when every ask has
// settled or been withdrawn for good, and is yes if every one settled on
// proceed; or when the subject no longer matches, and is then no. One refusal
// does not decide it while another ask is open, and an ask a suspension
// withdrew decides nothing.
func (s *Firing) verdict() (yes, decided bool) {
	switch {
	case !s.Matches && !wrong.NoRecheckAtGate:
		return false, true
	case wrong.GateLeavesOnFirst && (s.Out == EndedOK || s.Out2 == EndedOK):
		return true, true
	}
	return s.Out == EndedOK && s.Out2 == EndedOK, s.Out >= EndedOK && s.Out2 >= EndedOK
}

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
	return s.Rec && !s.Pending && ((s.Out == None && s.Out2 == None) || s.ended())
}

// held: a suspension holds it. A record at an onCancelled, under a cancelled
// revision, is not held by one.
func (s *Firing) held() bool { return s.Susp && !(s.Cancelled && s.Canc) }

// stopped: its revision is cancelled, and it is not at an onCancelled.
func (s *Firing) stopped() bool { return s.Cancelled && !s.Canc }

func (s *Firing) move(p Pos, canc bool) {
	s.At, s.Canc, s.Out, s.Out2, s.Runner, s.Pending, s.Acked = p, canc, None, None, false, true, false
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

func (s *Firing) next() (Pos, bool) {
	switch s.At {
	case Gate:
		return First, true
	case First:
		return Last, true
	case Last:
		return Hook, true
	}
	return 0, false
}

// Step: the record is due, not suspended, its revision not cancelled. One
// system commit moves it to its next position, with that position's writes
// owed; or removes it. It leaves the gate for the action only if every ask
// was allowed and the subject still matches; the same commit withdraws the
// asks still open.
func (s *Firing) Step() bool {
	if !s.due() || s.Susp || s.Canc || (s.Cancelled && !wrong.CancelReadNotRequired) {
		return false
	}
	if s.At == Gate && (s.Out != None || s.Out2 != None) {
		yes, _ := s.verdict()
		if !yes {
			s.remove()
			return true
		}
		s.Stale = s.Stale || !s.Matches
		s.Unallowed = s.Out != EndedOK || s.Out2 != EndedOK
		s.Dangling = s.Dangling || open(s.Out) || open(s.Out2)
		s.move(First, false)
		return true
	}
	switch s.Out {
	case None: // at the gate, just taken
		if !s.Matches {
			if wrong.NoRecheckAtGate {
				s.Stale = true
				s.move(First, false)
				return true
			}
			s.remove()
			return true
		}
		s.Out, s.Out2 = ToCreate, ToCreate
	case EndedOK:
		if p, ok := s.next(); ok {
			s.move(p, false)
		} else {
			s.remove()
		}
	case EndedBad:
		s.remove()
	default: // ended cancelled: the element's onCancelled, where it has one
		if s.At == First || s.At == Last {
			s.move(s.At, true)
		} else {
			s.remove()
		}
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
	if s.Acked && !wrong.NoAcknowledgement {
		return false
	}
	if s.stopped() && !wrong.CancelReadNotRequired {
		return false
	}
	s.Late = s.Late || s.stopped()
	switch {
	case s.Canc:
		bump(&s.CW)
	case s.At == First:
		bump(&s.W1)
	case s.At == Last:
		bump(&s.W2)
	case s.At == Hook:
		bump(&s.W3)
	}
	s.Acked = true
	return true
}

// Skip: the hook's patch could not be worked out: it reads something the
// subject does not have. The rule writes the mark and the trouble, and no
// patch. One commit, as the rule, on the same conditions as Write.
func (s *Firing) Skip() bool {
	if !s.Rec || !s.Pending || s.Acked || s.Refused || s.held() || s.stopped() || s.At != Hook || s.Canc {
		return false
	}
	bump(&s.K3)
	s.Acked, s.Skipped = true, true
	return true
}

// Derive: the rule makes the derives the mark carries. They may be made
// again: an engine that has just started cannot tell that they were.
func (s *Firing) Derive() bool {
	if !s.Rec || !s.Pending || !s.Acked || s.Skipped || s.DNow || s.Refused || s.held() {
		return false
	}
	if s.stopped() && !wrong.CancelReadNotRequired {
		return false
	}
	s.Late = s.Late || s.stopped()
	s.Der, s.DNow = true, true
	return true
}

func (s *Firing) startable() bool {
	return s.Rec && s.Pending && s.Acked && (s.DNow || s.Skipped || wrong.StartWithoutDerives) && !s.held() && !s.stopped()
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
	s.NoDer = s.NoDer || (!s.Der && !s.Skipped)
	s.Pending, s.Acked, s.Skipped, s.DNow, s.Der = false, false, false, false, false
	if s.Canc {
		s.remove()
		return true
	}
	s.Out = ToCreate
	if s.At == Hook {
		s.giveUp()
	}
	return true
}

// StartRefused: the position's task is refused (no runner offers it). The
// writes stand, and the record moves as if the position had ended failed;
// the rule modelled has no onFailed, so it is removed.
func (s *Firing) StartRefused() bool {
	if !s.startable() || s.Canc {
		return false
	}
	s.remove()
	return true
}

// Create: the task's or the ask's own record is made, by its id, if it does
// not stand.
func (s *Firing) Create() bool {
	if !s.Rec || s.Out != ToCreate || s.Susp || s.Cancelled {
		return false
	}
	switch s.At {
	case Gate:
		bump(&s.S0)
	case First:
		bump(&s.S1)
	case Last:
		bump(&s.S2)
	case Hook:
		bump(&s.S3)
	}
	s.Out = Created
	return true
}

// Create2: the gate's second ask is made.
func (s *Firing) Create2() bool {
	if !s.Rec || s.Out2 != ToCreate || s.Susp || s.Cancelled {
		return false
	}
	bump(&s.S0b)
	s.Out2 = Created
	return true
}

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

// Ask: the runner the record names is asked to work the task, or the ask is
// put.
func (s *Firing) Ask() bool {
	if !s.Rec || s.Out != Created || s.Susp || s.Cancelled {
		return false
	}
	if s.At != Gate && !s.Runner && !wrong.NoRunnerOnRecord {
		return false
	}
	s.Out = InHand
	return true
}

func (s *Firing) Ask2() bool {
	if !s.Rec || s.Out2 != Created || s.Susp || s.Cancelled {
		return false
	}
	s.Out2 = InHand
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
	switch {
	case open(s.Out):
		s.Out = Held
	case open(s.Out2):
		s.Out2 = Held
	default:
		return false
	}
	return true
}

// Repose: the suspension has lifted and the subject still matches. An ask it
// withdrew is put again; the record of it is the one that stands.
func (s *Firing) Repose() bool {
	if !s.Rec || s.At != Gate || s.Susp || s.Cancelled || !s.Matches {
		return false
	}
	switch {
	case s.Out == Held:
		s.Out = Created
	case s.Out2 == Held:
		s.Out2 = Created
	default:
		return false
	}
	return true
}

// EndCancelled: under a cancelled revision, what the record waits on is
// ended cancelled: it obeyed the ask to cancel, or the time limit passed and
// the system wrote the end.
func (s *Firing) EndCancelled() bool {
	// An ask a suspension withdrew is ended with the rest: a cancel is not held by one.
	live := func(o Out) bool { return open(o) || (o == Held && !wrong.HeldAskOutlivesRecord) }
	if !s.Rec || !s.Cancelled || (!live(s.Out) && !live(s.Out2)) {
		return false
	}
	if wrong.SuspensionBeforeCancel && s.Susp {
		return false
	}
	if live(s.Out) {
		s.Out = EndedCancelled
	}
	if live(s.Out2) {
		s.Out2 = EndedCancelled
	}
	return true
}

// FinishCancel: under a cancelled revision, the record waits on nothing
// still running. One system commit drops what it carried and moves it to the
// position's onCancelled, where it has one and nothing ended some other way;
// else removes it.
func (s *Firing) FinishCancel() bool {
	if !s.Rec || !s.stopped() || open(s.Out) || open(s.Out2) {
		return false
	}
	if (s.Out == Held || s.Out2 == Held) && !wrong.HeldAskOutlivesRecord {
		return false // EndCancelled ends it first
	}
	if wrong.SuspensionBeforeCancel && s.Susp {
		return false
	}
	if (s.Out == None || s.Out == ToCreate || s.Out == EndedCancelled) && (s.At == First || s.At == Last) {
		s.move(s.At, true)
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
// system wrote the end; or its record was made and no runner would take it,
// and its end was written with the reason.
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

func (s *Firing) EndsOK2() bool {
	if s.Out2 != InHand || s.Susp {
		return false
	}
	s.Out2 = EndedOK
	return true
}

func (s *Firing) EndsBad2() bool {
	if s.Out2 != InHand {
		return false
	}
	s.Out2 = EndedBad
	return true
}

func (s *Firing) EndsCancel2() bool {
	if !open(s.Out2) {
		return false
	}
	s.Out2 = EndedCancelled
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
	if !wrong.AckCanBeRemoved || !s.Acked {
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
		Facts: []lp.AnyFact[Firing]{Up, Behind, Matches, Rec, At, Outside, Outside2, Runner, Holding, Pending, Acked,
			Skipped, DNow, Canc, HoldOther, Owed, Susp, Cancelled, Refused, W1, W2, W3, CW, S0, S0b, S1, S2, S3, K3,
			Der, NoDer, Unallowed, Dangling, TwoRuns, Turned, Stale, Late},
		Steps: lp.Steps(Take, TakeOwed, Step, Write, Skip, Derive, Start, StartRefused, Create, Create2, Place, Ask, Ask2,
			AskAgain, Hold, Repose, EndCancelled, FinishCancel),
		Assumes: lp.Steps(Match, Unmatch, EndsOK, EndsBad, EndsCancel, EndsOK2, EndsBad2, EndsCancel2, OtherGivesUp,
			Suspend, Lift, Cancel, Refuse, Allow, Unack),
		Always: []lp.Statement[Firing]{
			{Name: "one holder", Holds: func(s Firing) bool { return !(s.Holding && s.HoldOther) }},
			{Name: "a hold is a standing record's, until its hook has written", Holds: func(s Firing) bool {
				return lp.Implies(s.Holding, s.Rec && (s.At != Hook || s.Pending))
			}},
			{Name: "each position's writes at most once", Holds: func(s Firing) bool {
				return s.W1 <= 1 && s.W2 <= 1 && s.W3 <= 1 && s.CW <= 1
			}},
			{Name: "one task or ask per position", Holds: func(s Firing) bool {
				return s.S0 <= 1 && s.S0b <= 1 && s.S1 <= 1 && s.S2 <= 1 && s.S3 <= 1
			}},
			{Name: "a task or ask belongs to a record", Holds: func(s Firing) bool {
				return lp.Implies(s.Out != None || s.Out2 != None, s.Rec) && lp.Implies(s.Out2 != None, s.At == Gate) &&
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
				return lp.Implies(s.Pending, s.Out == None && s.Out2 == None)
			}},
			{Name: "the walk is in order", Holds: func(s Firing) bool {
				return lp.Implies(s.W2 > 0, s.W1 > 0) && lp.Implies(s.W3+s.K3 > 0, s.W2 > 0) &&
					lp.Implies(s.W1 > 0, s.S0 > 0)
			}},
			{Name: "a task is created after its position's writes", Holds: func(s Firing) bool {
				return s.S1 <= s.W1 && s.S2 <= s.W2 && s.S3 <= s.W3+s.K3 && s.W3+s.K3 <= 1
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
				return lp.Implies(s.CW > 0, s.S0 > 0 && s.W3 == 0)
			}},
		},
	}
}

// AtGate and IsCreated are what the code reads of a position and of an
// outside record where it reads less than the whole value.
func AtGate(p Pos) bool     { return p == Gate }
func IsCreated(o Out) bool  { return o == Created }
func IsToCreate(o Out) bool { return o == ToCreate }
