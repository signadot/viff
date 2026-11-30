package trigger

// A stratum is one level of the charter's declared ordering. Rules live in one; a rule's
// SUBJECT must fall inside its stratum's pattern, and an action's DERIVE must fall inside some
// strictly higher stratum's. Those two constraints are the whole of the level discipline, and
// both are answered at install without reading the store.
//
// The ordering is declared rather than inferred. Inferring it would mean building a graph over
// triggers — decidable for a literal patch, best-effort through a template — and best-effort is
// the wrong shape for a guarantee: an edge a template hid is an edge the check silently does not
// have. Declared, a cross-level write is ruled out by construction, so there is nothing for a
// template to hide. See docs/strata.md.
//
// WHAT THIS IS NOT. It is not a convergence guarantee and cannot be made into one: recursion
// INSIDE a stratum is exactly what a level ordering permits, which is stratified Datalog's
// bargain. A cycle among a stratum's own rules is caught at runtime by the causal-depth throttle
// (causal.go), as it was before strata existed.
//
// The durable shape follows the charter's: one entity per stratum, trigger:strata:<name>, for
// the reasons one-entity-per-rule already turns on (charter.go). The NAME addresses and the
// LEVEL orders — a rule says `stratum: sdlc`, which reads as what it means where `10` does not
// — and because the level is then an ordinary field rather than an address, two strata sharing
// one has to be refused explicitly. It is refused: the number is the whole ordering, and a
// charter that gives it twice has not said which comes first.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	tony "github.com/signadot/tony-format/go-tony"
	"github.com/signadot/tony-format/go-tony/gomap"
	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
)

// Stratum is one level of the ordering: what it owns, and where it sits.
//
// The codec is hand-written for the reason tonycodec.go gives for Match's: `match` accepts one
// pattern bare or a union as a list, and a generator that has to be told a field takes two
// shapes is being told to write the codec anyway.
//
//tony:schemagen=viff-stratum,notag,codec=custom
type Stratum struct {
	Name  string        `tony:"field=name"`
	Level int           `tony:"field=level"`
	Match []match.Match `tony:"field=match"`
}

// ToTonyIR writes the stratum as `{name, level, match}`.
func (s *Stratum) ToTonyIR(opts ...gomap.MapOption) (*ir.Node, error) {
	if s == nil {
		return ir.Null(), nil
	}
	m, err := match.Matches(s.Match).ToTonyIR(opts...)
	if err != nil {
		return nil, fmt.Errorf("stratum %q: %w", s.Name, err)
	}
	return ir.FromMap(map[string]*ir.Node{
		"name":  ir.FromString(s.Name),
		"level": ir.FromInt(int64(s.Level)),
		"match": m,
	}), nil
}

// FromTonyIR reads it back.
func (s *Stratum) FromTonyIR(node *ir.Node, opts ...gomap.UnmapOption) error {
	node = ir.Uncomment(node)
	if node == nil || node.Type == ir.NullType {
		return nil
	}
	if node.Type != ir.ObjectType {
		return fmt.Errorf("stratum: want an object of {name, level, match}, got %v", node.Type)
	}
	for i, field := range node.Fields {
		val := ir.Uncomment(node.Values[i])
		switch field.String {
		case "name":
			if val.Type != ir.StringType {
				return fmt.Errorf("stratum: %q must be a string, got %v", "name", val.Type)
			}
			s.Name = val.String
		case "level":
			// An INTEGER, not any number: 1.5 between two levels is a plausible thing to try
			// and would order fine, but the level is also what a person reads as the charter's
			// spine, and "level 1.5" is a renumbering nobody did on purpose.
			if val.Type != ir.NumberType || val.Int64 == nil {
				return fmt.Errorf("stratum %q: %q must be an integer, got %v", s.Name, "level", val.Type)
			}
			s.Level = int(*val.Int64)
		case "match":
			if err := (*match.Matches)(&s.Match).FromTonyIR(node.Values[i], opts...); err != nil {
				return fmt.Errorf("stratum %q: %w", s.Name, err)
			}
		default:
			// Named rather than ignored. A stratum has three fields and a misspelling of any
			// of them is silent otherwise — `levle: 10` would install at level 0, which is a
			// different ordering that nothing would report.
			return fmt.Errorf("stratum: unknown field %q (want name, level, match)", field.String)
		}
	}
	return nil
}

