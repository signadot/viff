package edge

import (
	"fmt"
	"slices"
	"sort"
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
// selects in the state at the commit and the commit is a cause for (woken). Every one of them
// where its `on` rose there or the commit made the rule stand.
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
	if !whole && wroteOnlyBookkeeping(t, l.Book, c) {
		return nil, nil // it wrote only bookkeeping, said by the commit itself: not a cause
	}
	if !whole && t.Condition.On == nil {
		if subjects, ok, err := l.each(c); ok || err != nil {
			return subjects, err
		}
	}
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
	selected := subject.Select(now)
	if whole || t.Condition.On != nil {
		// The commit that made the rule stand, or an edge that rose: the cause is the rule's,
		// and every subject it selects is named.
		return selected, nil
	}
	return l.woken(c, selected, subject, match.Paths(reads)), nil
}

// subjectAlone reports whether what the rule selects is decided by each subject's own state and
// nothing else: no `when`, no read of another entity in its condition, and a subject that is a
// pattern of names and wildcards, of one depth. Its pattern is answered with it. Such a rule is
// asked about one subject by reading that subject.
func subjectAlone(t rules.Trigger) (entity.Pattern, bool) {
	m := t.Condition.Subject
	if t.Condition.When != nil {
		return entity.Pattern{}, false
	}
	if _, names := m.Names(); names {
		return entity.Pattern{}, false
	}
	if pred := m.Predicate(); pred != nil {
		if specs, err := refs.ReadTargets(pred); err != nil || len(specs) > 0 {
			return entity.Pattern{}, false
		}
	}
	p, err := m.Pattern()
	if err != nil || p.Depth() == 0 || len(p.Place()) == 0 {
		return entity.Pattern{}, false
	}
	for _, seg := range p.Path {
		if entity.PathIsDescend(seg) {
			return entity.Pattern{}, false
		}
	}
	return p, true
}

// selectsAlone reports whether a rule whose subject stands alone (subjectAlone) selects ref at
// rev, by reading ref there and nothing else. The state read is answered with it.
func (l Look) selectsAlone(rev int64, ref entity.Ref) (bool, entity.Snapshot, error) {
	now, err := l.Store.AsOf(rev, ref.Segs())
	if err != nil {
		return false, nil, err
	}
	return slices.Contains(l.Rule.Condition.Subject.Select(now), ref), now, nil
}

// each is At for a rule with no `on` whose subject stands alone, at a commit that says which
// subjects it changed: each of those is read, and named where the rule selects it there and
// the commit changed more of it than the rule's own bookkeeping. A subject the commit did not
// change reads what it read at the commit before, and is not asked about. So a commit that
// changes one subject of a thousand costs a read of one, where it cost a read of them all.
//
// ok is false where it cannot be asked this way, and At asks as it does for every other rule.
func (l Look) each(c entity.Commit) (subjects []entity.Ref, ok bool, err error) {
	t := l.Rule
	if c.Net() {
		return nil, false, nil
	}
	p, alone := subjectAlone(t)
	if !alone {
		return nil, false, nil
	}
	changed, ok := c.ChangedAt(p.Depth(), p.Place())
	if !ok {
		return nil, false, nil
	}
	for _, ref := range changed {
		if !p.MatchRef(ref) {
			continue
		}
		selected, now, err := l.selectsAlone(c.Rev, ref)
		if err != nil {
			return nil, true, err
		}
		if !selected || onlyOwnBookkeeping(t, l.Book, c, l.Store, [][]string{ref.Segs()}, now) {
			continue
		}
		subjects = append(subjects, ref)
	}
	sort.Slice(subjects, func(i, j int) bool { return subjects[i].String() < subjects[j].String() })
	return subjects, true, nil
}

// woken is those of the subjects selected at a commit that the commit is a cause for: the
// ones not selected at the commit before, and the ones the commit itself changed. A subject
// selected before and after that the commit did not change reads what it read before, so its
// firing would decide what the last one decided; it is not named.
//
// What a condition reads beside its subject is the same for every subject, since a condition
// cannot name its subject (conditionMatch). Where what it read is the same at the commit and
// the one before, all it does to one subject is select it or not, and that is compared here
// subject by subject. Where it differs, every subject selected is named. Where the commit before cannot be read
// or its condition answered, every subject selected is named, as before this was asked.
func (l Look) woken(c entity.Commit, selected []entity.Ref, now match.Match, at [][]string) []entity.Ref {
	if len(selected) == 0 {
		return selected
	}
	t := l.Rule
	before, err := l.Store.AsOf(c.Rev-1, at...)
	if err != nil {
		return selected
	}
	if t.Condition.When != nil {
		if ok, _ := t.Condition.When.Eval(before); !ok {
			return selected // its `when` came to hold at this commit, for every subject
		}
	}
	subject, err := conditionMatch(t.Condition.Subject, before)
	if err != nil {
		return selected
	}
	if a, b := subject.Predicate(), now.Predicate(); (a == nil) != (b == nil) || (a != nil && !a.DeepEqual(b)) {
		// What the condition reads of another entity changed at this commit. That is a
		// change to what every subject is asked, and a firing may copy it: main moves again
		// while a proposal stays stale, and the rule is to see the new tip.
		return selected
	}
	was := map[string]bool{}
	for _, ref := range subject.Select(before) {
		was[strings.Join(ref.Segs(), "\x00")] = true
	}
	var out []entity.Ref
	for _, ref := range selected {
		if !was[strings.Join(ref.Segs(), "\x00")] || c.Changed(ref) {
			out = append(out, ref)
		}
	}
	return out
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

// Selects reports whether the rule's `when` holds and its subject selects this entity, in the
// state at rev. It does not ask about `on`: that is an edge, and a subject does not stop being
// selected because the edge that named it has passed.
func (l Look) Selects(rev int64, subj entity.Ref) (bool, error) {
	t := l.Rule
	if p, alone := subjectAlone(t); alone && p.MatchRef(subj) {
		selected, _, err := l.selectsAlone(rev, subj)
		return selected, err
	}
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
