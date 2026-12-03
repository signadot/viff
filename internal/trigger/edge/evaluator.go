package edge

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/trouble"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
)

// A CONDITION may read another entity, and this is what makes that mean something.
//
// `!get-path` and `!list-paths` already reach an entity the firing is not about — but only from
// an ACTION, which is where a value gets copied. A condition could NAME another entity (`when`
// and `on` are matches over the whole viff instance) and could not compare against one: a match tests a
// field against a literal or an operator, so "this field differs from that entity's field" was
// unsayable. The predicate that wants it is not exotic. It is the ordinary shape of one thing
// being stale with respect to another:
//
//	condition:
//	  subject:
//	    system: merge
//	    kind:   proposal
//	    value: !let
//	      let: [{tip: !get-path {at: "git.viff.head", path: sha}}]
//	      in:  {state: open, base: !not .[tip]}
//
// — every open proposal cut from a commit that is no longer the tip of main, which is exactly
// "which of these branches are stale" with no git, no ancestry walk and no task
// (git-issue 8wt1ta8r).
//
// `!let` is tony's, `!get-path` is viff's, and neither is new. What is new is that the read is
// answered before the predicate is matched, so the binding holds a value from the store rather
// than a constant somebody had to know when they wrote the rule.
//
// TWO THINGS ARE DIFFERENT HERE FROM A READ IN AN ACTION, and both follow from a condition being
// a question rather than a consequence:
//
//   - IT JOINS THE READ SET. An action's read copies and does not track (see path.go): the value
//     is taken at the firing and nothing re-runs when it changes. A condition's read decides
//     WHETHER the rule fires and over WHAT, so a change to it changes the answer — and `touches`
//     skips a commit on the argument that a trigger whose reads did not change would reach the
//     same verdict. That argument is only true if this counts as a read. See Trigger.reads.
//   - IT CANNOT NAME `subject`. In an action the subject is settled and its fields are the useful
//     thing to address by; in a condition the subject is what is being SELECTED, so there is no
//     one entity to be about yet. Refused by name below rather than resolving to nothing.
func conditionMatch(m match.Match, snap entity.Snapshot) (match.Match, error) {
	pred := m.Predicate()
	if pred == nil {
		return m, nil
	}
	specs, err := refs.ReadTargets(pred)
	if err != nil {
		return nil, err
	}
	if len(specs) == 0 {
		return m, nil // the ordinary case: no read, no snapshot, nothing to do
	}
	// The reads alone are answered. The predicate's own strings are a pattern's: a `!let`'s
	// `.[name]` is tony's to bind when the match runs, and evaluating it here, against an
	// environment that binds nothing, would refuse every one of them.
	expanded := pred.DeepCopy()
	if err := refs.AnswerReads(expanded, ConditionEnv(), readerAt(snap)); err != nil {
		return nil, err
	}
	out := make(match.Match, len(m))
	for k, v := range m {
		out[k] = v
	}
	out[match.KeyValue] = expanded
	return out, nil
}

// readerAt binds a snapshot into the reader the expander calls.
func readerAt(snap entity.Snapshot) refs.ReadFn {
	return func(node *ir.Node, env launch.Binding) (entity.Payload, error) {
		return refs.ResolveReadAt(node, env, snap)
	}
}

// conditionEnv is what a condition's read may name in its address: nothing. It binds no
// `subject`, so `.[subject.ref]` in a condition fails as no such name — see
// checkConditionReads, which says why in the rule's own terms at install.
func ConditionEnv() launch.Binding { return launch.Binding{} }

// evaluator is the condition's half of a firing: given a rule and a commit, the subjects the
// rule's condition names there, once per (rule, commit). It holds the commits each rule was
// evaluated at (seen); of the engine it is given how a rule reads the store and which
// suspensions hold a rule whole.
type Evaluator struct {
	Store    entity.Store
	Troubles *trouble.Log
	Trace    func(format string, a ...any)

	// seen is the commits each rule has been evaluated at, which makes one verdict per
	// (rule, commit). See firstSight.
	mu   sync.Mutex
	seen map[string]*sight

	Reader      func(rule string) entity.Store // the store as the rule reads it
	HoldingRule func(rule string) []string     // the suspensions holding the rule whole
}

