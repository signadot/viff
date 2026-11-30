// Package trigger is the ECA core: it observes the entity-viff, matches triggers
// against each change, gates the ones that match, and fires their actions. This is
// the loop that makes SDLC flows *emergent* — no one authors the path; it falls
// out of triggers reacting to state that other actions write.
//
// Two grammars carry the whole model, and keeping them apart is the point:
//
//	Match   — POINT-IN-TIME: which entities satisfy this right now. The atom, and the
//	          leaf of every Formula. A Subject and a flow address are bare Matches.
//	Formula — a Match asked of the viff instance's evolution: at two revisions for a cause (`on`),
//	          at one for a condition (`when`). Nothing composes it over time.
//
// Name entities at an instant → a Match; ask one of the store as it moves → a Formula. See
// docs/trigger-model.md.
package trigger

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// Trigger is one ECA rule — fully declarative (JSON-serializable, no Go closure), so a
// charter can be installed over the wire, persisted, or reflected as an entity, and the
// engine interprets it directly (there is no separate compiled form). When the Condition
// holds and every Gate resolves to proceed, the Action fires. Gates are conjunctive
// (all-of); an empty Gates fires with no approval.
//
//tony:schemagen=viff-trigger,notag,comment=Doc,lineComment=Note
type Trigger struct {
	// Doc and Note are the comments the rule was WRITTEN with — the lines above it, and the one
	// beside it — carried through the decode and re-encode a charter makes on its way into the
	// store. Nothing reads them and no rule acts on them; they are here so the record is the
	// rule as its author left it, reasons included.
	//
	// A rule is persisted from this struct (`persist` writes `t.ToTonyIR()`), so without them an
	// installed charter came back stripped of every comment except those inside a field carried
	// as a raw node — `action.patch` kept its notes and the lines above `name:` did not, which
	// is the arbitrary half of a document surviving that is worse than none of it.
	//
	// `tony:"-"` because they ride the NODE rather than being fields of the document: a head
	// comment wraps the value it precedes, a line comment sits on the value it follows. Codegen
	// leaves them out of the field set for the same reason (isCommentCarrier), so neither path
	// spells them as keys.
	//
	// Needs go-tony v0.0.142, which built the encode half of these annotations; before it they
	// captured on the way in and were dropped on the way out.
	Doc  []string `tony:"-"`
	Note []string `tony:"-"`

	// The per-FIELD comment carriers: <Field>Doc is the lines written above that field,
	// <Field>Note the one written beside its value.
	//
	// ConditionDoc is the reason the field form exists at all. A struct-level `comment=`
	// captures the comment on a struct's OWN node, and Condition has no generated codec to
	// capture it with (its codec is hand-written). The field-level form (go-tony v0.0.145) names
	// the field's VALUE instead, which exists whatever the value turns out to be.
	//
	// The Notes are the same argument for the other position. A struct-level `lineComment=`
	// carries the note beside the RULE (`- {name: r} # …` in a list); the note beside a FIELD's
	// value is a different place in the document, and a scalar field has no type of its own to
	// carry it — which is why `name: comment # this is a comment`, about as ordinary a line as a
	// charter contains, was the one comment that reached the store and came back missing.
	//
	// GatesDoc takes the comment above `gates:` AND the one above its first entry, which are one
	// comment: a block list begins at its first element, so both head the list. Every later
	// entry keeps its own, carried by Gate itself.
	//
	// `gating:` and `action:` are absent here on purpose: Gating and Action have generated
	// codecs of their own, so their struct-level comment=/lineComment= already carry both
	// positions. A second carrier on the field would capture the same lines twice.
	NameDoc       []string `tony:"-"`
	NameNote      []string `tony:"-"`
	StratumDoc    []string `tony:"-"`
	StratumNote   []string `tony:"-"`
	ConditionDoc  []string `tony:"-"`
	ConditionNote []string `tony:"-"`
	GatesDoc      []string `tony:"-"`
	GatesNote     []string `tony:"-"`

	Name string `tony:"field=name,comment=NameDoc,lineComment=NameNote"`
	// Stratum names the level this rule lives in — a trigger:strata:<name> entity carrying
	// the pattern its subject must fall inside, and the level a derive must climb above.
	// Empty is the IMPLICIT stratum: unordered, checked against nothing, which is exactly
	// what every rule written before strata existed means. See stratum.go.
	Stratum   string    `tony:"field=stratum,omitzero,comment=StratumDoc,lineComment=StratumNote"`
	Condition Condition `tony:"field=condition,comment=ConditionDoc,lineComment=ConditionNote"`
	// conjunctive (all must proceed)
	Gates []Gate `tony:"field=gates,omitzero,comment=GatesDoc,lineComment=GatesNote"`
	// Gating groups the two facts about a rule's OWN gates: which they are, and who answers
	// them. `gates:` at the top level still works and means `gating: {gates: …}` — the two
	// are one field read two ways, not two fields that can disagree, and writing both is
	// refused rather than merged.
	//
	// It exists because a resolver had nowhere to be named for a FIRING's gates. A spawn
	// says `resolver:` for the run it starts; a rule had no counterpart, so the named door
	// was open on one side of the design and shut on the other.
	Gating *Gating       `tony:"field=gating,omitzero"`
	Action action.Action `tony:"field=action"`
	// OnDenied is what a NO means for the subject: the action applied when the rule's gates
	// refuse, about the same subject the firing was about. It is the other branch of the
	// gates' verdict, beside Action: a yes runs Action, a no runs OnDenied, and a question
	// nobody settled (an answerer unreached, a subject that left the selection) runs neither.
	//
	// It exists because a denied firing otherwise writes nothing at all, so the subject is
	// left in the state that asked the question. Any later commit that touches it re-selects
	// it, the rule fires again, and the gate asks again — a new question, about what somebody
	// already answered. The latch a well-formed rule carries lives in Action, and on a deny
	// Action never runs.
	//
	// ONE PER RULE, AND IT RUNS ONCE PER DENIED FIRING, whichever gates refused and however
	// many did. Which gate refused, on which option and by whom is what its expressions read
	// as `denied` (deniedRecord), so a rule whose gates refuse for different reasons writes
	// the reason down rather than carrying an action for each.
	//
	// It is an ordinary action and not a completion hook: it needs no spawn, and its own
	// onDone/onFailed/onCancelled are its spawn's. Its chain is `<rule>.onDenied`.
	//
	// A gate's own `onDenied` (Gate.OnDenied) is the older spelling of this field, still read
	// where it says the same thing: see Denied.
	OnDenied *action.Action `tony:"field=onDenied,omitzero"`

	// Task is the task whose tools installed the rule, or "" for one a person or the system
	// installed. TaskEnvironment is what that task could hand on when it installed the rule, its
	// launch less installing charters: the rule's spawns stay within it (the viff daemon checks
	// it as each one fires) for as long as the rule stands, whatever becomes of the task's own
	// record. Both are the record's, beside the spec and never in it, so no file can claim them;
	// written with the rule and read back with it.
	Task            string               `tony:"-"`
	TaskEnvironment *systems.Environment `tony:"-"`
}

