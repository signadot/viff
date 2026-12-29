// Package charterflow reads charters as a flow: what starts each rule, whom it asks, what it runs,
// and which rule each outcome leads to. It reads the documents alone, so a charter can be looked at
// before it is installed.
//
// One rule leads to another where what it writes satisfies the other's condition: its subject, its
// `on` or its `when`. Where the charter alone cannot say, the edge says what it turns on.
package charterflow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/gate"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/charterfile"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/schedule"
	"go.viff.dev/viff/pkg/task"
)

// The kinds of node.
const (
	Start    = "start"    // something outside the charters
	Rule     = "rule"     // a rule that neither asks nor runs anything: it only writes
	Question = "question" // a gate that asks
	Task     = "task"     // a script, an agent or a person
	End      = "end"      // no rule follows
)

// Node is one step. A question's ID is its ask's id without the subject, and a task's is its
// task's id without the subject, so a record in the store names its node.
type Node struct {
	ID      string
	Kind    string
	Charter string
	Rule    string
	Title   string
	About   string // the comment the rule was written with
	Pose    string
	Who     []string // whom a question names
	Runs    string   // script, agent or person
	Body    string   // the script or the prompt
	When    string   // the rule's condition, in words
	Writes  string
	Subject string // the address the rule is about
}

// Edge leads from one node to the next.
type Edge struct {
	From, To string
	On       string // yes, no, done, failed, cancelled, another option's id, or "" for always
	Says     string // what an option means
	If       string // what the edge turns on, where the charter cannot say
	Writes   string // what taking it writes, where a hook or a refusal does
}

// Flow is the graph of some charters.
type Flow struct {
	Nodes []Node
	Edges []Edge
}

type ruleAt struct {
	rules.Trigger
	at    string
	segs  []string // at, as segments
	owner string
	entry string
	what  *known
}

type builder struct {
	flow  Flow
	rules []*ruleAt
	led   map[string]bool // the rules another rule leads to
	have  map[string]bool
}

// Read is the flow of charter documents, as their files hold them.
func Read(docs []*ir.Node) (*Flow, error) {
	b := &builder{led: map[string]bool{}, have: map[string]bool{}}
	every := map[string]string{}
	for _, doc := range docs {
		if !charterfile.IsDoc(doc) {
			return nil, fmt.Errorf("a document is no charter")
		}
		doc = codec.Unwrap(doc)
		at := stringOf(get(doc, "at"))
		segs, err := charterfile.AddrSegs(at)
		if err != nil {
			return nil, err
		}
		if rows := codec.Unwrap(get(doc, "schedules")); rows != nil {
			for _, row := range rows.Values {
				name := stringOf(get(row, "name"))
				if at != "" {
					name = at + ":" + name
				}
				every[name] = rhythm(stringOf(get(row, "every")), stringOf(get(row, "from")))
			}
		}
		whole := field(doc, "rules")
		list := codec.Unwrap(whole)
		if list == nil {
			continue
		}
		for i, n := range list.Values {
			r := &ruleAt{at: at, segs: segs, owner: ids.Owner(segs)}
			if err := codec.FromNode(n, &r.Trigger); err != nil {
				return nil, fmt.Errorf("%s: rule %d: %w", at, i+1, err)
			}
			if i == 0 && len(r.Doc) == 0 && whole.Type == ir.CommentType {
				r.Doc = whole.Lines // the comment above a list's first element heads the list
			}
			r.what = required(r.Condition.Subject.Predicate())
			b.rules = append(b.rules, r)
		}
	}
	for _, r := range b.rules {
		for _, g := range r.AllGates() {
			if _, err := g.ModeOf(); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", r.at, r.Name, err)
			}
		}
		r.entry = b.entryOf(r)
	}
	for _, r := range b.rules {
		if err := b.rule(r); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", r.at, r.Name, err)
		}
	}
	b.starts(every)
	return &b.flow, nil
}

func (b *builder) node(n Node) {
	if !b.have[n.ID] {
		b.have[n.ID] = true
		b.flow.Nodes = append(b.flow.Nodes, n)
	}
}

func (b *builder) edge(e Edge) {
	if !slices.Contains(b.flow.Edges, e) {
		b.flow.Edges = append(b.flow.Edges, e)
	}
}

func asking(r *ruleAt) []gate.Gate {
	var out []gate.Gate
	for _, g := range r.AllGates() {
		if m, _ := g.ModeOf(); m == gate.ModeAsk {
			out = append(out, g)
		}
	}
	return out
}