// validate reports whether the stratum is installable on its own terms. What it does not check
// is anything about the OTHER strata — a duplicate level, an overlap — because those are
// properties of the set and belong to addStratum.
func (s Stratum) validate() error {
	if err := validTriggerName(s.Name); err != nil {
		return fmt.Errorf("stratum name: %w", err)
	}
	if s.Level < 0 {
		return fmt.Errorf("stratum %q has level %d: a level orders, and a negative one buys "+
			"nothing an insertion above zero does not", s.Name, s.Level)
	}
	if len(s.Match) == 0 {
		return fmt.Errorf("stratum %q has no match: a stratum's pattern says both what subjects "+
			"it owns and what derivations it accepts from below, so a stratum without one owns "+
			"nothing and accepts nothing", s.Name)
	}
	for i, m := range s.Match {
		if err := m.Validate(); err != nil {
			return fmt.Errorf("stratum %q match[%d]: %w", s.Name, i, err)
		}
		// A stratum owns ADDRESSES, not states: what a node looks like changes as rules fire, so a
		// level that depended on it would not be a level.
		if m.HasPredicate() {
			return fmt.Errorf("stratum %q match[%d] carries a payload predicate: a stratum owns "+
				"ADDRESSES, not states. What a node looks like changes as rules fire, so a "+
				"level that depended on it would not be a level", s.Name, i)
		}
		if len(m.SegNodes()) == 0 {
			return fmt.Errorf("stratum %q match[%d] names no path: a stratum owns the addresses under "+
				"a place, and one naming none would own the whole tree", s.Name, i)
		}
	}
	// Within one stratum, two patterns that overlap are harmless (a union is a union), so
	// nothing is checked here beyond each pattern standing on its own.
	return nil
}

// Strata returns the installed strata, ordered by level. A copy, so a caller cannot mutate the
// engine's ordering by holding the slice.
func (e *Engine) Strata() []Stratum {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	out := append([]Stratum(nil), e.strata...)
	sort.Slice(out, func(i, j int) bool { return out[i].Level < out[j].Level })
	return out
}

// ErrNoStratum marks a removal naming one that is not installed — told apart from a removal
// REFUSED because rules still name it, which is a different answer to a different question.
var ErrNoStratum = errors.New("no such stratum")

// Stratum returns one installed stratum by name.
func (e *Engine) Stratum(name string) (Stratum, bool) { return e.stratum(name) }

// stratum looks one up by name.
func (e *Engine) stratum(name string) (Stratum, bool) {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	return e.stratumLocked(name)
}

// stratumLocked is stratum with trigMu HELD.
func (e *Engine) stratumLocked(name string) (Stratum, bool) {
	for _, s := range e.strata {
		if s.Name == name {
			return s, true
		}
	}
	return Stratum{}, false
}

// AddStratum installs a stratum — durably, as its trigger:strata:<name> entity — refusing a
// name in use. InstallStratum replaces.
func (e *Engine) AddStratum(s Stratum) error {
	if _, stands := e.stratum(s.Name); stands {
		return fmt.Errorf("stratum %q already exists (remove it first)", s.Name)
	}
	return e.InstallStratumAs(context.Background(), "", s)
}

// InstallStratum is AddStratum for a CHARTER FILE: a level already installed EXACTLY as declared
// is a no-op, and one that DIFFERS is REPLACED — the same answer InstallTrigger gives a rule,
// because the file is what the operator means and re-applying an edited one is the ordinary way
// to change a charter.
//
// The rules in a stratum were checked against it when they installed (checkLevels), so moving
// it under them would leave a charter whose ordering nobody has verified. The check is RE-RUN
// rather than the change refused: every rule standing in this charter faces the level
// discipline again against the new ordering, and one that no longer fits refuses the CHANGE,
// naming itself. Nothing is left standing unchecked, and nothing has to be taken down to get
// it. It is RecheckReads one axis over, which is what an operator NARROWING a `reads:`
// declaration already gets.
func (e *Engine) InstallStratum(s Stratum) error {
	return e.InstallStratumAs(context.Background(), "", s)
}

// InstallStratumAs is InstallStratum on behalf of a principal, the way InstallTriggerAs is,
// answered once the engine's follow has the level's record (reached), bounded by ctx.
//
// A LEVEL IS APPLIED TO THE ORDERING BEFORE IT IS WRITTEN, where a rule is written and then
// placed from its record (follow.go): the checks a level faces are over the ordering it joins
// — the set's properties, and every rule's fit under the edited level — and are made in
// memory, with the record written last so that a level the engine would not accept is not
// one the records say. The follow finds the record saying what the ordering already does.
func (e *Engine) InstallStratumAs(ctx context.Context, as string, s Stratum) error {
	if e.isClosing() {
		return ErrClosing
	}
	old, ok := e.stratum(s.Name)
	if !ok {
		return e.addStratumTaking(ctx, s, as, true)
	}
	if old.Level == s.Level && matchesText(old.Match) == matchesText(s.Match) {
		return nil // the same level, declared again: the file has been applied twice
	}
	// Asked before anything moves, for the reason InstallTriggerAs asks: the swap writes the
	// standing record through the engine's own store.
	if err := e.MayRemoveStratum(as, s.Name); err != nil {
		return err
	}
	return e.replaceStratum(ctx, old, s, as)
}