// Gating is a rule's own gates.
//
//tony:schemagen=viff-gating,notag,comment=Doc,lineComment=Note
type Gating struct {
	// Doc and Note are the comments this was WRITTEN with — the lines above it, and the one
	// beside it. See Trigger.Doc: they ride the node rather than being fields of the document,
	// and they exist so a charter read back is the one its author wrote.
	Doc  []string `tony:"-"`
	Note []string `tony:"-"`
	// The per-field carriers, as on Trigger: a scalar field has no type of its own to hold
	// what was written about it.
	GatesDoc  []string `tony:"-"`
	GatesNote []string `tony:"-"`
	Gates     []Gate   `tony:"field=gates,omitzero,comment=GatesDoc,lineComment=GatesNote"`
}

// AllGates is the rule's gates however they were written.
func (t Trigger) AllGates() []Gate {
	if t.Gating != nil && len(t.Gating.Gates) > 0 {
		return t.Gating.Gates
	}
	return t.Gates
}

// deniedField is the field a rule's refusal action is written under, and the segment its chain
// descends by: `<rule>.onDenied`.
const deniedField = "onDenied"

// Denied is the rule's onDenied however it was written: the rule's own, or the one its gate
// carries, which is the older spelling. nil where the rule says nothing about a no.
//
// The two are one field read two ways, as `gates:` and `gating.gates` are, and a rule that
// writes both is refused rather than merged. The gate's spelling is read only where it means
// what the rule's does — ONE action, run when the rule's gates refuse:
//
//   - one gate carries it, and
//   - every gate that asks is that gate.
//
// Anything else said something the rule's field cannot: two gates with an action each, or a
// gate that asks beside one whose refusal alone had a consequence. Those are refused with what
// to write, because reading them as the rule's would run an action on a refusal its author gave
// none.
func (t Trigger) Denied() (*action.Action, error) {
	var carrier = -1
	var carriers []string
	gates := t.AllGates()
	for i, g := range gates {
		if g.OnDenied == nil {
			continue
		}
		carrier = i
		carriers = append(carriers, g.nameIn(t.Name))
	}
	if t.OnDenied != nil {
		if len(carriers) > 0 {
			return nil, fmt.Errorf("onDenied is written twice — on the rule and on gate %q. They are "+
				"one field read two ways; keep the rule's", carriers[0])
		}
		return t.OnDenied, nil
	}
	switch len(carriers) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, fmt.Errorf("gates %s each carry an onDenied, and a rule has one: it runs once "+
			"when its gates refuse, whichever did. Write one `onDenied` on the rule, beside "+
			"`action`; which gate refused is `denied.gate` in its expressions "+
			"(`patch: {rejectedAt: .[denied.gate]}`)", strings.Join(carriers, ", "))
	}
	for i, g := range gates {
		if i == carrier {
			continue
		}
		if m, err := g.mode(); err == nil && m.Blocks() {
			return nil, fmt.Errorf("gate %q carries an onDenied and gate %q, which also asks, carries "+
				"none: a rule's onDenied runs when its gates refuse, whichever did. Write it on the "+
				"rule, beside `action`; which gate refused is `denied.gate` in its expressions",
				carriers[0], g.nameIn(t.Name))
		}
	}
	return gates[carrier].OnDenied, nil
}

// denied is Denied for a rule that was vetted: the action, or nil.
func (t Trigger) denied() *action.Action {
	a, _ := t.Denied()
	return a
}

// nameIn is the gate's name in rule: its own, or the rule's where it has none.
func (g Gate) nameIn(rule string) string {
	if g.Name == "" {
		return rule
	}
	return g.Name
}

// Condition is the ECA "cause": what the firing is about, and what fires it. Subject and
// When are grouped rather than nested because the Subject is resolved at the instant When
// fires — there is no subject before the match — yet neither field owns the other. Two
// halves of "about Y, when X", in two DIFFERENT grammars: Subject is point-in-time, When
// is temporal.
//
// The REQUIRED half is the Subject. An implicit subject — "whatever entity the when
// matched" — reads fine on a when that names one place, and has no coherent general
// meaning at all: `demo.*.*` already spans many, and a disjunctive when (`!or [a.b.c,
// {path: "d.e.*"}]`) makes it plain, since "the matched entity" answers *which entity
// fired* when the question is *what is this rule about*. A trigger that acts on whichever
// disjunct happened to fire is not a rule anyone wrote down.
//
//tony:schemagen=viff-condition,notag,codec=custom
type Condition struct {
	// SubjectDoc/OnDoc/WhenDoc are the comments written above those three fields, and the
	// Notes the ones written beside their values.
	//
	// They are captured and re-emitted by Condition's OWN codec (tonycodec.go), which is what
	// this case needs and the annotations cannot supply: `comment=` is emitted by codegen, and
	// codegen writes no codec for a `codec=custom` type. Every other comment in a charter is
	// carried either by the value's type or by the field holding it in a GENERATED parent; a
	// field of a hand-written codec has neither, so the codec does it by hand.
	SubjectDoc  []string `tony:"-"`
	SubjectNote []string `tony:"-"`
	OnDoc       []string `tony:"-"`
	OnNote      []string `tony:"-"`
	WhenDoc     []string `tony:"-"`
	WhenNote    []string `tony:"-"`

	// Subject is what the firing is ABOUT, selected at the fire instant — never
	// accumulated, so it carries no temporal operators. An address names one entity; a
	// system+kind selector is a pattern — the changed entity when there is no When,
	// otherwise the firing's own subject (a reflected task's `flow`) when it carries
	// one, else the SET of matching entities in the store, one action per member.
	Subject match.Match `tony:"field=subject"`
	// On is the CAUSE, as a rising edge of a store predicate: the trigger fires at the commit
	// where `on` first holds, having not held at the commit before. Optional.
	//
	// It is the same grammar as When and evaluated the same way — a predicate over the store,
	// satisfied when something matching it exists — differing only in WHEN it is asked. `on`
	// is asked twice, at C-1 and at C, and fires on ¬P → P. `when` is asked once, at C, and
	// gates. Cause and condition, in one language, told apart by edge and level.
	//
	// A trigger carrying one dispatches by that rule and by nothing else: the subject is a
	// selection over the store at C, one firing per member, and a change to a subject entity
	// is not a cause. A trigger without one keeps the older dispatch (below), which is what
	// every charter written so far relies on.
	//
	// Two consequences worth knowing before writing one. An EDGE DOES NOT RE-FIRE while it
	// stays true: `on: {path: "demo.pr.*", value: {stage: reviewed}}` rises when the
	// first PR reaches `reviewed` and says nothing about the second, because the predicate was
	// already true. And an `on` trigger does NOT act on the backlog — installed over a viff instance
	// where its predicate already holds, there is no rising edge to observe, where a
	// subject-dispatched trigger acts on everything already standing (see the level-triggered
	// seed in docs/change-events.md).
	On *match.Formula `tony:"field=on,omitzero"`
	// When fires the trigger. Its atom form is a single match, dispatched on the edge of
	// one change event; temporal operators relate the viff instance's evolution instead.
	//
	// Optional, and an omitted When IS the Subject: the ordinary rule reacts to the thing it
	// is about ("when a pr goes open, review that pr"), so saying the same match twice would
	// be the common case paying for the general one. A When is what a trigger adds when the
	// cause and the subject come apart — a completion trigger firing on `task:instance`
	// but acting on the PR, or one change advancing a whole selected set.
	When *match.Formula `tony:"field=when,omitzero"`
}

