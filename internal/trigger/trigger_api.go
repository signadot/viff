package trigger

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/advise"
	"go.viff.dev/viff/internal/trigger/apply"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/task"
)

// AddTrigger installs a rule into the charter, refusing a name in use: one rule at a time,
// where a name already taken is a collision somebody has not noticed. InstallTrigger replaces.
func (e *Engine) AddTrigger(t rules.Trigger) error {
	e.trigMu.Lock()
	err := e.nameTaken(t.Name)
	e.trigMu.Unlock()
	if err != nil {
		return err
	}
	return e.InstallTriggerAs(context.Background(), "", t)
}

// InstallTrigger is AddTrigger for a CHARTER FILE: a rule of the same name is REPLACED rather
// than refused, because the file is what the operator means and re-applying one is the ordinary
// way to change a rule. Installed or held, both: a rule waiting for its stratum is still a rule
// of this name.
func (e *Engine) InstallTrigger(t rules.Trigger) error {
	return e.InstallTriggerAs(context.Background(), "", t)
}

// InstallTriggerAs is InstallTrigger on behalf of a principal: the rule's record is written as
// theirs, so the charter acts as its installer from then on. The empty principal is the
// store's own — the system — and is what InstallTrigger passes. It returns once the engine
// holds the rule (followed), bounded by ctx.
//
// THE RECORD IS THE RULE (follow.go): the install is the write, and what the engine runs
// follows from it. Every check a rule faces is made first, with the old one still standing: a
// file re-applied with a mistake in it is refused and leaves what stood standing.
func (e *Engine) InstallTriggerAs(ctx context.Context, as string, t rules.Trigger) error {
	if e.flow.IsClosing() {
		return apply.ErrClosing
	}
	// REPLACING A RULE IS ITS OWNER'S ACT, asked before anything is touched: the record is
	// written through the engine's own store, which is the system's, so a check made only by
	// the write would pass for anybody.
	if err := e.MayRemoveTrigger(as, t.Name); err != nil {
		return err
	}
	hold, err := e.vet(t, as, RunnersChecked)
	if err != nil {
		return err
	}
	_, had := e.rule(t.Name)
	// WRITTEN OVER, NOT DELETED AND WRITTEN. A rule's spec is stored raw, so a write replaces
	// it whole, and deleting the record first would take its owner record with it — the grants
	// on it, and whose the rule is: the replacement would be recorded as whoever replaced it
	// and fire as them. A rule stays its installer's through an edit by a co-owner; only the
	// system, installing at a name it decides, takes it (takeForTheSystem).
	rev, err := e.persist(t, as, true)
	if err != nil {
		if rev > 0 && !had {
			// Written and not taken: a record standing under a name nobody placed is worse
			// than none, where the name was free.
			if _, back := e.forget(t.Name); back != nil {
				e.logger.Error("the record of a refused install could not be taken back", "trigger", t.Name, "err", back)
			}
		}
		return err
	}
	if err := e.followed(ctx, rev, func() { e.admit(t, hold) }); err != nil {
		return err
	}
	e.reworded(t)
	// The owner record lands after the rule's, so the follow may have vetted the rule as whose
	// it was, or held it for the record (asOwner): a pass vets it again as whose it is.
	e.kick()
	e.passed(ctx, t.Name)
	return nil
}

// passed waits for the pass a placed rule waits on to answer for it: armed, or held for what a
// pass does not clear. A pass is the vet and the asks for the rule's watches, answered at once
// — the store opens them behind the arm — so an install's answer says what the rule waits for,
// and not that it waits for the pass.
//
// A rule with no owner record is one no pass arms: the install's write is what records whose
// it is, and it has returned, so a record that is not here now was not written — the installer
// holds less than `owner` there, or the store did not record it. There is nothing to wait for,
// and the rule stays held for its record, which is what the caller is answered with.
func (e *Engine) passed(ctx context.Context, name string) {
	e.trigMu.Lock()
	var settled chan struct{}
	if i := e.pendingIndex(name); i >= 0 && e.pending[i].cause.passing() {
		settled = e.pending[i].settled
	}
	e.trigMu.Unlock()
	if settled == nil {
		return
	}
	if _, hold := e.asOwner(name); hold != nil && hold.kind == causeOwner {
		return
	}
	select {
	case <-settled:
	case <-ctx.Done():
	case <-time.After(followWait):
	}
}