// MayRemoveStratum is MayRemoveTrigger for a level.
func (e *Engine) MayRemoveStratum(principal, name string) error {
	if principal == "" || entity.IsSystem(principal) {
		return nil
	}
	if _, ok := e.stratum(name); !ok {
		return nil
	}
	return entity.Check(e.store, principal, entity.OwnerLevel, charter.StratumRef(e.confine.Stamp(), name), "removing it")
}

// RemoveStratumAs is RemoveStratum on behalf of a principal, refused where they may not.
func (e *Engine) RemoveStratumAs(ctx context.Context, principal, name string) error {
	if err := e.MayRemoveStratum(principal, name); err != nil {
		return err
	}
	return e.removeStratumAt(ctx, name)
}

// replaceStratum swaps an installed level for an edited one, and puts the old one back if the
// rules standing in this charter do not survive the change.
//
// The order is addStratumTaking's, for its reasons: the set-properties first (against the other
// strata — the level being replaced is not its own neighbour), then the swap in memory, then the
// re-check, and the durable record LAST, so a level the engine would not accept is not one the
// records say.
//
// The re-check runs OFF trigMu, so a firing in flight can see the edited level before the check
// that puts it back has finished. checkLevels takes the lock itself and holding it across them
// would deadlock, and the window is the one an install already has between appending a level and
// promoting the rules held for it — install-time, and bounded by a syntactic check.
func (e *Engine) replaceStratum(ctx context.Context, old, s Stratum, as string) error {
	if err := s.validate(); err != nil {
		return err
	}
	e.trigMu.Lock()
	if err := e.checkStrataSetLocked(s, s.Name); err != nil {
		e.trigMu.Unlock()
		return err
	}
	e.swapStratumLocked(s)
	e.trigMu.Unlock()
	if err := e.recheckLevels(); err != nil {
		e.swapStratum(old)
		return fmt.Errorf("stratum %q cannot become level %d %s (it is level %d %s): %w",
			s.Name, s.Level, matchesText(s.Match), old.Level, matchesText(old.Match), err)
	}
	// WRITTEN OVER. The spec is stored raw, so the write replaces it whole — a match that lost a
	// dimension does not keep it — and nothing is deleted first: a delete would take the
	// level's owner record with it, and the grants on it, and hand the level to whoever edited
	// it. A write that does not land leaves the old record standing, so there is nothing to put
	// back in the store.
	rev, err := e.persistStratum(s, as, true)
	if err != nil {
		e.swapStratum(old)
		return err
	}
	return e.reached(ctx, rev)
}

// RestoreStratum puts a level back as it stood — the undo of a replacement, for a transaction
// that is backing out. The engine's own act, asked of nobody, and it CLAIMS NOTHING: put back
// as an install by nobody would be, the level would be taken for the system, and its installer
// refused the next time they edited it.
func (e *Engine) RestoreStratum(ctx context.Context, old Stratum) error {
	if _, ok := e.stratum(old.Name); !ok {
		return e.addStratumTaking(ctx, old, "", false)
	}
	e.swapStratum(old)
	rev, err := e.persistStratum(old, "", false)
	if err != nil {
		return err
	}
	return e.reached(ctx, rev)
}

// recheckLevels asks the level discipline of every rule already installed, which is what an
// operator EDITING a level needs — exactly as RecheckReads is what one narrowing an `reads:`
// needs. A rule that fitted the ordering that stands and does not fit the edited one must refuse
// the CHANGE rather than be quietly left at a level nothing checked it against.
//
// A rule that comes back DORMANT is not a failure: that is checkLevels saying the rule names a
// stratum which is not installed, and the one being replaced keeps its name, so no installed rule
// can lose the level it declared here.
func (e *Engine) recheckLevels() error {
	for _, t := range e.Triggers() {
		if _, err := e.checkLevels(t); err != nil {
			return fmt.Errorf("rule %q no longer fits: %w — it is installed, so change the level to "+
				"keep it, or remove the rule first", t.Name, err)
		}
	}
	return nil
}

