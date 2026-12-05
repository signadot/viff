package refs

import (
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
	tonyeval "github.com/signadot/tony-format/go-tony/eval"
	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/exprs"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
)

// Reading a value OUT of what fired an action, and writing it.
//
// A charter names a value with go-tony's expressions, everywhere a firing reads one: a spawn's
// strings and a gate's pose (launch.Expand), and the values of a patch and a derive, and a path
// read's address (expandPatch). One grammar, evaluated against one environment per firing, so a
// prompt, a pose and the patch beside them cannot disagree about what they saw.
//
// In a document a firing WRITES, the difference between the two spellings is the type. A value
// that is one `.[…]` and nothing else is the expression's value — a number stays a number and an
// object an object — which is what lets a task's output become a fact the next `when` matches
// on: a match is exact about type, and `3` written as `"3"` is a different fact. A `$[…]` inside
// text is interpolated, and the value is a string because it was written as one.
//
// The ENVIRONMENT is the fields of the payload the action reads, by name (refPayload), and
// `subject` (subjectFor). A completion hook's payload is its task's record, with every fact of it
// present (taskFacts), as its spawn has it.

// refSource says whose fields an action's expressions read by name. There are exactly two
// answers, and which one applies is a property of WHY the action is running.
type RefSource int

const (
	// fromSubject — a trigger firing. The change that dispatched it is a doorbell and may
	// name an entirely different entity (a CI status, a note, a task), whose fields have
	// no meaning on the subject being acted on. So the names read the SUBJECT's own payload.
	FromSubject RefSource = iota
	// fromCause — a completion hook, or a sequence element one drives. The action is
	// downstream of a TASK, and `result`, `err` and `data` are exactly the facts it exists to
	// read. That payload is the task's record as it ended, which is the event that woke the
	// hook (flow.Tracker.Reap); for work that never started it is the tracker's own account
	// (flow.Tracker.neverStarted).
	FromCause
)

// refEnv is what an action's expressions are evaluated against: the fields of the payload named
// by src, and `subject` as subjectFor resolved it. A hook's task has every fact present
// (taskFacts), so `.[data]` on a task that gave no document is null rather than absent.
//
// `subject` is set LAST, the same rule bindingFor states: it is the one reserved name, and a
// payload field that happens to be called "subject" must not shadow it.
func RefEnv(payload entity.Payload, subject map[string]any, src RefSource) launch.Binding {
	b := launch.Binding{}
	for k, v := range entity.Fields(payload) { // nil for a scalar payload — no named parts
		b[k] = AnyOf(v)
	}
	if src == FromCause {
		TaskFacts(b)
	}
	b[RefSubject] = subject
	return b
}

// The reserved name and its parts. `subject` is a RECORD, and the parts fall in two groups that
// the rest of the model treats differently:
//
//	ref name             IDENTITY — which node this firing is about, and the key it stands at
//	value commit         the FIRING — what was true, and when
const (
	RefSubject  = "subject"
	subjPartRef = "ref"
	// name is the last segment of the subject's path: the key it stands at in its parent.
	subjPartName = "name"
	// value is the subject's payload AT THE COMMIT THAT CAUSED THE FIRING, not at the moment
	// the action runs. Those differ by however long a gate took to answer, and reading late
	// would let an approval that took a day act on a state nobody evaluated — the model's rule
	// is that a firing is settled at one snapshot, and this is that rule reaching expressions.
	SubjPartValue = "value"
	// commit is the revision of that same causing commit. It is in the record only where an
	// expression names it, `subject.commit`: the record whole is `{ref, name, value}`, so writing
	// it does not stamp the subject anew on every firing.
	SubjPartCommit = "commit"
	// task is the id of the task this firing starts where it is read: the one its position's
	// spawn starts. A task's id includes its firing, so a charter cannot spell it; a patch
	// beside a spawn reads it here, and writes it where whoever needs the task or a question it
	// asks (the task's id, `~`, and the number of the call) can find it. Like commit it is in
	// the record only where an expression names it, and a derive may not read it.
	SubjPartTask = "task"
)

