package asking

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/gate"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/internal/trigger/trouble"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// asker puts a rule's gates to their answerers and brings back one verdict (askGates). It
// settles who is asked and by when from the subject, numbers the question on its docket, and
// keeps a question withdrawn while a suspension holds its subject.
//
// What it holds itself is the signal a lift wakes waiting questions by. Of the engine it is given
// only what the fields below name.
type Asker struct {
	Store    entity.Store
	Resolver task.Resolver
	Troubles *trouble.Log
	Logger   *slog.Logger
	Trace    func(format string, a ...any)

	// lifted is closed and replaced whenever a suspension lifts, so a firing waiting on one
	// wakes and asks whether it is still held (awaitLift). Guarded by liftMu.
	liftMu sync.Mutex
	lifted chan struct{}

	Owner   func() string                               // the engine's id owner
	Scope   func() string                               // the scope a question is asked in
	At      func() string                               // the charter package's address
	Selects func(t rules.Trigger, subj entity.Ref) bool // does the rule still select the subject
	Settled func(rule string, subj entity.Ref) []string // the suspensions holding a subject's work
	// moveDeadline moves a standing question's clock; nil where nothing can.
	MoveDeadline func(scope, id string, at time.Time) error
	// checkAnswerers refuses answerers that cannot carry the gate.
	CheckAnswerers func(answerers []string, need int, options []task.Option) error
}

// AN ASK SETTLES ONCE. The id a firing derives for its question (gateID, selectID) names what is
// being decided, and it is where that question is asked — until an answer settles it. A firing
// that comes back afterwards, the subject selected again and the gate asked again, is a new
// question with an id of its own: the answer given stands on the ask it answered, with its
// verdict and its ballots, until that ask's keep removes it (viffd askttl.go). A firing is not
// an edit of the ask before it.
//
// An asking that is still open is JOINED, under the id it stands at: a firing posing while one
// stands pending is the same asking reported twice (task.Registry.Resolve), and one standing
// orphaned lost its waiter without anybody deciding it — a restart, or a suspension that
// withdrew it — so the firing that comes back to it takes up the ballots already cast and the
// clock already running.
//
// The asks of one derived id are the id itself and then `<id>-2`, `<id>-3`, … in the order they
// were asked. The suffix follows the whole id, after task.GateSep, so the id still cuts once to
// its owner there. A new asking takes the number after the highest standing, not the first
// free: asks go after their keep oldest first, so the earliest numbers are the ones free, and
// reusing one would name a new question after an old one while its successors still stand.
// Once none stands the next asking is the derived id again.

// askingID is the id the next asking of the question derived as base goes under: the open one
// among its asks where one stands, and a new one where none does. The error is the docket not
// answering, and then nothing is asked: a guess would either pose over a settled answer or split
// an open question in two.
func (ak *Asker) ID(base string) (string, error) {
	ents, err := entity.BelowErr(ak.Store, func(ref entity.Ref) bool {
		_, ok := ids.AskingOrdinal(base, ref.Name())
		return ok
	}, 1, entity.ViffRoot, mirror.AskSystem)
	if err != nil {
		return "", err
	}
	top, open := 0, 0
	for _, ent := range ents {
		n, _ := ids.AskingOrdinal(base, ent.Ref.Name())
		top = max(top, n)
		if !answered(ent.Payload) {
			open = max(open, n)
		}
	}
	switch {
	case open > 0:
		return ids.AskingName(base, open), nil
	case top == 0:
		return base, nil
	default:
		return ids.AskingName(base, top+1), nil
	}
}

// answered reports whether an ask has been decided: answered, or carrying a verdict.
func answered(p entity.Payload) bool {
	return entity.Str(p, "status") == mirror.QuestionAnswered || entity.Str(p, "verdict") != ""
}