// checkStrataSetLocked asks the two properties that are about the ORDERING s is joining rather
// than about s itself: a name already taken, a level already held, and an overlap. Called with
// trigMu HELD, so the check and the append or swap that follows it are one step.
//
// `replacing` names the stratum s stands in for, and is skipped: an edited level is not its own
// neighbour, so comparing it with what it replaces would report every edit as a duplicate level.
// Empty for a fresh install, where a name already there is the refusal.
func (e *Engine) checkStrataSetLocked(s Stratum, replacing string) error {
	for _, x := range e.strata {
		if replacing != "" && x.Name == replacing {
			continue
		}
		if x.Name == s.Name {
			return fmt.Errorf("stratum %q already exists (remove it first)", s.Name)
		}
		// The level is the ordering, and two strata holding one have not said which comes
		// first. Refused rather than resolved: neither answer is the author's, and "strictly
		// higher" stops being a question with one answer the moment it is ambiguous.
		if x.Level == s.Level {
			return fmt.Errorf("stratum %q wants level %d, which %q already holds: the level IS "+
				"the ordering, so two strata at one level do not say which comes first. Give it "+
				"its own (the gaps are there to be used)", s.Name, s.Level, x.Name)
		}
		// Without disjointness the ordering is vacuous: an entity landing in the intersection
		// of two strata is both above and at, and a derive into it has two answers.
		if match.Matches(x.Match).Overlaps(s.Match) {
			return fmt.Errorf("stratum %q overlaps %q: an entity matching both would be at two "+
				"levels at once, and \"strictly higher\" would have two answers for it. Strata "+
				"must be pairwise disjoint", s.Name, x.Name)
		}
	}
	return nil
}

// swapStratum puts s in place of the installed stratum of the same name.
func (e *Engine) swapStratum(s Stratum) {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	e.swapStratumLocked(s)
}

// swapStratumLocked is swapStratum for a caller already holding trigMu.
func (e *Engine) swapStratumLocked(s Stratum) {
	for i := range e.strata {
		if e.strata[i].Name == s.Name {
			e.strata[i] = s
			return
		}
	}
}

// addStratum puts a stratum into the ordering, with nothing written: for the check's engine
// (Check), and for an install before it writes. The two set-properties live here rather than in
// validate because neither is a property of the stratum being installed: both are about the
// ordering it is joining.
func (e *Engine) addStratum(s Stratum) error {
	if err := s.validate(); err != nil {
		return err
	}
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	if err := e.checkStrataSetLocked(s, ""); err != nil {
		return err
	}
	e.strata = append(e.strata, s)
	return nil
}

// addStratumTaking installs a stratum durably, saying whether a system install claims the
// record, and answers once the follow has it.
func (e *Engine) addStratumTaking(ctx context.Context, s Stratum, as string, take bool) error {
	if err := e.addStratum(s); err != nil {
		return err
	}
	rev, err := e.persistStratum(s, as, take)
	if err != nil {
		e.removeStratum(s.Name)
		return err
	}
	// A rule installed before its stratum was held rather than refused; this is what it was
	// waiting for.
	e.promote(s.Name)
	return e.reached(ctx, rev)
}

// RemoveStratum removes a stratum by name. It is REFUSED while any installed rule names it.
//
// Not symmetry with anything — a rule can be removed freely — but because the alternative is
// silent: those rules passed check #1 against a pattern that would no longer exist, and nothing
// re-runs a check when its subject disappears. They would go on firing, unstratified, having
// been told they were ordered. That is a guarantee withdrawn without saying so, which is worse
// than an error the operator can answer by removing the rules first.
func (e *Engine) RemoveStratum(name string) error {
	return e.removeStratumAt(context.Background(), name)
}