// subjectRecord assembles the record `subject` is bound to. value and commit are omitted when
// the firing did not ask for them, which is what keeps a charter that never mentions them from
// paying for a snapshot read.
func SubjectRecord(subj entity.Ref, value entity.Payload, commit int64) map[string]any {
	rec := map[string]any{
		subjPartRef:  subj.String(),
		subjPartName: subj.Name(),
	}
	if value != nil {
		rec[SubjPartValue] = AnyOf(value)
	}
	if commit > 0 {
		rec[SubjPartCommit] = int(commit)
	}
	return rec
}

// subjectWants is what a firing needs about its subject beyond identity. Identity is free —
// the path is already in hand — while `value` may cost a read at a revision, which the store
// answers by replaying its log to that commit (pkg/entity/logdstore.go). So it is asked for rather
// than always supplied.
type SubjectWants struct{ Value, Commit, Task bool }

// or merges two sets of wants: what either half of a construct reaches for. A fan-out has
// three documents — what to walk, how to address an element, what to write — and they are
// resolved against environments built at different moments, so their wants are asked
// separately and combined rather than computed once over a node nobody wrote.
func (w SubjectWants) Or(o SubjectWants) SubjectWants {
	return SubjectWants{Value: w.Value || o.Value, Commit: w.Commit || o.Commit, Task: w.Task || o.Task}
}

// wantsOf reports which costly parts of `subject` a document's expressions read (exprs.Reads):
// `value` where one reads subject other than as `subject.ref` or `subject.name` — `subject`
// whole and `$env` among them — and `commit` where one names it. An expression that does not
// parse reads nothing; it is refused where it is evaluated.
func WantsOf(p entity.Payload) SubjectWants {
	var w SubjectWants
	EachText(p, func(s string) {
		reads, err := exprs.ReadsIn(s)
		if err != nil {
			return
		}
		for _, r := range reads {
			switch {
			case r[0] == exprs.Env:
				w.Value = true
			case r[0] != RefSubject:
			case len(r) == 1:
				w.Value = true
			case r[1] == SubjPartCommit:
				w.Commit = true
			case r[1] == SubjPartTask:
				w.Task = true
			case r[1] != subjPartRef && r[1] != subjPartName:
				w.Value = true
			}
		}
	})
	return w
}

// eachText calls fn for every string VALUE in a document, past comment wrappers: what the
// expansion evaluates (expandInto), and so what is asked about before it runs. Keys are not
// values and are never expanded.
func EachText(n entity.Payload, fn func(string)) {
	if n == nil {
		return
	}
	switch n.Type {
	// CommentType for the reason expandInto walks it: a head comment wraps the value under it,
	// and a walk that stops at the wrapper does not see what it holds. Here that made the
	// derive content check — "a derive may read its subject and never the occasion of the
	// firing" — pass a document carrying `subject.commit`, as long as somebody had written a
	// comment above it. The check exists to rule out an unbounded cascade across a level; a
	// comment must not be what turns it off.
	case ir.ObjectType, ir.ArrayType, ir.CommentType:
		for _, v := range n.Values {
			EachText(v, fn)
		}
	case ir.StringType:
		fn(n.String)
	}
}

// expandPatch returns the document with every expression in a string value evaluated against
// env, and every path read answered by read, or the first error.
//
// It walks a DEEP COPY and replaces leaves in place, rather than rebuilding the document.
// A patch is not a plain map: it carries the mergeop tags (`!delete`, `!replace`) that give
// it its write semantics, and field order besides. Rebuilding would mean re-deriving both,
// and a dropped tag turns a deletion into a write of null.
func ExpandPatch(p entity.Payload, env launch.Binding, read ReadFn) (entity.Payload, error) {
	if p == nil {
		return nil, nil
	}
	cp := p.DeepCopy()
	if err := expandInto(cp, env, read); err != nil {
		return nil, err
	}
	return cp, nil
}

