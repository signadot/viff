package gate

import (
	"fmt"
	"strings"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/pkg/task"
)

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

// nameIn is the gate's name in rule: its own, or the rule's where it has none.
func (g Gate) NameIn(rule string) string {
	if g.Name == "" {
		return rule
	}
	return g.Name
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
func (g Gate) Validate() error {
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
			opts := g.AllOptions()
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
		if _, ok := g.AnswerersPath(); !ok {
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

// Blocks reports whether the mode holds the firing for somebody: ask does, auto does not.
func (m Mode) Blocks() bool { return m != ModeAuto }

func (g Gate) ModeOf() (Mode, error) {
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
func (g Gate) AnswerersPath() ([]string, bool) {
	if !fieldPath(g.AnswerersFrom) {
		return nil, false
	}
	return strings.Split(g.AnswerersFrom, "."), true
}

// options is what the gate's question offers: its own options when it names them, the two
// default ones with `proceed` at the threshold `need` asks for, or nothing — the default
// two, one ballot each — when it says neither.
func (g Gate) AllOptions() []task.Option {
	if len(g.Options) > 0 {
		return g.Options
	}
	if g.Need > 1 {
		return []task.Option{{ID: task.Proceed, Need: g.Need}, {ID: task.Deny, Need: 1}}
	}
	return nil
}

// ParseMode maps a gate mode name to a Mode.
func ParseMode(s string) (Mode, error) {
	switch s {
	case "auto", "":
		return ModeAuto, nil
	case "ask":
		return ModeAsk, nil
	default:
		return ModeAuto, fmt.Errorf("unknown gate mode %q (want auto|ask)", s)
	}
}

const (
	ModeAuto Mode = "auto"
	ModeAsk  Mode = "ask"
)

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