// removeStratumAt is the removal, asked of nobody: the record is deleted, and the ordering
// follows — here, since the level's checks are over the ordering in memory, and through the
// follow, which finds it gone already.
func (e *Engine) removeStratumAt(ctx context.Context, name string) error {
	e.trigMu.Lock()
	var users []string
	for _, t := range e.triggers {
		if t.Stratum == name {
			users = append(users, t.Name)
			continue
		}
		// A RULE THAT DERIVES INTO IT IS A USER TOO, and counting only the rules that LIVE in a
		// stratum let the other kind through: `ledger` owns `viff-dev.drift.finding`, no rule
		// declares `stratum: ledger`, and removing it left `comment-drift` deriving into a level
		// that no longer existed. That is precisely the state install refuses ("derive into X
		// matches no stratum: every derived entity has to belong to a level"), reached through
		// the back door — and this refusal's own sentence, "installed and unchecked", is what
		// it becomes.
		for _, d := range t.Action.AllDerives() {
			if at := e.stratumForLocked(d.Match()); at != nil && at.Name == name {
				users = append(users, t.Name)
				break
			}
		}
	}
	found := false
	for _, s := range e.strata {
		if s.Name == name {
			found = true
			break
		}
	}
	e.trigMu.Unlock()
	if !found {
		return fmt.Errorf("%w: %q", ErrNoStratum, name)
	}
	if len(users) > 0 {
		// PATHS, not names: a path is where to look, and a name is only something to search
		// for — the same rule name can stand in several packages.
		sort.Strings(users)
		var shown []string
		for i, u := range users {
			if i == 3 {
				shown = append(shown, "…")
				break
			}
			shown = append(shown, e.RuleRef(u).String())
		}
		return fmt.Errorf("stratum %q at %s still holds %d rule(s) (%s): removing it would leave "+
			"them installed and unchecked — every subject that passed its pattern would be "+
			"answering to nothing. Remove the rules first, or move them",
			name, charter.StratumRef(e.confine.Stamp(), name), len(users), strings.Join(shown, ", "))
	}
	ref := charter.StratumRef(e.confine.Stamp(), name)
	_, rev, err := e.store.Write(entity.Write{At: ref.At()})
	if err != nil {
		return fmt.Errorf("%w: stratum %q: deleting %s: %w", ErrCharter, name, ref, err)
	}
	e.removeStratum(name)
	return e.reached(ctx, rev)
}

// removeStratum drops it from the in-memory ordering.
func (e *Engine) removeStratum(name string) {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	out := e.strata[:0]
	for _, s := range e.strata {
		if s.Name != name {
			out = append(out, s)
		}
	}
	e.strata = out
}

// nameTaken reports a name already in use, by an installed rule or a held one. Called with
// trigMu HELD, so the check and the append that follows it are one step: two concurrent installs
// of a name must not both find it free.
func (e *Engine) nameTaken(name string) error {
	for _, existing := range e.triggers {
		if existing.Name == name {
			return fmt.Errorf("trigger %q already exists (remove it first)", name)
		}
	}
	for _, h := range e.pending {
		if h.Name == name {
			return fmt.Errorf("trigger %q is already pending, %s (remove it first)", name, h.cause)
		}
	}
	return nil
}

// promote asks the reconciler for a pass: a rule held for this stratum is armed by it, now that
// the stratum is here (reconcile.go).
func (e *Engine) promote(string) { e.kick() }

// persistStratum writes s into the viff instance as its stratum entity. Raw for the same reason a rule
// is raw: a match is full of operator tags, and an unescaped write has the store execute them
// rather than store them (see charter.go's charter.SpecField).
func (e *Engine) persistStratum(s Stratum, as string, take bool) (int64, error) {
	doc, err := s.ToTonyIR()
	if err != nil {
		return 0, fmt.Errorf("stratum %q: encoding it: %w", s.Name, err)
	}
	ref := charter.StratumRef(e.confine.Stamp(), s.Name)
	_, rev, err := e.store.Write(entity.Write{
		At:        ref.At(),
		Value:     e.record(doc),
		Principal: as,
	})
	if err != nil {
		return 0, fmt.Errorf("%w: stratum %q: writing %s: %w", ErrCharter, s.Name, ref, err)
	}
	if !take {
		return rev, nil
	}
	return rev, e.takeForTheSystem(ref, as)
}

// stratumOf decodes one stratum record. A name disagreeing with the address is refused for the
// reason ruleOf gives: the name is what a rule references and the address is what a removal
// deletes, so the two diverging leaves a stratum nothing can get rid of.
func stratumOf(rec charter.Record) (Stratum, error) {
	if rec.Spec == nil {
		return Stratum{}, fmt.Errorf("stratum %s: no %s field", rec.Ref, charter.SpecField)
	}
	var s Stratum
	if err := s.FromTonyIR(rec.Spec); err != nil {
		return Stratum{}, fmt.Errorf("stratum %s: %w", rec.Ref, err)
	}
	if s.Name != rec.Name { // the tail: a package's records carry its address
		return Stratum{}, fmt.Errorf("stratum %s: it names itself %q; a stratum is addressed by "+
			"its name, so it would install as one and be removed as another", rec.Ref, s.Name)
	}
	return s, nil
}