// validate reports whether the condition is installable. It is deliberately strict: the
// subject is what every other part of a firing is stated relative to, and the "when" is where
// complexity hides, so a charter that cannot mean what it says fails at install rather than
// silently matching nothing.
func (c Condition) validate() error {
	if err := c.validateOn(); err != nil {
		return err
	}
	if len(c.Subject) == 0 {
		return fmt.Errorf(`condition.subject required: a trigger has to say what it acts on, ` +
			`because nothing else in it does — the action has no target of its own, and a when ` +
			`that spans places has no one entity to inherit. Name it ("demo.pr.1"), or select ` +
			`with a glob ("demo.pr.*"). A subject alone is a complete condition: it fires ` +
			`on changes to what it names`)
	}
	if err := c.Subject.Validate(); err != nil {
		return fmt.Errorf("condition.subject: %w", err)
	}
	// A read inside the subject's predicate: its shape, and the one thing it may not address.
	// Checked here so a rule that cannot mean what it says fails at install, where its author
	// is, rather than at a firing they are not watching.
	if err := checkConditionReads(c.Subject); err != nil {
		return fmt.Errorf("condition.subject: %w", err)
	}
	if c.On != nil {
		// The cause is `on`, and validateOn has already checked what the edge rule reads. A
		// `when` beside it is the level guard, checked below like any other.
		if c.When == nil {
			return nil
		}
	} else if c.When == nil {
		// The subject is the cause too: this fires on changes to what it is about, one firing
		// per change, so the subject is never asked to select a set out of the store and needs
		// no definite place. `demo.*.*` is a complete condition — every node there that
		// changes, about the one that changed.
		return nil
	}
	if c.On == nil {
		_, names := c.Subject.Names()
		if !names && !c.Subject.Selects() {
			return fmt.Errorf(`condition.subject must be a path beginning with a literal ("demo.pr.1", ` +
				`"demo.pr.*") when the condition has its own when: the change that fires is not the ` +
				`subject then, so the subject selects out of the store, and a selection starts at a place`)
		}
	}
	if !c.When.IsMatchAtom() {
		return fmt.Errorf("condition.when carries temporal operators, which are not evaluated " +
			"yet: a temporal when has no change to dispatch on, so it needs a long-lived monitor " +
			"over the subtrees it reads (see docs/reference/condition.md). Use a point-in-time " +
			"match here; a gate's threshold and its clock are `need:` and `deadline:` on the gate")
	}
	if err := c.When.Req.Facts.Validate(); err != nil {
		return fmt.Errorf("condition.when: %w", err)
	}
	return nil
}

// validateOn checks the cause half of the condition. An `on` trigger dispatches by the edge
// rule, so what it needs is exactly what that rule reads: a predicate the store can answer at
// two revisions, a subject that selects, and a system to watch.
func (c Condition) validateOn() error {
	if c.On == nil {
		return nil
	}
	if !c.On.IsMatchAtom() {
		return fmt.Errorf("condition.on carries temporal operators, which are not evaluated " +
			"yet: `on` is a store predicate asked at two revisions, so it has to be answerable " +
			"at one. Use a point-in-time match; a gate's threshold and its clock are `need:` " +
			"and `deadline:` on the gate")
	}
	if err := c.On.Req.Facts.Validate(); err != nil {
		return fmt.Errorf("condition.on: %w", err)
	}
	if !c.On.Req.Facts.Selects() {
		return fmt.Errorf("condition.on needs a path beginning with a literal: it names the subtree " +
			"whose changes are the cause, and a watch cannot be opened on a wildcard at the top")
	}
	_, names := c.Subject.Names()
	if !names && !c.Subject.Selects() {
		return fmt.Errorf(`condition.subject must be a path beginning with a literal ("demo.pr.1", ` +
			`"demo.pr.*") when the condition has an ` + "`on`" + `: the cause is not the subject then, ` +
			`so the subject selects out of the store, and a selection starts at a place`)
	}
	return nil
}

// Gate is one decision point on a trigger firing. A trigger's gates are conjunctive — every
// one must resolve positively for the action to fire (e.g. a deploy needing both a security
// and a release-manager approval). Each poses a QUESTION with two options unless it says
// otherwise: `need` is how many ballots `proceed` takes, `options` names outcomes of the
// gate's own, and `deadline` says how long the question stands and what it settles on when
// the clock passes. A gate that says none of these is answered by one person, yes or no.
//
//tony:schemagen=viff-trigger-gate,notag,comment=Doc,lineComment=Note
type Gate struct {
	// Doc and Note are the comments this was WRITTEN with — the lines above it, and the one
	// beside it. See Trigger.Doc: they ride the node rather than being fields of the document,
	// and they exist so a charter read back is the one its author wrote.
	Doc  []string `tony:"-"`
	Note []string `tony:"-"`
	// The per-field carriers, as on Trigger.
	NameDoc  []string `tony:"-"`
	NameNote []string `tony:"-"`
	ModeDoc  []string `tony:"-"`
	ModeNote []string `tony:"-"`
	Name     string   `tony:"field=name,omitzero,comment=NameDoc,lineComment=NameNote"`
	// auto | ask. Empty is auto, unless the gate carries a threshold, options or a
	// deadline, which only make sense for a question somebody is asked; then it is ask.
	Mode string `tony:"field=mode,omitzero,comment=ModeDoc,lineComment=ModeNote"`
	// Need is how many ballots settle `proceed`; one `deny` still refuses. It is the short
	// spelling of `options: [{id: proceed, need: N}, {id: deny, need: 1}]`, and the two
	// are not written together.
	Need int `tony:"field=need,omitzero"`
	// Options are the gate's own outcomes, each with its threshold, for a question that is
	// not yes or no — or one where a refusal takes more than one voice. Ordered: the first
	// to reach its threshold settles the question.
	Options []task.Option `tony:"field=options,omitzero"`
	// Deadline is how long the question stands, and the option it settles on when the clock
	// passes with none at its threshold. An empty default settles on nothing, which the
	// firing reads as a refusal nobody made.
	Deadline *task.Deadline `tony:"field=deadline,omitzero"`
	// Pose is the question in WORDS, and the only thing on a gate that is written for a person
	// rather than for the engine. Everything else a question carries says who asked and how it
	// settles; a name and an address are not what somebody deciding needs to read.
	//
	// It is expanded against the subject the firing settled on, with go-tony's expressions:
	//
	//	pose: "Deploy *$[subject.value.title]* ($[subject.value.changes] changes) to staging?"
	//
	// Expanded HERE, at the firing, and carried as words: the presenter that shows it — a
	// docket, Slack, a resolver — may hold no grant on the subject, and the sentence has to say
	// what the rule saw rather than what the subject looks like by the time somebody reads it.
	// Text with no expression in it is text.
	Pose string `tony:"field=pose,omitzero"`
	// Answerers is who the question is held out to, when the gate says: grantees, the way a
	// grant names them — a person, a kind (`user`, `agent`), `*`, a group's or a resolver's
	// address. Written as the question's `read-write` grant when it is posed, in place of the
	// docket's default, so a gate naming oscar is oscar's to answer and the charter's owner's,
	// who co-owns what their rule asked. `need` is how many of them it takes.
	Answerers []string `tony:"field=answerers,omitzero"`
	// AnswerersFrom names the field of the SUBJECT'S value that says who else is asked: a dotted
	// path (`answerers`, `review.by`) holding one grantee or a list of them. Read at the firing,
	// added to Answerers, and held to exactly the checks Answerers is held to at install — a
	// name the grammar reads, a group or a resolver that stands, a threshold somebody can meet.
	// It is how a record that ASKS names whom: one standing rule poses every ask, and each ask
	// says who it is for. A record without the field says nothing, and the question is the
	// gate's own names' — or open, where the gate names nobody either.
	//
	// A field and not an expression, deliberately: who gets asked is adjacent to authority, and
	// the expression language that words a `pose` is not what should decide it — the same line
	// a spawn's `tools` and `virtualKey` hold, which are never expanded.
	AnswerersFrom string `tony:"field=answerersFrom,omitzero"`
	// Labels ride on the gate's question — `team: payments` — for whoever watches asks to match
	// on. Words the charter's author and the resolvers agree on; viff routes nothing by one.
	Labels map[string]string `tony:"field=labels,omitzero"`
	// OnDenied is the OLDER SPELLING of the rule's onDenied (Trigger.OnDenied), kept so a
	// charter written before that field reads as it did. Nothing applies it from here: a no
	// is the gates' verdict and what follows it is the rule's, so the rule reads it
	// (Trigger.Denied), and only where it says what the rule's own field would. New charters
	// write `onDenied` on the rule, beside `action`.
	OnDenied *action.Action `tony:"field=onDenied,omitzero"`
}