func questionID(r *ruleAt, g gate.Gate) string {
	id, _, _ := strings.Cut(ids.GateID(r.owner, r.Name, g.Name, nil), task.GateSep)
	return id
}

// taskID is a task's id without its subject and firing, as obligation.Record.TaskID mints it: the
// rule's token, then where in the rule the task stands.
func taskID(r *ruleAt, chain string) string {
	rule := entity.SegToken(append(slices.Clone(r.segs), r.Name))
	return rule + strings.TrimPrefix(ids.ChainID(chain), r.Name)
}

// entryOf is the node a rule is come to by.
func (b *builder) entryOf(r *ruleAt) string {
	if gs := asking(r); len(gs) > 0 {
		return questionID(r, gs[0])
	}
	if id := firstTask(r, &r.Action, r.Name); id != "" {
		return id
	}
	return r.owner + r.Name + "#rule"
}

func firstTask(r *ruleAt, a *action.Action, chain string) string {
	if a.Spawn != nil {
		return taskID(r, chain)
	}
	if len(a.Seq) > 0 {
		return firstTask(r, &a.Seq[0], ids.SeqChain(chain, 0))
	}
	return ""
}

func (b *builder) rule(r *ruleAt) error {
	when := conditionWords(r)
	about := strings.Join(comment(r.Doc), " ")
	base := Node{Charter: r.at, Rule: r.Name, About: about, When: when, Subject: pathWords(r.Condition.Subject)}
	if strings.HasSuffix(r.entry, "#rule") {
		n := base
		n.ID, n.Kind, n.Title = r.entry, Rule, r.Name
		if about != "" {
			n.Title, _, _ = strings.Cut(about, ".")
		}
		b.node(n)
	}
	denied, err := r.Denied()
	if err != nil {
		return err
	}
	from := []Edge{{From: r.entry}}
	gs := asking(r)
	for i, g := range gs {
		id := questionID(r, g)
		n := base
		n.ID, n.Kind, n.Title, n.Pose = id, Question, r.Name, g.Pose
		n.Who = append(slices.Clone(g.Answerers), fieldOf(g.AnswerersFrom)...)
		b.node(n)
		proceed := Edge{From: id, On: "yes"}
		no := []Edge{{From: id, On: "no"}}
		if len(g.Options) > 0 {
			no = nil
			for _, o := range g.Options {
				switch o.ID {
				case "proceed":
					proceed.Says = o.Says
				case "deny":
					no = append(no, Edge{From: id, On: "no", Says: o.Says})
				default:
					no = append(no, Edge{From: id, On: o.ID, Says: o.Says})
				}
			}
		}
		if denied != nil {
			for i := range no {
				no[i].Writes = writesWords(denied)
			}
			b.action(r, base, denied, r.Name+"."+rules.DeniedField, no, r.what)
		} else {
			b.stops(r, no, "nothing happens")
		}
		if i+1 < len(gs) {
			proceed.To = questionID(r, gs[i+1])
			b.edge(proceed)
			continue
		}
		from = []Edge{proceed}
	}
	if len(gs) == 0 && !strings.HasSuffix(r.entry, "#rule") {
		from = nil
	}
	b.action(r, base, &r.Action, r.Name, from, r.what)
	return nil
}

func fieldOf(name string) []string {
	if name == "" {
		return nil
	}
	return []string{"whoever the record's `" + name + "` names"}
}

// action draws one action reached by the edges in from, whose ends are open, and what it leads to.
// It answers with the open edges of what is left to say once the action is done.
func (b *builder) action(r *ruleAt, base Node, a *action.Action, chain string, from []Edge, now *known) {
	b.walk(r, base, a, chain, from, now, true)
}