// checkLevels is the level discipline at install: check #1 over the rule's subject, and check #2
// over every derive in its action tree.
//
// It returns (installed, error). Not installed and no error is the DORMANT case — the rule names
// a stratum that is not here yet — which is held rather than refused so that the order of two
// independent installs does not matter. That is the property one-entity-per-rule exists to
// protect, and refusing here would spend it.
func (e *Engine) checkLevels(t Trigger) (bool, error) {
	if t.Stratum == "" {
		// The implicit stratum: no pattern, so check #1 is vacuous, which is exactly today's
		// semantics for a charter that declares no strata.
		//
		// A derive from here is REFUSED, though, and this is the one place the implicit stratum
		// is not simply permissive. Check #2 wants a STRICTLY HIGHER stratum and an unstratified
		// rule has no level, so the question has no answer rather than a lenient one. Reading it
		// leniently would hand back the unchecked cross-entity write in the first release that
		// has the feature — and a derive is the whole reason the ordering exists.
		if d := t.Action.AllDerives(); len(d) > 0 {
			return false, fmt.Errorf("action derives into %s but the rule declares no `stratum:`: "+
				"a derive must land STRICTLY ABOVE the rule that writes it, and a rule outside "+
				"the ordering has no level to be above. Put the rule in a stratum", d[0].Addr())
		}
		return true, nil
	}
	st, ok := e.stratum(t.Stratum)
	if !ok {
		return false, nil // dormant: held until its stratum arrives
	}
	if !match.Matches(st.Match).Contains(t.Condition.Subject) {
		return false, fmt.Errorf("subject %s is outside stratum %q (%s): a rule acts on what it "+
			"selects, and a stratum's pattern says which subjects it owns — a rule reaching past "+
			"it is acting at a level it did not declare",
			subjectText(t.Condition.Subject), st.Name, matchesText(st.Match))
	}
	// A path read inside a DERIVE must resolve at or below this rule's own level. Derive
	// inertness rests on the levels above being unable to influence what a derive writes, and a
	// read reaching upward is precisely how they would: the thing above changes, the derive
	// writes different bytes, the level above wakes, and it goes round — across a level, which
	// is the cycle the ordering exists to exclude. At or below cannot do that, because an entity
	// there is written only by rules at that level or derived into from below it.
	//
	// A patch is unconstrained: nothing downstream depends on a patch being reproducible.
	for _, d := range t.Action.AllDerives() {
		targets, err := refs.ReadTargets(d.Payload)
		if err != nil {
			return false, err // shape; Action.validate says it better, but this path sees hooks too
		}
		for _, rt := range targets {
			at := e.stratumFor(rt.Place())
			if at == nil {
				return false, fmt.Errorf("derive into %s reads %s, which is in no stratum: a read "+
					"inside a derive has to be at or below the rule's own level, and an entity "+
					"outside the ordering has no level to compare. Put it in a stratum, or move the "+
					"read into the `patch`, where nothing constrains it", d.Addr(), rt)
			}
			if at.Level > st.Level {
				return false, fmt.Errorf("derive into %s reads %s, which is in stratum %q (level %d), "+
					"above %q (level %d): a derive may READ at or below its own level and no higher. "+
					"Reading upward is how a level above would change what this derive writes, and a "+
					"derive that writes something new every lap wakes that level again — a cycle "+
					"across a level, which is what the ordering rules out. A `patch` may read it",
					d.Addr(), rt, at.Name, at.Level, st.Name, st.Level)
			}
		}
	}
	above := e.strataAbove(st.Level)
	for _, d := range t.Action.AllDerives() {
		target := d.Match()
		var landed *Stratum
		for i := range above {
			if match.Matches(above[i].Match).Contains(target) {
				landed = &above[i]
				break
			}
		}
		if landed == nil {
			// Told apart deliberately: landing nowhere is a missing stratum, landing at or below
			// is a cycle waiting to happen, and they are different mistakes to have made.
			if at := e.stratumFor(target); at != nil {
				return false, fmt.Errorf("derive into %s lands in stratum %q (level %d), which is "+
					"not above %q (level %d): a derive must strictly increase level — that is what "+
					"makes a cascade finite, and a derive sideways or downward is a cycle the "+
					"ordering was supposed to rule out",
					d.Addr(), at.Name, at.Level, st.Name, st.Level)
			}
			return false, fmt.Errorf("derive into %s matches no stratum: every derived entity has "+
				"to belong to a level, and there is none that owns %s (declared strata: %s)",
				d.Addr(), d.Addr(), strataText(e.Strata()))
		}
	}
	return true, nil
}

// strataAbove returns the strata strictly above a level, nearest first — so a derive lands in
// the LOWEST stratum that owns it, which is the only answer disjointness leaves anyway.
func (e *Engine) strataAbove(level int) []Stratum {
	var out []Stratum
	for _, s := range e.Strata() {
		if s.Level > level {
			out = append(out, s)
		}
	}
	return out
}

// stratumFor finds the stratum owning a target, at any level — used only to say a better thing
// about a derive that landed in the wrong place.
func (e *Engine) stratumFor(target match.Match) *Stratum {
	all := e.Strata()
	return stratumIn(all, target)
}