// fire names what the firing is about, resolves the trigger's gates (conjunctively), and
// runs its action if they all proceed. All blocking gates are posed *concurrently* — so a
// trigger's gates appear together and approvers can act in parallel — then fire waits for
// every one; any denial stops the firing.
//
// The subject is resolved BEFORE any gate, because it is named at the instant When fires:
// a long approval then cannot slide it (and, under fan-out, cannot change the member set
// between asking and acting), and a firing that resolves to nothing never troubles an
// approver. Gates are per FIRING, not per subject — a broadcast raises one approval.
// spawnLabel names the task a firing WILL start if its gates pass. spawnID is a pure
// function of the trigger name and the subject, both settled before the gate is raised, so
// this is the very id the spawn will use — not a guess and not a second scheme. apply() calls
// the same function, and a test pins the two together so they cannot drift apart.
//
// Empty when the action has no spawn: a set-only trigger starts no task, and inventing an
// id for one would be worse than saying nothing. Note the id is what the task WILL be
// called — the gate may be denied, and then nothing by that name is ever created.
func (ak *Asker) SpawnLabel(t rules.Trigger, subjects []entity.Ref) string {
	if t.Action.Spawn == nil || len(subjects) == 0 {
		return ""
	}
	return ids.SpawnID(ak.Owner(), t.Name, subjects[0])
}

// pose is a gate's question in words, expanded against the subject this firing settled on.
//
// The environment is a spawn's in the same firing (bindingFor), expanded as a spawn's strings are
// (launch.Expand): the subject's fields by name, and `subject` as `ref`, `name` and `value`. The
// payload is the one the action's own references read (refPayload), so a sentence and the patch
// beneath it can never disagree about what they saw.
//
// It is the EXPRESSIONS that are borrowed from go-tony, not its operations: `$[…]` is evaluated
// against that environment, and `!exec`, `!file` and the rest of the eval registry are nowhere in
// reach of a charter, because nothing here runs the tool that would register them.
//
// A sentence that will not expand does not stop the question. The words are dropped and the
// failure is kept on the rule (trouble.go), so its author sees that the charter is broken
// while the people it waits on are still asked, in the terms `reason` has always given.
func (ak *Asker) pose(rule string, g gate.Gate, oc firing.Occasion, subj entity.Ref) string {
	if g.Pose == "" {
		return ""
	}
	v := firing.RefPayload(ak.Store, oc.Event, subj, refs.FromSubject)
	said, err := launch.Expand(g.Pose, refs.BindingFor(v, subj, v))
	if err != nil {
		ak.Trace("%s: gate %s: its pose did not expand: %v", g.Name, subj, err)
		ak.Troubles.Failed(rule+"."+g.Name+".pose", subj, fmt.Errorf("the pose did not expand: %w", err))
		return ""
	}
	return said
}

// answerersOf is who a gate's question is held out to at this firing: the names the gate wrote,
// and — where it reads them from the subject (AnswerersFrom) — the names at that field, one or a
// list. What the subject contributes is held to the checks a gate's own names meet at install,
// asked now because it could not be asked then: a name somebody wrote into a record is exactly
// as likely to be a typo, a group that was removed, or one person short of the threshold.
func (ak *Asker) answerersOf(g gate.Gate, oc firing.Occasion, subj entity.Ref) ([]string, error) {
	if _, reads := g.AnswerersPath(); !reads {
		return g.Answerers, nil
	}
	v := readField(firing.RefPayload(ak.Store, oc.Event, subj, refs.FromSubject), g.AnswerersFrom)
	var named []string
	switch {
	case v == nil:
		// NOT SAID IS NOT NOBODY. A record that names no answerers leaves the question to the
		// gate's own names, or open to whoever the docket admits — the ask that names nobody in
		// particular. What a record DOES say is held to account below, an empty list included.
		return g.Answerers, nil
	case v.Type == ir.StringType:
		named = []string{v.String}
	case v.Type == ir.ArrayType:
		for _, el := range v.Values {
			if el.Type != ir.StringType {
				return nil, fmt.Errorf("answerersFrom %s: %s holds a %v where a name goes",
					g.AnswerersFrom, subj, el.Type)
			}
			named = append(named, el.String)
		}
	default:
		return nil, fmt.Errorf("answerersFrom %s: %s holds a %v, not a name or a list of them",
			g.AnswerersFrom, subj, v.Type)
	}
	if len(named) == 0 {
		return nil, fmt.Errorf("answerersFrom %s: %s names nobody", g.AnswerersFrom, subj)
	}
	all := append(append([]string(nil), g.Answerers...), named...)
	if err := ak.CheckAnswerers(all, g.Need, g.Options); err != nil {
		return nil, fmt.Errorf("answerersFrom %s: %w", g.AnswerersFrom, err)
	}
	return all, nil
}

