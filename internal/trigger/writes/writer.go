package writes

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	tony "github.com/signadot/tony-format/go-tony"
	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/internal/trigger/causal"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
)

// ruleWriter is the writes a rule's firing makes, and the refusals they meet: a write is made as
// the rule (Principal), recorded as caused by the commit that woke the firing (causal), refused
// outside what the charter may write (mayWrite), refused in viff's half unless the system's own
// rule makes it (reservedWrite), and refused about a subject a suspension holds (patchEntity).
type Writer struct {
	Store   entity.Store
	Causal  *causal.Tracker
	Confine func() match.Subtree                        // where the charter may write
	Holding func(rule string, subj entity.Ref) []string // the suspensions holding a subject
	OwnerOf func(rule string) string                    // who installed a rule
	Ctx     func() context.Context                      // ends when the engine does; nil before it starts
	Logger  *slog.Logger
	Trace   func(format string, a ...any)
}

// caused returns the store a firing writes through: one that remembers what woke it, and stamps
// the chain onto whatever it commits.
//
// It is a Store rather than an engine method because entity.Modify takes a Store — so every
// compare-and-swap write goes through the stamp without knowing it exists, which is the property
// that keeps this from being a stamp at ten call sites that an eleventh bypasses.
//
// parent is the revision of the commit that woke the firing, and 0 means the firing had no
// engine-caused cause: a person, a task completing, a mirror, a peer. Both are handled by the
// same lookup — an absent parent has depth 0, so its children stamp 1, which is exactly "an
// external write starts a fresh chain".
func (rw *Writer) Caused(chain string, parent int64) entity.Store {
	return rw.Causal.Store(rw.Store, chain, parent, rw.Principal(chain))
}

// Principal is who a firing acts as: the rule's own record, as a place acting —
// `via:mirror.trigger.rule.<name>` (`<package>:<name>` in a package). The rule and not its owner, because a firing has
// no launcher — nobody typed it — and a write carrying the installer's name would say they
// acted when they did not. The perms mirror resolves the address to whoever owns the record,
// which is how the charter acts as its owner without the write saying so.
//
// A chain is the trigger name at its root, then the hooks beneath it (review.onDone), and a
// name cannot carry a dot (validTriggerName), so the root is everything before the first one.
func (rw *Writer) Principal(chain string) string {
	return entity.Via(charter.RuleRef(rw.Confine().Stamp(), ids.ChainRule(chain)))
}

// checkConfined refuses a rule that would write outside this engine's confinement.
//
// It asks about WRITES only, and the subject is a write ONLY WHEN THE ACTION PATCHES IT. That
// distinction is the difference between a useful package and a useless one, and the charter we
// run is what says so: comment-drift's `head-moved` selects `git.viff.head` and derives into
// `drift.head` — it reads a source as its subject and writes somewhere else entirely. A rule
// like that belongs to the `drift` package, and a check that asked only "is the subject inside"
// would refuse it, leaving packages unable to react to any source — which two charters both
// reading `git:*` is the ordinary case for, not the exotic one.
//
// So: a `derive` target is always checked, since a derive writes one; the subject is checked
// when the action, one of its completion hooks, a sequence element or the rule's `onDenied`
// carries a `patch`, since that is what writes the subject.
//
// A subject that NAMES one entity is checked the same way a selecting one is — the containment
// question is about the address, and naming does not make it somebody else's to write.
// VIFF'S HALF IS WRITTEN BY THE VERBS THAT OWN IT, and a rule's action is not one of them. The
// api refuses a generic write under `mirror` for that reason (a rule is installed by `charter -a`,
// a runner by `runner add`, a question answered by `question approve`), and a firing's patch or
// derive is the same generic write arriving by another door. Left open, it is how a name the
// system has not used yet is taken: the rows there hold `child-owner` out to everyone, so a
// person's rule deriving `mirror.schedule.date` before the base charter first does creates it,
// owns it, and the system then writes into a node that is theirs. A rule READS viff's half
// freely — a posed question, a tick, a task's mirror are subjects like any other.
//
// The system's own rules are the exception, being how the system writes there: the base
// charter derives the calendar.
//
// Asked twice, as the confinement is: checkReserved at install, of what the rule names
// literally, so its author hears it; and reservedWrite at the write, of the address itself,
// since a derive's target and a subject's first segment may not be literal.
var ErrReservedWrite = fmt.Errorf("%w: what stands under %s is written by the verbs that own it "+
	"(charter -a, runner add, iod add, resolver add, question approve), not by a rule's patch or "+
	"derive; a rule may read it, select it as a subject and spawn about it", entity.ErrForbidden, entity.ViffRoot)