// stratumForLocked is stratumFor for a caller already holding trigMu — Strata takes it.
func (e *Engine) stratumForLocked(target match.Match) *Stratum {
	all := append([]Stratum(nil), e.strata...)
	return stratumIn(all, target)
}

func stratumIn(all []Stratum, target match.Match) *Stratum {
	for i := range all {
		if match.Matches(all[i].Match).Contains(target) {
			return &all[i]
		}
	}
	return nil
}

// eachElements resolves a fan-out's `over` and yields the elements to derive from.
//
// `over` must name a LIST. That is narrower than it could be — a kpath can select across
// structure — and the narrowness is the point: a fan-out over something that is not a list
// would derive it as a single element whose `key` cannot resolve, and a fan-out that quietly
// derives one entity is the failure this whole construct exists to stop being possible. A
// charter that wants a nested answer flattened says so in its answer contract, where the shape is
// already declared, or in the expression: `.[data.groups | flatten()]`.
func (e *Engine) eachElements(spec *action.EachSpec, env launch.Binding) ([]entity.Payload, error) {
	over, _ := action.WholeExpr(spec.Over) // install-checked
	node, err := launch.ExpandValue(over, env)
	if err != nil {
		return nil, fmt.Errorf("!each over %s: %w", over, err)
	}
	if node.Type != ir.ArrayType {
		return nil, fmt.Errorf("!each over %s is %s, and a fan-out walks a LIST: ask for one in "+
			"the answer contract (`findings: !irtype []`) rather than deriving from a shape "+
			"nobody declared", over, node.Type)
	}
	return node.Values, nil
}

// eachEnvFor builds the environment ONE element resolves against: the subject, and `item`.
//
// The firing's own payload is deliberately not in it. Install already refuses a `value` that
// reads anything else, and this is the same rule said structurally — a derive reaches its
// subject and its element, and a reader of this function does not have to trust a check
// somewhere else to know that.
func eachEnvFor(subject map[string]any, item entity.Payload) launch.Binding {
	return launch.Binding{refs.RefSubject: subject, action.RefItem: refs.AnyOf(item)}
}

// eachSegs addresses one derived element: (rule, subject, key), one segment per part.
//
// THE KEY IS A SEGMENT, so it needs neither flattening nor a hash. Both were an ID's: the keys
// this construct invites are exactly the ones a flattening would rewrite — `source/github.Reflect`
// carries a slash, Go's own spelling of a method carries more — and two DISTINCT keys that
// flattened alike shared one entity, which is a fan-out silently losing a member, invisible
// because the ledger simply reads short. Nothing flattens now, so nothing can collide.
func eachSegs(chain string, ref entity.Ref, key string) []string {
	return append(ids.DeriveSegs(chain, ref), key)
}

// deriveFromField is where the engine records what a derived entity is about, under the reserved
// root: @sys.meta.derivedFrom = {rule, subject}.
//
// Engine-owned, on the exact precedent a spawn sets — "the subject is the engine's to set, not
// the charter's" — and for the same reason: a derivation is about exactly one subject, and which
// one is the Condition's answer, not something the charter should be trusted to interpolate.
const deriveFromField = "derivedFrom"

// deriveContent resolves what a derive writes: its expressions evaluated against `subject` alone,
// then the engine's linkage merged in.
func (e *Engine) deriveContent(payload entity.Payload, chain string, oc occasion, subj entity.Ref, projection bool) (entity.Payload, error) {
	sn, err := e.deriveSubject(oc, subj, payload)
	if err != nil {
		return nil, err
	}
	// Against an environment holding ONLY the subject, not the payload that fired the action: a
	// derive reaches its own subject and nothing else, and that is structural here rather than a
	// rule enforced only at install.
	expanded, err := refs.ExpandPatch(payload, launch.Binding{refs.RefSubject: sn}, e.readerFor(oc))
	if err != nil {
		return nil, err
	}
	return deriveLinkage(expanded, chain, subj, projection)
}

// deriveSubject is the subject a derive's content reads: the parts its expressions ask for
// (wantsOf), with `commit` cleared whatever they asked for. Install refuses subject.commit in a
// derive, and clearing it here means the expression cannot resolve either: two ends saying the
// same thing, so relaxing one alone cannot open the other. A derive that wrote something new on
// every lap would wake the level above, which wakes the rule again.
func (e *Engine) deriveSubject(oc occasion, subj entity.Ref, content entity.Payload) (map[string]any, error) {
	w := refs.WantsOf(content)
	w.Commit = false
	return e.subjectFor(oc, subj, w)
}