// reworded swaps a rule's words in where the follow could not: a watch reports what differs
// in value, and a rule written over with the same value and other words — the comments its
// author left above it moved — is a commit it says nothing of. The record holds the words, a
// restart reads them, and the engine's copy follows here.
func (e *Engine) reworded(t rules.Trigger) {
	if cur, ok := e.rule(t.Name); ok && match.SameValue(cur.Detached(), t.Detached()) && !match.SameText(cur.Detached(), t.Detached()) {
		e.reword(t)
	}
}

// addTrigger puts a rule into the engine with nothing written, vetted with runners as the
// caller says and refused as that vet refuses: for a test. The record is the rule everywhere
// else.
func (e *Engine) addTrigger(t rules.Trigger, as string, runners Runners) error {
	hold, err := e.vet(t, as, runners)
	if err != nil {
		return err
	}
	e.admit(t, hold)
	return nil
}

// RestoreTrigger puts a rule back as it stood — the undo of a replacement, for a transaction
// that is backing out. It is the engine's own act and is asked of nobody: it writes the old
// content over what stands and CLAIMS NOTHING, so whose the rule is does not move — restored as
// an install would be, a rule put back by the engine would be taken for the system.
func (e *Engine) RestoreTrigger(ctx context.Context, old rules.Trigger) error {
	rev, err := e.persist(old, "", false)
	if err != nil {
		return err
	}
	if err := e.followed(ctx, rev, func() { e.place(old) }); err != nil {
		return err
	}
	e.reworded(old)
	return nil
}

// MayRemoveTrigger reports whether principal may remove the rule of this name, installed or
// held: they hold `owner` on its record, since removing a node is its owner's act and what goes
// with this one is whatever fires through it. nil where no such rule stands, and for the empty
// principal and the system, which are the engine's own callers (a restore, an undo).
//
// The engine asks because the engine is what removes: its store acts as the system, so a caller
// that did not ask first has had the system delete somebody's rule on a stranger's say-so.
func (e *Engine) MayRemoveTrigger(principal, name string) error {
	if principal == "" || entity.IsSystem(principal) {
		return nil
	}
	if _, ok := e.rule(name); !ok {
		return nil
	}
	return entity.Check(e.store, principal, entity.OwnerLevel, charter.RuleRef(e.confine.Stamp(), name), "removing it")
}

// RemoveTrigger removes a rule by name — armed or pending, since either occupies the name — and
// reports whether it stood. The removal is the delete of its record, which is what the next
// start reads, and the engine follows: the rule's watches stop with it, or a removed rule keeps
// firing off a watch nothing lists any more.
//
// It is the host's, and is not refused once the engine closes: taking a closed charter down is
// how its rules go (Close).
func (e *Engine) RemoveTrigger(name string) bool {
	stood, err := e.removeTrigger(context.Background(), "", name)
	if err != nil {
		e.logger.Warn("a rule's removal did not land", "trigger", name, "err", err)
	}
	return stood
}

// RemoveTriggerAs is RemoveTrigger on behalf of a principal, refused where they may not, and
// answered once the engine no longer holds the rule (followed), bounded by ctx.
//
// IT IS REFUSED ONCE THE ENGINE CLOSES (ErrClosing), as an install is: the tasks a closing
// engine cancels end with their rules standing, and a rule removed meanwhile leaves its task's
// end with no hook to run. Asked as work (begin), so a Close waits for a removal under way and
// refuses one after it.
func (e *Engine) RemoveTriggerAs(ctx context.Context, principal, name string) (bool, error) {
	if !e.flow.Begin() {
		return false, apply.ErrClosing
	}
	defer e.flow.Begun()
	return e.removeTrigger(ctx, principal, name)
}

// removeTrigger is the removal, refused where principal may not.
func (e *Engine) removeTrigger(ctx context.Context, principal, name string) (bool, error) {
	if err := e.MayRemoveTrigger(principal, name); err != nil {
		return false, err
	}
	_, stood := e.rule(name)
	rev, err := e.forget(name)
	if err != nil {
		return false, err
	}
	return stood, e.followed(ctx, rev, func() { e.unplace(name) })
}