// validate refuses a gate whose question cannot be posed as written. Every refusal names
// the spelling that would work, because each of these is a plausible thing to write.
func (g Gate) validate() error {
	if g.Need < 0 {
		return fmt.Errorf("need %d: a threshold is at least one", g.Need)
	}
	if err := task.CheckLabels(g.Labels); err != nil {
		return err
	}
	if g.Pose != "" && g.Mode == "auto" {
		return fmt.Errorf("`pose` is the words a question is asked in, and an auto gate asks " +
			"nobody: leave the mode off, or say `mode: ask`")
	}
	if g.Need > 0 && len(g.Options) > 0 {
		return fmt.Errorf("`need` and `options` are written together; a threshold per " +
			"option is spelled on the option")
	}
	seen := map[string]bool{}
	for _, o := range g.Options {
		if o.ID == "" {
			return fmt.Errorf("an option has no id")
		}
		if seen[o.ID] {
			return fmt.Errorf("option %q is written twice", o.ID)
		}
		seen[o.ID] = true
		if o.Need < 0 {
			return fmt.Errorf("option %q: need %d: a threshold is at least one", o.ID, o.Need)
		}
	}
	if g.Deadline != nil && g.Deadline.At != "" {
		return fmt.Errorf("deadline `at:` is the engine's, resolved from `atFrom` at the firing; " +
			"a rule says where the date is (`atFrom: by`) or how long it stands (`within: \"24h\"`)")
	}
	if g.Deadline != nil && g.Deadline.AtFrom != "" {
		if g.Deadline.Within != "" {
			return fmt.Errorf("deadline has both `within` and `atFrom`: a clock runs from when it is " +
				"posed or to a date the record says, not both")
		}
		if !fieldPath(g.Deadline.AtFrom) {
			return fmt.Errorf("deadline atFrom %q: a field of the subject's value, dotted "+
				"(`by`, `review.due`)", g.Deadline.AtFrom)
		}
	}
	if g.Deadline != nil && g.Deadline.AtFrom == "" {
		d, err := g.Deadline.After()
		if err != nil {
			return fmt.Errorf("deadline: %w (within is a duration, such as 24h or 90m)", err)
		}
		if d <= 0 {
			return fmt.Errorf("deadline: within %q: a deadline is in the future", g.Deadline.Within)
		}
	}
	if g.Deadline != nil {
		if dflt := g.Deadline.Default; dflt != "" {
			opts := g.options()
			if opts == nil {
				opts = task.DefaultOptions()
			}
			if _, ok := task.Need(opts, dflt); !ok {
				return fmt.Errorf("deadline default %q is not one of this gate's options (%s)",
					dflt, strings.Join(task.OptionIDs(opts), ", "))
			}
		}
	}
	// A RULE'S GATE IS ASKED BY ITS RULE, which acts for nobody: $principal would name no one.
	if task.NamesPrincipal(g.Answerers) {
		return fmt.Errorf("answerers: %s is whom a task acts for, and a rule's own gate is asked by "+
			"the rule; name who answers, or read them from the subject (`answerersFrom`)", task.PrincipalAnswerer)
	}
	if g.AnswerersFrom != "" {
		if _, ok := g.answerersPath(); !ok {
			return fmt.Errorf("answerersFrom %q: a field of the subject's value, dotted "+
				"(`answerers`, `review.by`)", g.AnswerersFrom)
		}
	}
	if g.asks() && strings.EqualFold(g.Mode, "auto") {
		return fmt.Errorf("mode auto asks nobody, so a threshold, options, a deadline or " +
			"answerersFrom have nothing to settle; drop them or drop the mode")
	}
	return nil
}

// mode resolves the gate's mode. Empty is auto, unless the gate carries a
// threshold, options or a deadline — a question shaped for somebody to answer — and then it
// is ask.
// Mode is how a rule's gate decides: `auto` passes the firing without asking, and `ask` poses a
// question and waits. A rule's gate is viff's own (the firing's), so these are viff's words and
// not the runner's.
type Mode string

const (
	ModeAuto Mode = "auto"
	ModeAsk  Mode = "ask"
)

// Blocks reports whether the mode holds the firing for somebody: ask does, auto does not.
func (m Mode) Blocks() bool { return m != ModeAuto }

func (g Gate) mode() (Mode, error) {
	m := g.Mode
	if m == "" && g.asks() {
		m = "ask"
	}
	return ParseMode(m)
}

// asks reports whether the gate says anything that only a posed question can honour: how it
// settles, or the words it is asked in.
func (g Gate) asks() bool {
	return g.Need > 0 || len(g.Options) > 0 || g.Deadline != nil || g.Pose != "" || g.AnswerersFrom != ""
}

// answerersPath is AnswerersFrom as the segments it reads, and false where it names no field.
func (g Gate) answerersPath() ([]string, bool) {
	if !fieldPath(g.AnswerersFrom) {
		return nil, false
	}
	return strings.Split(g.AnswerersFrom, "."), true
}

// fieldPath reports whether p names a field of a subject's value: dotted, no empty segment.
func fieldPath(p string) bool {
	if p == "" {
		return false
	}
	for _, s := range strings.Split(p, ".") {
		if s == "" {
			return false
		}
	}
	return true
}

// readField is the value at a dotted field path in v, nil where anything along it is missing.
func readField(v entity.Payload, path string) entity.Payload {
	for _, seg := range strings.Split(path, ".") {
		v = entity.Get(v, seg)
	}
	return v
}

// options is what the gate's question offers: its own options when it names them, the two
// default ones with `proceed` at the threshold `need` asks for, or nothing — the default
// two, one ballot each — when it says neither.
func (g Gate) options() []task.Option {
	if len(g.Options) > 0 {
		return g.Options
	}
	if g.Need > 1 {
		return []task.Option{{ID: task.Proceed, Need: g.Need}, {ID: task.Deny, Need: 1}}
	}
	return nil
}

