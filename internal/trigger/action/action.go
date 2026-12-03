package action

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/exprs"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// EachSpawn visits every spawn under an action with the chain that names it — the action's
// own, each completion hook's, each `seq` element's — in the same spellings navigate reads
// back. It is the walk a check over what a charter would launch needs, and it lives beside
// navigate so the two cannot disagree about what a chain is.
func (a *Action) EachSpawn(fn func(chain string, spec *launch.Spec)) {
	a.EachSpawnAt("", fn)
}

func (a *Action) EachSpawnAt(chain string, fn func(string, *launch.Spec)) {
	if a == nil {
		return
	}
	if a.Spawn != nil {
		fn(chain, a.Spawn)
	}
	for _, h := range []struct {
		name string
		act  *Action
	}{{"onDone", a.OnDone}, {"onFailed", a.OnFailed}, {"onCancelled", a.OnCancelled}} {
		h.act.EachSpawnAt(chain+"."+h.name, fn)
	}
	for i := range a.Seq {
		a.Seq[i].EachSpawnAt(fmt.Sprintf("%s.%s[%d]", chain, ids.SeqField, i), fn)
	}
}

// hookNamed resolves a completion hook by its FIELD name — the inverse of hookField, and the
// half navigate needs, since a chain carries the name rather than the status.
func (a *Action) HookNamed(field string) *Action {
	switch field {
	case "onDone":
		return a.OnDone
	case "onFailed":
		return a.OnFailed
	case "onCancelled":
		return a.OnCancelled
	}
	return nil
}

func (a Action) WritesSubject() bool {
	if a.Patch != nil {
		return true
	}
	for _, el := range a.Seq {
		if el.WritesSubject() {
			return true
		}
	}
	for _, h := range []*Action{a.OnDone, a.OnFailed, a.OnCancelled} {
		if h != nil && h.WritesSubject() {
			return true
		}
	}
	return false
}

// deriveTarget is one derive's address and content: the place it writes, then the payload.
type DeriveTarget struct {
	// Path is the place the derive writes under.
	Path []string
	// Key makes the derived id a function of (rule, subject, KEY) rather than of (rule,
	// subject) — one entity per value of something, where a plain derive gives exactly one.
	//
	// It is `!each`'s key without the fan-out, and it exists because "one per tip" could not be
	// said: a merge train needs a batch per main, and a derive re-firing at a new tip wrote the
	// same address, so the SAME gate id was asked and the second batch inherited the first
	// batch's answer. A gate is identified by (trigger, gate, subject); if the subject cannot
	// vary, two batches are one subject, asked about as one.
	//
	// It keys on STATE deliberately, which `!each` already does (`key: .[item.symbol]`), and the
	// invariant is the one a fan-out rests on rather than an exception to it: a derive may carry
	// state exactly when its address is a function of that same state. A re-fire reading the
	// same subject computes the same key, writes the same bytes to the same address, and dies as
	// the no-op that lets a rule read a higher level safely.
	Key entity.Payload
	// ID is `key` with the composition dropped: the derived entity is the place plus this
	// value, verbatim, so `viff-dev.drift.head.aaaa1111` is an address a charter can SPELL.
	//
	// That is the whole difference, and it is the reader's. A keyed id is
	// `head-moved@git.viff.head@aaaa1111` — a function of (rule, subject, key), which no
	// charter can compose, so anything wanting that record has to describe it instead of naming
	// it. Describing it costs a glob and a predicate at every reader; naming it costs nothing.
	//
	// WHAT THE PREFIX BOUGHT, and who pays for it now: two subjects of one rule that compute the
	// same key share one entity here, where `key` gives them one each. So `id` says the key
	// identifies the record ACROSS subjects — `head-moved`'s does, its subject being the single
	// entity `git.viff.head` — and `key` says it identifies it only within one. Getting that
	// backwards is the clobber this charter already paid for once, one plane over.
	//
	// The PLACE is still the engine's: a derive may only write inside its own stratum, checked
	// at install, and `id` does not touch that. What the author takes on is the id within it.
	ID      entity.Payload
	Payload entity.Payload
	// Each is set when this target fans out: one derived entity per element of `over`,
	// addressed by `key`. Payload is nil then, and vice versa.
	Each *EachSpec
}

// segs is the target's address.
func (d DeriveTarget) Segs() []string { return d.Path }

// refFor is the entity this derive writes: the target's own place, then the segments the engine
// derived for it.
//
// SEGMENTS RATHER THAN AN ID, so a derived entity is as deep as what it is about — the target,
// the rule, and the subject's own address. What that costs is stated where it is paid: a reader
// of derived entities says how deep they are, and how deep they are follows from the depth of
// the subjects the producing rule selects.
func (d DeriveTarget) RefFor(segs ...string) entity.Ref {
	return entity.RefAt(append(append([]string{}, d.Segs()...), segs...)...)
}

// match is the target as the pattern the level and confinement checks compare against. A
// literal `id` is part of the address the checks can see, so a level may own exactly the
// entity a projection writes rather than the whole place beneath it.
func (d DeriveTarget) Match() match.Match {
	segs := make([]*ir.Node, 0, len(d.Path)+1)
	for _, sg := range d.Path {
		segs = append(segs, ir.FromString(sg))
	}
	if lit := LiteralKey(d.ID); lit != "" {
		segs = append(segs, ir.FromString(lit))
	}
	return match.Match{match.KeyPath: segs}
}

func (d DeriveTarget) Addr() string { return entity.JoinSegs(d.Segs()) }