// walk is action, saying whether nothing comes after a: then a writes with no rule behind them end
// the flow, and otherwise the open edges are handed back.
func (b *builder) walk(r *ruleAt, base Node, a *action.Action, chain string, from []Edge, now *known, last bool) ([]Edge, *known) {
	now = now.written(a.Patch)
	if len(a.Seq) > 0 {
		at := from
		if len(at) == 0 { // the rule opens with the sequence's first task
			at = []Edge{{From: r.entry}}
		}
		b.writes(r, a, chain, at, now)
		for i := range a.Seq {
			from, now = b.walk(r, base, &a.Seq[i], ids.SeqChain(chain, i), from, now, last && a.OnDone == nil && i == len(a.Seq)-1)
		}
		if a.OnDone != nil {
			return b.walk(r, base, a.OnDone, chain+".onDone", from, now, last)
		}
		return from, now
	}
	if a.Spawn == nil {
		if !b.writes(r, a, chain, from, now) && last {
			b.ends(r, a, from)
		}
		return from, now
	}
	id := taskID(r, chain)
	n := base
	n.ID, n.Kind, n.Writes = id, Task, writesWords(a)
	n.Runs, n.Body = "agent", a.Spawn.Prompt
	switch {
	case a.Spawn.Script != "":
		n.Runs, n.Body = "script", a.Spawn.Script
	case a.Spawn.Person != "":
		n.Runs = "person"
	}
	n.Title = titleOf(a, chain)
	b.node(n)
	for _, e := range from {
		e.To = id
		b.edge(e)
	}
	b.writes(r, a, chain, []Edge{{From: id}}, now)
	now = now.aged()
	done := []Edge{{From: id, On: "done"}}
	for _, h := range []struct {
		on   string
		hook *action.Action
	}{{"failed", a.OnFailed}, {"cancelled", a.OnCancelled}} {
		out := []Edge{{From: id, On: h.on}}
		if h.hook != nil {
			out[0].Writes = writesWords(h.hook)
			b.walk(r, base, h.hook, chain+"."+action.HookField(task.Status(h.on)), out, now, true)
		} else if h.on == "failed" {
			b.stops(r, out, "it stops here: nothing handles a failure")
		}
	}
	if a.OnDone != nil {
		done[0].Writes = writesWords(a.OnDone)
		return b.walk(r, base, a.OnDone, chain+".onDone", done, now, last)
	}
	if last {
		b.stops(r, done, "done")
	}
	return done, now
}

// writes closes each edge of from on every rule that a's writes lead to, and says whether any did.
func (b *builder) writes(r *ruleAt, a *action.Action, chain string, from []Edge, now *known) bool {
	led := false
	follow := func(w write) {
		for _, to := range b.rules {
			ifs, ok := w.leads(to)
			if !ok {
				continue
			}
			led = true
			if to != r {
				b.led[to.entry] = true
			}
			for _, e := range from {
				e.To, e.If = to.entry, strings.Join(ifs, " and ")
				b.edge(e)
			}
		}
	}
	if patch := codec.Unwrap(a.Patch); patch != nil {
		follow(write{at: r.Condition.Subject, fields: fieldsOf(patch), value: now})
	}
	for _, d := range a.Derives() {
		follow(derived(r, chain, d))
	}
	return led
}

// write is a value put at a place. fields are the ones it touches, nil where that is all of it, and
// fresh is the value where the write makes the record, if it may.
type write struct {
	at     match.Match
	fields []string
	value  *known
	fresh  *known
}

func fieldsOf(patch *ir.Node) []string {
	if patch.Type != ir.ObjectType || operator(patch) != "" {
		return nil
	}
	return append([]string{}, keys(patch)...)
}

// derived is what a derive writes, at the address the engine gives it (ids.DeriveSegs).
func derived(r *ruleAt, chain string, d action.DeriveTarget) write {
	value, key, id := d.Payload, d.Key, d.ID
	if d.Each != nil {
		value, key, id = d.Each.Value, d.Each.Key, d.Each.ID
	}
	var at []*ir.Node
	for _, seg := range d.Path {
		at = append(at, ir.FromString(seg))
	}
	one := func(n *ir.Node) *ir.Node { return ir.FromString(cmp(action.LiteralKey(n), "*")) }
	if id != nil {
		at = append(at, one(id))
	} else {
		at = append(append(at, ir.FromString(ids.ChainID(chain))), r.Condition.Subject.SegNodes()...)
		if key != nil {
			at = append(at, one(key))
		}
	}
	w := write{at: match.Match{match.KeyPath: at}, value: (&known{state: object}).written(value), fresh: (&known{state: object, whole: true}).written(value)}
	if value = codec.Unwrap(value); value != nil {
		w.fields = fieldsOf(value)
	}
	return w
}

// samePlace is whether one record can stand at both paths. match.Overlap says yes of a path and the
// ones under it too, so it is asked one segment at a time.
func samePlace(a, b match.Match) bool {
	one := func(n *ir.Node) match.Match { return match.Match{match.KeyPath: []*ir.Node{n}} }
	var meet func(x, y []*ir.Node) bool
	meet = func(x, y []*ir.Node) bool {
		if len(x) == 0 {
			x, y = y, x
		}
		switch {
		case len(x) == 0:
			return true
		case entity.PathIsDescend(x[0]): // it ends here, or takes the segment y spends next
			return meet(x[1:], y) || len(y) > 0 && meet(x, y[1:])
		case len(y) == 0:
			return false
		case entity.PathIsDescend(y[0]):
			return meet(x, y[1:]) || meet(x[1:], y)
		}
		return match.Overlap(one(x[0]), one(y[0])) && meet(x[1:], y[1:])
	}
	return meet(a.SegNodes(), b.SegNodes())
}