// reservedWrite is the same refusal at the moment of the write, of the address written. Whose
// the rule is, is its owner record's to say (OwnerOf): one with none is nobody's, and refused.
func (rw *Writer) reservedWrite(chain string, ref entity.Ref) error {
	if !ref.Reserved() || entity.PolicyOf(rw.Store) == nil {
		return nil
	}
	if entity.IsSystem(rw.OwnerOf(ids.ChainRule(chain))) {
		return nil
	}
	return fmt.Errorf("%s: %w", ref, ErrReservedWrite)
}

// mayWrite is the run-time half: the refusal that makes the confinement a guarantee rather than
// a check somebody's template can walk past.
//
// It is asked on the CHARTER's writes — a patch, a derive — and not on the engine's own, which
// are about viff's running rather than about the world and live in the reserved half.
func (rw *Writer) MayWrite(ref entity.Ref) error {
	if !rw.Confine().Confined() {
		return nil
	}
	if rw.Confine().Covers(ref) {
		return nil
	}
	return fmt.Errorf("%s is outside %s: this charter may only write inside the address it was "+
		"installed at", ref, rw.Confine())
}

// modify read-modify-writes an entity under compare-and-swap, bounded so a losing writer
// cannot spin forever. Like write, a failure is logged rather than returned: the engine is
// reacting, and there is nobody to hand an error to.
func (rw *Writer) Modify(ref entity.Ref, fn func(entity.Payload) entity.Payload) {
	if err := rw.ModifyErr(ref, fn); err != nil {
		rw.Logger.Warn("read-modify-write failed; the reaction did not land", "ref", ref.String(), "err", err)
	}
}

// modifyErr is modify with the failure RETURNED. A reaction has nobody to return one to, so
// modify logs; a request does (an install), and a caller that can refuse the whole operation
// should not have to read the log to find out that it half-happened.
func (rw *Writer) ModifyErr(ref entity.Ref, fn func(entity.Payload) entity.Payload) error {
	return rw.ModifyOn(rw.Store, ref, fn)
}

