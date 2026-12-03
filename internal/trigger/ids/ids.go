package ids

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/signadot/tony-format/go-tony/ir/kpath"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/task"
)

// askingName is the id of the nth asking of base, the first being base itself.
func AskingName(base string, n int) string {
	if n <= 1 {
		return base
	}
	return base + "-" + strconv.Itoa(n)
}

// askingOrdinal is which asking of base the id name is, and whether it is one at all.
func AskingOrdinal(base, name string) (int, bool) {
	if name == base {
		return 1, true
	}
	rest, ok := strings.CutPrefix(name, base+"-")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 2 || AskingName(base, n) != name {
		return 0, false
	}
	return n, true
}

// chainID renders a chain for a task id: `review.seq[2]` → `review.seq.2`.
func ChainID(canonical string) string {
	r := strings.NewReplacer("[", ".", "]", "")
	return r.Replace(canonical)
}

// chainKPath is chainID's inverse: `review.seq.2` → `review.seq[2]`. A numeric segment is an
// INDEX only where the schema says an index belongs — directly after `seq` — so a field that
// happens to be named `2` elsewhere stays a field, and the round trip is exact.
func ChainKPath(id string) string {
	segs := strings.Split(id, ".")
	var b strings.Builder
	for i, s := range segs {
		if i > 0 && segs[i-1] == SeqField {
			if _, err := strconv.Atoi(s); err == nil {
				fmt.Fprintf(&b, "[%s]", s)
				continue
			}
		}
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(s)
	}
	return b.String()
}

// seqChain extends a carrier's chain with an element index.
func SeqChain(carrier string, i int) string {
	return fmt.Sprintf("%s.%s[%d]", carrier, SeqField, i)
}

// seqIndexOf reads a chain that addresses a sequence ELEMENT, returning the carrier's chain
// and the index. ok is false for any other chain — a hook, a root, or a chain whose last
// segments are not `seq[n]`.
func SeqIndexOf(chain string) (carrier string, idx int, ok bool) {
	kp, err := kpath.Parse(chain)
	if err != nil {
		return "", 0, false
	}
	last := kp.LastSegment()
	if last == nil || last.Index == nil {
		return "", 0, false
	}
	parent := kp.Parent()
	if parent == nil {
		return "", 0, false
	}
	// The segment BEFORE the index must be the seq field: `review.seq[2]`, never a bare
	// `review[2]`, which the grammar has no way to produce but a hand-built chain could.
	pl := parent.LastSegment()
	if pl == nil || pl.Field == nil || *pl.Field != SeqField {
		return "", 0, false
	}
	// The carrier is the action HOLDING the seq — everything above the `seq` field itself.
	gp := parent.Parent()
	if gp == nil {
		return "", 0, false
	}
	return gp.String(), *last.Index, true
}

// chainUnder reports whether target lies at or below prefix, comparing SEGMENTS rather than
// characters — so `review.seq` does not match a trigger named `review.sequel` (which cannot
// exist today, since a trigger name may not contain a dot, but the check should not depend on
// that being true forever).
func chainUnder(prefix, target string) bool {
	p, err := kpath.Parse(prefix)
	if err != nil {
		return false
	}
	t, err := kpath.Parse(target)
	if err != nil {
		return false
	}
	return p.MatchesPrefix(t)
}

// OwnerOf is the owner prefix an id carries, the Owner of the engine whose rule minted it. It
// ends at the last AtSep ahead of the id's ChainSep, since neither stands in a chain.
func OwnerOf(id string) string {
	head, _, _ := strings.Cut(id, ChainSep)
	return head[:strings.LastIndex(head, AtSep)+1]
}

// OwnerAt is the Owner of the engine of the charter package at an address in baseline.
func OwnerAt(at match.Subtree) string {
	var path []string
	if at.Confined() {
		path = at.Path()
	}
	return Owner("", path)
}

