package match

import (
	"fmt"
	"strings"

	"go.viff.dev/viff/pkg/codec"
)

// evaluate is THE firing rule, and the only one:
//
//	at commit C, if `on` is vacuous or ¬on(C-1) ∧ on(C), and `when` holds at C,
//	fire once for every entity the subject selects at C.
//
// Three things distinguish it from the per-change dispatch it replaced, and all three come
// from the rule rather than from the implementation.
//
// It is asked ONCE PER COMMIT, not once per changed entity. `on` and `when` are predicates
// over the whole store, so "does this hold" is a question about the commit; asking it per
// entity would answer it once for each and fire that many times.
//
// It reads ONE SNAPSHOT PAIR. The guard and the selection both come from store@C, so a firing
// cannot act on a member under a condition that stopped holding between two reads; and the
// edge is C-1 against C rather than "what I saw last time", so a missed or replayed commit
// re-derives the same answer instead of depending on what this engine happened to observe.
//
// It fires per SUBJECT MEMBER. One commit can put N firings in flight, each about one entity,
// which is what makes a firing's identity — its spawn id, its gate question, its motion — a
// function of the subject.
//
// A VACUOUS `on` is the ordinary case, and it means the trigger is considered at every commit
// it reads anything of. What stops it acting forever is not the dispatcher but the charter: an
// action whose write takes its subject out of the selection fires once and then selects
// nothing, and one that writes the same value again produces no commit and so raises no next
// evaluation. Latch, or run at every commit — see the install-time lint in AddTrigger.
// subjectAddr is a subject's ADDRESS for a trace line — without the predicate, which
// subjectText appends and which is a whole charter paragraph once a rule has comments in it.
// A trace says which rule and where; the predicate is in `viff c rules <name>`.
func SubjectAddr(m Match) string {
	if s, ok := m.Address(); ok {
		return s
	}
	if segs := m.Segs(); len(segs) > 0 {
		return strings.Join(segs, ".")
	}
	return SubjectText(m)
}

// subjectText / matchesText / strataText render for error messages only.
func SubjectText(m Match) string {
	if s, ok := m.Address(); ok {
		return s
	}
	// A PATH renders as the address it is, never as the Go map holding it.
	if segs := m.Segs(); len(segs) > 0 {
		out := strings.Join(segs, ".")
		if p := m.Predicate(); p != nil {
			out += " " + matchText(map[string]any{KeyValue: p})
		}
		return out
	}
	return matchText(map[string]any(m))
}

// matchText renders a match pattern the way the charter that declared it is written, so
// the operator can compare the message against their own file rather than translate Go's
// map formatting back into tony.
func matchText(m map[string]any) string {
	b, err := codec.Marshal(m, codec.Tony)
	if err != nil {
		return fmt.Sprintf("%v", m)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}