// deadlineOf is the clock a gate's question stands under at this firing: the gate's own, or —
// where it reads the date from the subject (Deadline.AtFrom) — that date, resolved to the instant
// the question carries. A date the record does not hold, or holds in no form a clock can read, is
// a question that would never settle as its asker meant, so it is refused like a name nobody can
// ask (answerersOf).
func (ak *Asker) deadlineOf(g gate.Gate, v entity.Payload) (*task.Deadline, error) {
	if g.Deadline == nil || g.Deadline.AtFrom == "" {
		return g.Deadline, nil
	}
	// A record that gives no date gives no clock: the question stands until it is answered, as a
	// gate with no deadline does. A date it gives that no clock reads is refused (DateAt).
	if readField(v, g.Deadline.AtFrom) == nil {
		return nil, nil
	}
	at, err := DateAt(v, g.Deadline.AtFrom)
	if err != nil {
		return nil, err
	}
	// AtFrom rides WITH the instant: whoever arms the clock reads the date again as it arms, so
	// an edit landing between this firing and the posting is not lost to a question that had
	// not been written yet when the edit was followed (viffd armQuestion).
	return &task.Deadline{At: at.UTC().Format(time.RFC3339Nano), AtFrom: g.Deadline.AtFrom,
		Default: g.Deadline.Default}, nil
}

// DateAt reads the RFC 3339 instant at a field of a subject's value: what a gate's
// `deadline.atFrom` names, read at the firing, while the question stands, and when it is armed.
func DateAt(v entity.Payload, path string) (time.Time, error) {
	f := readField(v, path)
	if f == nil || f.Type != ir.StringType {
		return time.Time{}, fmt.Errorf("deadline atFrom %s: no date there", path)
	}
	at, err := time.Parse(time.RFC3339, f.String)
	if err != nil {
		return time.Time{}, fmt.Errorf("deadline atFrom %s: %q is not an RFC 3339 time (%v)", path, f.String, err)
	}
	return at, nil
}

// Question is the question a rule's gate asks about subj at this firing, under id: its words,
// who it is held out to and the clock it stands under, each settled from the subject as the
// occasion reads it. spawns names the task a yes starts, "" where it starts none.
//
// The error is a question nobody could settle as its asker meant: a name the subject gives
// that does not parse, a group that is not there, fewer people than the threshold, or a date
// no clock reads. Nothing is asked then.
func (ak *Asker) Question(t rules.Trigger, g gate.Gate, id, spawns string, oc firing.Occasion, subj entity.Ref) (task.GateQuestion, error) {
	gname := g.NameIn(t.Name)
	who, err := ak.answerersOf(g, oc, subj)
	if err != nil {
		return task.GateQuestion{}, fmt.Errorf("who it asks could not be settled: %w", err)
	}
	clock, err := ak.deadlineOf(g, firing.RefPayload(ak.Store, oc.Event, subj, refs.FromSubject))
	if err != nil {
		return task.GateQuestion{}, fmt.Errorf("its deadline could not be settled: %w", err)
	}
	return task.GateQuestion{
		ID: id, Origin: t.Name, Gate: gname,
		Reason: fmt.Sprintf("trigger %s gate %s on %s", t.Name, gname, subj),
		// And the same thing in words, when the gate wrote any. `reason` says which rule
		// asked; `pose` says what is being decided, which is the half a person needs.
		Pose: ak.pose(t.Name, g, oc, subj),
		// What the approver is deciding about, and what saying yes starts. One subject,
		// named exactly: the question is about this entity and no other.
		Subject: subj.String(),
		Spawns:  spawns,
		// The named layer for a FIRING's gates, which a spawn has had all along and a
		// rule did not. Empty leaves the question to the standing layer, and then to
		// the docket a person reads.
		// And WHICH scope is asking, for the same reason a spawn carries it: the
		// question is about this engine's subject, which outside this scope is an entity
		// that does not exist.
		Scope: ak.Scope(),
		// And which CHARTER's rule is asking. Origin above is the rule's NAME, which is
		// unique in a charter and not across them, so a docket that printed it alone
		// left the reader to guess which `review` this was.
		At: ak.At(),
		// How the question settles: the gate's own options and threshold, and the clock
		// it stands under. Empty is the question every gate has always asked, yes or no
		// from one person; the tally and the clock are whoever answers' to keep.
		Options:  g.AllOptions(),
		Deadline: clock,
		// And who it is held out to, when the gate says: its own names, and the
		// subject's where it reads them from there (answerersOf, above).
		Answerers: who,
		Labels:    g.Labels,
	}, nil
}

