// Package vet is every check an install makes of a rule, and of a level joining a charter's
// ordering, as functions of what they are checked against: the store, the charter's address,
// what it declares it reads, its levels, and what the runners offer. It keeps nothing and
// changes nothing, so the engine that holds rules in memory and the queue that holds them as
// records ask the same questions.
package vet

import (
	"errors"
	"fmt"
	"sort"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/asking"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/internal/trigger/writes"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/task"
)

// ErrNoOffer marks an offer check's refusal of a spawn no runner offers at all, as against one
// some runner offers and none takes. Both are refused where the author is present: an install,
// and a check unless it asks otherwise. A rule placed from its record is held for a runner
// instead (Runners).
var ErrNoOffer = errors.New("no runner offers it")

// Runners is what a vet makes of a spawn no runner offers at all (ErrNoOffer).
//
// THE CALLER SAYS WHICH, so the answer depends on the call and never on when it is made: an
// install made while viff is starting is refused as one made an hour later. The hold is the
// placing's: a record was accepted, and a restore places the records' rules before the runners
// have been heard from, so a spawn no runner offers then may be one whose runner is still to
// come.
type Runners int

const (
	// RunnersChecked refuses a spawn no runner offers, as every other offer failure is refused.
	// An install's vet, and a check's unless it asks otherwise.
	RunnersChecked Runners = iota
	// RunnersToCome holds it, "waiting for a runner": the vet of a rule placed from its record
	// or tried again in a pass, and a check that asks for it.
	RunnersToCome
)

// Hold is why a rule that passes every check that can be made is not yet to be armed: a check
// that cannot be made yet, which waiting can clear.
type Hold struct {
	Kind Kind
	Why  string // the words: the stratum's name, the runner refusal, the read's error
}

// Kind is the kind of thing a held rule waits for.
type Kind int

const (
	Stratum Kind = iota // the stratum it names is not installed
	Runner              // no runner offers what its spawn asks
	Read                // a read the vetting needs did not happen
)

// Charter is what a rule is vetted against.
type Charter struct {
	Store   entity.Store    // as the vetting reads it
	Confine match.Subtree   // the charter's address; unconfined for baseline
	Reads   []match.Subtree // what the charter declares it reads beyond its address
	Strata  []strata.Stratum
	// Offer asks the runners whether one takes a launch; nil asks nobody.
	Offer func(runner.Launch) error
}

// installer is who a rule is installed as: as, or whoever the store is read as.
func (v Charter) installer(as string) string {
	if as != "" {
		return as
	}
	return entity.PrincipalOf(v.Store)
}

// sorted is the charter's levels, lowest first.
func (v Charter) sorted() []strata.Stratum {
	out := append([]strata.Stratum(nil), v.Strata...)
	sort.Slice(out, func(i, j int) bool { return out[i].Level < out[j].Level })
	return out
}

func (v Charter) stratum(name string) (strata.Stratum, bool) {
	for _, s := range v.Strata {
		if s.Name == name {
			return s, true
		}
	}
	return strata.Stratum{}, false
}