// occasion is what an action needs to know about the firing it is running for. It exists
// because two revisions live here that are easy to conflate, and conflating them is a real bug
// rather than a tidiness question:
//
//	parent — the causal PARENT, for the throttle: the commit this firing's writes descend from.
//	         It is deliberately 0 when the firing begins a fresh chain — a gate paced it, or the
//	         waking commit did not change this subject (see causeFor).
//	commit — the commit that CAUSED this firing. Never zeroed for pacing: a gated firing still
//	         happened because of one particular commit, and that commit is the state the rule
//	         was evaluated against, which is what subject.value must be read at and what
//	         subject.commit names.
//
// Before this they were one field and `parent` won, so a firing held at a gate reported no
// causing commit at all.
type occasion struct {
	// ev is the CHANGE, carried for a completion hook, whose references read the task's
	// payload rather than the subject's (see refSource). Zero for a subject-dispatched firing,
	// where the change is a doorbell and nothing reads it.
	ev entity.Event
	// commit is the causing commit, with its per-entity changes — so a subject that was itself
	// changed by it yields its payload at C for free, and only a fan-out member that did NOT
	// change costs a read at a revision.
	commit entity.Commit
	parent int64
	// snap is the firing's snapshot of the viff instance at that commit, taken at most once and shared
	// by everything in the action that needs one. A pointer, because an occasion is copied
	// down the action tree and the whole point is that the copies agree.
	//
	// One per FIRING rather than one per reference: Store.AsOf answers by replaying the log to
	// that commit, so an action with three path reads would otherwise pay three replays to learn
	// three things about one world — and, worse, could learn them about three different ones if
	// the replays were not pinned to the same revision. They are, so this is about cost; and the
	// cost is real: see within.
	snap *snapCache
	// within is the places that snapshot holds — firingWithin, computed from the rule. Empty
	// reads the whole viff instance, which is what a rule reading a place it cannot name leaves as the
	// only safe answer.
	within [][]string
	// reader is the store this firing reads through: the engine's, as the rule that is
	// firing, so what a reference resolves to is what the rule's owner may read. nil reads as
	// the engine itself.
	reader entity.Store
	// passed is the gates this firing passed, set once they all have and before its action is
	// applied: what the rule's own spawn carries as launch.Spec.Passed. Empty for a completion
	// hook and for a sequence's steps, which no gate was asked about when they start.
	passed []launch.Passed
	// denied is the refusal this occasion's action is the consequence of (deniedRecord), set for
	// a rule's onDenied and nil for everything else. It is what that action's own patch and
	// spawn read as `denied`; its sequence's steps and its spawn's hooks start later, off a
	// task's end, and do not carry it.
	denied map[string]any
	// begun says the work this occasion is part of is counted as work that may launch (begin),
	// by whoever started it, until that returns: an action applied under it does not ask again.
	begun bool
}

// refDenied is the name a rule's onDenied reads its refusal by, and the parts of the record.
const (
	refDenied        = "denied"
	deniedPartGate   = "gate"
	deniedPartOption = "option"
	deniedPartBy     = "by"
)

// deniedRecord is what `denied` is bound to in a rule's onDenied: the gate that refused, the
// option the question settled on (`deny`, or one of the gate's own that is not `proceed`), and
// who settled it, as the resolution says (task.Resolution.By).
func deniedRecord(gate string, res task.Resolution) map[string]any {
	return map[string]any{deniedPartGate: gate, deniedPartOption: res.Chosen(), deniedPartBy: res.By}
}

// bindDenied adds `denied` to what an action's expressions read, where the occasion is a
// refusal's. Set over a payload field of the same name, as `subject` is: in an onDenied the name
// is the refusal's, and the subject's own field is `subject.value.denied`.
func (oc occasion) bindDenied(b launch.Binding) launch.Binding {
	if oc.denied != nil {
		b[refDenied] = oc.denied
	}
	return b
}

// reads is the store the occasion's reads go through.
func (oc occasion) reads(e *Engine) entity.Store {
	if oc.reader != nil {
		return oc.reader
	}
	return e.store
}

// snapCache is a snapshot taken lazily and at most once. A charter that never reads at a
// revision never takes one.
type snapCache struct {
	once sync.Once
	snap entity.Snapshot
	err  error
}

// snapshot returns the firing's view of the viff instance at the commit that caused it.
func (oc occasion) snapshot(e *Engine) (entity.Snapshot, error) {
	if oc.commit.Rev == 0 {
		return nil, fmt.Errorf("this firing has no causing commit to read at, so there is no " +
			"revision to be as of. A completion hook reads at the head, the viff instance as it is when " +
			"its task ends")
	}
	if oc.snap == nil {
		return oc.reads(e).AsOf(oc.commit.Rev, oc.within...) // no cache wired: correct, just unshared
	}
	oc.snap.once.Do(func() {
		oc.snap.snap, oc.snap.err = oc.reads(e).AsOf(oc.commit.Rev, oc.within...)
	})
	return oc.snap.snap, oc.snap.err
}

// firingWithin is the places a firing's snapshot must hold: every place the rule reads anywhere
// — its condition's subtrees, and the literal prefix of every path read in its action, its gates
// and its hooks (Trigger.outsideReads). Nil is the whole viff.
//
// IT IS WHAT MAKES A FIRING AFFORDABLE, and the difference is not small. A whole-viff snapshot
// costs the log replay to that commit and grows with the store — measured at seconds once a few
// thousand commits have landed, against tens of milliseconds for a narrowed one, which is flat.
// A firing that read the whole viff instance paid for every entity its rule cannot see, on a store that
// only grows, against a read budget that does not (entity.sessionBudget).
//
// A PREFIX rather than the address, so what it names is a SUPERSET of what the reads can reach:
// an address with an expression in it (`[demo, pr, .[id]]`) narrows to the place it stands in,
// and the expression is resolved inside that. A read whose FIRST segment is templated names no place at all, and there
// the snapshot is taken whole — narrowing to what could not be worked out would answer "nothing"
// for a read that should have found something, which is the one failure worth paying seconds to
// avoid.
func firingWithin(t Trigger) [][]string {
	var out [][]string
	place := func(segs []string) bool {
		if len(segs) == 0 {
			return false
		}
		for _, s := range segs {
			// A segment that is a reference is not a place until the firing resolves it, and
			// `demo."$[kind]".x` narrowed to `demo."$[kind]"` is a narrowing to nothing at all.
			// Any dollar at all, rather than a well-formed expression: reading the whole viff instance
			// for a place named `$5` is the cheap way to be wrong here.
			if strings.Contains(s, "$") {
				return false
			}
		}
		out = append(out, segs)
		return true
	}
	for _, st := range t.reads() {
		if !place(st.Path()) {
			return nil
		}
	}
	// The action's reads, its gates' and its hooks', by walking the rule's own document — so a
	// new place to hold one cannot quietly escape this. An error is NOT ignored here, unlike in
	// outsideReads, where a read it cannot resolve merely goes undeclared: here the same silence
	// would narrow that read's own place away and answer it with nothing.
	doc, err := t.ToTonyIR()
	if err != nil {
		return nil
	}
	specs, err := refs.ReadTargets(doc)
	if err != nil {
		return nil
	}
	for _, sp := range specs {
		if !place(sp.Place().Segs()) {
			return nil
		}
	}
	return out
}