// leads is whether the write brings the rule to a record: to the one written, where it is the
// rule's subject, or to any, where it is what the rule's `on` or `when` reads.
func (w write) leads(to *ruleAt) (ifs []string, ok bool) {
	subject := to.Condition.Subject
	if ifs, ok = w.satisfies(subject); ok {
		return append(ifs, outside(to, nil)...), true
	}
	for _, f := range formulas(to) {
		if ifs, ok = w.satisfies(f.Req.Facts); ok {
			if subject.HasPredicate() {
				ifs = append(ifs, placeWords(subject))
			}
			return append(ifs, outside(to, f)...), true
		}
	}
	return nil, false
}

func (w write) satisfies(m match.Match) (ifs []string, ok bool) {
	pattern := m.Predicate()
	if w.value.state == absent || !samePlace(m, w.at) {
		return nil, false
	}
	if w.fresh != nil {
		if v, _ := satisfies(pattern, w.fresh, ""); v == yes {
			return nil, true
		}
	}
	if pattern != nil && !mentions(pattern, w.fields) {
		return nil, false
	}
	v, ifs := satisfies(pattern, w.value, "")
	if v == yes {
		ifs = nil
	}
	return ifs, v != no
}

func formulas(r *ruleAt) []*match.Formula {
	var out []*match.Formula
	for _, f := range []*match.Formula{r.Condition.On, r.Condition.When} {
		if f.IsMatchAtom() {
			out = append(out, f)
		}
	}
	return out
}

// outside is what a rule asks of the store beside its subject and but, in words.
func outside(r *ruleAt, but *match.Formula) []string {
	var out []string
	for _, f := range formulas(r) {
		if f != but {
			out = append(out, placeWords(f.Req.Facts))
		}
	}
	return out
}

// ends closes edges on what is left standing where no rule follows a write.
func (b *builder) ends(r *ruleAt, a *action.Action, from []Edge) {
	b.stops(r, from, cmp(writesWords(a), "done"))
}

func (b *builder) stops(r *ruleAt, from []Edge, says string) {
	id := r.owner + "#end:" + says
	b.node(Node{ID: id, Kind: End, Charter: r.at, Title: says})
	for _, e := range from {
		e.To = id
		b.edge(e)
	}
}

// starts draws what comes from outside: a rule no other leads to, one that asks for a record nobody
// has handled yet, which anybody may write, and the first rule of a circle nothing else leads into.
func (b *builder) starts(every map[string]string) {
	next, reached := map[string][]string{}, map[string]bool{}
	for _, e := range b.flow.Edges {
		next[e.From] = append(next[e.From], e.To)
	}
	start := func(r *ruleAt, fresh bool) {
		b.start(r, fresh, every)
		for todo := []string{r.entry}; len(todo) > 0; {
			at := todo[0]
			if todo = todo[1:]; !reached[at] {
				reached[at] = true
				todo = append(todo, next[at]...)
			}
		}
	}
	for _, r := range b.rules {
		if fresh := asksForFresh(codec.Unwrap(r.Condition.Subject.Predicate())); fresh || !b.led[r.entry] {
			start(r, fresh)
		}
	}
	for _, r := range b.rules {
		if !reached[r.entry] {
			start(r, false)
		}
	}
}

func (b *builder) start(r *ruleAt, fresh bool, every map[string]string) {
	at := pathWords(r.Condition.Subject)
	n := Node{Kind: Start, Charter: r.at, Subject: at, Title: at}
	segs := r.Condition.Subject.Segs()
	if schedule.IsTickSubject(segs) {
		n.Title, n.About = cmp(every[segs[2]], "On the schedule "+segs[2]), "The schedule "+segs[2]+"."
	} else if fresh {
		n.Title, n.About = "New record at "+at, "Anybody who may write there starts it."
	} else if when := conditionWords(r); when != "" {
		n.Title += ": " + when
	}
	n.ID = "#start:" + r.owner + n.Title
	b.node(n)
	b.edge(Edge{From: n.ID, To: r.entry})
}

// asksForFresh is whether a pattern asks that some field is not there yet: the latch of a rule
// that takes a record up.
func asksForFresh(p *ir.Node) bool {
	if p == nil {
		return false
	}
	switch operator(p) {
	case "not", "not.has-path":
		return refused(p).state == object
	case "and":
		return slices.ContainsFunc(p.Values, func(v *ir.Node) bool { return asksForFresh(codec.Unwrap(v)) })
	}
	return false
}