// forgetFrom has a rule evaluated again at rev and after, and highest is the latest commit it
// was evaluated at, 0 for none.
func (ev *Evaluator) ForgetFrom(rule string, rev int64) {
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if s := ev.seen[rule]; s != nil {
		s.forgetFrom(rev)
	}
}

func (ev *Evaluator) Highest(rule string) int64 {
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if s := ev.seen[rule]; s != nil {
		return s.high
	}
	return 0
}

// Look is one rule's condition, asked of the store as the rule reads it. It keeps nothing: the
// same question of the same commit has the same answer, whoever asks and when.
type Look struct {
	Rule rules.Trigger
	// Book is the name the rule's bookkeeping stands under on a subject, @sys.charter.<Book>:
	// a commit that changed nothing else the rule reads does not wake it.
	Book string
	// Store is the store as the rule reads it: what its owner may not read is not there.
	Store entity.Store
}

// At is the subjects the rule's condition names at a commit: where its `on` rose there (it
// holds at the commit and did not at the one before), its `when` holds there, those its subject
// selects in the state at the commit. Every one of them, not only those the commit changed.
//
// whole says the commit is to be read as a change to everything the rule reads: the commit that
// made the rule stand. Otherwise a commit that changed only the rule's own bookkeeping names
// nobody. Whether the commit touches what the rule reads at all is the caller's to ask first
// (rules.Trigger.Touches); At does not.
//
// An error is a commit that could not be read. It is not an answer of nobody.
func (l Look) At(c entity.Commit, whole bool) ([]entity.Ref, error) {
	t := l.Rule
	// Scoped to what this rule reads. This bounds what crosses the wire and does NOT make the
	// read cheaper: a read costs the log replay to that commit whatever path it names (see
	// LogdStore.AsOf). The cost of evaluating per commit is the read itself.
	reads := t.Reads()
	// AS THE RULE'S OWNER: the snapshot holds what the owner may read and nothing else, so a
	// condition over what they may not read does not hold, and a subject they may not read is
	// not selected.
	store := l.Store
	now, err := store.AsOf(c.Rev, match.Paths(reads)...)
	if err != nil {
		return nil, err
	}
	if !whole && onlyOwnBookkeeping(t, l.Book, c, store, match.Paths(reads), now) {
		return nil, nil // it changed only the rule's own bookkeeping: not a cause
	}
	if t.Condition.On != nil {
		if ok, _ := t.Condition.On.Eval(now); !ok {
			return nil, nil // the cause does not hold here, so there is no edge to have risen
		}
		// C-1 rather than "the value I last saw": logd revisions are monotonic but sparse, so
		// this is the state as of the commit before C whether or not C-1 is itself a commit.
		// Deriving the edge from the store instead of from engine memory is what makes a
		// replayed commit (a catch-up, a restart) reach the same verdict as the live one.
		before, err := store.AsOf(c.Rev-1, match.Paths(reads)...)
		if err != nil {
			return nil, fmt.Errorf("reading the commit before it, rev %d: %w", c.Rev-1, err)
		}
		if ok, _ := t.Condition.On.Eval(before); ok {
			return nil, nil // it already held: a level, not an edge
		}
	}

	if t.Condition.When != nil {
		if ok, _ := t.Condition.When.Eval(now); !ok {
			return nil, nil // the condition does not hold at this commit
		}
	}
	// A condition that reads another entity is answered HERE, from the same snapshot the rest
	// of the condition was evaluated against, so the selection and the guard are decisions about
	// one world. Ordinary conditions carry no read and this costs a nil check. See condread.go.
	subject, err := conditionMatch(t.Condition.Subject, now)
	if err != nil {
		return nil, fmt.Errorf("reading what its condition reads: %w", err)
	}
	return subject.Select(now), nil
}