// Action is what a trigger does when it fires

// apply runs the action once per resolved subject: apply the Set (a state transition on
// that subject) then spawn (if any). chain is this action's kpath inside its trigger (the
// trigger name at the top, `review.onDone` for a hook), used to derive the spawned task
// id. Writing entities advances state — which wakes the next trigger, closing the loop.
// It returns the first subject's failure, if any. A fan-out still attempts every subject —
// one member's bad reference must not stop the others — but the error is reported rather
// than only traced, so a caller that has somewhere to record it (a completion hook, which
// knows the task it belongs to) can persist it instead of dropping it into the log.
func (e *Engine) applyAction(a action.Action, chain string, oc occasion, subjects []entity.Ref, src refs.RefSource) error {
	// AN ACTION THAT WOULD LAUNCH IS REFUSED WHOLE WHILE ITS CHARTER IS BEING TAKEN DOWN, its
	// write with its launch: a hook's as a firing's. Asked under the lock the closing is set
	// under and counted until this returns, so a close waits for a launch that began (Close),
	// and for the steps of a sequence that run off it here.
	if (a.Spawn != nil || len(a.Seq) > 0) && !oc.begun {
		if !e.begin() {
			return ErrClosing
		}
		defer e.work.Done()
		oc.begun = true
	}
	var first error
	for _, subj := range subjects {
		h, err := e.applyOne(a, chain, oc, subj, src)
		if errors.Is(err, errHeld) {
			continue // held, not failed: the hold's end owes the subject its evaluation (reconsider)
		}
		if errors.Is(err, errParked) {
			continue // written, and its launch waits for a suspension to lift
		}
		if err != nil {
			if first == nil {
				first = err
			}
			// Kept on the rule, for its author: this is the one place every action passes
			// through, a rule's own and a hook's and a gate's onDenied alike.
			e.failed(chain, subj, err)
			continue // this subject does not advance
		}
		// A sequence starts once the carrier's own write has landed. It cannot also have
		// spawned (validate rejects spawn+seq), so there is nothing in flight to race.
		if len(a.Seq) > 0 && h == nil {
			// The steps start as the ones before them finish, which may be long after the gate
			// was answered: what it passed is the rule's own spawn's to carry, and not theirs.
			steps := oc
			steps.passed = nil
			steps.denied = nil // as passed: the first step would have it and the rest would not
			e.startSeq(chain, a, steps, subj, src)
		}
	}
	return first
}

// applyOne is apply for exactly one subject: the write, then the spawn. It returns the
// spawned task (nil when the action starts none) and the write's error, which is what lets
// a sequence tell "this element is running" from "this element is already finished" — the
// distinction advanceSeq turns on.
func (e *Engine) applyOne(a action.Action, chain string, oc occasion, subj entity.Ref, src refs.RefSource) (task.Handle, error) {
	// A HOOKED SPAWN HOLDS ITS SUBJECT. An action whose spawn carries a completion hook takes a
	// claim on (action, subject) before it writes anything, and the rule does not fire about
	// the subject again until the hook has run: applyHook releases the claim on every path out,
	// and nothing else does. The hook reads the subject as it is when the task ends, so what the
	// firing wrote beside its spawn is what the hook finds — a firing in between would have
	// written over it. The repo-charters `propose` rule writes the `seen` it asked about; fired
	// again while the question stood, it would move that to a `seen` nobody was asked about.
	//
	// It is a sequence's run claim (claimRun), at this action's own chain: create-only in the
	// store, so two firings that race settle there, and durable, so a restart finds it and
	// pays what it is owed where no task is left to (Settle). fireOne asks the
	// same question before the gates (heldForHook); this is the answer that cannot be raced.
	hooked := a.Hooked()
	if hooked && !e.claimRun(chain, subj, entity.Obj{mirror.ClaimOfField: mirror.ClaimOfSpawn, "occurrence": oc.commit.Rev}) {
		e.tracef("trigger %s: a task of this action holds %s until its hook has run; not firing", chain, subj)
		return nil, errHeld
	}
	h, err := e.applyClaimed(a, chain, oc, subj, src)
	// A claim outlives this call only on a task that will end: one started, or parked for a
	// suspension to lift (launchSpawn), which starts then. Anything else — a reference that did
	// not resolve, a write refused, no spawner — leaves no task to release it.
	if hooked && h == nil && !errors.Is(err, errParked) {
		e.releaseRun(chain, subj)
	}
	return h, err
}

// errParked is applyOne's answer where the action's writes landed and a suspension holds what it
// would start (launchSpawn): the launch is parked, and the lift starts it. Not a failure, and not
// an action that started nothing: a sequence waits at a parked element as at a running one.
var errParked = errors.New("a suspension holds the launch until it lifts")

// errHeld is applyOne's answer where the action's hooked spawn is held: a task of it is still
// running about the subject, or ending with its hook not yet written. Not a failure of the
// firing, which apply keeps off the rule, and not an element that ran, which advanceSeq would
// otherwise take a nil handle for.
var errHeld = errors.New("a task of this action holds the subject until its hook has run")