// readFn answers a path read. It is a parameter rather than a method on the engine because two
// callers legitimately have none: expanding a read's own ADDRESS (a read inside a read would
// make how many entities a firing touches a question only the store could answer), and any
// caller that has no firing behind it. A nil reader reports the tag rather than ignoring it —
// silently writing a tagged node into an entity is exactly the shape of failure this whole
// package refuses elsewhere.
type ReadFn func(node *ir.Node, env launch.Binding) (entity.Payload, error)

// expandInto rewrites string leaves in place. Only VALUES are expanded: an expression in a key
// would make the patch's shape depend on the payload, and the shape is what a reader of the
// charter is entitled to know without running it.
func expandInto(n entity.Payload, env launch.Binding, read ReadFn) error {
	if n == nil {
		return nil
	}
	if PathKind(n) != "" {
		return answerRead(n, env, read)
	}
	switch n.Type {
	// A COMMENT IS A WRAPPER, and walking past it is not optional: a head comment above a list
	// element makes that element (or the list) a CommentType node holding the real one, and a
	// walk that switches on Object/Array alone stops there. Everything under a comment was then
	// invisible to the expansion — so a `!get-path` written under one was left in the document,
	// handed to tony.Match as an operator it does not know, and the match failed. Silently: a
	// predicate that cannot be evaluated is a non-match, so the rule simply never selected.
	//
	// That is a comment CHANGING BEHAVIOUR, in a codebase whose charters are more comment than
	// rule. It cost a live drive of the merge train and a long hunt (git-issue
	// 5dfazxf5h12krxvtg9n0): the same predicate fired in a test with no comments in it and never
	// fired in the file it was written in.
	case ir.ObjectType, ir.ArrayType, ir.CommentType:
		for _, v := range n.Values {
			if err := expandInto(v, env, read); err != nil {
				return err
			}
		}
		return nil
	case ir.StringType:
		if !exprs.Templated(n.String) {
			return nil
		}
		v, err := launch.ExpandValue(n.String, env)
		if err != nil {
			return err
		}
		// CloneTo copies content but clears the destination's parent linkage, so restore it:
		// the node stays where it is in the document, only its value changes.
		//
		// AND ITS TAG SURVIVES. CloneTo copies the source's tag over the destination's, and an
		// expanded value carries none — so `tmp: !delete .[x]` would otherwise hand back a write
		// of x, silently turning a deletion into its opposite. The tag belongs to the node's
		// place in the document, not to the value being substituted into it.
		//
		// None, because the environment holds values (eval.ToAny), not nodes: a tag or a comment
		// on what the expression reads is not carried, and a number held only as text arrives as
		// a string. The reference says so (docs/reference/action.md, Expressions).
		parent, field, index, tag := n.Parent, n.ParentField, n.ParentIndex, n.Tag
		v.CloneTo(n)
		n.Parent, n.ParentField, n.ParentIndex, n.Tag = parent, field, index, tag
		return nil
	}
	return nil
}

// answerRead replaces a path read with what it names. Checked before the type switch because
// the tag rides on the ADDRESS — an object or a string — and either would otherwise be walked as
// ordinary content. What a read brings in is not expanded again: it is the store's data, and the
// walk has already passed it.
func answerRead(n *ir.Node, env launch.Binding, read ReadFn) error {
	if read == nil {
		return fmt.Errorf("!%s is not available here: it reads at the commit that caused a "+
			"firing, so it needs one", PathKind(n))
	}
	v, err := read(n, env)
	if err != nil {
		return err
	}
	parent, field, index := n.Parent, n.ParentField, n.ParentIndex
	v.DeepCopy().CloneTo(n)
	n.Parent, n.ParentField, n.ParentIndex = parent, field, index
	return nil
}