// vet is every check an install makes of a rule, and changes nothing. A rule that fails one
// is REFUSED, with the error; one that passes them all is admitted, with no hold; and one whose
// checks cannot all be made yet is HELD, with the cause that can clear (reconcile.go) — its
// stratum not installed, a read that did not happen, and, where runners says the runners are
// still to come, no runner offering its spawn. A refusal outranks a hold: a rule wrong in some
// way that waiting will not cure is told about THAT.
func (e *Engine) vet(t rules.Trigger, as string, runners Runners) (*cause, error) {
	var hold *cause
	holdFor := func(c cause) {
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
	if entity.PolicyOf(e.store) != nil {
		for _, st := range t.Reads() {
			if p := st.Path(); len(p) >= 2 && p[0] == entity.ViffRoot && p[1] == entity.PermsSystem {
				ok, err := entity.Holds(e.store, as, entity.Read, entity.ViffRef(entity.PermsSystem))
				if err != nil {
					holdFor(cause{causeRead, err.Error()})
				} else if !ok {
					return nil, fmt.Errorf("trigger %q reads %s, which is the perms mirror: it is the "+
						"system's and held out to nobody, so a rule of anyone else's reading it "+
						"would never match. Policy is watched by the system's own charter", t.Name,
						entity.JoinSegs(p))
				}
			}
		}
	}
	if err := e.checkAnswerers(t); err != nil {
		if !entity.IsUnread(err) {
			return nil, err
		}
		holdFor(cause{causeRead, err.Error()})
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
	if e.offerCheck != nil {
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
			switch err := e.offerCheck(l); {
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
			holdFor(cause{causeRunner, unoffered.Error()})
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
	// VIFF'S OWN HALF FIRST, which no rule but the system's writes (checkReserved): it is the
	// more specific answer, and a rule told only that its derive needs a level would be given
	// one and told this next.
	if err := e.checkReserved(t, as); err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	// The verdict is held rather than acted on, because a rule whose stratum is not installed yet
	// is not refused (see below) and must still face every check that does not depend on the
	// ordering.
	ok, levelErr := e.checkLevels(t)
	if levelErr != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, levelErr)
	}
	if !ok {
		holdFor(cause{causeStratum, t.Stratum})
	}
	// The confinement, before the ordering below: a rule that may not write where it acts is
	// refused whatever its levels say, and "outside this charter's address" is the more
	// specific answer of the two.
	if err := e.checkConfined(t); err != nil {
		return nil, fmt.Errorf("trigger %q: %w", t.Name, err)
	}
	// And what it READS, against what the package declares. After the write check because the
	// two answer different questions and the write one is the sharper failure: a rule reaching
	// past its address to WRITE is a mistake, and one reaching past it to read is a dependency
	// somebody has not written down. See reads.go.
	if err := e.checkReads(t); err != nil {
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

// admit puts a vetted rule into the engine, in the stead of whatever stood under its name:
// armed where nothing holds it and nothing is to be opened for it (baseline mode), pending
// otherwise — for the pass it kicks, or with the cause vet held it for (reconcile.go).
//
// ONE STEP: what stood goes out and the rule comes in under one hold of the lock, so nothing
// that reads the charter between finds the name empty — a wait on the rule (Ready) follows a
// replacement through.
func (e *Engine) admit(t rules.Trigger, hold *cause) {
	if hold == nil {
		// Advisory checks: a charter can mean what it says and still not mean what its author
		// intended. These name it and install it anyway. And the ones that need the REST of the
		// charter to see — a derive of one rule over a field another rule owns is not visible
		// in either rule alone. A held rule is advised as it arms.
		for _, w := range append(advise.On(t), e.adviseDeriveClobber(t)...) {
			e.logger.Warn("charter", "trigger", t.Name, "note", w)
		}
	}
	e.trigMu.Lock()
	e.unplaceLocked(t.Name)
	switch {
	case hold != nil:
		e.hold(t, *hold)
	case e.subtree:
		e.hold(t, cause{causePass, ""})
	default:
		e.triggers = append(e.triggers, t)
	}
	e.trigMu.Unlock()
	// The shapes of its sequences are a constant of the charter, recorded for every rule placed
	// — a held one arms later, by the reconciler, and fires with them — and forgotten with it.
	e.apply.RecordShapes(t)
	switch {
	case hold == nil:
		if e.subtree {
			e.kick()
		}
	case hold.kind == causeRefused:
		e.logger.Warn("rule refused: it is written down, and fires on nothing until it passes as the world stands",
			"trigger", t.Name, "err", hold.why)
	case hold.passing(): // the pass its install kicks arms it: no news
	default:
		e.logger.Warn("rule held: it is written down, and fires on nothing until what it waits for is here",
			"trigger", t.Name, "waits", hold.String())
	}
}

// unplace takes a rule out of the ENGINE — armed or pending — and leaves what is written down.
func (e *Engine) unplace(name string) bool {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	return e.unplaceLocked(name)
}

// unplaceLocked is unplace with trigMu HELD. It STOPS THE RULE'S OBSERVATION, which in subtree
// mode is a set of live goroutines: each rule holds its own watches, so a removal that only
// edited the charter would leave them running and the removed rule firing — invisibly, since
// nothing lists it any more. A PENDING rule goes by the same name: it would arm the moment its
// cause cleared.
func (e *Engine) unplaceLocked(name string) bool {
	named := func(t rules.Trigger) bool { return t.Name == name }
	armed := slices.ContainsFunc(e.triggers, named)
	e.triggers = slices.DeleteFunc(slices.Clone(e.triggers), named)
	if armed {
		e.stopWatchers(name)
		e.troubles.Forget(name)
	}
	pending := false
	for i := range e.pending {
		if named(e.pending[i].Trigger) {
			pending = true
			e.settle(i)
		}
	}
	e.pending = slices.DeleteFunc(slices.Clone(e.pending), func(h held) bool { return named(h.Trigger) })
	if armed || pending {
		e.apply.ForgetShapes(name)
	}
	return armed || pending
}

// Trigger returns one installed trigger by name.
//
// It is a detached copy, as every rule the engine hands out is: the caller may encode it.
func (e *Engine) Trigger(name string) (rules.Trigger, bool) {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	for _, t := range e.triggers {
		if t.Name == name {
			return t.Detached(), true
		}
	}
	return rules.Trigger{}, false
}

// Rule returns one rule of the charter by name, ARMED OR PENDING.
//
// Trigger answers only the first, which is the question a firing asks. This is the question an
// INSTALLER asks — what stands under this name, so that an install which has to be undone can put
// it back — and there "it is not running" and "it is not there" are different answers: a pending
// rule is written down, occupies its name, and arms the moment its cause clears.
//
// It is a detached copy, as every rule the engine hands out is: the caller may encode it.
func (e *Engine) Rule(name string) (rules.Trigger, bool) {
	t, ok := e.rule(name)
	if !ok {
		return rules.Trigger{}, false
	}
	return t.Detached(), true
}

// rule is Rule for the engine's own parts: the rule as it is installed, which many firings
// read at once. It is not to be encoded (rules.Trigger.Detached).
func (e *Engine) rule(name string) (rules.Trigger, bool) {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	for _, set := range [][]rules.Trigger{e.triggers, e.pendingTriggers()} {
		for _, t := range set {
			if t.Name == name {
				return t, true
			}
		}
	}
	return rules.Trigger{}, false
}

// Notes is what an install has to say to whoever made it, beside whether it happened.
//
// NEITHER IS A REFUSAL, and both change what the author does next. A pending rule is installed
// in every sense but the one that matters to somebody watching for it to fire; an advisory is a
// rule that is legal and reads as something other than what it does. The engine's log has both,
// and the log is read by whoever runs the daemon — the author is whoever sent the file, and
// what they are told is the install's answer.
type Notes struct {
	// Waits is what the rule waits for: what a pending rule says (Pending.Cause), or for an
	// armed rule whose watches are not all open yet, what the store is doing for them, with
	// Arming set; "" for an armed rule watching.
	Waits  string
	Arming bool
	// Advice is what the rule says that its author may not have meant (advise).
	Advice []string
}

// NotesOn is what the install of t, just made, has to say.
func (e *Engine) NotesOn(t rules.Trigger) Notes {
	var n Notes
	e.trigMu.Lock()
	if i := e.pendingIndex(t.Name); i >= 0 {
		n.Waits = e.pending[i].cause.String()
	} else if ok, doing := e.watchingLocked(t.Name); !ok {
		n.Waits, n.Arming = doing, true
	}
	e.trigMu.Unlock()
	if n.Waits != "" && !n.Arming {
		// A held rule is advised when it arms: what it crosses is not known until then.
		return n
	}
	n.Advice = append(advise.On(t), e.adviseDeriveClobber(t)...)
	return n
}

// Triggers returns the installed triggers (the charter).
func (e *Engine) Triggers() []rules.Trigger {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	out := make([]rules.Trigger, len(e.triggers))
	for i, t := range e.triggers {
		out[i] = t.Detached() // handed out, so the caller may encode it
	}
	return out
}

// idOwner is ownerOf for this engine.
func (e *Engine) idOwner() string {
	var at []string
	if e.confine.Confined() {
		at = e.confine.Path()
	}
	return ids.Owner(e.scope, at)
}

// checkAnswerers refuses a gate whose question nobody could settle, at install rather than at
// the first firing: a threshold above the number of answerers named, when every one of them
// is a single principal and so casts at most one ballot; and an answerer the grammar does not
// read (entity.Grammar), or a group or a place acting that does not stand. A person is taken
// at their word before they have ever presented themselves, since a gate is routed to somebody
// before they act, not after.
//
// The spawn's own gates are checked the same way, since a task's questions are posed under
// them; a hook's spawn beneath the action is not walked here.
func (e *Engine) checkAnswerers(t rules.Trigger) error {
	var policy task.Autonomy
	if t.Action.Spawn != nil {
		policy = t.Action.Spawn.Autonomy
	}
	for i, g := range t.AllGates() {
		if err := e.checkGateAnswerers(g.Answerers, g.Need, nil); err != nil {
			return fmt.Errorf("trigger %q gates[%d]: %w", t.Name, i, err)
		}
	}
	if err := e.CheckAutonomyAnswerers(policy); err != nil {
		return fmt.Errorf("trigger %q spawn.%w", t.Name, err)
	}
	return nil
}

// CheckAutonomyAnswerers checks each ask row's answerers as a gate's are checked (checkAnswerers):
// for an autonomy a charter's spawn carries, a run started by hand, or a replacement.
func (e *Engine) CheckAutonomyAnswerers(p task.Autonomy) error {
	for i, r := range p {
		if r.Then.Ask == nil {
			continue
		}
		if err := e.checkGateAnswerers(r.Then.Ask.Answerers, r.Then.Ask.Need, nil); err != nil {
			return fmt.Errorf("autonomy[%d]: %w", i, err)
		}
	}
	return nil
}

func (e *Engine) checkGateAnswerers(answerers []string, need int, options []task.Option) error {
	if len(answerers) == 0 {
		return nil
	}
	bounded := true
	for _, a := range answerers {
		if a == task.PrincipalAnswerer {
			continue // one person, whom the task acts for: refused where it acts for nobody (validate)
		}
		g, err := entity.ParseGrantee(a)
		if err != nil {
			return fmt.Errorf("answerer %w", err)
		}
		var stands entity.Ref
		switch {
		case g.Kind == entity.Everyone, g.ID == entity.Everyone:
			bounded = false
		case g.Kind == entity.GroupKind:
			stands, bounded = entity.GroupRef(g.ID), false // a group may stand for any number
		case g.Kind == entity.ViaKind && g.Path[len(g.Path)-1] == entity.Everyone:
			bounded = false
		case g.Kind == entity.ViaKind:
			stands = entity.RefAt(g.Path...)
		}
		// A person, an agent or a runner is taken at their word; a group or a place is a record
		// somebody installed, and one that is not there is a question nobody is held out to.
		if len(stands.Segs()) > 0 {
			if _, ok, gerr := e.store.Get(stands); gerr != nil || !ok {
				return fmt.Errorf("answerer %q: nothing stands at %s", a, stands)
			}
		}
	}
	if !bounded {
		return nil
	}
	most := need
	for _, o := range options {
		if o.Need > most {
			most = o.Need
		}
	}
	if most > len(answerers) {
		return fmt.Errorf("a threshold of %d over %d answerer(s) is a question nobody can settle: "+
			"each answerer casts one ballot", most, len(answerers))
	}
	return nil
}