// PassedBy is a gate that asked and was passed, as its resolution says it was.
func PassedBy(gate, question string, res task.Resolution) launch.Passed {
	return passedBy(gate, question, res)
}

// askGates puts the rule's gates to their answerers about subj and waits for all of them. An auto
// gate passes without asking. fl is the firing's flight, under which a standing question is
// withdrawn (ask).
func (ak *Asker) Ask(ctx context.Context, fl *firing.Flight, t rules.Trigger, oc firing.Occasion, subj entity.Ref, subjects []entity.Ref) firing.Verdict {
	var wg sync.WaitGroup
	var mu sync.Mutex
	allProceed := true
	// The gates that actually REFUSED, which is not the same set as "the gates that did not
	// proceed": a resolver that errored, or a monitor that ended before its motion committed,
	// said nothing. Applying a refusal's consequence to those would write a rejection nobody
	// made.
	// Kept by the gate's place in the rule, so that which refusal the rule's onDenied is told
	// of does not depend on which answer arrived first.
	denied := map[int]map[string]any{}
	// And the ones that were passed, by the gate's place in the rule, with how each settled:
	// what the rule's own spawn carries, for a credential to vouch for (launch.Spec.Passed).
	passed := map[int]launch.Passed{}

	// WHO EACH GATE ASKS, settled before any is asked. A gate reading its answerers from the
	// subject can find a name that does not parse, a group that is not there, or fewer people
	// than its threshold — a question nobody could settle. Posing the others meanwhile would put
	// half a firing on the docket for a decision that cannot complete, so the firing stops here,
	// before anybody is asked, and says why. Not a refusal: nobody said no, so no onDenied runs.
	// And the clock each stands under, for the same reason: a date the record does not hold is
	// a question that would never settle as its asker meant.
	// And the id each is asked under, which is the docket's to say: the one standing open, or a
	// new one where the last was answered (askingID).
	asked := map[int]task.GateQuestion{}
	for i, g := range t.AllGates() {
		if m, _ := g.ModeOf(); !m.Blocks() {
			continue
		}
		gname := g.NameIn(t.Name)
		id, err := ak.ID(ids.GateID(ak.Owner(), t.Name, gname, subjects))
		if err != nil {
			ak.Trace("%s: gate %s on %s: the docket could not be read, so nothing is asked: %v",
				t.Name, gname, subj, err)
			return firing.Verdict{}
		}
		q, err := ak.Question(t, g, id, ak.SpawnLabel(t, subjects), oc, subj)
		if err != nil {
			ak.Trace("%s: gate %s on %s: %v, so nothing is asked", t.Name, g.Name, subj, err)
			return firing.Verdict{}
		}
		asked[i] = q
	}

	for gi, g := range t.AllGates() {
		m, _ := g.ModeOf() // validated at AddTrigger
		gname := g.Name
		if gname == "" {
			gname = t.Name
		}
		if !m.Blocks() { // auto: passes without a resolver, and is on the firing's account as that
			mu.Lock()
			passed[gi] = launch.Passed{Gate: gname, How: launch.PassedAuto}
			mu.Unlock()
			continue
		}
		d := asked[gi]
		wg.Add(1)
		go func(gi int, g gate.Gate, d task.GateQuestion, gname string) {
			defer wg.Done()
			// A gate asks its question of a WORLD, and the answer applies to that world.
			// While the question stands, the subject's own subtree is watched beside it: the
			// moment the rule would no longer select the subject, the wait is cancelled with
			// that as its cause, the question leaves the docket saying so, and nothing was
			// decided — a moot question is not a refusal, so no onDenied runs.
			//
			// Not hypothetical: a merge proposal was swept to `state: stale` while its gate
			// stood open, the ballot already cast carried, and a branch the sweep had retired
			// was merged (git-issue 8wt1ta8r).
			// And while it stands, a date the question reads from the subject follows the
			// subject: whoever may edit the record moves the clock by editing the date. The
			// question's own record is moved, not re-posed, and only while it is pending.
			var follow func()
			if g.Deadline != nil && g.Deadline.AtFrom != "" && d.Deadline != nil {
				last := d.Deadline.At
				follow = func() {
					cur, ok, err := ak.Store.Get(subj)
					if err != nil || !ok {
						return
					}
					at, err := DateAt(cur.Payload, g.Deadline.AtFrom)
					if err != nil {
						ak.Trace("gate %s/%s on %s: the date moved to one no clock reads, so it stands at %s: %v",
							t.Name, gname, subj, last, err)
						return
					}
					want := at.UTC().Format(time.RFC3339Nano)
					if want == last {
						return
					}
					if ak.MoveDeadline == nil {
						return
					}
					if err := ak.MoveDeadline(d.Scope, d.ID, at); err != nil {
						ak.Trace("gate %s/%s on %s: moving its deadline to %s: %v", t.Name, gname, subj, want, err)
						return
					}
					ak.Trace("gate %s/%s on %s: its deadline moved from %s to %s", t.Name, gname, subj, last, want)
					last = want
				}
			}
			wctx, stop := ak.untilMoot(ctx, t, subj, follow)
			defer stop()
			res, err := ak.ask(wctx, fl, t, subj, d)
			ak.Trace("gate %s/%s on %s → %s by %s", t.Name, gname, subj, proceedWord(res.Proceed), res.By)
			if err == nil && res.Proceed {
				// Answered yes — about a subject the rule may have stopped selecting between
				// the asking and the answer. Then the yes is about work that will not be
				// taken, and the firing withdraws rather than acts.
				if subj != (entity.Ref{}) && !ak.Selects(t, subj) {
					ak.Trace("gate %s/%s: %s left the selection after it was answered → withdrawn", t.Name, gname, subj)
					mu.Lock()
					allProceed = false
					mu.Unlock()
					return
				}
				mu.Lock()
				passed[gi] = passedBy(gname, d.ID, res)
				mu.Unlock()
				return
			}
			mu.Lock()
			allProceed = false
			if err == nil { // answered, and the answer was no
				denied[gi] = firing.DeniedRecord(gname, res)
			}
			mu.Unlock()
		}(gi, g, d, gname)
	}
	wg.Wait()

	v := firing.Verdict{Asked: true, Proceed: allProceed}
	for gi := range t.AllGates() {
		if p, ok := passed[gi]; ok {
			v.Passed = append(v.Passed, p)
		}
		if d, ok := denied[gi]; ok && v.Denied == nil {
			v.Denied = d
		}
	}
	return v
}