// eachSpec is `!each {over, key, value}` — the fan-out form of a derive.
//
// It exists because one firing derives exactly one entity, and a task that answers with twelve
// findings has eleven of them left as prose (git-issue e95q3frq, and now). The invariant it must not break is the one the level
// ordering rests on: a derive's content is fixed by its address, so a re-fire writes the same
// bytes to the same place and dies as a no-op. A fan-out keeps that in the generalised form —
// **content may carry state exactly when the address is a function of that same state** — which
// is what `key` declares and why it is not optional.
type EachSpec struct {
	Over entity.Payload // one whole `.[…]`: the collection to walk
	Key  entity.Payload // one whole `.[…]` read from the element: the address suffix
	// ID is Key with the composition dropped, exactly as a single derive's is: the element
	// lands at the place plus this value, so a fan-out can write onto entities a DIFFERENT
	// rule owns the naming of. That is the whole use — a fan-out addressed by `key` can only
	// ever create its own copies, and "mark every commit that is already reflected" needs to
	// land on the record the commit's own rule derives. See deriveTarget.ID.
	ID    entity.Payload
	Value entity.Payload // the payload template, per element
}

// isEach reports whether this derive target's value carries the fan-out tag.
func isEach(n entity.Payload) bool {
	if n == nil {
		return false
	}
	for _, t := range match.SemTags(n.Tag) {
		if head, _, _ := ir.TagArgs(t); head == eachTag {
			return true
		}
	}
	return false
}

// readEach pulls the triple out of a tagged node. It reports what is missing rather than
// filling in a default: every one of the three is load-bearing, and a fan-out with no `key`
// is the shape whose address would stop being a function of its content.
func readEach(n entity.Payload) (*EachSpec, error) {
	if n.Type != ir.ObjectType {
		return nil, fmt.Errorf("!each takes an object of over/key/value, got %v", n.Type)
	}
	spec := &EachSpec{}
	seen := map[string]bool{}
	for i, f := range n.Fields {
		name := f.String
		if !eachFields[name] {
			return nil, fmt.Errorf("!each has no field %q — it takes over, key and value", name)
		}
		seen[name] = true
		switch name {
		case "over":
			spec.Over = n.Values[i]
		case "key":
			spec.Key = n.Values[i]
		case "id":
			spec.ID = n.Values[i]
		case "value":
			spec.Value = n.Values[i]
		}
	}
	if seen["key"] && seen["id"] {
		return nil, fmt.Errorf("!each has both `key` and `id`, which are the same question " +
			"answered twice: `key` addresses each element beneath this rule and subject, `id` " +
			"addresses it by the value alone. Pick the one that says whether two subjects " +
			"fanning out over the same value write one entity or two")
	}
	for _, want := range []string{"over", "value"} {
		if !seen[want] {
			return nil, fmt.Errorf("!each is missing %q: it walks `over`, addresses each element "+
				"by `key` or `id`, and writes `value`", want)
		}
	}
	if !seen["key"] && !seen["id"] {
		return nil, fmt.Errorf("!each is missing an address: it walks `over` and writes `value`, " +
			"and each element needs a `key` (composed under this rule and subject) or an `id` " +
			"(the value alone)")
	}
	return spec, nil
}

// wholeExpr reports the expression a node consists ENTIRELY of: a string that is one `.[…]` and
// nothing else, answered as written. An expression embedded in text interpolates and yields a
// string, which is right for a prompt and wrong for both of these fields: `over` names a
// collection to walk and `key` names an identity, and neither has a meaning as "some text with a
// value in it".
func WholeExpr(n entity.Payload) (string, bool) {
	n = ir.Uncomment(n)
	if n == nil || n.Type != ir.StringType || !exprs.Whole(n.String) {
		return "", false
	}
	return n.String, true
}

// derives reads THIS action's derive block into its targets: a list of entries, each naming the
// place it writes under as a path.
func (a Action) Derives() []DeriveTarget {
	// UNWRAPPED AT EVERY LEVEL, because a charter is where people write comments and a head
	// comment WRAPS the value it precedes; a comment is not a container.
	d := ir.Uncomment(a.Derive)
	if d == nil || d.Type != ir.ArrayType {
		return nil // refused by validate; nothing to walk
	}
	var out []DeriveTarget
	for _, el := range d.Values {
		t, ok := derivePathTarget(ir.Uncomment(el))
		if !ok {
			continue // refused by validate; nothing to walk
		}
		out = append(out, t)
	}
	return out
}

// derivePathTarget reads one entry of the list form: an address as a path, and the content —
// a literal `value`, or an `!each` fan-out, exactly as the map form takes.
func derivePathTarget(el *ir.Node) (DeriveTarget, bool) {
	if el == nil || el.Type != ir.ObjectType {
		return DeriveTarget{}, false
	}
	var t DeriveTarget
	var content *ir.Node
	for i, key := range el.Fields {
		if key == nil || key.Type != ir.StringType {
			continue
		}
		val := ir.Uncomment(el.Values[i])
		switch key.String {
		case "path":
			segs, ok := addressSegs(val)
			if !ok {
				return DeriveTarget{}, false
			}
			t.Path = segs
		case "value":
			content = val
		case "key":
			t.Key = val
		case "id":
			t.ID = val
		}
	}
	if len(t.Path) == 0 {
		return DeriveTarget{}, false
	}
	if isEach(content) {
		t.Each, _ = readEach(content)
	} else {
		t.Payload = content
	}
	return t, true
}

// deriveContentNode is the `value` of one list-form derive entry — what goes at the address.
func deriveContentNode(el *ir.Node) *ir.Node {
	if el == nil || el.Type != ir.ObjectType {
		return nil
	}
	for i, key := range el.Fields {
		if key != nil && key.Type == ir.StringType && key.String == "value" {
			return ir.Uncomment(el.Values[i])
		}
	}
	return nil
}