func (ev *Evaluator) Rises(t rules.Trigger, c entity.Commit) []entity.Ref {
	if c.Rev <= 0 {
		return nil // a synthesized commit with no revision cannot be asked "and as of when?"
	}
	// A RULE SUSPENDED WHOLE is skipped BEFORE firstSight records the commit, so the replay a
	// lift opens at the head is admitted whether or not the lift wrote a commit. Placed after,
	// the skip would burn the revision, and a re-arm whose seed lands at that same head — a
	// scope's rules armed before its table loaded, a rule installed during a restore — would be
	// refused and never evaluate its backlog. A suspension of some subjects is asked per subject below.
	if held := ev.HoldingRule(t.Name); len(held) > 0 {
		ev.Trace("%s: suspended (%s); not evaluated at rev %d", t.Name, strings.Join(held, ", "), c.Rev)
		return nil
	}
	// One verdict per (trigger, commit). A trigger reading several subtrees is delivered the
	// same commit once per subtree it watches, and the rule is a function of the commit — so
	// without this it would reach the same verdict twice and fire twice for it.
	first, late := ev.FirstSight(t.Name, c.Rev)
	if !first {
		return nil
	}
	subjects, err := Look{Rule: t, Book: t.Name, Store: ev.Reader(t.Name)}.At(c, false)
	if err != nil {
		// NOT EVALUATED, AND NOT LOOKED AT AGAIN: the commit is marked seen above. It is
		// kept on the rule so that its author, and whoever counts how often the store does
		// not answer, can see a commit went by.
		ev.Troubles.Unread(t.Name, c.Rev, err)
		return nil
	}
	if len(subjects) == 0 {
		// SAID, NOT SKIPPED. "Selected nothing" is the ordinary answer at most commits and is
		// also what a rule that never fires looks like from outside, and the two were
		// indistinguishable: the trace showed a firing and every failure PAST selection, and
		// went quiet exactly where a charter author's question is. Debug-level, so it costs a
		// level check when nobody is listening.
		ev.Trace("%s selected nothing at rev %d (subject %s)", t.Name, c.Rev,
			match.SubjectAddr(t.Condition.Subject))
		return nil
	}
	if late {
		// A LATE COMMIT IS ANSWERED AS OF NOW. It arrived after a newer one this rule was
		// evaluated at, on another of its watches, so its snapshot is older than what the rule
		// has already acted on: a latch written since stands in the store and not in it. Each
		// subject it selects fires only if the rule still selects it, which is the check
		// endFlight makes of a change deferred behind a firing, and for the same reason.
		subjects = slices.DeleteFunc(subjects, func(subj entity.Ref) bool { return !ev.SelectsNow(t, subj) })
		if len(subjects) == 0 {
			ev.Trace("%s: late commit %d selects nothing now", t.Name, c.Rev)
			return nil
		}
	}
	ev.Trace("fire %s at rev %d (%d subject(s))", t.Name, c.Rev, len(subjects))
	// The commit stands in for the change an older firing carried: it names WHERE this
	// happened, which is what a gate's reason and a trace read. There is no cause entity to
	// hand on — that is the point of the rule — so the action's references read the subject.
	//
	// The commit is also what the cycle throttle reads, per subject — see fireSubjects.
	return subjects
}

// firstSight reports whether this is the first time the trigger has been evaluated at rev, and
// records it. A trigger reading several subtrees is delivered one commit once per subtree it
// watches; the rule is a function of the commit, so the second delivery would reach the same
// verdict and fire again for it.
//
// late says rev is below a commit the trigger has already been evaluated at. That is not a
// replay. Each subtree a rule reads is its own watch, and the watches do not order their
// deliveries against each other, so a commit to what the condition reads can arrive after the
// rule's own write to its subject. That write, landing during the firing that made it, is
// dropped (claimOrDefer); the earlier commit is then the only news the rule will get. The
// caller answers a late commit against the store as it is now (see evaluate).
//
// What is remembered is bounded: the revisions within sightWindow of the newest. A delivery
// older than that is taken for a replay.
func (ev *Evaluator) FirstSight(name string, rev int64) (first, late bool) {
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if ev.seen == nil {
		ev.seen = map[string]*sight{}
	}
	s := ev.seen[name]
	if s == nil {
		s = &sight{at: map[int64]bool{}}
		ev.seen[name] = s
	}
	if s.at[rev] || rev <= s.high-sightWindow {
		return false, false
	}
	s.at[rev] = true
	if rev < s.high {
		return true, true
	}
	s.high = rev
	for r := range s.at {
		if r <= s.high-sightWindow {
			delete(s.at, r)
		}
	}
	return true, false
}