// readsRoot is whether an operator in a pattern reads the document from its root, so that where it
// stands does not say what it reads.
func readsRoot(p *ir.Node) bool {
	p = codec.Unwrap(p)
	return p != nil && (strings.Contains(p.Tag, "get-path") || slices.ContainsFunc(p.Values, readsRoot))
}

// mentions is whether a pattern asks about one of the fields named, nil being all of them.
func mentions(p *ir.Node, fields []string) bool {
	if p = codec.Unwrap(p); fields == nil || p == nil {
		return fields == nil
	}
	if segs := hasPath(p); segs != nil {
		return slices.Contains(fields, segs[0])
	}
	if readsRoot(p) {
		return true
	}
	if p.Type == ir.ObjectType {
		if op := operator(p); op != "" && op != "not" {
			return true // an operator over a document may read any of it
		}
		return slices.ContainsFunc(keys(p), func(k string) bool { return slices.Contains(fields, k) })
	}
	if p.Type == ir.ArrayType {
		return slices.ContainsFunc(p.Values, func(v *ir.Node) bool { return mentions(v, fields) })
	}
	return true
}

func conditionWords(r *ruleAt) string {
	out := []string{}
	if p := r.Condition.Subject.Predicate(); p != nil {
		out = append(out, say(p, ""))
	}
	return strings.Join(append(out, outside(r, nil)...), ", and ")
}

func placeWords(m match.Match) string {
	if p := m.Predicate(); p != nil {
		return pathWords(m) + ": " + say(p, "")
	}
	return pathWords(m) + " is there"
}

// pathWords is a path with an operator in it said as `*`, and a descent as kpath writes it.
func pathWords(m match.Match) string {
	return strings.ReplaceAll(strings.Join(m.Segs(), "."), "....", "..")
}

func writesWords(a *action.Action) string {
	patch := codec.Unwrap(a.Patch)
	if patch == nil || patch.Type != ir.ObjectType {
		return ""
	}
	var out []string
	for i, k := range patch.Fields {
		v := codec.Unwrap(patch.Values[i])
		if v == nil || operator(v) != "" || v.Type == ir.ObjectType || v.Type == ir.ArrayType || isExpression(v) {
			continue
		}
		out = append(out, k.String+": "+text(v))
	}
	slices.Sort(out) // the store does not keep the order they were written in
	return strings.Join(out, " · ")
}

// titleOf is what a task does in a line: the comment a script opens with, the sentence a prompt opens with, or where it stands.
func titleOf(a *action.Action, chain string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(a.Spawn.Script), "\n")
	if t, ok := strings.CutPrefix(first, "# "); ok {
		return strings.TrimSuffix(t, ".")
	}
	first, _, _ = strings.Cut(strings.TrimSpace(a.Spawn.Prompt), "\n")
	if t, ok := strings.CutSuffix(first, "."); ok && len(t) <= 80 && !strings.Contains(t, "$[") {
		return t
	}
	return chain
}

func comment(lines []string) []string {
	var out []string
	for _, l := range lines {
		if l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#")); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func keys(n *ir.Node) []string {
	n = codec.Unwrap(n)
	if n == nil {
		return nil
	}
	var out []string
	for _, k := range n.Fields {
		out = append(out, k.String)
	}
	return out
}

// field is a field's value as it is written, its comment included.
func field(n *ir.Node, name string) *ir.Node {
	for i, k := range n.Fields {
		if k.String == name {
			return n.Values[i]
		}
	}
	return nil
}

func get(n *ir.Node, name string) *ir.Node {
	n = codec.Unwrap(n)
	if n == nil || n.Type != ir.ObjectType {
		return nil
	}
	return field(n, name)
}

func stringOf(n *ir.Node) string {
	if n = codec.Unwrap(n); n == nil {
		return ""
	}
	return text(n)
}

// rhythm is a schedule in words: its period, and the hour and the weekday where they never change.
func rhythm(every, from string) string {
	d, err := time.ParseDuration(every)
	if err != nil {
		return "Every " + every
	}
	at, err := time.Parse(time.RFC3339, from)
	const day = 24 * time.Hour
	switch {
	case err == nil && d == 7*day:
		return at.UTC().Format("Every Monday at 15:04 UTC")
	case err == nil && d == day:
		return at.UTC().Format("Every day at 15:04 UTC")
	case d > 0 && d%day == 0:
		return fmt.Sprintf("Every %d days", d/day)
	}
	return "Every " + every
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