// Rule is every check an install makes of a rule, and changes nothing. A rule that fails one
// is REFUSED, with the error; one that passes them all is admitted, with no hold; and one whose
// checks cannot all be made yet is HELD, with the cause that can clear (Hold) — its
// stratum not installed, a read that did not happen, and, where runners says the runners are
// still to come, no runner offering its spawn. A refusal outranks a hold: a rule wrong in some
// way that waiting will not cure is told about THAT.
func (v Charter) Rule(t rules.Trigger, as string, runners Runners) (*Hold, error) {
	var hold *Hold
	holdFor := func(c Hold) {
		if hold == nil {
			hold = &c
		}
	}
	if err := ids.ValidName(t.Name); err != nil {
		return nil, err
	}
	// A RULE THAT COULD NEVER MATCH IS REFUSED, not installed silent. The perms mirror is the
	// system's, with no read held out on it, so a rule reading it matches nothing unless it is
	// the system's own — and the one that should read it is exactly that one: a system charter
	// watching policy change. Anybody else's is told so here rather than left to wonder.
	if entity.PolicyOf(v.Store) != nil {
		for _, st := range t.Reads() {
			if p := st.Path(); len(p) >= 2 && p[0] == entity.ViffRoot && p[1] == entity.PermsSystem {
				ok, err := entity.Holds(v.Store, as, entity.Read, entity.ViffRef(entity.PermsSystem))
				if err != nil {
					holdFor(Hold{Read, err.Error()})
				} else if !ok {
					return nil, fmt.Errorf("trigger %q reads %s, which is the perms mirror: it is the "+
						"system's and held out to nobody, so a rule of anyone else's reading it "+
						"would never match. Policy is watched by the system's own charter", t.Name,
						entity.JoinSegs(p))
				}
			}
		}
	}
	if err := v.Answerers(t); err != nil {
		if !entity.IsUnread(err) {
			return nil, err
		}
		holdFor(Hold{Read, err.Error()})
	}
	if err := t.Condition.Validate(); err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	if err := t.Action.Validate(); err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	// AGAINST WHAT THE RUNNERS OFFER, where the author is present: a spawn a runner offers and
	// none takes — a model none takes, repos on a forge none has, an environment over every
	// ceiling — is refused here, with the offers named, rather than failing at its first firing.
	// A spawn NO RUNNER OFFERS (ErrNoOffer) is refused the same, unless the caller says the
	// runner may be still to come (RunnersToCome), as the engine's placing of a record does: then
	// it is held for one (git-issue xf2pp5j0h12krh1ywxn0).
	if v.Offer != nil {
		// Every spawn is asked: a refusal of a later one outranks a hold for an earlier one.
		var refused, unoffered error
		t.Action.EachSpawnAt(t.Name, func(chain string, spec *launch.Spec) {
			if refused != nil {
				return
			}
			l, known := action.InstallLaunch(*spec)
			if !known {
				return // the doer is picked or bound at the firing, and routed then
			}
			// Held to the runner's ceilings on its environment AS WRITTEN: a `$` attribute is
			// within where some binding of it could be (runnerd.CheckOfferAsWritten), which the
			// stand-ins installLaunch writes for it, being no binding, never are. The launch is
			// held to them again, bound.
			l.Environment = spec.Environment
			switch err := v.Offer(l); {
			case err == nil:
			case errors.Is(err, ErrNoOffer) && runners == RunnersToCome:
				if unoffered == nil {
					unoffered = fmt.Errorf("trigger %q: spawn: %w", chain, err)
				}
			default:
				refused = fmt.Errorf("trigger %q: spawn: %w", chain, err)
			}
		})
		if refused != nil {
			return nil, refused
		}
		if unoffered != nil {
			holdFor(Hold{Runner, unoffered.Error()})
		}
	}
	// A RULE THAT DOES NOTHING IS REFUSED. It installed, reported "installed 1 trigger(s)",
	// rendered back with `action: {}`, and then watched its subtree for the life of the viff instance
	// without ever writing anything (git-issue b2g9hsnfh12ks5vqg9n0).
	//
	// It is the failure every refusal around it exists to prevent — a rule that looks installed
	// and is not — and a worse instance than the ones already caught, because there is no
	// half-written field to notice: the whole action is missing. A gate does not rescue it
	// either. A gate with no action poses a question whose answer nothing reads.
	if !t.Action.Does() {
		return nil, fmt.Errorf("trigger %q: the action does nothing — it has no patch, derive, spawn "+
			"or seq, so the rule watches its subtree and writes nothing whatever it sees. Give "+
			"it an action (a `patch` is one line), or remove the rule", t.Name)
	}
	if err := t.Action.NoNestedSeq(false); err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	// A CREDENTIAL SAYS WHICH GATE LET THE WORK THROUGH, so it is asked for where there is one to
	// name: the rule's own spawn, of a rule that writes a gate. A gate written `auto` counts, and
	// a rule with none does not: work that reaches another system unattended does so because its
	// charter says so, where a reviewer reads it. Refused here, where the author is present, and
	// not at the first firing, which would start a task only to fail it.
	if where := t.Action.CredentialBeneath(""); where != "" {
		return nil, fmt.Errorf("trigger %q: %s asks for a credential, and a credential goes to the "+
			"spawn a gate let through, which is the rule's own: a hook or a sequence step starts "+
			"after the answer was given. Make the promotion a rule of its own, with its own gate", t.Name, where)
	}
	if t.Action.Spawn != nil && t.Action.Spawn.Credential != nil && len(t.AllGates()) == 0 {
		return nil, fmt.Errorf("trigger %q: the spawn asks for a credential, and the rule has no "+
			"gate: a credential says which gate let the work through, so the rule writes one. "+
			"`gates: [{name: …, mode: ask}]` has somebody answer; `mode: auto` asks nobody, and the "+
			"credential says that too", t.Name)
	}
	// One spelling or the other, never both. `gates:` at the top level means
	// `gating: {gates: …}`; a rule that writes both has said which gates it has twice, and
	// picking one silently is how a charter comes to gate on something its author removed.
	if t.Gating != nil && len(t.Gating.Gates) > 0 && len(t.Gates) > 0 {
		return nil, fmt.Errorf("trigger %q: gates are written twice — at the top level and under "+
			"`gating`. They are one field read two ways; keep one of them", t.Name)
	}
	for _, g := range t.AllGates() {
		if err := g.Validate(); err != nil {
			return nil, fmt.Errorf("trigger %q: gate %q: %w", t.Name, g.Name, err)
		}
		if _, err := g.ModeOf(); err != nil {
			return nil, err
		}
	}
	// WHAT A NO MEANS, however it was written (Denied): the rule's own field, or its gate's
	// where that says the same thing, and refused where the two disagree or the gate's says
	// something the rule's cannot. It is an ordinary action and faces every check one faces —
	// including that ITS own completion hooks need a spawn. What it does not need is a spawn
	// of its own: it is not a completion hook, it is what a refusal means.
	denied, err := t.Denied()
	if err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	if denied != nil {
		if err := denied.Validate(); err != nil {
			return nil, fmt.Errorf("trigger %q: onDenied: %w", t.Name, err)
		}
	}
	// LEVEL DISCIPLINE: a subject inside its stratum's pattern, a derive inside some strictly
	// higher one's. Syntactic like the rest, and neither reads the store.
	//
	// Before the latch check for the reason that check gives for being last — a charter wrong in
	// some other way should be told about THAT — and a rule acting outside the level it declared
	// is another way, and a more specific one.
	//
	// VIFF'S OWN HALF FIRST, which no rule but the system's writes (Reserved): it is the
	// more specific answer, and a rule told only that its derive needs a level would be given
	// one and told this next.
	if err := v.Reserved(t, as); err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	// The verdict is held rather than acted on, because a rule whose stratum is not installed yet
	// is not refused (see below) and must still face every check that does not depend on the
	// ordering.
	ok, levelErr := v.Levels(t)
	if levelErr != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, levelErr)
	}
	if !ok {
		holdFor(Hold{Stratum, t.Stratum})
	}
	// The confinement, before the ordering below: a rule that may not write where it acts is
	// refused whatever its levels say, and "outside this charter's address" is the more
	// specific answer of the two.
	if err := v.Confined(t); err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	// And what it READS, against what the package declares. After the write check because the
	// two answer different questions and the write one is the sharper failure: a rule reaching
	// past its address to WRITE is a mistake, and one reaching past it to read is a dependency
	// somebody has not written down. See reads.go.
	if err := v.ReadsDeclared(t); err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	// LAST, and fatal. A charter that cannot stop spawning is refused rather than logged: it
	// is not a style question but a rule with no end state, and the operator installing it is
	// the one person positioned to fix it.
	//
	// Last so that a charter which is wrong in some other way is told about THAT. A nested
	// sequence also fails this check, and "your action re-spawns" would be a true answer to
	// the wrong question.
	if err := rules.CheckLatch(t.Condition, t.Action); err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	return hold, nil
}