// applyClaimed is applyOne past the claim: the write, then the spawn.
func (e *Engine) applyClaimed(a action.Action, chain string, oc occasion, subj entity.Ref, src refs.RefSource) (task.Handle, error) {
	// What expressions read by name: the cause's payload for a hook, the subject's own otherwise.
	// Resolved once, so a patch and a spawn in one action cannot disagree about what `x` means.
	root := e.refPayload(oc.ev, subj, src)

	// EVERYTHING IS RESOLVED BEFORE ANYTHING IS WRITTEN. The patch is what takes the subject
	// out of the rule's selection, so a patch that lands ahead of a derive that then fails is
	// a subject latched over a write that never happened: the rule does not fire again to
	// try, and the viff instance says the work finished and holds no record of it. What can fail at a
	// firing in the ordinary way — a reference the answer did not carry, a read of an entity
	// that is not there — is known before any write, from the firing's own snapshot, so it is
	// found here and the firing writes nothing.
	//
	// The writes themselves are still one commit each, with no transaction between them: a
	// store that fails partway leaves what landed. Resolving first is what makes that the
	// store's failure and not the charter's.
	var patch entity.Payload
	if a.Patch != nil {
		// Evaluate expressions against the payload that fired this action, so a patch can
		// write a value it read (a completed task's `.[result]`, a nested
		// `.[viff.review.done]`) rather than only a constant. An absent plain path fails the
		// firing for the same reason a failed write does — and specifically must not be
		// dropped: the store distinguishes an absent key from a null one, so omitting it would
		// launder "the task never said" into "the task said nothing", which a match reads as a
		// different fact. `?.` and `??` are how a charter says what absence means.
		sn, err := e.subjectFor(oc, subj, refs.WantsOf(a.Patch))
		if err != nil {
			e.tracef("trigger %s: %v; not spawning", chain, err)
			return nil, err
		}
		patch, err = refs.ExpandPatch(a.Patch, oc.bindDenied(refs.RefEnv(root, sn, src)), e.readerFor(oc))
		if err != nil {
			e.tracef("trigger %s: patch on %s could not be resolved (%v); not spawning", chain, subj, err)
			return nil, err
		}
	}
	derived, err := e.resolveDerives(a, chain, oc, subj, root, src)
	if err != nil {
		return nil, err
	}

	if a.Patch != nil {
		// ev.Rev is the commit that woke this firing, and carrying it into the write is what
		// makes the resulting commit a HOP rather than a fresh cause. It is 0 for a firing with
		// no engine-caused cause — a completion hook, whose event comes off a task finishing —
		// and 0 is exactly right there: the world came back, so the chain starts again. See
		// causal.go.
		if err := e.patchEntity(chain, oc.parent, subj, subj, patch); err != nil {
			// Fail the firing rather than continuing into the spawn: a task started about
			// a state the trigger FAILED to establish is worse than no task at all, and it
			// would be the harder failure to read afterwards.
			e.tracef("trigger %s: patch on %s failed (%v); not spawning", chain, subj, err)
			return nil, err
		}
	}
	// DERIVATIONS, after the subject's own write and before the spawn — a derive is state, and
	// a task started about a state the trigger failed to establish is the same failure the
	// patch above already refuses to create.
	for _, d := range derived {
		// ev.Rev as the parent, exactly as the subject patch above: the derived entity is what
		// wakes the higher stratum's rule, so this is where a cascade's causal chain crosses a
		// level. Losing it would not loosen the throttle's bound — a chain never returns to a
		// stratum it has left, so a per-segment count still trips — but it would truncate the
		// report, which names the rules that looped by walking back parents (causal.go).
		if err := e.patchEntity(chain, oc.parent, subj, d.ref, d.payload); err != nil {
			e.tracef("trigger %s: derive into %s failed (%v); not spawning", chain, d.ref, err)
			return nil, err
		}
	}
	if a.Spawn == nil {
		return nil, nil
	}
	value, err := e.spawnSubjectValue(chain, oc, subj, root, src)
	if err != nil {
		e.tracef("trigger %s: %v; not spawning", chain, err)
		return nil, err
	}
	b := oc.bindDenied(refs.BindingFor(root, subj, value))
	if src == refs.FromCause {
		refs.TaskFacts(b)
	}
	return e.launchSpawn(a, chain, subj, b, oc.commit.Rev, oc.passed, oc.within)
}

// spawnSubjectValue is what `subject.value` is in a spawn's expressions: the subject's payload,
// as the same action's patch reads it.
//
// For a rule's own firing that is root, the subject's payload. For a COMPLETION HOOK root is the
// finished task's record, which is not the subject: a hook's patch reads the subject as it is
// when the task ends (subjectFor, subjectValueAt, at the head applyHook's occasion names), and
// its spawn reads it there too, so `vars: {ROUND: $[subject.value.round]}` is the subject's
// round. The task's own facts are the binding's top-level names, `status`, `result`, `data` and
// `err`.
//
// A firing with no commit has nothing to read the subject at, so its subject has no value, and an
// expression reading one is refused as any absent path is. A read that fails fails the firing,
// as the hook's patch does.
func (e *Engine) spawnSubjectValue(chain string, oc occasion, subj entity.Ref, root entity.Payload,
	src refs.RefSource) (entity.Payload, error) {
	if src != refs.FromCause {
		return root, nil
	}
	if oc.commit.Rev == 0 {
		e.tracef("trigger %s: no causing commit to read %s at; the spawn's %s has no %s",
			chain, subj, refs.RefSubject, refs.SubjPartValue)
		return nil, nil
	}
	return e.subjectValueAt(oc, subj)
}

// derivedWrite is one entity an action derives, resolved: where it goes and what it holds.
type derivedWrite struct {
	ref     entity.Ref
	payload entity.Payload
}

// resolveDerives resolves every entity an action derives about one subject, and writes none of
// them: each address and each content, in the order the action declares them.
//
// The only name a derive's expressions may read is subject, checked at install (validateDerive) and
// resolved against a root holding nothing else. What the engine adds beyond that is the
// linkage — which subject this derivation is about — on the precedent the spawn sets for its
// own subject.
func (e *Engine) resolveDerives(a action.Action, chain string, oc occasion, subj entity.Ref, root entity.Payload, src refs.RefSource) ([]derivedWrite, error) {
	var out []derivedWrite
	for _, d := range a.Derives() {
		// A FAN-OUT: one derived entity per element of `over`, addressed by `key`.
		//
		// `over` resolves against the payload the action reads — the finished task's in a hook,
		// which is where an answer with twelve findings arrives — while each element's `value`
		// resolves against the subject and `item` alone. Two roots, because they are two
		// different questions: what to walk, and what one element writes.
		if d.Each != nil {
			// The subject parts `over` and `key` reach for: `over: .[subject.value.findings]` is
			// the trigger-side spelling and it costs a read at the causing commit, which is
			// exactly what wantsOf exists to ask for rather than always paying.
			sn, err := e.subjectFor(oc, subj, refs.WantsOf(d.Each.Over).Or(refs.WantsOf(d.Each.Key)))
			if err != nil {
				e.tracef("trigger %s: %v; not spawning", chain, err)
				return nil, err
			}
			elems, err := e.eachElements(d.Each, refs.RefEnv(root, sn, src))
			if err != nil {
				e.tracef("trigger %s: derive into %s failed (%v); not spawning", chain, d.Addr(), err)
				return nil, err
			}
			// What each element's `value` reads of the subject is one question, asked once here
			// rather than once per element: the answer is the same for all of them.
			valueSubj, err := e.deriveSubject(oc, subj, d.Each.Value)
			if err != nil {
				e.tracef("trigger %s: %v; not spawning", chain, err)
				return nil, err
			}
			for i, item := range elems {
				key, err := eachKey(d.Each, eachEnvFor(sn, item), i)
				if err != nil {
					e.tracef("trigger %s: derive into %s failed (%v); not spawning", chain, d.Addr(), err)
					return nil, err
				}
				segs := eachSegs(ids.ChainID(chain), subj, key)
				if d.Each.ID != nil {
					segs = namedSegs(key) // author-named: the place plus the value, see deriveTarget.ID
				}
				ref := d.RefFor(segs...)
				payload, err := e.eachContent(d.Each, chain, oc, subj, valueSubj, item)
				if err != nil {
					e.tracef("trigger %s: derive into %s failed (%v); not spawning", chain, ref, err)
					return nil, err
				}
				out = append(out, derivedWrite{ref: ref, payload: payload})
			}
			continue
		}
		segs := ids.DeriveSegs(ids.ChainID(chain), subj)
		if d.Key != nil {
			// A KEYED derive: one entity per value, addressed the way a fan-out's elements are.
			// The key is read from the same environment the content is, so
			// `key: .[subject.value.sha]` says "one of these per tip".
			sn, err := e.subjectFor(oc, subj, refs.WantsOf(d.Key))
			if err != nil {
				e.tracef("trigger %s: %v; not spawning", chain, err)
				return nil, err
			}
			key, err := keyText(d.Key, launch.Binding{refs.RefSubject: sn})
			if err != nil {
				e.tracef("trigger %s: derive into %s failed (%v); not spawning", chain, d.Addr(), err)
				return nil, err
			}
			segs = eachSegs(ids.ChainID(chain), subj, key)
		}
		if d.ID != nil {
			// AN AUTHOR-NAMED derive: the same key, addressed by itself. See deriveTarget.ID
			// for what the composition bought and who pays for it now.
			sn, err := e.subjectFor(oc, subj, refs.WantsOf(d.ID))
			if err != nil {
				e.tracef("trigger %s: %v; not spawning", chain, err)
				return nil, err
			}
			key, err := keyText(d.ID, launch.Binding{refs.RefSubject: sn})
			if err != nil {
				e.tracef("trigger %s: derive into %s failed (%v); not spawning", chain, d.Addr(), err)
				return nil, err
			}
			segs = namedSegs(key)
		}
		ref := d.RefFor(segs...)
		payload, err := e.deriveContent(d.Payload, chain, oc, subj, action.LiteralKey(d.ID) != "")
		if err != nil {
			e.tracef("trigger %s: derive into %s failed (%v); not spawning", chain, ref, err)
			return nil, err
		}
		out = append(out, derivedWrite{ref: ref, payload: payload})
	}
	return out, nil
}