// addressSegs reads an address written as a list of names — `[viff-dev, drift, head]`, or the
// same under `!viff-path`. A derive TARGET is a place to write, so its segments are names: an
// operator selects, and there is nothing to select when the question is where to put something.
func addressSegs(n *ir.Node) ([]string, bool) {
	if n == nil {
		return nil, false
	}
	if n.Type == ir.StringType {
		segs, err := entity.PathSegs(n.String)
		return segs, err == nil && len(segs) > 0
	}
	if n.Type != ir.ArrayType {
		return nil, false
	}
	out := make([]string, 0, len(n.Values))
	for _, v := range n.Values {
		text, ok := match.StepText(ir.Uncomment(v))
		if !ok || text == "" {
			return nil, false
		}
		out = append(out, text)
	}
	return out, len(out) > 0
}

// allDerives reads the derives of this action AND everything below it — a sequence's elements,
// a completion hook's action. An install check has to see the whole tree, because a derive
// inside an onDone crosses a level exactly as one at the top does.
func (a Action) AllDerives() []DeriveTarget {
	out := a.Derives()
	for _, el := range a.Seq {
		out = append(out, el.AllDerives()...)
	}
	for _, h := range []*Action{a.OnDone, a.OnFailed, a.OnCancelled} {
		if h != nil {
			out = append(out, h.AllDerives()...)
		}
	}
	return out
}

