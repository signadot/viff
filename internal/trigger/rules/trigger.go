package rules

import (
	"fmt"
	"sort"
	"strings"

	"github.com/signadot/tony-format/go-tony/gomap"
	"github.com/signadot/tony-format/go-tony/ir"
	"github.com/signadot/tony-format/go-tony/ir/kpath"
	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/condition"
	"go.viff.dev/viff/internal/trigger/gate"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/systems"
)

// ActsAsSubjectOver answers the place this rule selects its subjects in, where any of its
// actions spawns `as: subject` — a task that acts on the subject owner's authority — and false
// where none does.
//
// The place is the subject's literal prefix: the settled part of the address, the last segment
// left out, as a stratum's place is (literalPrefix). The installer has to own it. A rule's task
// acting as whoever wrote a record is safe only where writing that record is writing into the
// charter's own place; a rule over somebody else's space (`spaces.victor.*`) would otherwise
// run a task of its author's design as Victor.
func (t Trigger) ActsAsSubjectOver() (entity.Ref, bool) {
	if !t.spawnsAsSubject() {
		return entity.Ref{}, false
	}
	segs := t.Condition.Subject.SegNodes()
	if len(segs) == 0 {
		return entity.RefAt(), true
	}
	var place []string
	for _, n := range refs.LiteralPrefix(segs) {
		s, _ := entity.PathLiteral(n)
		place = append(place, s)
	}
	return entity.RefAt(place...), true
}

func (t Trigger) spawnsAsSubject() bool {
	if asSubject(&t.Action) || asSubject(t.OnDenied) {
		return true
	}
	// And a gate's, the older spelling, wherever one is written: this is asked of rules that
	// were not vetted, and a spawn `as: subject` is one whichever reading it has.
	gates := t.Gates
	if t.Gating != nil {
		gates = append(append([]gate.Gate(nil), gates...), t.Gating.Gates...)
	}
	for _, g := range gates {
		if asSubject(g.OnDenied) {
			return true
		}
	}
	return false
}

// blocks reports whether a firing of this trigger will wait on a decision — an ask posed to
// whoever answers.
func (t Trigger) Blocks() bool {
	for _, g := range t.AllGates() {
		if m, err := g.ModeOf(); err == nil && m.Blocks() {
			return true
		}
	}
	return false
}

// navigate resolves a chain to the Action it addresses inside t. This is what makes a chain a
// lookup key into the charter rather than a label: given `review.seq[2].onFailed` off a
// completed task, the engine can fetch exactly the action that spawned it — which is what
// advancing a sequence needs, and what finding a resumed task's hooks needs
// (docs/trigger-model.md).
//
// Only the shapes a chain can actually have are walked: the root is the trigger name, then
// `onDenied` for the rule's refusal action, a field segment is one of the completion hooks, and an index segment selects a `seq` element.
// Anything else is not a chain this engine built.
func Navigate(t Trigger, chain string) (*action.Action, bool) {
	kp, err := kpath.Parse(chain)
	if err != nil || kp == nil || kp.Field == nil || *kp.Field != t.Name {
		return nil, false
	}
	cur := &t.Action
	first := kp.Next
	// `<rule>.onDenied` is the rule's other action, what a refusal means (Trigger.Denied), and
	// everything beneath it is addressed as beneath the rule's own.
	if first != nil && first.Field != nil && *first.Field == DeniedField {
		if cur = t.DeniedAction(); cur == nil {
			return nil, false
		}
		first = first.Next
	}
	for seg := first; seg != nil; seg = seg.Next {
		switch {
		case seg.Field != nil && *seg.Field == ids.SeqField:
			// `seq` names the list, not an element — the element is the NEXT segment, so
			// this one is consumed there. A chain ending at `.seq` addresses no action.
			next := seg.Next
			if next == nil || next.Index == nil {
				return nil, false
			}
			if *next.Index < 0 || *next.Index >= len(cur.Seq) {
				return nil, false // the charter changed under a live chain
			}
			cur = &cur.Seq[*next.Index]
			seg = next
		case seg.Field != nil:
			hook := cur.HookNamed(*seg.Field)
			if hook == nil {
				return nil, false
			}
			cur = hook
		default:
			return nil, false // an index with no `seq` before it, a wildcard, a key
		}
	}
	return cur, true
}