// answerReads replaces every path read in a document with what it names, and touches nothing
// else: a CONDITION's predicate, whose strings are a pattern's (a `!let`'s `.[name]` is tony's
// to bind, when the match runs) and are not a firing's expressions. A read's own address is
// expanded, against env.
func AnswerReads(n entity.Payload, env launch.Binding, read ReadFn) error {
	if n == nil {
		return nil
	}
	if PathKind(n) != "" {
		return answerRead(n, env, read)
	}
	switch n.Type {
	case ir.ObjectType, ir.ArrayType, ir.CommentType:
		for _, v := range n.Values {
			if err := AnswerReads(v, env, read); err != nil {
				return err
			}
		}
	}
	return nil
}

// THE OLD SPELLING. Before a patch's and a derive's values were expressions, a reference was
// `$name`, a kpath read by viff: `$subject.value.sha`. Left as it is, that text is now text,
// and a patch would write the six words onto the subject where it meant the sha. A prompt can
// carry `$HOME` to an agent as written; a fact cannot carry a reference nobody resolved. So it is
// refused at install, by name, with the spelling to write (legacyRef).

// legacyRef is the first old-spelling reference in a document's string values, outside the
// expressions it holds — `$[$env["pr-number"]]` is not one — or "" for none.
func LegacyRef(n entity.Payload) string {
	found := ""
	EachText(n, func(s string) {
		if found != "" {
			return
		}
		last := 0
		for _, sp := range exprs.Expressions(s) {
			if r := legacyIn(s[last:sp.Start]); r != "" {
				found = r
				return
			}
			last = sp.End
		}
		found = legacyIn(s[last:])
	})
	return found
}

// legacyIn is the first `$name` in text, with the steps the old spelling took after it
// (`.field`, `[0]`), without its `$`; "" for none. A `$` before anything but a name is text:
// `$5`, `100$`, a lone `$`, and `$$`.
func legacyIn(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] != '$' {
			continue
		}
		if i+1 < len(s) && s[i+1] == '$' {
			i++
			continue
		}
		if l := refAt(s[i:]); l > 0 {
			return s[i+1 : i+l]
		}
	}
	return ""
}

// legacyRefusal says what to write instead of the old spelling of ref, found at where.
func LegacyRefusal(where, ref string) error {
	return fmt.Errorf("%s carries $%s, the old spelling of a reference. A value is an expression "+
		"now: write .[%s] for the value itself, typed, or $[%s] inside text. Text that means a "+
		"literal dollar is written as an expression too: '$[\"$%s\"]'",
		where, ref, ref, ref, ref)
}

// legacyAddress is the refusal of the old spelling in a read's address written as a string,
// nil for none. The general refusal (legacyRefusal) says to write `.[ref]`, which a dotted address
// refuses in its turn (dottedExpressions); this one says what a dotted address takes: the
// expression in a quoted segment, or the address as a list.
func LegacyAddress(where string, doc entity.Payload) error {
	return eachPathRead(doc, func(n *ir.Node) error {
		s, ok := addressText(n)
		if !ok {
			return nil
		}
		ref := LegacyRef(ir.FromString(s))
		if ref == "" {
			return nil
		}
		return fmt.Errorf("%s: !%s %q carries $%s, the old spelling of a reference. In a dotted "+
			"address the expression goes in a quoted segment, `%s`, or the address is written as a "+
			"list with the expression as a segment of its own, `.[%s]`", where, PathKind(n), s, ref,
			quotedRespelling(s, ref), ref)
	})
}

// quotedRespelling is s with its first `$ref` written as `$[ref]` and the segment holding it
// quoted: `git.repo.$subject.value.head` is `git.repo."$[subject.value.head]"`.
func quotedRespelling(s, ref string) string {
	tok := "$" + ref
	start := strings.Index(s, tok)
	if start < 0 {
		return s
	}
	end := start + len(tok)
	segStart := strings.LastIndex(s[:start], ".") + 1
	if segStart < len(s) && (s[segStart] == '"' || s[segStart] == '\'') {
		// Quoted already: the expression is all it needs.
		return s[:start] + "$[" + ref + "]" + s[end:]
	}
	segEnd := len(s)
	if i := strings.Index(s[end:], "."); i >= 0 {
		segEnd = end + i
	}
	return s[:segStart] + `"` + s[segStart:start] + "$[" + ref + "]" + s[end:segEnd] + `"` + s[segEnd:]
}