// modifyOn is modifyErr through a NAMED store rather than the engine's own — which is how an
// action's write reaches the store that stamps its causal chain (see caused). The engine's
// machinery keeps passing e.store and so stays outside every chain, deliberately: a motion
// ledger, a charter record and a reaped status are bookkeeping about a firing, not the state
// transition the firing exists to make, and only the latter can wake the rule that closes a loop.
func (rw *Writer) ModifyOn(s entity.Store, ref entity.Ref, fn func(entity.Payload) entity.Payload) error {
	parent := rw.Ctx()
	if parent == nil {
		parent = context.Background() // not started (a direct call in a test)
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	// READ AS WHOEVER WRITES. A firing's store reads as the engine, which is the system and sees
	// everything, and writes as the rule; a patch reads the node, changes it and writes the
	// whole of it back — so read as the system, what it writes back carries every place inside
	// the node, somebody else's included, and the write is refused for reaching into them: no
	// rule patches a row that holds another party's place. Read as the rule, the node comes
	// back without what the rule may not read, and what is written is the rule's.
	if c, ok := s.(causal.Writes); ok && entity.PolicyOf(c.Store) != nil {
		s = readsAs{Store: c, reader: entity.As(c.Store, c.Principal)}
	}
	return entity.Modify(ctx, s, ref, fn)
}

// readsAs is a store whose Get is made through another view of it: the firing's store, reading
// as the rule it writes as.
type readsAs struct {
	entity.Store
	reader entity.Store
}

func (r readsAs) Get(ref entity.Ref) (entity.Entity, bool, error) { return r.reader.Get(ref) }

// write applies a value at a path. A failed write is LOGGED, at Warn: the engine is
// reacting, not being called, so there is nobody to return an error to — and a reaction
// that did not land is exactly the thing an operator must not have to infer from the
// absence of what should have happened next.
func (rw *Writer) Write(at entity.Path, v entity.Payload) {
	if _, _, err := rw.Store.Write(entity.Write{At: at, Value: v}); err != nil {
		rw.Logger.Warn("write failed; the reaction did not land", "at", at.String(), "err", err)
	}
}

// patchEntity applies a tony patch to an entity's payload, atomically.
//
// Via Modify (compare-and-swap) so two triggers advancing the same entity cannot lose each
// other's writes — and now at DEPTH, since a patch merges subtrees where the old field
// overlay replaced whichever top-level key it touched. The error is captured out of the
// closure because Modify's fn cannot fail; fn may run more than once under retry, so the last
// run's verdict is the one that stands.
//
// THIS IS THE ACTION'S WRITE, and so the one place a causal chain is carried forward. chain
// names the firing (its trigger, then any hook or sequence descent) and parent is the revision
// of the commit that woke it — 0 when nothing this engine wrote did, which is how a chain
// begins. Every other write the engine makes goes through e.store and stays outside every
// chain; see modifyOn for why that is the right cut rather than an omission.
func (rw *Writer) PatchSubject(chain string, parent int64, subj, ref entity.Ref, patch entity.Payload) error {
	// THE OTHER BACKSTOP: every charter-authored write passes here, so a firing's write about a
	// suspended subject is refused even when the firing began before the suspension landed. A
	// completion hook's writes and a sequence step's are not: they record what a task did, and
	// recording is not progress — what they wake is itself held.
	if !recordsCompletion(chain) {
		if held := rw.Holding(mirror.TriggerOf(chain), subj); len(held) > 0 {
			err := fmt.Errorf("%s is suspended (%s)", subj, strings.Join(held, ", "))
			rw.Trace("%s: write to %s refused: %v", chain, ref, err)
			return err
		}
	}
	return rw.Patch(chain, parent, ref, patch)
}

// patchRecord is patchEntity past the suspension: the write of what records, which lands whatever
// holds the subject. A completion hook's writes and a sequence step's come here through
// patchEntity; a run's own facts come here directly (publishSeq).
func (rw *Writer) Patch(chain string, parent int64, ref entity.Ref, patch entity.Payload) error {
	// THE CONFINEMENT, at the moment of the write. A static check at install cannot be the
	// whole answer while a derive's address can be templated, and this is the one place every
	// charter-authored write passes through — which is what lets it be a promise rather than a
	// convention each action keeps.
	if err := rw.MayWrite(ref); err != nil {
		rw.Logger.Warn("a charter write was refused: it is outside what this charter may write",
			"chain", chain, "ref", ref.String(), "err", err)
		return err
	}
	// AND VIFF'S OWN HALF, for the same reason at the same moment (reservedWrite).
	if err := rw.reservedWrite(chain, ref); err != nil {
		rw.Logger.Warn("a charter write was refused: viff's half is not a rule's to write",
			"chain", chain, "ref", ref.String(), "err", err)
		return err
	}
	var perr error
	if err := rw.ModifyOn(rw.Caused(chain, parent), ref, func(cur entity.Payload) entity.Payload {
		// An ABSENT entity is a null document, not a nil one — tony.Patch panics on a nil
		// doc, and null is what "nothing there yet" means in tony anyway. This is what keeps
		// a named subject's patch CREATING the entity, as the old `set` did.
		if cur == nil {
			cur = ir.Null()
		}
		// WHERE THE PATCH WOULD LAND ON A VALUE, refuse instead. A nested object in a patch
		// merges into an object and REPLACES anything else, so a rule patching a field under a
		// subject whose field holds an array took the array away and reported success. The
		// question is asked here because this is where the current payload is in hand — see
		// entity.PatchLands, and git-issue mbjpdr6sh12ksa5zgsn0.
		if err := entity.PatchLands(cur, patch); err != nil {
			perr = err
			return cur // leave it exactly as it was
		}
		out, err := tony.Patch(cur, patch)
		if err != nil {
			perr = err
			return cur // leave it exactly as it was
		}
		return out
	}); err != nil {
		// The store failing is not the patch failing, and only the second is returned (a firing
		// stops on a patch it could not resolve). Reported here rather than swallowed, and named
		// by chain, because a state transition that did not land is the thing an operator would
		// otherwise have to infer from the absence of whatever it was supposed to wake.
		rw.Logger.Warn("patch did not land; the firing's state transition was lost",
			"chain", chain, "ref", ref.String(), "err", err)
	}
	return perr
}

// recordsCompletion reports whether a chain is a completion hook's or a sequence step's: work
// that records what a task did, whose writes land under a suspension while its launches park.
func recordsCompletion(chain string) bool {
	segs := strings.FieldsFunc(chain, func(r rune) bool { return r == '.' || r == '[' || r == ']' })
	for _, seg := range segs[min(1, len(segs)):] { // past the rule's own name
		switch seg {
		case "onDone", "onFailed", "onCancelled", ids.SeqField:
			return true
		}
	}
	return false
}