// ownerOf is the prefix naming the engine an id is minted in: the scope's token and ScopeSep,
// then the charter address's token and AtSep, each only when there is one.
func Owner(scope string, at []string) string {
	var b strings.Builder
	if scope != "" {
		b.WriteString(ownerToken([]string{scope}))
		b.WriteString(ScopeSep)
	}
	if len(at) > 0 {
		b.WriteString(ownerToken(at))
		b.WriteString(AtSep)
	}
	return b.String()
}

// ownerToken is entity.SegToken with ':' and '@' rewritten too, since both bound an id's parts
// here; the hash over the original segments keeps a rewrite from merging two names.
func ownerToken(segs []string) string {
	safe := make([]string, len(segs))
	lossy := false
	for i, sg := range segs {
		safe[i] = strings.Map(func(r rune) rune {
			if r == ':' || r == '@' {
				return '_'
			}
			return r
		}, entity.SafeSeg(sg))
		if safe[i] != sg || strings.Contains(sg, ".") {
			lossy = true
		}
	}
	out := strings.Join(safe, ".")
	if lossy {
		out += entity.HashSep + entity.SegHash(segs)
	}
	return out
}

// spawnID makes a legible, collision-resistant, URL- and shell-safe task id from a
// CHAIN (the kpath of the spawning action inside its trigger — "review", "review.onDone",
// "review.onDone.onFailed") and the whole address the firing is about. It routes through
// /tasks/{id} (one path segment), so it must not contain path-breaking characters, and it gets
// pasted back onto a command line, so it must not contain shell globs either.
//
// It keys off the whole address (not just the last segment, so demo.pr.1 and other.pr.1 differ),
// and it leads with the engine that minted it (ownerOf).
func SpawnID(owner, chain string, ref entity.Ref) string {
	return owner + chain + ChainSep + entity.SegToken(ref.Segs())
}

// deriveSegs is where the entity a firing derives STANDS, under the target the rule names: the
// chain as ONE segment, then the address it is about. A function of (rule, subject) and nothing
// else, which is what makes a re-fire idempotent and what retires "two triggers, one field" for
// everything derived — rule names are unique across the charter and the segments are injective
// in the subject, so no two rules and no two subjects can address the same derived entity.
//
// AN ADDRESS RATHER THAN AN ID, which is the difference from spawnID beside it. A task id must
// be one URL path segment, so it is the same vector FLATTENED — sanitised per segment, joined,
// hashed where that is lossy. A derived entity is an ENTITY: it can simply be deeper. So it
// keeps the subject's segments exactly as they are, which means the address of a derivation
// carries what it is about faithfully, where the flattened id could only carry a lossy trace of
// it (the reason the engine also writes `@sys.meta.derivedFrom`).
//
// THE CHAIN IS EXACTLY ONE SEGMENT, and that is what keeps the composition injective: the
// boundary between the rule and the subject is a POSITION rather than a character, so nothing
// has to be spent as punctuation. validTriggerName already guarantees a name is a single bare
// field; a hook chain (`review.onDone`) holds a dot and is one segment that gets quoted when it
// is rendered, which is the ordinary treatment of a name holding a delimiter.
func DeriveSegs(chain string, ref entity.Ref) []string {
	return append([]string{chain}, ref.Segs()...)
}

// chainOf splits a spawn id back into its chain and the (safeSeg'd) subject it is about.
// Not the inverse of spawnID — safeSeg is lossy and the hash is not a ref — but the chain
// half IS exact, which is what reads a task's position in its trigger's action tree.
func ChainOf(id string) (chain string, rest string, ok bool) {
	chain, rest, ok = strings.Cut(id, ChainSep)
	if i := strings.LastIndex(chain, AtSep); i >= 0 { // the engine that minted it, not the chain
		chain = chain[i+len(AtSep):]
	}
	return chain, rest, ok
}