// Answerers refuses a gate whose question nobody could settle, at install rather than at
// the first firing: a threshold above the number of answerers named, when every one of them
// is a single principal and so casts at most one ballot; and an answerer the grammar does not
// read (entity.Grammar), or a group or a place acting that does not stand. A person is taken
// at their word before they have ever presented themselves, since a gate is routed to somebody
// before they act, not after.
//
// The spawn's own gates are checked the same way, since a task's questions are posed under
// them; a hook's spawn beneath the action is not walked here.
func (v Charter) Answerers(t rules.Trigger) error {
	var policy task.Autonomy
	if t.Action.Spawn != nil {
		policy = t.Action.Spawn.Autonomy
	}
	for i, g := range t.AllGates() {
		if err := asking.CheckAnswerers(v.Store, g.Answerers, g.Need, nil); err != nil {
			return fmt.Errorf("trigger %q gates[%d]: %w", t.Name, i, err)
		}
	}
	if err := AutonomyAnswerers(v.Store, policy); err != nil {
		return fmt.Errorf("trigger %q spawn.%w", t.Name, err)
	}
	return nil
}

// AutonomyAnswerers checks each ask row's answerers as a gate's are checked (Answerers):
// for an autonomy a charter's spawn carries, a run started by hand, or a replacement.
func AutonomyAnswerers(store entity.Store, p task.Autonomy) error {
	for i, r := range p {
		if r.Then.Ask == nil {
			continue
		}
		if err := asking.CheckAnswerers(store, r.Then.Ask.Answerers, r.Then.Ask.Need, nil); err != nil {
			return fmt.Errorf("autonomy[%d]: %w", i, err)
		}
	}
	return nil
}

