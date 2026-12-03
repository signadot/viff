package condition

import (
	"fmt"
	"strings"

	"github.com/signadot/tony-format/go-tony/gomap"
	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/exprs"
)

// Condition is hand-written for two reasons, both about its custom-codec fields.
//
// Subject is a Match — a named map with its own codec — and gomap's REFLECTION path does not
// dispatch to a value field's codec on the way IN (it does on the way out, and generated
// code does both; filed as tony-format#f69agjyeh12ksa25cnn0 item 15). Writing the decode
// explicitly makes Condition correct however it is reached.
//
// And `omitzero` is inert on a field whose type carries a custom codec, so a generated
// Condition emitted `when: null` on every charter that names no when — the same shape as item
// 12. Here, an absent When (or On) is simply absent. The Subject is emitted unconditionally, because a
// condition without one is not installable (Condition.validate) and hiding that in the
// rendering would turn an install error into a document that reads fine.
func (c Condition) ToTonyIR(opts ...gomap.MapOption) (*ir.Node, error) {
	var kvs []ir.KeyVal
	s, err := c.Subject.ToTonyIR(opts...)
	if err != nil {
		return nil, fmt.Errorf("condition.subject: %w", err)
	}
	kvs = append(kvs, ir.KeyVal{Key: ir.FromString("subject"),
		Val: gomap.ApplyComments(s, c.SubjectDoc, c.SubjectNote)})
	// `on` before `when`: cause then condition, which is the order they are read in.
	if c.On != nil {
		o, err := c.On.ToTonyIR(opts...)
		if err != nil {
			return nil, fmt.Errorf("condition.on: %w", err)
		}
		kvs = append(kvs, ir.KeyVal{Key: ir.FromString("on"),
			Val: gomap.ApplyComments(o, c.OnDoc, c.OnNote)})
	}
	if c.When != nil {
		w, err := c.When.ToTonyIR(opts...)
		if err != nil {
			return nil, fmt.Errorf("condition.when: %w", err)
		}
		kvs = append(kvs, ir.KeyVal{Key: ir.FromString("when"),
			Val: gomap.ApplyComments(w, c.WhenDoc, c.WhenNote)})
	}
	return ir.FromKeyVals(kvs), nil
}

func (c *Condition) FromTonyIR(node *ir.Node, opts ...gomap.UnmapOption) error {
	node = ir.Uncomment(node)
	if node == nil || node.Type == ir.NullType {
		*c = Condition{}
		return nil
	}
	if node.Type != ir.ObjectType {
		return fmt.Errorf("condition: want an object, got %v", node.Type)
	}
	// The comment BEFORE unwrapping, since unwrapping is what discards it. A field absent from
	// the document has no node and so no comment, which is why each read is guarded the same
	// way the value's is.
	c.SubjectDoc, c.OnDoc, c.WhenDoc = headLines(ir.Get(node, "subject")),
		headLines(ir.Get(node, "on")), headLines(ir.Get(node, "when"))
	c.SubjectNote, c.OnNote, c.WhenNote = lineLines(ir.Get(node, "subject")),
		lineLines(ir.Get(node, "on")), lineLines(ir.Get(node, "when"))
	if o := ir.Uncomment(ir.Get(node, "on")); o != nil && o.Type != ir.NullType {
		var f match.Formula
		if err := f.FromTonyIR(o, opts...); err != nil {
			return fmt.Errorf("condition.on: %w", err)
		}
		c.On = &f
	}
	if w := ir.Uncomment(ir.Get(node, "when")); w != nil && w.Type != ir.NullType {
		var f match.Formula
		if err := f.FromTonyIR(w, opts...); err != nil {
			return fmt.Errorf("condition.when: %w", err)
		}
		c.When = &f
	}
	if s := ir.Uncomment(ir.Get(node, "subject")); s != nil && s.Type != ir.NullType {
		if err := c.Subject.FromTonyIR(s, opts...); err != nil {
			return fmt.Errorf("condition.subject: %w", err)
		}
	}
	return nil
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
func (c Condition) Validate() error {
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

// conditionReads is the subtrees a condition's own reads touch, for Trigger.reads.
//
// System and kind are always literal in a path read — path.go turns the level check on that —
// so the subtree is knowable without firing anything, which is what lets a read participate in
// the skip rather than defeating it.
func Reads(m match.Match) []match.Subtree {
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
