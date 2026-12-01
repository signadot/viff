package trigger

import (
	"fmt"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/writes"
	"go.viff.dev/viff/pkg/entity"
)

// A CONFINED ENGINE may only write inside one subtree of the viff.
//
// It is what makes a charter's isolation a guarantee rather than a convention. Two groups
// running rules in one viff instance are isolated when neither can write where the other reads, and
// "neither does today" is a property of the rules somebody happens to have installed — it stops
// being true the moment one is edited. A confinement is a property of the ENGINE, so it holds
// over whatever the charter says next.
//
// READS ARE NOT CONFINED, deliberately. A rule's `on`/`when` is a cause, and "react to what
// happened over there, record what it means over here" is the shape most real rules have: the
// drift charter reads `git:*` and writes `drift:*`. What isolation needs is that nobody else's
// state MOVES, and a read moves nothing.
//
// Two checks, and both are needed:
//
//   - At INSTALL, statically: a rule whose subject or derive target provably falls outside is
//     refused, so the failure lands on whoever wrote it, at the moment they wrote it, naming
//     the address. This is `Matches.contains` — the same containment `checkLevels` asks about
//     a stratum — asked of one more outer pattern.
//   - At RUN, dynamically: `patchEntity` refuses a write outside. This is the half that makes
//     it a guarantee: a derive's address can be templated (`!each` keys, the subject in a key),
//     and a static check over templates is best-effort, which stratum.go's own opening comment
//     already names as the wrong shape for a promise.
//
// IT BOUNDS DAMAGE, NOT INTERFERENCE, and that limit is filed rather than fixed: two packages
// can still feed each other through the store — A reads what B writes while B reads what A
// writes — and neither charter's author can see the loop in their own charter. Nothing catches
// it today, because the level discipline is per package and the cycle throttle bounds a chain
// within one engine. The shape of an answer is an acyclic reads graph between packages, where
// a package declares what it reads and the graph is checked at install. See git-issue
// dpz3jxzdh12ksb6mg5n0; it needs two packages deliberately arranged to feed each other, which is
// not what anybody hits on the way in.
//
// What it does NOT confine is a spawn. A rule's task acts in the world under its `grant`, and
// store confinement is not world confinement: the task's autonomy is the dial that
// is. Nor does it confine what the ENGINE writes about its own running (a task's mirror, a
// motion, a posed question): those are viff's, they land in viff's half of the tree, and a
// charter cannot address them anyway.

// Confine narrows what this engine's charter may write to one subtree. The zero subtree is no
// confinement, which is what a baseline engine has.
//
// It is set before rules are installed and does not change afterwards: a confinement that could
// be widened later is not one, since the rules that were refused under the old one are exactly
// the ones somebody would widen it for.
func (e *Engine) Confine(at match.Subtree) { e.confine = at }

// Confinement is the subtree this engine may write in, zero when it may write anywhere.
func (e *Engine) Confinement() match.Subtree { return e.confine }

// At is the ADDRESS of the charter this engine runs — `viff-dev.merge` — and empty for
// baseline. It is the confinement said as a place rather than as a permission, and it is what
// a record has to carry for anything to know afterwards WHOSE rule wrote it.
//
// A rule's name is unique within a charter and not across them: two packages may each hold a
// `review`, which is most of what packages are for. So a name alone does not identify a rule,
// and everything that stores one — a gate question's `from.rule` — stores half an identity
// without it, which is why `from.at` sits beside it.
func (e *Engine) At() string { return e.confine.KPath() }

// checkReserved refuses, at install, a rule of anybody's but the system's that names an address
// under `mirror` to write: a subject it patches, or a derive's target.
func (e *Engine) checkReserved(t rules.Trigger, as string) error {
	if entity.PolicyOf(e.store) == nil || entity.IsSystem(e.installer(as)) {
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

func (e *Engine) checkConfined(t rules.Trigger) error {
	if !e.confine.Confined() {
		return nil
	}
	outer := match.Matches{e.confine.Match()}
	if t.WritesSubject() && !outer.Contains(t.Condition.Subject) {
		return fmt.Errorf("subject %s is outside %s: a charter installed at an address may only "+
			"write inside it, and this rule patches the subject it selects (a rule that only "+
			"READS its subject — deriving elsewhere from it — may select anywhere)",
			match.SubjectText(t.Condition.Subject), e.confine)
	}
	for _, d := range t.Action.AllDerives() {
		if !outer.Contains(d.Match()) {
			return fmt.Errorf("derive into %s is outside %s: a charter installed at an address "+
				"may only write inside it", d.Addr(), e.confine)
		}
	}
	return nil
}

// A STRATUM IS NOT CONFINED, and the charter we run is why: comment-drift's lowest level,
// `reflected`, owns `system: git` — the source slice its rules select from and never write. A
// stratum says which subjects a level OWNS for ordering purposes, and a package's rules select
// from what they read, so a stratum naming a source is the ordinary case rather than a reach.
//
// Nothing is lost by leaving it open. What a stratum governs is the DIRECTION of a derive
// (strictly higher), and where a derive may land is checked against the confinement on its own
// — so a level naming somebody else's slice cannot become a write into it.