// Reserved refuses, at install, a rule of anybody's but the system's that names an address
// under `mirror` to write: a subject it patches, or a derive's target.
func (v Charter) Reserved(t rules.Trigger, as string) error {
	if entity.PolicyOf(v.Store) == nil || entity.IsSystem(v.installer(as)) {
		return nil
	}
	under := func(segs []string) bool { return len(segs) > 0 && segs[0] == entity.ViffRoot }
	if t.WritesSubject() && under(t.Condition.Subject.Segs()) {
		return fmt.Errorf("subject %s is patched by this rule: %w", match.SubjectText(t.Condition.Subject), writes.ErrReservedWrite)
	}
	for _, d := range t.Action.AllDerives() {
		if under(d.Segs()) {
			return fmt.Errorf("derive into %s: %w", d.Addr(), writes.ErrReservedWrite)
		}
	}
	return nil
}

func (v Charter) Confined(t rules.Trigger) error {
	if !v.Confine.Confined() {
		return nil
	}
	outer := match.Matches{v.Confine.Match()}
	if t.WritesSubject() && !outer.Contains(t.Condition.Subject) {
		return fmt.Errorf("subject %s is outside %s: a charter installed at an address may only "+
			"write inside it, and this rule patches the subject it selects (a rule that only "+
			"READS its subject — deriving elsewhere from it — may select anywhere)",
			match.SubjectText(t.Condition.Subject), v.Confine)
	}
	for _, d := range t.Action.AllDerives() {
		if !outer.Contains(d.Match()) {
			return fmt.Errorf("derive into %s is outside %s: a charter installed at an address "+
				"may only write inside it", d.Addr(), v.Confine)
		}
	}
	return nil
}

// readable is everything the charter may read: its own address, and what it declares it reads.
//
// Its own address is always readable and is never written down — a package reading what it
// wrote is not a dependency on anybody, and requiring it to be declared would make every
// charter carry a line that says nothing.
func (v Charter) readable() match.Matches {
	out := match.Matches{v.Confine.Match()}
	for _, im := range v.Reads {
		out = append(out, im.Match())
	}
	return out
}

// ReadsDeclared refuses a rule that reads outside what its package declares.
//
// An unconfined charter is unchecked: baseline has no address to be outside of, and a charter that
// may write anywhere has nothing a reads graph would tell anybody.
func (v Charter) ReadsDeclared(t rules.Trigger) error {
	if !v.Confine.Confined() {
		return nil
	}
	allowed := v.readable()
	for _, st := range t.OutsideReads() {
		if allowed.Contains(st.Match()) {
			continue
		}
		return fmt.Errorf("rule %q reads %s, which %s does not declare: a charter installed at an "+
			"address reads inside it and what it declares, so that the graph over packages can be "+
			"checked for a cycle. Add it: `reads: [%s]`%s",
			t.Name, st.ReadText(), v.Confine, st.Stamp(), match.ReadsHint(v.Reads))
	}
	return nil
}