// writesSubject reports whether a rule writes the entity it selects — which is what makes the
// subject's address a write rather than a read.
//
// A `patch` is the only thing that writes the subject: a `derive` writes the address it names,
// a `spawn` writes a task record in viff's own half, and neither is the subject. The walk goes
// through the same places `allDerives` looks — hooks, sequence elements — plus the rule's
// `onDenied`, which is an action about the same subjects and is how a refusal is recorded.
func (t Trigger) WritesSubject() bool {
	if t.Action.WritesSubject() {
		return true
	}
	if d := t.DeniedAction(); d != nil && d.WritesSubject() {
		return true
	}
	return false
}

// reads returns the (system, kind) subtrees a trigger's condition reads: its cause, its
// condition, and the set it acts on. It is both what a scoped engine watches and what the
// commit skip is asked about — the same list, because a trigger's verdict can only change when
// something it reads does.
func (t Trigger) Reads() []match.Subtree {
	seen := map[match.Subtree]bool{}
	var out []match.Subtree
	add := func(sts []match.Subtree) {
		for _, st := range sts {
			if !seen[st] {
				seen[st] = true
				out = append(out, st)
			}
		}
	}
	add(t.Condition.On.Subtrees())
	add(t.Condition.When.Subtrees())
	add(match.MatchWhen(t.Condition.Subject).Subtrees())
	// What the SUBJECT's own predicate reads, which is a read like any other for this purpose.
	// `touches` skips a commit on the argument that a trigger whose reads did not change reaches
	// the same verdict — and a condition comparing against another entity's field reaches a
	// different one the moment that field moves. Leaving it out would make the skip a lie in
	// exactly the case the feature exists for: main moving is what makes a proposal stale.
	add(condition.Reads(t.Condition.Subject))
	return out
}

// touches reports whether a commit changed anything in the subtrees a trigger reads.
//
// This is the skip, and it is exact rather than a heuristic. If nothing the trigger reads
// changed, then on(C) = on(C-1) — no edge — and for a vacuous `on` the evaluation would read
// the same predicates over the same state and produce the same writes as the last one, which
// being the same values produce no commit (docs/change-events.md, edge-on-real-change). Either
// way the outcome is indistinguishable from not running, which is what makes per-commit
// evaluation affordable: a trigger costs nothing at a commit that cannot change its answer.
func (t Trigger) Touches(c entity.Commit) bool {
	for _, st := range t.Reads() {
		// ASKED AS A PATH, which is what the commit can answer exactly: a write at the subtree,
		// beneath it, or one that replaced or removed a place ABOVE it — a scalar written at
		// `demo`, or `demo` removed, replaces everything a rule about `demo.pr.*` reads though
		// no address under it is named. A rule about `demo.pr.*` is still not woken by the task
		// record of the run reviewing it: the segments are compared as segments.
		if c.Touches(st.KPattern()) {
			return true
		}
	}
	return false
}

// importReads is every subtree this rule READS: its condition's, and the path reads anywhere in
// it — an action's `!get-path`, a gate's, a hook's.
//
// `reads()` is the condition side and is what a watch is built from; the action side is not
// watched (a read inside an action is answered when the action fires, not before) and is a
// dependency all the same. So this walks the rule's own document for path reads rather than
// enumerating the places an action can hold one — a walk cannot fall behind a new field.
func (t Trigger) OutsideReads() []match.Subtree {
	seen := map[match.Subtree]bool{}
	var out []match.Subtree
	add := func(st match.Subtree) {
		if !seen[st] {
			seen[st] = true
			out = append(out, st)
		}
	}
	for _, st := range t.Reads() {
		add(st)
	}
	d := t.Detached() // encoded below, and t may be installed (Detached)
	if doc, err := d.ToTonyIR(); err == nil {
		specs, err := refs.ReadTargets(doc)
		if err == nil {
			for _, sp := range specs {
				// The read's PLACE, which is its address minus the entity it names — and which
				// a path read carries as a path rather than as two dimensions. Reading
				// System/Kind here answered "" for an `at:` read, so a declared read of
				// `viff-dev.drift.finding` looked like a read of everything.
				add(match.SubtreeAt(sp.Place().Segs()...))
			}
		}
	}
	return out
}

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
	Stratum   string              `tony:"field=stratum,omitzero,comment=StratumDoc,lineComment=StratumNote"`
	Condition condition.Condition `tony:"field=condition,comment=ConditionDoc,lineComment=ConditionNote"`
	// conjunctive (all must proceed)
	Gates []gate.Gate `tony:"field=gates,omitzero,comment=GatesDoc,lineComment=GatesNote"`
	// Gating groups the two facts about a rule's OWN gates: which they are, and who answers
	// them. `gates:` at the top level still works and means `gating: {gates: …}` — the two
	// are one field read two ways, not two fields that can disagree, and writing both is
	// refused rather than merged.
	//
	// It exists because a resolver had nowhere to be named for a FIRING's gates. A spawn
	// says `resolver:` for the run it starts; a rule had no counterpart, so the named door
	// was open on one side of the design and shut on the other.
	Gating *gate.Gating  `tony:"field=gating,omitzero"`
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