// gateID makes the id of a trigger gate's question, deterministically from the trigger, the
// gate, and WHAT THE FIRING IS ABOUT — never from a counter.
//
// A counter made every firing a new question, which was invisible while a firing needed a
// fresh edge on the trigger's own subtree to happen at all. It stops being invisible the
// moment a trigger is re-evaluated rather than re-edged: the same decision, about the same
// subjects, lands on the docket again and again, and an approver answers a queue of identical
// questions. Derived from the subjects instead, a re-firing while the question stands open poses
// the id already standing there and JOINS it (task.Registry.Resolve) — one entry, one decision,
// delivered to every firing waiting on it. Once it is answered it is settled, and a firing after
// that asks a new question under an id derived from this one (askingID).
//
// It HASHES the subject list rather than spelling it: the id crosses a URL path and a command
// line (see spawnID and safeSeg), and a broadcast's subject list is unbounded. Subjects arrive
// sorted (Match.Select), so the same firing always hashes the same.
//
// Over SEGMENTS rather than renderings, for segToken's reason: a rendering is a spelling, and an
// id that tracks the spelling changes when the spelling does. The subjects are flattened into
// one vector with a NUL between each segment AND between each subject, so nothing about where
// one address ends is lost to the hash.
func GateID(owner, trigger, gate string, subjects []entity.Ref) string {
	// No capacity hint: how many segments a subject has is the subject's, not a number this
	// package knows, and a hint computed from a wrong arity is worse than letting append size it.
	var segs []string
	for _, s := range subjects {
		segs = append(segs, s.Segs()...)
		segs = append(segs, "") // an empty segment bounds one subject from the next: none can be one
	}
	// Dotted, like every other address-shaped name: it is not parsed back as one, but a
	// question id that reads as an address in a spelling nothing else uses is a second grammar
	// growing where nobody meant to plant one.
	return fmt.Sprintf("%s%s.trigger.%s.%s%s%s", owner, entity.ViffRoot,
		entity.SafeSeg(trigger), entity.SafeSeg(gate), task.GateSep, entity.SegHash(segs))
}

// ChainRule is the rule a chain belongs to: the chain's first segment. A rule's name holds no
// dot (validTriggerName), so the first one bounds it. One reading, for whoever asks which rule
// a firing is of: who it acts as (Principal), what it may write (reservedWrite), its trouble, and
// the daemon's hold on a task's rule.
func ChainRule(chain string) string {
	rule, _, _ := strings.Cut(ChainID(chain), ".")
	return rule
}

// seqField is the action field whose elements a chain indexes. Named once because both
// renderings and the schema walk have to agree on it.
const SeqField = "seq"

// ChainSep bounds a task id's CHAIN from its SUBJECT: `review.onDone@demo.pr.1` is
// "the onDone hook of trigger review, about demo.pr.1". It is '@' because the chain is a
// kpath and so is the address, so the boundary needs a character neither grammar spends —
// and because '@' survives a URL path segment and a shell word intact.
//
// A chain cannot contain '@' (validTriggerName rejects it, and every descent appends a
// Go field name), so the FIRST '@' is always the boundary, whatever the address carries.
const ChainSep = "@"

// AtSep and ScopeSep bound WHICH ENGINE minted an id from the chain it was minted for, in every
// id a firing mints — its task, its gate question. A rule is (scope,
// charter address, name), and names are unique only within an engine, while every engine of a
// viff shares one runtime and one question registry: without the two, baseline's `review` and
// a package's `review` about one subject would spawn under one task id and wait on one question.
//
//	review.onDone@demo.pr.1                 baseline's rule
//	viff-dev.drift:claim@git.viff.head    a package's, at its address
//	me::review@demo.pr.1                    scope me's
//
// Each is absent when empty, so baseline's ids read as they always have. Neither character can
// stand in a chain (validTriggerName refuses ':' and a descent appends a Go field name), and the
// scope and the address are rendered as tokens with none of ':', '@' or '~' (ownerToken), so the
// first "::" bounds the scope, the next ':' the address, and the first '@' the chain: the
// composition is injective, and the spellings `viff flow --charter` reads share it.
const (
	AtSep    = ":"
	ScopeSep = "::"
)