// Levels is the level discipline at install: check #1 over the rule's subject, and check #2
// over every derive in its action tree.
//
// It returns (installed, error). Not installed and no error is the DORMANT case — the rule names
// a stratum that is not here yet — which is held rather than refused so that the order of two
// independent installs does not matter. That is the property one-entity-per-rule exists to
// protect, and refusing here would spend it.
func (v Charter) Levels(t rules.Trigger) (bool, error) {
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
	st, ok := v.stratum(t.Stratum)
	if !ok {
		return false, nil // dormant: held until its stratum arrives
	}
	if !match.Matches(st.Match).Contains(t.Condition.Subject) {
		return false, fmt.Errorf("subject %s is outside stratum %q (%s): a rule acts on what it "+
			"selects, and a stratum's pattern says which subjects it owns — a rule reaching past "+
			"it is acting at a level it did not declare",
			match.SubjectText(t.Condition.Subject), st.Name, MatchesText(st.Match))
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
			at := v.stratumFor(rt.Place())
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
	above := v.strataAbove(st.Level)
	for _, d := range t.Action.AllDerives() {
		target := d.Match()
		var landed *strata.Stratum
		for i := range above {
			if match.Matches(above[i].Match).Contains(target) {
				landed = &above[i]
				break
			}
		}
		if landed == nil {
			// Told apart deliberately: landing nowhere is a missing stratum, landing at or below
			// is a cycle waiting to happen, and they are different mistakes to have made.
			if at := v.stratumFor(target); at != nil {
				return false, fmt.Errorf("derive into %s lands in stratum %q (level %d), which is "+
					"not above %q (level %d): a derive must strictly increase level — that is what "+
					"makes a cascade finite, and a derive sideways or downward is a cycle the "+
					"ordering was supposed to rule out",
					d.Addr(), at.Name, at.Level, st.Name, st.Level)
			}
			return false, fmt.Errorf("derive into %s matches no stratum: every derived entity has "+
				"to belong to a level, and there is none that owns %s (declared strata: %s)",
				d.Addr(), d.Addr(), strataText(v.sorted()))
		}
	}
	return true, nil
}

// strataAbove returns the strata strictly above a level, nearest first — so a derive lands in
// the LOWEST stratum that owns it, which is the only answer disjointness leaves anyway.
func (v Charter) strataAbove(level int) []strata.Stratum {
	var out []strata.Stratum
	for _, s := range v.sorted() {
		if s.Level > level {
			out = append(out, s)
		}
	}
	return out
}

// stratumFor finds the stratum owning a target, at any level — used only to say a better thing
// about a derive that landed in the wrong place.
func (v Charter) stratumFor(target match.Match) *strata.Stratum {
	return strata.For(v.sorted(), target)
}

// MatchesText is patterns as a refusal says them.
func MatchesText(ms []match.Match) string {
	parts := make([]string, 0, len(ms))
	for _, m := range ms {
		parts = append(parts, match.SubjectText(m))
	}
	return fmt.Sprintf("%v", parts)
}

func strataText(all []strata.Stratum) string {
	if len(all) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(all))
	for _, s := range all {
		parts = append(parts, fmt.Sprintf("%s=%d %s", s.Name, s.Level, MatchesText(s.Match)))
	}
	return fmt.Sprintf("%v", parts)
}

// Joins asks the properties that are about the ORDERING s is joining rather than about s
// itself: a name already taken, a level already held, and an overlap.
//
// `replacing` names the stratum s stands in for, and is skipped: an edited level is not its own
// neighbour, so comparing it with what it replaces would report every edit as a duplicate level.
// Empty for a fresh install, where a name already there is the refusal.
func Joins(set []strata.Stratum, s strata.Stratum, replacing string) error {
	for _, x := range set {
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

// Held answers whether one charter's levels and rules would stand, changing nothing: the first
// refusal, as an install gives it, or for each rule that would be held, what it waits for.
// The rules face the levels given and not whatever stood, and each is vetted as whoever
// installs it.
func Held(store entity.Store, confine match.Subtree, reads []match.Subtree, as string, levels []strata.Stratum, rs []rules.Trigger,
	offer func(runner.Launch) error, runners Runners) (held map[string]string, err error) {
	holds, err := Holds(store, confine, reads, as, levels, rs, offer, runners)
	if err != nil {
		return nil, err
	}
	held = map[string]string{}
	for name, h := range holds {
		held[name] = h.Why
	}
	return held, nil
}

// Holds is Held, with the kind of thing each held rule waits for.
func Holds(store entity.Store, confine match.Subtree, reads []match.Subtree, as string, levels []strata.Stratum, rs []rules.Trigger,
	offer func(runner.Launch) error, runners Runners) (held map[string]Hold, err error) {
	v := Charter{Store: store, Confine: confine, Reads: reads, Offer: offer}
	for _, st := range levels {
		if err := st.Validate(); err != nil {
			return nil, fmt.Errorf("stratum %q: %w", st.Name, err)
		}
		if err := Joins(v.Strata, st, ""); err != nil {
			return nil, fmt.Errorf("stratum %q: %w", st.Name, err)
		}
		v.Strata = append(v.Strata, st)
	}
	held = map[string]Hold{}
	seen := map[string]bool{}
	for _, t := range rs {
		if seen[t.Name] {
			return nil, fmt.Errorf("the package names rule %q twice", t.Name)
		}
		seen[t.Name] = true
		hold, err := v.Rule(t, as, runners)
		if err != nil {
			return nil, err
		}
		if hold != nil {
			held[t.Name] = *hold
		}
	}
	return held, nil
}
