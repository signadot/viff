package trigger

import (
	"context"
	"slices"
	"time"

	"go.viff.dev/viff/internal/trigger/advise"
	"go.viff.dev/viff/internal/trigger/apply"
	"go.viff.dev/viff/internal/trigger/asking"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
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

func (e *Engine) checkGateAnswerers(answerers []string, need int, options []task.Option) error {
	return asking.CheckAnswerers(e.store, answerers, need, options)
}
