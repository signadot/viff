package trigger

import (
	"fmt"
	"strings"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/exprs"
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
func (e *Engine) conditionMatch(m match.Match, snap entity.Snapshot) (match.Match, error) {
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
	if err := refs.AnswerReads(expanded, conditionEnv(), readerAt(snap)); err != nil {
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
func conditionEnv() launch.Binding { return launch.Binding{} }

// conditionReads is the subtrees a condition's own reads touch, for Trigger.reads.
//
// System and kind are always literal in a path read — path.go turns the level check on that —
// so the subtree is knowable without firing anything, which is what lets a read participate in
// the skip rather than defeating it.
func conditionReads(m match.Match) []match.Subtree {
	specs, err := refs.ReadTargets(m.Predicate())
	if err != nil {
		return nil // a malformed read is refused at install; here it simply reads nothing
	}
	out := make([]match.Subtree, 0, len(specs))
	for _, s := range specs {
		out = append(out, match.SubtreeAt(s.Place().Segs()...)) // the read's place, at whatever depth
	}
	return out
}

// checkConditionReads is the install-time half: a read in a condition is checked for shape like
// any other, and refused outright if it names the subject, or a `!let` binding.
//
// The refusal is by NAME rather than by letting the expansion fail at fire time, because the two
// failures read differently to whoever wrote the rule. "no such name subject" invites them to go
// looking for a typo; this says the thing that is actually true — a condition is what chooses
// the subject, so there is not one yet to read a field from.
func checkConditionReads(m match.Match) error {
	pred := m.Predicate()
	if pred == nil {
		return nil
	}
	specs, err := refs.ReadTargets(pred)
	if err != nil {
		return err
	}
	for _, s := range specs {
		// EVERY SEGMENT OF THE ADDRESS, in whichever spelling it was written: `s.match().Segs()`
		// reads the `at:` vector and the three dimensions alike, so a read that named the
		// subject in an `at:` is refused the same way one that named it in an `id:` is. Asking
		// the three dimensions alone was the same question only while they were the only
		// spelling — an `at:` walked straight past this and failed at fire time instead.
		segs := append(s.Match().Segs(), s.Path)
		for _, seg := range segs {
			if namesSubject(seg) {
				return fmt.Errorf("a condition's read cannot name %s (%s): the subject is what "+
					"the condition selects, so the firing has none yet — address the entity "+
					"literally, or read it in the action instead", refs.RefSubject, s.Target())
			}
			// THE OLD SPELLING, which is text now: `m.proposal.$kind` would read an entity
			// named `$kind` and answer nothing. A condition's read has no reference to make
			// in either spelling (checkNoBinding), so the refusal says to address it literally.
			if ref := refs.LegacyRef(ir.FromString(seg)); ref != "" {
				return fmt.Errorf("!%s %s carries $%s, the old spelling of a reference, which is "+
					"text now: the read would name an entity called $%s and answer nothing. A "+
					"condition's read is answered before the `!let` around it is evaluated and "+
					"before there is a subject, so it has nothing to refer to: address the entity "+
					"literally", s.Kind, s.Target(), ref, ref)
			}
		}
		if err := s.CheckNoBinding(); err != nil {
			return err
		}
	}
	return nil
}

// namesSubject is whether a segment of a condition's read reads `subject`: in an expression, or
// in the old spelling, `$subject`, which is refused here with the reason that is true of both.
func namesSubject(seg string) bool {
	if strings.Contains(seg, "$"+refs.RefSubject) {
		return true
	}
	reads, err := exprs.ReadsIn(seg)
	if err != nil {
		return false
	}
	for _, r := range reads {
		if r[0] == refs.RefSubject || r[0] == exprs.Env {
			return true
		}
	}
	return false
}