// expressionRefusal is what is wrong with the first expression in doc that is refused at
// install, nil for none. where names the document, `action.patch`.
//
// AN EXPRESSION THAT DOES NOT PARSE is refused here rather than at the firing, where it would
// fail every firing of the rule, and before that, a firing's question of what the expressions
// read of the subject (wantsOf) would have gone unasked.
//
// A WHOLE VALUE THAT IS A MAP OR A LIST LITERAL, `.[{findings: data.findings}]`, is refused for
// what it does with absence. A plain path that is not there refuses the firing, and that is the
// rule a value written into the store is held to. Inside a larger expression the same path is
// null, and a literal is a larger expression: the map would be written with `findings: null`,
// a fact nobody stated. In tony the map is a map already, and each value its own expression,
// `{findings: .[data.findings]}`, so each field is held to the rule. A literal deeper in the
// expression, `map(data.items, {{id: #.id}})`, builds what tony cannot, and stands.
func ExpressionRefusal(where string, doc entity.Payload) error {
	var err error
	EachText(doc, func(s string) {
		if err != nil {
			return
		}
		for _, sp := range exprs.Expressions(s) {
			tree, perr := parser.Parse(sp.Expr)
			if perr != nil {
				err = fmt.Errorf("%s: %q does not parse: %w", where, s, perr)
				return
			}
			if !exprs.Whole(s) {
				continue
			}
			if tony, ok := tonyLiteral(tree.Node); ok {
				err = fmt.Errorf("%s: %q builds a %s inside an expression, where a field that "+
					"is not there is null rather than a refusal. Write it in tony, each value its "+
					"own expression: %s", where, s, literalKind(tree.Node), tony)
				return
			}
		}
	})
	return err
}

// tonyLiteral is a map or a list literal respelled as tony, each value its own `.[…]`; false
// for anything else. A key that is computed has no tony spelling, and the respelling is a
// pattern for one.
func tonyLiteral(n ast.Node) (string, bool) {
	switch x := n.(type) {
	case *ast.MapNode:
		parts := make([]string, len(x.Pairs))
		for i, pn := range x.Pairs {
			pair := pn.(*ast.PairNode)
			k, ok := pair.Key.(*ast.StringNode)
			if !ok {
				return "{name: .[expression], …}", true
			}
			key := k.Value
			if !plainKey(key) {
				key = strconv.Quote(key)
			}
			parts[i] = key + ": .[" + pair.Value.String() + "]"
		}
		return "{" + strings.Join(parts, ", ") + "}", true
	case *ast.ArrayNode:
		parts := make([]string, len(x.Nodes))
		for i, el := range x.Nodes {
			parts[i] = ".[" + el.String() + "]"
		}
		return "[" + strings.Join(parts, ", ") + "]", true
	}
	return "", false
}

func literalKind(n ast.Node) string {
	if _, ok := n.(*ast.MapNode); ok {
		return "map"
	}
	return "list"
}

// plainKey is whether a map key reads as itself unquoted in tony.
func plainKey(k string) bool {
	if k == "" || !identStart(k[0]) {
		return false
	}
	for i := 1; i < len(k); i++ {
		if !identPart(k[i]) && k[i] != '-' {
			return false
		}
	}
	return true
}

// refAt reports the length of the old spelling's reference token at the start of s, or 0 when
// what follows '$' is not one: a name, then `.name` and `[digits]` steps.
func refAt(s string) int {
	if len(s) < 2 || s[0] != '$' || !identStart(s[1]) {
		return 0
	}
	i := 1
	for i < len(s) && identPart(s[i]) {
		i++
	}
	for i < len(s) {
		switch {
		case s[i] == '.' && i+1 < len(s) && identStart(s[i+1]):
			i += 2
			for i < len(s) && identPart(s[i]) {
				i++
			}
		case s[i] == '[':
			j := i + 1
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if j == i+1 || j >= len(s) || s[j] != ']' {
				return i
			}
			i = j + 1
		default:
			return i
		}
	}
	return i
}

func identStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func identPart(c byte) bool { return identStart(c) || (c >= '0' && c <= '9') }

// bindingFor is what an action's spawn expressions are evaluated against (launch.Binding): each
// field of the payload its references read (see refSource), by its name, and `subject`, the
// RESOLVED subject it is about, as {ref, name, value}: its address, the address's last segment,
// and its payload.
//
// value is its own argument because it is not always payload: for a completion hook payload is
// the finished task's record, whose fields are `status`, `result`, `data` and `err`, and value is
// the subject as it is when the task ends (apply.Applier.spawnSubjectValue). nil leaves
// `subject.value` out, so an expression that reads it is refused as naming something absent.
//
// `subject` is set LAST: it is the one reserved name, and a payload field happening to be called
// `subject` must not shadow it.
//
// entity.Fields and not ir.ToMap, because a payload put from a file with a head comment is stored
// with it: its root is a Comment node wrapping the object. IsObj sees through the wrapper, so the
// rule's condition matches; Fields unwraps, as the match does. A payload that is not an object (42,
// true) has no named parts, so only `subject` is bound.
//
// CONVERTED ONCE where value is the payload, a rule's own firing and a gate's pose: its fields
// are the entries of the whole, which an expression only reads.
func BindingFor(payload entity.Payload, subject entity.Ref, value entity.Payload) launch.Binding {
	b := launch.Binding{}
	whole := AnyOf(value)
	if m, ok := whole.(map[string]any); ok && value == payload {
		maps.Copy(b, m)
	} else {
		for k, v := range entity.Fields(payload) {
			b[k] = AnyOf(v)
		}
	}
	subj := map[string]any{subjPartRef: subject.String(), subjPartName: subject.Name()}
	if value != nil {
		subj[SubjPartValue] = whole
	}
	b[RefSubject] = subj
	return b
}

// taskFacts gives a completion hook's spawn every fact of the task that ended, whether or not
// the task had it: `result` and `err` are "" where it said nothing, and `data` is null where its
// result is no document. So `$[err]` in a prompt an onDone and an onFailed share reads the same
// in both, as `$[status]` does. And `orphaned` is false where the record does not say it: an
// absent path refuses a firing, so a hook that reads it finds it on every end.
func TaskFacts(b launch.Binding) {
	for _, k := range []string{"result", "err"} {
		if _, ok := b[k]; !ok {
			b[k] = ""
		}
	}
	if _, ok := b["data"]; !ok {
		b["data"] = nil
	}
	if _, ok := b[mirror.OrphanedField]; !ok {
		b[mirror.OrphanedField] = false
	}
}

// anyOf is n as an expression reads it (eval.ToAny), nil for no node.
func AnyOf(n entity.Payload) any {
	if n == nil {
		return nil
	}
	return tonyeval.ToAny(n)
}

// payloadPaths is every field under a payload, keyed by its dotted path (`a.b`), at any depth of
// objects: what the clobber advice compares between a derive and a patch (clobberNotes). A list
// is one field, and its elements are not paths of their own: a patch writing `reviewers` writes
// the list.
//
// A SEGMENT HOLDING A DOT IS SKIPPED, itself and everything under it: `a.b` as a field name and
// `a` containing `b` would produce the same key, and one would silently win.
func PayloadPaths(payload entity.Payload) map[string]entity.Payload {
	out := map[string]entity.Payload{}
	var walk func(n entity.Payload, prefix string)
	walk = func(n entity.Payload, prefix string) {
		for k, v := range entity.Fields(ir.Uncomment(n)) {
			if strings.Contains(k, ".") {
				continue
			}
			path := k
			if prefix != "" {
				path = prefix + "." + k
			}
			out[path] = v
			walk(v, path)
		}
	}
	walk(payload, "")
	return out
}