// launchSpawn is the spawn half of an action: bind the spec and start the task under its
// deterministic id. Its own function rather than the tail of applyOne, since a parked launch
// (a suspension's) re-enters here when it is released.
//
// b is what the spawn's expressions read (bindingFor): the cause's payload for a hook, the
// subject's own otherwise, and the subject; occurrence is the store
// revision this run is about, 0 when nothing caused it; passed is the gates the firing passed,
// nil for a launch no firing's gates admitted.
func (e *Engine) launchSpawn(a action.Action, chain string, subj entity.Ref, b launch.Binding,
	occurrence int64, passed []launch.Passed, within [][]string) (task.Handle, error) {
	// A SUSPENDED SUBJECT STARTS NOTHING. A hook's writes and derives have landed by now —
	// recording is not progress — and what it would start is parked here. The lift starts it.
	if held := e.settled(mirror.TriggerOf(chain), subj); len(held) > 0 {
		e.park(parkedLaunch{a: a, chain: chain, subj: subj, binding: b, occurrence: occurrence, passed: passed, within: within})
		e.tracef("%s: %s is suspended (%s); its launch is parked", chain, subj, strings.Join(held, ", "))
		return nil, errParked
	}
	return e.launch(a, chain, subj, b, occurrence, passed, within)
}

// ownerSettle is how long a firing spawning `as: subject` waits for the subject's owner record to
// land, when the subject has none of its own yet.
const ownerSettle = 250 * time.Millisecond

// launch is launchSpawn past the suspension: what a parked launch re-enters when it is released.
// within is the firing's narrowing (occasion.within), which the task's hooks read by.
func (e *Engine) launch(a action.Action, chain string, subj entity.Ref, b launch.Binding,
	occurrence int64, passed []launch.Passed, within [][]string) (task.Handle, error) {
	spec, refused := a.Spawn.Bind(b)
	// What the firing's gates settled, the engine's to say and nobody else's: it is what a
	// credential vouches for, so a value a charter wrote there does not survive to it.
	spec.Passed = append([]launch.Passed(nil), passed...)
	// The subject is the engine's to set, not the charter's: a task is about exactly
	// one subject, and which one is the Condition's answer.
	spec.Subject = subj.String()
	// And whom it acts for, the same way: cleared on every launch, and set only where the rule says
	// `as: subject`, from the subject's owner record — the only account of who wrote it, since
	// an event carries no writer. A subject nobody owns has nobody to act as, and the spawn
	// fails rather than running as the rule alone: `as: subject` asked for the owner's bound,
	// and running without it would lift the one limit the author chose.
	spec.ActsFor = ""
	if spec.As == launch.AsSubject {
		// SETTLED, because this firing may be hearing the write that made the subject before the
		// record saying who made it has landed (entity.SettledOwnerOf).
		owner, err := entity.SettledOwnerOf(e.store, subj, ownerSettle)
		if err != nil {
			return nil, fmt.Errorf("spawn as the owner of %s: whose it is could not be read: %w", subj, err)
		}
		if owner == "" {
			return nil, fmt.Errorf("spawn as the owner of %s: no owner is on record for it", subj)
		}
		spec.ActsFor = owner
	}
	// The chain rides the spec so the SPAWNER can mirror it: mirror.Reflect owns the task
	// entity's payload and re-Puts it on every event, so a field the engine wrote afterwards
	// would be clobbered. Engine-owned, like Subject above.
	//
	// The lookup key a resumed task's hooks are found by when it ends (hooksOf).
	spec.Chain = chain
	// And WHICH RUN this is. The id names the work — chain plus subject, so a re-fire is
	// idempotent — and nothing named the occurrence, so a second run overwrote the first
	// record: staging held one that read `ended` fifty minutes before its `started`. The
	// causing commit is in hand here and is what an operator is holding when they ask which
	// run they are looking at. Engine-owned, and it rides to the record only — a DERIVE that
	// referenced its cause is the cycle deriveMayReference exists to refuse.
	spec.Occurrence = occurrence
	// Keyed by the SUBJECT, not the matched entity, so a re-fire about the same subject is
	// idempotent (and, under fan-out, each member gets its own deterministic id). The action
	// carries its own completion hooks (onX): they ride the spawned task's flowTask and
	// fire when it reaches a terminal status. chain is this action's kpath, so a hook's own
	// spawn — or a sequence's next element — gets a distinct, deterministic id.
	hooks := a
	id := ids.SpawnID(e.idOwner(), ids.ChainID(chain), subj)
	// AN EXPRESSION THAT WILL NOT EXPAND REFUSES THE LAUNCH, as an absent reference refuses a
	// patch: a `$[subject.value.handoff.summary]` put after the handoff was cleared, a
	// `$[data.summary]` on a result without one, a `$[now()]`. Bind left it as written, and a
	// pull request's body is no place for an expression. A `$` that does not open `$[` is not an
	// expression: `$HOME` stays as written.
	//
	// AS A FAILED TASK, and not as an error from the firing. The firing's own writes have landed —
	// the patch that took the subject out of the rule's selection with them — so a refusal that
	// stopped here would leave the subject latched with nothing saying why. A failed task ends
	// the way a launch the runner refuses ends: the action's onFailed runs, with this as `err`,
	// and can write the subject down as failed. It is kept on the rule as well, for its author.
	//
	// THROUGH THE SPAWNER, with the refusal on the spec (launch.Spec.Refusal), so the task is
	// recorded where every other refusal is: viffd writes a failed record at the task id with
	// the reason, as it does for a launch it refuses itself, and `viff task get` shows it. The
	// Spawner starts nothing for it. One that answers no handle still leaves a failed task here,
	// so the hooks run either way.
	if refused != nil {
		err := fmt.Errorf("spawn refused: %w", refused)
		e.tracef("trigger %s: %v; the task fails without starting", chain, err)
		e.failed(chain, subj, err)
		spec.Refusal = err.Error()
		return e.startHooked(id, spec, &hooks, chain, within, func(id string, spec launch.Spec) task.Handle {
			if h := e.spawn(id, spec); h != nil {
				return h
			}
			return task.FailedHandle(spec.Refusal)
		}), nil
	}
	return e.startHooked(id, spec, &hooks, chain, within, e.spawn), nil
}