// sightWindow is how far below the newest commit a trigger has been evaluated at it still tells
// a late commit from a replay. Revisions are the store's, and sparse, so it is a span of the
// log rather than a count of commits: wide enough for any delivery one watch can trail another
// by, and the memory it costs is the commits a rule was evaluated at within it.
const sightWindow = 4096

// sight is the commits one trigger has been evaluated at: the newest, and those within
// sightWindow of it.
type sight struct {
	high int64
	at   map[int64]bool
}

// forgetFrom unremembers every commit at or after rev, so a replay of them is evaluated again.
func (s *sight) forgetFrom(rev int64) {
	for r := range s.at {
		if r >= rev {
			delete(s.at, r)
		}
	}
	if s.high >= rev {
		s.high = rev - 1
	}
}

// stillSelects reports whether a trigger's subject predicate still picks this entity out of the
// viff as it stands — the same question the dispatcher asks per commit, asked once at startup
// against the current revision.
//
// It answers TRUE when it cannot tell (an unreadable store, a predicate whose read fails).
// Leaving a question standing costs a stale docket entry; settling one wrongly takes a live
// question away from the people it is in front of, and this is not the code that should be
// deciding that on a guess.
//
// It asks about the SUBJECT alone, not the cause: a rule fired by an `on` edge may still select
// its subject and never see that edge again. So a question this keeps is not a promise that
// the rule will re-fire — only that nothing about the subject says it cannot.
func (ev *Evaluator) StillSelects(t rules.Trigger, subj entity.Ref) bool {
	// HEAD, not Rev, and this is the one call that makes a resume expensive. Rev SYNCS — it
	// opens a watch on the root and is seeded with a read — and this runs once per question, so
	// a viff instance coming back with a docket would pay that per question: the session budget, so a
	// timeout rather than work.
	//
	// Head is the session's known commit (libctl's mark, raised by every answer that carries
	// one), so it costs nothing and is the store's head rather than the last CHANGED commit —
	// which is what "as of now" means here. It can lag an idle store by a heartbeat; a resume
	// is not that, and this function already errs toward keeping a question when it cannot tell.
	now, err := ev.Reader(t.Name).AsOf(ev.Store.Head(), match.Paths(t.Reads())...)
	if err != nil {
		return true
	}
	m, err := conditionMatch(t.Condition.Subject, now)
	if err != nil {
		return true
	}
	for _, r := range m.Select(now) {
		if r == subj {
			return true
		}
	}
	return false
}

// selectsNow is stillSelects for a firing about to happen: whether the rule's `when` holds and its
// subject picks this entity out of the viff instance as it stands. It answers FALSE when it cannot tell,
// where stillSelects answers true: here the cost of a wrong yes is an action applied, and the
// next commit that touches what the rule reads asks again.
func (ev *Evaluator) SelectsNow(t rules.Trigger, subj entity.Ref) bool {
	ok, err := Look{Rule: t, Book: t.Name, Store: ev.Reader(t.Name)}.Selects(ev.Store.Head(), subj)
	return ok && err == nil
}

// Selects reports whether the rule's `when` holds and its subject selects this entity, in the
// state at rev. It does not ask about `on`: that is an edge, and a subject does not stop being
// selected because the edge that named it has passed.
func (l Look) Selects(rev int64, subj entity.Ref) (bool, error) {
	t := l.Rule
	now, err := l.Store.AsOf(rev, match.Paths(t.Reads())...)
	if err != nil {
		return false, err
	}
	if t.Condition.When != nil {
		if ok, _ := t.Condition.When.Eval(now); !ok {
			return false, nil
		}
	}
	m, err := conditionMatch(t.Condition.Subject, now)
	if err != nil {
		return false, err
	}
	return slices.Contains(m.Select(now), subj), nil
}