// eachContent resolves what ONE element derives: its `value` with `item` and the subject sn
// evaluated, then the engine's linkage. deriveContent's twin. sn is deriveSubject's for
// spec.Value, asked once per firing by the caller: it is the same for every element.
func (e *Engine) eachContent(spec *action.EachSpec, chain string, oc occasion, subj entity.Ref, sn map[string]any, item entity.Payload) (entity.Payload, error) {
	expanded, err := refs.ExpandPatch(spec.Value, eachEnvFor(sn, item), e.readerFor(oc))
	if err != nil {
		return nil, err
	}
	return deriveLinkage(expanded, chain, subj, false)
}

// eachKey resolves one element's address suffix.
//
// An empty key FAILS THE FIRING, and this is the residual's open question answered: derive the
// others and record the refusal, or refuse the lot. Refuse. A fan-out that drops a member
// produces a ledger that is quietly short, and short is the one failure a reader cannot see —
// where a refused firing is loud, is about the whole answer, and leaves the previous state
// standing to be re-derived when the answer is fixed.
func eachKey(spec *action.EachSpec, env launch.Binding, at int) (string, error) {
	which, spelling := spec.Key, "key"
	if spec.ID != nil {
		which, spelling = spec.ID, "id"
	}
	s, err := keyText(which, env)
	if err != nil {
		return "", fmt.Errorf("!each %s on element %d: %w", spelling, at, err)
	}
	return s, nil
}

// keyText resolves a key expression — a fan-out element's, or a single derive's — to the text
// that goes in the address.
//
// An EMPTY key is a failure rather than a blank segment, in both spellings and for one reason:
// an address that silently collapses to the unkeyed one is the fan-out deriving a single entity,
// or the keyed derive re-asking a question it has already had answered. Both are the failure the
// key was written to prevent, and neither is visible in what stands afterwards. A NULL key is
// an empty one, and not the segment `null`: two elements that both lack the field would
// otherwise share an entity. A composite is not a name at all.
func keyText(key entity.Payload, env launch.Binding) (string, error) {
	if lit := action.LiteralKey(key); lit != "" {
		return lit, nil // an author-named id: the same address for every subject
	}
	x, _ := action.WholeExpr(key) // install-checked
	n, err := launch.ExpandValue(x, env)
	if err != nil {
		return "", fmt.Errorf("key %s: %w", x, err)
	}
	s, ok := match.ScalarText(n)
	if !ok {
		return "", fmt.Errorf("key %s is %s, which is not a name: an address segment is the "+
			"text of a scalar", x, ir.Uncomment(n).Type)
	}
	if s == "" {
		return "", fmt.Errorf("key %s is empty: an address read from a value only tells two "+
			"of them apart while every one of them carries it", x)
	}
	return s, nil
}

// deriveLinkage merges the engine's record of what this derivation is about into the content the
// charter wrote.
//
// A PROJECTION — a derive with a literal `id`, one entity for every subject — records the rule
// and not the subject. The entity is about whichever subject fired last, and naming it would
// make every firing new bytes: `mirror.schedule.date` would commit at every hourly tick rather
// than once a day, which is the whole point of a fact standing at its own address.
func deriveLinkage(payload entity.Payload, chain string, subj entity.Ref, projection bool) (entity.Payload, error) {
	from := entity.Obj{"rule": ids.ChainKPath(chain)}
	if !projection {
		from["subject"] = subj.String()
	}
	link := entity.Obj{
		entity.ReservedRoot: entity.Obj{
			entity.MetaKey: entity.Obj{
				deriveFromField: from,
			},
		},
	}.Payload()
	out, err := tony.Patch(payload.DeepCopy(), link)
	if err != nil {
		return nil, fmt.Errorf("recording what the derivation is about: %w", err)
	}
	return out, nil
}

// subjectText / matchesText / strataText render for error messages only.
func subjectText(m match.Match) string {
	if s, ok := m.Address(); ok {
		return s
	}
	// A PATH renders as the address it is, never as the Go map holding it.
	if segs := m.Segs(); len(segs) > 0 {
		out := strings.Join(segs, ".")
		if p := m.Predicate(); p != nil {
			out += " " + matchText(map[string]any{match.KeyValue: p})
		}
		return out
	}
	return matchText(map[string]any(m))
}

func matchesText(ms []match.Match) string {
	parts := make([]string, 0, len(ms))
	for _, m := range ms {
		parts = append(parts, subjectText(m))
	}
	return fmt.Sprintf("%v", parts)
}

func strataText(all []Stratum) string {
	if len(all) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(all))
	for _, s := range all {
		parts = append(parts, fmt.Sprintf("%s=%d %s", s.Name, s.Level, matchesText(s.Match)))
	}
	return fmt.Sprintf("%v", parts)
}