// AllGates is the rule's gates however they were written.
func (t Trigger) AllGates() []gate.Gate {
	if t.Gating != nil && len(t.Gating.Gates) > 0 {
		return t.Gating.Gates
	}
	return t.Gates
}

// deniedField is the field a rule's refusal action is written under, and the segment its chain
// descends by: `<rule>.onDenied`.
const DeniedField = "onDenied"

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
		carriers = append(carriers, g.NameIn(t.Name))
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
		if m, err := g.ModeOf(); err == nil && m.Blocks() {
			return nil, fmt.Errorf("gate %q carries an onDenied and gate %q, which also asks, carries "+
				"none: a rule's onDenied runs when its gates refuse, whichever did. Write it on the "+
				"rule, beside `action`; which gate refused is `denied.gate` in its expressions",
				carriers[0], g.NameIn(t.Name))
		}
	}
	return gates[carrier].OnDenied, nil
}

// denied is Denied for a rule that was vetted: the action, or nil.
func (t Trigger) DeniedAction() *action.Action {
	a, _ := t.Denied()
	return a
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
func FiringWithin(t Trigger) [][]string {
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
	for _, st := range t.Reads() {
		if !place(st.Path()) {
			return nil
		}
	}
	// The action's reads, its gates' and its hooks', by walking the rule's own document — so a
	// new place to hold one cannot quietly escape this. An error is NOT ignored here, unlike in
	// outsideReads, where a read it cannot resolve merely goes undeclared: here the same silence
	// would narrow that read's own place away and answer it with nothing.
	// Of a detached copy: the rule is installed, and this runs at each firing (Detached).
	d := t.Detached()
	doc, err := d.ToTonyIR()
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

// CheckFields reports a field name a rule does not have, before the rule is decoded.
//
// It exists because an unknown field DECODES SILENTLY: gomap ignores what it does not
// recognise and has no strict-unmap option, so `startum: sdlc` installs cleanly into the
// implicit stratum and reports success — the one field that says which guarantees apply is
// exactly what a misspelling discards. Every field below has that character to some degree
// (`derve:` is a derive that never happens, `gatse:` an approval nobody is asked for), and the
// failure is always the same shape: the charter does less than it says, quietly.
//
// It is a check at the DECODE BOUNDARY rather than in the codec, because the codec is
// generated. Depth stops where the shape stops being this package's: a spawn is a launch.Spec,
// read strictly as one, and a patch or a derive is an arbitrary payload whose keys are the
// author's.
func CheckFields(node *ir.Node) error {
	return checkFields(node, "trigger", map[string]bool{
		"name": true, "stratum": true, "condition": true, "gates": true, "gating": true,
		"action": true, DeniedField: true,
	}, func(field string, val *ir.Node) error {
		switch field {
		case DeniedField:
			if err := checkAction(val); err != nil {
				return fmt.Errorf("%s: %w", DeniedField, err)
			}
			return nil
		case "condition":
			return checkFields(val, "condition", map[string]bool{
				"subject": true, "on": true, "when": true,
			}, nil)
		case "gates":
			return checkGates(val)
		case "gating":
			if ir.Get(val, "resolver") != nil {
				return fmt.Errorf("gating.resolver: %s", retiredResolver)
			}
			return checkFields(val, "gating", map[string]bool{
				"gates": true,
			}, func(field string, val *ir.Node) error {
				if field == "gates" {
					return checkGates(val)
				}
				return nil
			})
		case "action":
			return checkAction(val)
		}
		return nil
	})
}

// checkGates is CheckFields for a rule's gates. `formula` is called out by name: it was a kind
// of gate, and a charter that still writes one is told what replaced it rather than that
// the field is unknown.
func checkGates(node *ir.Node) error {
	node = ir.Uncomment(node)
	if node == nil || node.Type != ir.ArrayType {
		return nil
	}
	for i, el := range node.Values {
		el = ir.Uncomment(el)
		if el != nil && el.Type == ir.ObjectType && ir.Get(el, "formula") != nil {
			return fmt.Errorf("gates[%d] carries a `formula`, which is no longer a kind of gate. A "+
				"gate is a question with options: write `need: N` for a threshold on proceed, "+
				"`options: [{id, need}]` for outcomes of its own, and `deadline: {within: \"24h\", "+
				"default: deny}` for a clock. Waiting for a fact is `when:`, not a gate", i)
		}
		if err := checkFields(el, "gate", map[string]bool{
			"name": true, "mode": true, "need": true, "options": true, "deadline": true, "onDenied": true,
			"answerers": true, "answerersFrom": true, "pose": true, "labels": true,
		}, func(field string, val *ir.Node) error {
			if field == "onDenied" {
				return checkAction(val)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("gates[%d]: %w", i, err)
		}
	}
	return nil
}

// checkAction is CheckFields for an action, recursing where an action nests one: a sequence's
// elements and the four completion hooks, each of which is a full action.
func checkAction(node *ir.Node) error {
	return checkFields(node, "action", map[string]bool{
		"patch": true, "derive": true, "spawn": true, "seq": true,
		"onDone": true, "onFailed": true, "onCancelled": true,
	}, func(field string, val *ir.Node) error {
		switch field {
		case "spawn":
			if val != nil && val.Type == ir.ObjectType && ir.Get(val, "resolver") != nil {
				return fmt.Errorf("spawn.resolver: %s", retiredResolver)
			}
			// A spawn's own keys are launch.Spec's, read strictly: one it does not have (`doer`,
			// `autonomy`) would install a task that runs without what it says.
			var spec launch.Spec
			if err := gomap.FromTonyIR(ir.Uncomment(val), &spec, gomap.Strict()); err != nil {
				return fmt.Errorf("spawn: %w", err)
			}
		case "seq":
			if val.Type != ir.ArrayType {
				return nil // shape is validate's to report, in its own words
			}
			for i, el := range val.Values {
				if err := checkAction(ir.Uncomment(el)); err != nil {
					return fmt.Errorf("seq[%d]: %w", i, err)
				}
			}
		case "onDone", "onFailed", "onCancelled":
			if err := checkAction(val); err != nil {
				return fmt.Errorf("%s: %w", field, err)
			}
		}
		return nil
	})
}

// checkFields names any key outside the known set, and descends where descend says to.
func checkFields(node *ir.Node, what string, known map[string]bool, descend func(string, *ir.Node) error) error {
	node = ir.Uncomment(node)
	if node == nil || node.Type != ir.ObjectType {
		return nil // not an object: the decoder's complaint to make, in its own terms
	}
	for i, field := range node.Fields {
		name := field.String
		if !known[name] {
			want := make([]string, 0, len(known))
			for k := range known {
				want = append(want, k)
			}
			sort.Strings(want)
			return fmt.Errorf("%s has no field %q (want any of %s) — an unknown field decodes "+
				"silently, so this would install as a rule that does less than it says",
				what, name, strings.Join(want, ", "))
		}
		if descend != nil {
			if err := descend(name, ir.Uncomment(node.Values[i])); err != nil {
				return err
			}
		}
	}
	return nil
}

// retiredResolver is what a rule naming its gates' resolver is told (9ce3bva0, stage 4): nothing
// names who answers. A gate names its answerers, and whoever is asked grants the resolver that
// answers for them.
const retiredResolver = "retired: nothing names a resolver to answer a rule's or a run's gates. A gate " +
	"names its `answerers`, and whoever is asked grants the resolver that answers for them " +
	"(`viff resolver grant`)"