// passedBy is a gate that asked and was passed, as its resolution says it was: on a ballot somebody cast, or on its
// default when the clock ran out. A resolution that is neither (a resolver set to let every
// question through) leaves How empty, which vouches for nothing.
func passedBy(gate, question string, res task.Resolution) launch.Passed {
	p := launch.Passed{Gate: gate, Question: question, Choice: res.Chosen()}
	switch {
	case res.By == task.ByDeadline:
		p.How = launch.PassedDeadline
	case res.Cast():
		p.How, p.By, p.Via, p.Authenticated = launch.PassedBallots, res.By, res.Via, res.Authenticated
	}
	return p
}

// untilMoot derives the context a firing waits on: cancelled, with the reason as its cause,
// the moment the rule would no longer select the subject. The subject's own subtree is
// watched, and stillSelects is asked on each change — it answers TRUE when it cannot tell,
// so a shutdown mid-read does not settle a live question on a guess.
//
// The cause is what the docket says: the registry renders it as the question's `why` when
// the last waiter leaves (task.Registry, dropReason), so a reader sees that the question
// stopped being about anything, in the rule's own terms, at the change that made it so.
//
// changed, when not nil, runs on each commit to the subject that leaves it selected: what a
// standing question reads from its subject (a date it settles at) is followed while it stands.
func (ak *Asker) untilMoot(ctx context.Context, t rules.Trigger, subj entity.Ref, changed func()) (context.Context, func()) {
	wctx, cancel := context.WithCancelCause(ctx)
	stop := func() { cancel(nil) }
	if subj == (entity.Ref{}) {
		return wctx, stop
	}
	st := match.SubtreeAt(subj.Segs()...)
	ch, unsub, err := ak.Store.WatchSubtree(st.Depth(), st.Path()...)
	if err != nil {
		return wctx, stop
	}
	go func() {
		defer unsub()
		for {
			select {
			case <-wctx.Done():
				return
			case _, ok := <-ch:
				if !ok {
					return
				}
				if !ak.Selects(t, subj) {
					cancel(fmt.Errorf("%s no longer selects %s, so the question it asked is moot", t.Name, subj))
					return
				}
				if changed != nil {
					changed()
				}
			}
		}
	}()
	return wctx, stop
}