// validateDerive checks one action's derive block: the address is two levels, the content is an
// object, and — the load-bearing one — the content is LITERAL.
func (a Action) validateDerive() error {
	if a.Derive == nil {
		return nil
	}
	// A SUSPENSION IS NOT A DERIVATION. The table a suspension holds by is written by the route
	// that writes its record, and by nothing that observes the store, so a record a rule derived
	// would suspend nothing while every listing said it did.
	for _, t := range a.Derives() {
		if segs := t.Segs(); len(segs) >= 2 && segs[0] == entity.ViffRoot && segs[1] == charter.System &&
			(len(segs) == 2 || segs[2] == charter.SuspensionKind) {
			return fmt.Errorf("action.derive into %s: a suspension is made by `viff flow suspend`, "+
				"and a record a rule wrote there would hold nothing", strings.Join(segs, "."))
		}
	}
	// Past the comment wrapper before asking what the shape is — see derives(), which walks the
	// same block and refused a correctly written rule for the same reason.
	d := ir.Uncomment(a.Derive)
	// Each entry names its place as a path, and its content is a literal payload or an `!each`.
	if d.Type == ir.ArrayType {
		if len(d.Values) == 0 {
			return fmt.Errorf("action.derive is empty: it names where to write and what goes there")
		}
		for i, el := range d.Values {
			t, ok := derivePathTarget(ir.Uncomment(el))
			if !ok {
				return fmt.Errorf("action.derive[%d] must be {path: \"<a.kinded.path>\", value: …}: the "+
					"path is where it writes and the value is what goes there", i)
			}
			if isEach(deriveContentNode(ir.Uncomment(el))) {
				// The `!each` NODE, not the entry holding it: the entry carries `path` and
				// `value`, and the fan-out's closed keyspace is over/key/value.
				if err := validateEach(deriveContentNode(ir.Uncomment(el))); err != nil {
					return fmt.Errorf("action.derive[%d]: %w", i, err)
				}
				continue
			}
			where := strings.Join(t.Path, ".")
			if err := checkLiteralDerive(t.Payload, where); err != nil {
				return err
			}
			if t.Key != nil && t.ID != nil {
				return fmt.Errorf("action.derive.%s has both `key` and `id`, which are the same "+
					"question answered twice: `key` addresses one entity per value BENEATH this "+
					"rule and subject, `id` addresses it by the value alone. Pick the one that "+
					"says whether two subjects with the same value are one record or two", where)
			}
			if err := checkDeriveKey(t.Key, where); err != nil {
				return err
			}
			if err := checkDeriveID(t.ID, where); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("action.derive is a list of {path: \"<a.kinded.path>\", value: …} entries: the path " +
		"is the place it writes under and the value is what goes there")
}

// validateEach checks a fan-out at install: the triple is there, `over` and `key` are single
// references, `key` is rooted at the element, and `value` is an object whose references reach
// the element or the subject's identity and nothing else.
//
// This is where the plain form's rule is RELAXED, and it is worth being exact about what
// replaces it. A plain derive may not carry state because its address is (rule, subject) and a
// stateful payload at a fixed address would make a read of a higher level live. A fan-out's
// address is (rule, subject, key) and `key` is read out of the element — so the same answer
// yields the same addresses carrying the same payloads, which is the same no-op by a different
// route. Content may carry state exactly when the address is a function of that same state.
func validateEach(n entity.Payload) error {
	spec, err := readEach(n)
	if err != nil {
		return err
	}
	if _, ok := WholeExpr(spec.Over); !ok {
		return fmt.Errorf("!each `over` must be one expression and nothing else, the collection " +
			"to walk (`over: .[data.findings]`), not text with one in it: an expression embedded " +
			"in a string interpolates to text, and there is nothing to walk in that")
	}
	// `key` or `id` — the same check, since they differ in what the engine puts in FRONT of
	// the value, not in what the value may be read from.
	which, spelling := spec.Key, "key"
	if spec.ID != nil {
		which, spelling = spec.ID, "id"
	}
	key, ok := WholeExpr(which)
	if !ok {
		return fmt.Errorf("!each `%s` must be one expression and nothing else, read from the "+
			"element (`%s: .[item.symbol]`, or composed, `'.[item.symbol + \"-\" + item.kind]'`)",
			spelling, spelling)
	}
	if bad := ReadsOnly(ir.FromString(key), false, RefItem); bad != "" {
		return fmt.Errorf("!each `%s` is %s, which reads %s: an element's address must be read "+
			"out of THE ELEMENT, `%s`, and nothing else. That is the whole of what makes a "+
			"fan-out safe — the same answer yields the same addresses — and one read from "+
			"anywhere else would give every element the same address", spelling, key, bad, RefItem)
	}
	// AND IT READS THE ELEMENT. Refusing every name but `item` leaves a key that reads no name at
	// all, `.["fixed"]` or `.[1 + 1]`, and that is the same address for every element: each
	// writes over the last, and the fan-out derives one entity.
	if reads, _ := exprs.ReadsIn(key); !slices.ContainsFunc(reads, func(r exprs.Path) bool { return r[0] == RefItem }) {
		return fmt.Errorf("!each `%s` is %s, which reads nothing of the element: every element "+
			"would land at one address, each writing over the last. An element's address is read "+
			"out of THE ELEMENT, `%s: .[item.symbol]`", spelling, key, spelling)
	}
	if spec.Value == nil || spec.Value.Type != ir.ObjectType {
		// Same reason a plain derive's payload must be an object: the engine writes the subject
		// linkage into it, and a scalar has nowhere to hold it.
		return fmt.Errorf("!each `value` must be an object: the engine writes the subject this " +
			"derivation is about into it, which a scalar has nowhere to hold")
	}
	if bad := ReadsOnly(spec.Value, true, RefItem, refs.RefSubject); bad != "" {
		return fmt.Errorf("!each `value` reads %s: an element's payload may read the ELEMENT "+
			"(`%s`) and the firing's subject (`%s` and its parts), and nothing else. "+
			"`%s.commit` is refused here for the reason it is refused in a plain derive: it is "+
			"a function of WHEN the firing happened rather than of what it is about, so a derive "+
			"carrying one writes something new on every lap", bad, RefItem, refs.RefSubject, refs.RefSubject)
	}
	return nil
}

// Action is what a trigger does when it fires and its gates proceed — declarative data,
// not a Go closure: optionally set fields on an entity (a state transition) and/or spawn a
// task (a launch.Spec). The engine interprets it via apply.
//
// It has no target of its own: what an action acts on is the Condition's Subject. (This
// replaced a `setRef` field and a charter-set `spawn.subject`, which expressed the same
// thing twice, by side channel, and only existed because the subject reference was wired to
// the matched entity rather than to the subject.)
//
// The names an action's expressions read: each field of the changed payload by name (`stage`,
// `path`, …), and `subject`, the RESOLVED subject, set last so a payload field cannot shadow
// it. A Patch value that is one `.[…]` and nothing else becomes the expression's value, keeping
// its type (`.[result]`, `.[viff.review.step]`, `.[result.findings[0].id]`) — see deref.go,
// which is what lets a task's output become a fact the next `when` can match rather than only
// text in the next prompt. A `$[…]` inside text is written into the text, in a patch as in a
// Spawn's strings (launch.Spec.Bind).
//
//tony:schemagen=viff-action,notag,comment=Doc,lineComment=Note
type Action struct {
	// Doc and Note are the comments this was WRITTEN with — the lines above it, and the one
	// beside it. See Trigger.Doc: they ride the node rather than being fields of the document,
	// and they exist so a charter read back is the one its author wrote.
	Doc  []string `tony:"-"`
	Note []string `tony:"-"`
	// Patch is applied to the subject's payload with tony.Patch — the WRITE half of the
	// vocabulary whose read half is a Match. It merges rather than assigns, so a nested
	// write touches one subtree instead of replacing its parent, and it can carry the
	// mergeop operators (`!delete`, `!replace`, …) that a field overlay had no way to say.
	//
	// It replaced `set`, a shallow top-level overlay. The name went with the semantics:
	// this deep-merges, deletes and replaces, and "set" describes one of those. (Like the
	// read side's `value`, it is unrestricted in shape: `patch: 42` is a legitimate
	// whole-value replace, because a payload is any tony value.) See docs/trigger-model.md.
	// Spelled entity.Payload, which is what it IS. That was impossible until go-tony
	// v0.0.95: the resolver could not follow an alias ("Payload is not a named type"), so
	// every schemagen'd field had to say *ir.Node and the domain vocabulary was absent from
	// exactly the declarations a reader of the schema reads. Fixed, so the name is back.
	Patch entity.Payload `tony:"field=patch,omitzero"`

	// Derive writes an entity that is NOT the subject — the one thing a patch cannot do, and
	// the reason the level ordering exists. It is addressed <system>.<kind>, exactly two
	// levels, and everything below is payload; the derived entity's id is the engine's (a
	// function of rule and subject), as a spawn's is, so a re-fire is idempotent and no two
	// rules can ever address the same derived entity.
	//
	// Its content may reference the firing's SUBJECT and nothing else — every part of it,
	// including subject.value, and refused at install for anything further (validateDerive,
	// via deriveMayReference). The line is not "no references": that was where this started
	// and it was too strict, since including something of the subject in another entity is
	// what a derive is FOR.
	//
	// What the ordering actually needs is content the levels above cannot influence. Nothing
	// above can write the subject — a patch touches only its own subject and a derive only
	// climbs — so a read from above that wakes the rule without changing the subject resolves
	// subject.value to the same bytes, writes them to the same address, and dies as a no-op
	// the store ends by itself. That is what lets a rule read a HIGHER level without the read
	// becoming a cycle. subject.commit is the one part refused, because it is a function of
	// WHEN the firing happened rather than of the subject, so a read from above does change
	// it. The worked cycle is on deriveMayReference. See stratum.go and docs/strata.md.
	Derive entity.Payload `tony:"field=derive,omitzero"`

	Spawn *launch.Spec `tony:"field=spawn,omitzero"`

	// Seq runs its elements IN ORDER, each starting when the previous one completes. It is
	// the only construct the model needed for sequencing, because parallelism already has
	// one: independent triggers matching the same condition. The two axes stay orthogonal in
	// the id space — breadth is distinct roots sharing a subject, depth is extension of one
	// chain — which is why there is no `par`. See docs/trigger-model.md.
	//
	// The sequence owns the DONE slot of each element: an element may carry onFailed /
	// onCancelled as off-ramps (firing one ends the sequence), but not onDone,
	// because the list already says what comes next. This action's own onDone fires after the
	// WHOLE sequence, so a sequence is a unit with its own completion and nesting composes.
	// SeqDoc/SeqNote: the list is not a struct, so the comments about `seq:` need the field.
	// SeqDoc takes the line above `seq:` AND the one above its first element, which are one
	// comment (see Trigger.GatesDoc); each later element keeps its own on the Action it is.
	SeqDoc  []string `tony:"-"`
	SeqNote []string `tony:"-"`
	Seq     []Action `tony:"field=seq,omitzero,comment=SeqDoc,lineComment=SeqNote"`

	// Completion hooks: when this action's Spawn reaches a terminal status, the matching
	// hook fires as a full Action (set + spawn + its own onX) about the same subject — so a
	// chain (review → merge → approve) reads top-to-bottom in one trigger. The engine applies
	// it scoped to exactly this spawn's task (see Engine.applyHook / hookFor). A task that
	// ended because viff and its runner lost each other is `failed`, and its record says
	// `orphaned: true`, which onFailed reads.
	OnDone      *Action `tony:"field=onDone,omitzero"`      // status done (success)
	OnFailed    *Action `tony:"field=onFailed,omitzero"`    // status failed
	OnCancelled *Action `tony:"field=onCancelled,omitzero"` // status cancelled
}

// hookFor returns the completion hook for a terminal status (nil if none). The three terminal
// statuses map to the three onX fields; non-terminal statuses have no hook.
func (a *Action) HookFor(s task.Status) *Action {
	switch s {
	case task.Done:
		return a.OnDone
	case task.Failed:
		return a.OnFailed
	case task.Cancelled:
		return a.OnCancelled
	}
	return nil
}

// hookField is hookFor's other half: the NAME of the field a terminal status fires, which
// is the segment a chain kpath descends by. `review` + status done → `review.onDone`, which
// is the address of that hook inside the trigger — so a chain reads back as a lookup into
// the charter rather than as a private naming scheme. Empty for a non-terminal status.
func HookField(s task.Status) string {
	switch s {
	case task.Done:
		return "onDone"
	case task.Failed:
		return "onFailed"
	case task.Cancelled:
		return "onCancelled"
	}
	return ""
}

// hasHooks reports whether any completion hook is set — used to require a spawn for them.
func (a *Action) hasHooks() bool {
	return a.OnDone != nil || a.OnFailed != nil || a.OnCancelled != nil
}

// does reports whether this action would do anything at all: write the subject, write another
// entity, or start work. Hooks are not among them — a hook is what happens WHEN something
// finishes, and there is nothing here to finish (validate refuses that separately).
func (a *Action) Does() bool {
	return a.Patch != nil || a.Derive != nil || a.Spawn != nil || len(a.Seq) > 0
}

// validate reports whether the action is installable (called from AddTrigger). A completion
// hook needs a task to complete, so any onX requires a spawn; each hook is itself an action
// and is validated recursively.
func (a Action) Validate() error {
	// THE OLD SPELLING, refused before anything is asked of the expressions: `$subject.value.sha`
	// in a patch is text now, and would land on the subject as text (deref.go, legacyRef). The
	// refusal says what to write, which no later check could.
	for _, part := range []struct {
		name string
		doc  entity.Payload
	}{{"action.patch", a.Patch}, {"action.derive", a.Derive}} {
		if err := refs.LegacyAddress(part.name, part.doc); err != nil {
			return err
		}
		if ref := refs.LegacyRef(part.doc); ref != "" {
			return refs.LegacyRefusal(part.name, ref)
		}
		// Each expression parses, and a whole value is not a map or list literal, which would
		// write null for what is absent (deref.go, expressionRefusal).
		if err := refs.ExpressionRefusal(part.name, part.doc); err != nil {
			return err
		}
	}
	// The derive's own shape and its content rule. Checked here so it runs over every action in
	// the tree — validate recurses into a sequence's elements and a hook's action — while WHERE
	// a derive may land, and where a path read inside one may reach, are checked once per rule
	// against the strata (stratum.go).
	if err := a.validateDerive(); err != nil {
		return err
	}
	// A path read anywhere in this action, patch or derive: its shape, and the two segments the
	// level check reads. `!get-path` additionally refuses anything that could name several
	// things, which is what tells it apart from `!list-paths`.
	for _, p := range []entity.Payload{a.Patch, a.Derive} {
		if _, err := refs.ReadTargets(p); err != nil {
			return err
		}
	}
	// A hook needs something that can COMPLETE. That used to mean a spawn; a sequence
	// completes too, when its last element does.
	if a.hasHooks() && a.Spawn == nil && len(a.Seq) == 0 {
		return fmt.Errorf("action.onX requires a spawn or a seq — a completion hook needs " +
			"something that finishes")
	}
	if len(a.Seq) > 0 && a.Spawn != nil {
		return fmt.Errorf("action has both `spawn` and `seq`: which one the sequence waits " +
			"for would be a coin flip. Put the spawn in the sequence as its first element")
	}
	// WHOSE AUTHORITY A TASK CARRIES is the charter's to ask for and the engine's to find out:
	// `as: subject` says "with whoever owns the record this is about", and the engine reads who
	// that is at the firing. A charter naming whom its task acts for would be naming whoever it
	// liked to act as, so that is refused rather than overwritten — the author is here to be told.
	if a.Spawn != nil {
		if a.Spawn.As != "" && a.Spawn.As != launch.AsSubject {
			return fmt.Errorf("spawn `as: %s`: the one thing a task can act with beside its rule is "+
				"`as: subject`, the owner of the record the firing is about", a.Spawn.As)
		}
		if a.Spawn.ActsFor != "" {
			return fmt.Errorf("spawn `actsFor:` is the engine's to set, from `as: subject` at the " +
				"firing; a charter naming who its task acts as would act as anybody")
		}
		// What the firing's gates settled is the engine's account too, and for a sharper reason:
		// it is what a credential vouches for.
		if len(a.Spawn.Passed) > 0 {
			return fmt.Errorf("spawn `passed:` is the engine's to set, from the gates the firing " +
				"passed; a charter naming them would vouch for an answer nobody gave")
		}
		// A credential's audience is declared: a word the charter wrote, read with the rule.
		if c := a.Spawn.Credential; c != nil {
			switch aud := strings.TrimSpace(c.Audience); {
			case aud == "":
				return fmt.Errorf("spawn `credential:` names no audience: `credential: {audience: …}` " +
					"says which system the token is for")
			case exprs.Templated(aud):
				return fmt.Errorf("spawn `credential: {audience: %s}`: the audience is declared and "+
					"not derived, so text in the subject cannot choose which system a token is good for", aud)
			}
		}
		// What the task can reach: the shape is checked here, with the author present, rather
		// than at a firing.
		if err := templatedEnvironment(a.Spawn.Environment).Check(); err != nil {
			return fmt.Errorf("spawn.environment.%w", err)
		}
		// $principal is whom the task acts for, and a rule's task acts for somebody only `as:
		// subject`.
		if a.Spawn.As == "" && a.Spawn.Autonomy.NamesPrincipal() {
			return fmt.Errorf("spawn.autonomy: %s is whom the task acts for, and this rule's task acts "+
				"for nobody but its rule; spawn it `as: subject`, or name who answers", task.PrincipalAnswerer)
		}
		// A spawn's autonomy is checked as the runner will check it, here, with the author present.
		if err := a.Spawn.Autonomy.Check(); err != nil {
			return fmt.Errorf("spawn.autonomy%w", err)
		}
		// Each row reaches the environment as written, its `$[…]` attributes still unbound, before
		// they are stood in for below.
		if err := runner.CheckReach(a.Spawn.Autonomy, a.Spawn.Environment); err != nil {
			return fmt.Errorf("spawn.%w", err)
		}
		// THE WHOLE SHAPE, as the runner checks it at the launch: a script with a prompt, a
		// model on a script, a network mode, an environment name, a timeout. Here, with the
		// author present, rather than at every firing.
		if l, _ := InstallLaunch(*a.Spawn); l.Check() != nil {
			return fmt.Errorf("spawn: %w", l.Check())
		}
		if err := launch.CheckAnnotations(a.Spawn.Agent); err != nil {
			return fmt.Errorf("spawn.%w", err)
		}
	}
	for i, el := range a.Seq {
		// The sequence owns each element's done slot — the list already says what comes
		// next, so a second answer in the same place is a contradiction, not a composition.
		if el.OnDone != nil {
			return fmt.Errorf("seq[%d] carries onDone: a sequence already says what follows "+
				"an element. Use the next element, or this action's own onDone to run after "+
				"the WHOLE sequence", i)
		}
		if err := el.Validate(); err != nil {
			return fmt.Errorf("seq[%d]: %w", i, err)
		}
	}
	for _, h := range []*Action{a.OnDone, a.OnFailed, a.OnCancelled} {
		if h == nil {
			continue
		}
		if err := h.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// credentialBeneath is the place of the first spawn below this action — a sequence's step, a
// completion hook's, however deep — that asks for a credential, and "" where none does. The
// action's own spawn is not looked at: it is the one a rule's gate admits.
func (a Action) CredentialBeneath(at string) string {
	for i, el := range a.Seq {
		where := fmt.Sprintf("%sseq[%d]", at, i)
		if el.Spawn != nil && el.Spawn.Credential != nil {
			return where
		}
		if found := el.CredentialBeneath(where + "."); found != "" {
			return found
		}
	}
	for name, h := range map[string]*Action{"onDone": a.OnDone, "onFailed": a.OnFailed, "onCancelled": a.OnCancelled} {
		if h == nil {
			continue
		}
		if h.Spawn != nil && h.Spawn.Credential != nil {
			return at + name
		}
		if found := h.CredentialBeneath(at + name + "."); found != "" {
			return found
		}
	}
	return ""
}

// noNestedSeq rejects a second `seq` anywhere below one. Stated over CHAINS rather than over
// elements — "no chain may contain two seq segments" — because an element's onFailed holding
// a sequence nests just as much as an element holding one directly, only further away.
//
// It is what keeps re-fire idempotence a PREDICATE rather than a search: with at most one seq
// per chain, "the sequence this live task belongs to" is a unique ancestor rather than a
// stack of them (docs/trigger-model.md).
func (a Action) NoNestedSeq(inSeq bool) error {
	if len(a.Seq) > 0 {
		if inSeq {
			return fmt.Errorf("a sequence inside a sequence: no chain may carry two `seq` " +
				"segments, because then which sequence a running task belongs to has more " +
				"than one answer")
		}
		inSeq = true
	}
	for _, el := range a.Seq {
		if err := el.NoNestedSeq(inSeq); err != nil {
			return err
		}
	}
	for _, h := range []*Action{a.OnDone, a.OnFailed, a.OnCancelled} {
		if h == nil {
			continue
		}
		if err := h.NoNestedSeq(inSeq); err != nil {
			return err
		}
	}
	return nil
}

// hooked reports whether the action spawns with a completion hook: the actions whose subject a
// firing holds (applyOne) and whose task's end releases it (applyHook).
func (a Action) Hooked() bool {
	return a.Spawn != nil && (a.OnDone != nil || a.OnFailed != nil || a.OnCancelled != nil)
}

// installLaunch is a charter's spawn as the launch it will become, for the checks made at
// install: each value the firing binds stood in by one that passes, so what is checked is
// everything but what the firing cannot know yet. known is whether the doer is the one that
// will run: an agent named by an expression is bound at the firing, so it cannot be checked against what
// a runner offers here.
func InstallLaunch(spec launch.Spec) (l runner.Launch, known bool) {
	l = runner.Launch{
		ID: "install", Prompt: spec.Prompt, Script: spec.Script, Person: spec.Person,
		Environment: templatedEnvironment(spec.Environment), Autonomy: spec.Autonomy, Timeout: spec.Timeout,
		Lease: spec.Lease,
	}
	known = true
	if spec.Agent != nil {
		a := *spec.Agent
		a.Annotations = maps.Clone(spec.Agent.Annotations)
		if exprs.Templated(a.Name) {
			known, a.Name = false, "chosen-at-the-firing"
		}
		// A setting the firing binds is the launch's to check, bound: left out here.
		a.Settings = maps.Clone(spec.Agent.Settings)
		maps.DeleteFunc(a.Settings, func(_, v string) bool { return exprs.Templated(v) })
		l.Agent = &a
	}
	if spec.VirtualKey != "" {
		// The firing carries the key's name as an annotation, which the runner's offer must take.
		if l.Agent == nil {
			l.Agent = &runner.Agent{}
		}
		if l.Agent.Annotations == nil {
			l.Agent.Annotations = map[string]string{}
		}
		l.Agent.Annotations[launch.AnnotationVirtualKey] = "install"
	}
	return l, known
}

// templatedEnvironment is a spawn's environment with each expression in an attribute the firing
// expands (a repo's `repo` and `from`, a tracker's `repo`) stood in by a placeholder that
// passes the shape check, so a charter writing `repo: $[subject.value.repo]` is checked for everything
// but the name it cannot know yet. Each templated name stands in for its own text, so two that
// the firing names apart read as two checkouts and a tracker written as its repo is reads as
// that repo's; a host written before the expression is kept, since which forge a repository is on is
// what a runner's offer is checked for.
func templatedEnvironment(e systems.Environment) systems.Environment {
	out := systems.Environment{Vars: e.Vars}
	if e.Systems == nil {
		return out
	}
	out.Systems = systems.Systems{}
	for name, blocks := range e.Systems {
		d, _ := systems.Get(name)
		for _, b := range blocks {
			nb := systems.Block{Attributes: map[string]string{}, Verbs: b.Verbs}
			for k, v := range b.Attributes {
				if exprs.Templated(v) {
					a, _ := d.Attribute(k)
					switch a.Form {
					case systems.FormRepo:
						v = templatedRepoName(v)
					case systems.FormBranch:
						v = "main"
					default:
						v = "templated"
					}
				}
				nb.Attributes[k] = v
			}
			out.Systems[name] = append(out.Systems[name], nb)
		}
	}
	return out
}

// templatedRepoName is a repo's name with an expression in it stood in by a placeholder for that text.
// Where only the name is templated, the owner (and the host) written before it are kept, since a
// runner's ceiling may be scoped to an owner.
func templatedRepoName(name string) string {
	if !exprs.Templated(name) {
		return name
	}
	whole := exprs.Whole(name)
	word := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '-'
	}, name)
	if i := strings.LastIndex(name, "/"); !whole && i > 0 && !exprs.Templated(name[:i]) &&
		(strings.Contains(name[:i], "/") || !strings.Contains(name[:i], ".")) { // an owner, not a host alone
		return name[:i] + "/templated-" + strings.Trim(word, "-")
	}
	out := "owner/templated-" + strings.Trim(word, "-")
	if host, rest, ok := strings.Cut(name, "/"); !whole && ok && strings.Contains(host, ".") &&
		!exprs.Templated(host) && rest != "" {
		out = host + "/" + out
	}
	return out
}

// eachTag names the fan-out. Matched through semTags rather than against Node.Tag, because a
// tag is a dot-separated CHAIN carrying layout the parser wrote: the same charter reads
// `!each` in block style and `!bracket.each` in flow style, and comparing the string would
// have quietly fanned out one of them and derived a payload with three odd fields from the
// other.
const eachTag = "!each"

// eachFields is the closed keyspace under the tag. Closed on purpose: the residual worried
// that reserved keys make a payload with a field called `over` unspellable, and a TAG answers
// that — under it, the keys are the construct's and an unknown one is a typo rather than data.
var eachFields = map[string]bool{"over": true, "key": true, "id": true, "value": true}

// refItem is the element binding inside a fan-out. `item` rather than `resultItem` because
// the construct is meant to work over `subject.value.something` too, and a name that hard-codes
// where the collection came from would have to be renamed or duplicated the first time it does.
const RefItem = "item"

// A derive may read its SUBJECT and nothing else — every part of it, including the subject's
// state, but not the occasion of the firing.
//
// The line is not "identity, never state", which is where this started and which was too
// strict. What the ordering actually needs is content THE LEVELS ABOVE CANNOT INFLUENCE, and an
// expression cannot reach another entity at all: it reads the firing's own subject, or a
// task's result. Nothing above can write the subject — a patch touches only its own subject
// and a derive only climbs — so an upward read that wakes the rule without changing the subject
// resolves subject.value to the same bytes, writes them to the same address, and dies as a
// no-op. That is the property "reads may go anywhere" rests on, and subject.value keeps it.
//
// subject.commit does not, and it is the one part refused here. It is a function of WHEN the
// firing happened rather than of the subject, so a read from above changes it:
//
//	L (level 0, subject S, reads D)   derive: { at: .[subject.commit] }
//	H (level 10, subject D)           patch:  { seen: true }
//
//	S changes → L derives D{at: 100} → H patches D → L's read wakes it at commit 102 →
//	D{at: 102}, a real change → H fires → …
//
// Unbounded, across a level, paced only by the throttle — the cycle the ordering exists to rule
// out, and it would cost the read side its freedom (`read at your level or below` would have to
// come back). The engine's own linkage stays commit-free for exactly this reason: recording the
// causing commit at @sys.meta.derivedFrom would reintroduce the loop from inside the engine.
//
// readsOnly is the check, over every expression in a document: the first that reads a name
// outside allowed, or subject.commit, as text to quote; "" when none does. `$env` reads every
// name the environment holds, which is allowed exactly where the environment holds allowed and
// nothing else (env). An expression that does not parse is answered with its error, since what
// it reads cannot be said.
func ReadsOnly(n entity.Payload, env bool, allowed ...string) string {
	bad := ""
	refs.EachText(n, func(s string) {
		for _, sp := range exprs.Expressions(s) {
			if bad != "" {
				return
			}
			reads, err := exprs.Reads(sp.Expr)
			if err != nil {
				bad = fmt.Sprintf("%q, which does not parse (%v)", sp.Expr, err)
				return
			}
			for _, r := range reads {
				if !deriveMayRead(r, env, allowed) {
					bad = fmt.Sprintf("%q in %q", strings.Join(r, "."), sp.Expr)
					return
				}
			}
		}
	})
	return bad
}

// checkDeriveKey checks a single derive's `key` — the same two questions `!each`'s key answers,
// minus the one about the element.
//
// It must be ONE expression and nothing else, for the reason a fan-out's must: one embedded in
// text interpolates to a string, and an address assembled out of prose is not one anybody can
// predict or find. And it may read only what the CONTENT may — the subject, including its state
// — since the two are the same claim: the address is a function of the state, which is exactly
// what makes carrying that state in the payload sound.
// It is `id`'s check too: the two differ in what the engine puts in front of the value, not in
// what the value may be read from.
func checkDeriveKey(key entity.Payload, where string) error {
	if key == nil {
		return nil
	}
	x, ok := WholeExpr(key)
	if !ok {
		return fmt.Errorf("action.derive.%s `key` must be one expression and nothing else "+
			"(`key: .[%s.value.sha]`): an expression embedded in a string interpolates to text, "+
			"and an address is not something to assemble out of prose", where, refs.RefSubject)
	}
	if bad := ReadsOnly(key, true, refs.RefSubject); bad != "" {
		return fmt.Errorf("action.derive.%s `key` is %s, which reads %s: a keyed derive's address "+
			"may be read from the firing's SUBJECT and nothing else — %s.commit included, since a "+
			"key that is a function of WHEN the rule fired writes a new entity on every lap",
			where, x, bad, refs.RefSubject)
	}
	return nil
}

// checkDeriveID is checkDeriveKey for `id`, which admits one more spelling: A LITERAL. `id:
// date` names one entity for every subject the rule ever fires about — the projection shape,
// where the latest firing's bytes stand at an address a reader can spell. It is sound for the
// reason a keyed derive is: the address is fixed and the content is the subject's, so a
// re-fire about the same subject is a no-op, and a later subject is the later value. The base
// charter's calendar is the customer: `mirror.schedule.date` is derived from every hourly tick.
func checkDeriveID(id entity.Payload, where string) error {
	if LiteralKey(id) != "" {
		return nil
	}
	return checkDeriveKey(id, where)
}

// literalKey is the text of a key that is a plain string holding no expression, "" otherwise.
func LiteralKey(key entity.Payload) string {
	key = ir.Uncomment(key)
	if key == nil || key.Type != ir.StringType || key.String == "" || exprs.Templated(key.String) {
		return ""
	}
	return key.String
}

// checkLiteralDerive is the content check both derive spellings share: an object (the engine
// writes the subject linkage into it, and expressions that read the subject alone.
func checkLiteralDerive(payload entity.Payload, where string) error {
	if payload == nil || payload.Type != ir.ObjectType {
		return fmt.Errorf("action.derive.%s must be an object: the engine writes the subject this "+
			"derivation is about into it, which a scalar has nowhere to hold", where)
	}
	if bad := ReadsOnly(payload, true, refs.RefSubject); bad != "" {
		return fmt.Errorf("action.derive.%s reads %s: a derive may read the firing's SUBJECT "+
			"(`%s` and its parts) and nothing else. That is what the whole ordering rests on: "+
			"nothing above a derive's level can write its subject, so a re-fire woken from above "+
			"writes the same bytes to the same address — a no-op the store ends by itself, which "+
			"is why a rule may read a HIGHER level without that read becoming a cycle. "+
			"%s.commit is refused for the same reason: it is a function of WHEN the rule fired, "+
			"so a derive carrying it writes something new on every lap", where, bad, refs.RefSubject,
			refs.RefSubject)
	}
	return nil
}

// deriveMayRead is whether a derive may read r: a name in allowed, and never subject.commit.
func deriveMayRead(r exprs.Path, env bool, allowed []string) bool {
	if r[0] == exprs.Env {
		return env
	}
	if !slices.Contains(allowed, r[0]) {
		return false
	}
	return r[0] != refs.RefSubject || len(r) < 2 || r[1] != refs.SubjPartCommit
}