// ask poses a firing's gate question and waits for its answer, for as long as the work it is
// about is not suspended. Each pose has a context of its own under the mootness context, so a
// suspension withdraws the question — the record goes orphaned with the suspension as its `why`
// and keeps its ballots and its deadline stamp — while the firing keeps its flight and waits for
// the lift. Then, if the rule still selects the subject, it asks the same question again under
// the same id, joining what was cast, with the time it had left on its clock. Mootness still ends
// a suspended firing, since the pose sits under it.
func (ak *Asker) ask(wctx context.Context, fl *firing.Flight, t rules.Trigger, subj entity.Ref, d task.GateQuestion) (task.Resolution, error) {
	tool := task.ToolUse{Name: "viff:trigger:" + t.Name}
	for withdrawn := false; ; {
		if !ak.awaitLift(wctx, t.Name, subj) {
			return task.Resolution{By: task.ByCancelled, Question: d}, context.Cause(wctx)
		}
		if withdrawn {
			if !ak.Selects(t, subj) {
				err := fmt.Errorf("%s no longer selects %s, so the question it asked is moot", t.Name, subj)
				return task.Resolution{By: task.ByCancelled, Question: d}, err
			}
			ak.resumeClock(d.ID)
		}
		pctx, cancel := context.WithCancelCause(wctx)
		done := fl.Posing(cancel)
		// Asked again once the pose is registered: a suspension landing between the wait above and
		// here has already walked the flights, and would otherwise be missed.
		if held := ak.Settled(t.Name, subj); len(held) > 0 {
			cancel(suspend.Error{IDs: held})
		}
		res, err := ak.Resolver.Resolve(pctx, d, tool)
		done()
		var susp suspend.Error
		if err != nil && wctx.Err() == nil && errors.As(context.Cause(pctx), &susp) {
			cancel(nil)
			ak.Trace("gate %s on %s: %v", d.ID, subj, susp)
			fl.SetWithdrawn(susp.IDs)
			withdrawn = true
			continue
		}
		fl.SetWithdrawn(nil)
		cancel(nil)
		return res, err
	}
}

// awaitLift waits until the work is not suspended, or ctx ends; false means it ended.
func (ak *Asker) awaitLift(ctx context.Context, rule string, subj entity.Ref) bool {
	for {
		lifted := ak.liftSignal() // before the question, so a lift in between still wakes it
		if len(ak.Settled(rule, subj)) == 0 {
			return true
		}
		select {
		case <-lifted:
		case <-ctx.Done():
			return false
		}
	}
}

// liftSignal is closed at the next lift.
func (ak *Asker) liftSignal() <-chan struct{} {
	ak.liftMu.Lock()
	defer ak.liftMu.Unlock()
	if ak.lifted == nil {
		ak.lifted = make(chan struct{})
	}
	return ak.lifted
}

// signalLift wakes everything waiting on a lift.
func (ak *Asker) SignalLift() {
	ak.liftMu.Lock()
	defer ak.liftMu.Unlock()
	if ak.lifted != nil {
		close(ak.lifted)
	}
	ak.lifted = make(chan struct{})
}

// resumeClock gives a withdrawn question the time it had left, from now.
func (ak *Asker) resumeClock(id string) {
	if err := mirror.ResumeDeadline(ak.Store, id, time.Now()); err != nil {
		ak.Logger.Warn("a withdrawn question's deadline could not be moved to its lift",
			"question", id, "err", err)
	}
}

func proceedWord(ok bool) string {
	if ok {
		return "proceed"
	}
	return "deny"
}

// readField is the value at a dotted field path in v, nil where anything along it is missing.
func readField(v entity.Payload, path string) entity.Payload {
	for _, seg := range strings.Split(path, ".") {
		v = entity.Get(v, seg)
	}
	return v
}

// CheckAnswerers refuses answerers that cannot carry a gate: a name that does not parse, a
// group or a place nothing stands at, or fewer people than the highest threshold.
func CheckAnswerers(store entity.Reader, answerers []string, need int, options []task.Option) error {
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
			if _, ok, gerr := store.Get(stands); gerr != nil || !ok {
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
