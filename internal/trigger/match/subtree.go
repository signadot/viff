package match

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/signadot/tony-format/go-tony/gomap"
	"github.com/signadot/tony-format/go-tony/ir"
	"github.com/signadot/tony-format/go-tony/ir/kpath"
	"go.viff.dev/viff/pkg/entity"
)

// confined reports whether a subtree is set at all.
func (s Subtree) Confined() bool { return s != Subtree{} }

// match renders the confinement as the pattern the containment checks compare against.
//
// It writes the address into the dimensions a Match has today — root, then system, then kind —
// which is what containment compares. A subtree deeper than that has no dimension left to hold
// its tail, and that is the next step of the path model rather than a silent
// truncation: it is refused where it is parsed (ParseAt), so nothing reaches here that this
// cannot say.
func (s Subtree) Match() Match {
	segs := s.Path()
	nodes := make([]*ir.Node, 0, len(segs))
	for _, sg := range segs {
		nodes = append(nodes, ir.FromString(sg))
	}
	if len(nodes) == 0 {
		return Match{}
	}
	return Match{KeyPath: nodes}
}

// String is the confinement as an address prefix — what an error message shows.
func (s Subtree) String() string {
	if !s.Confined() {
		return "*"
	}
	return entity.JoinSegs(s.Path()) + ".*"
}

// stamp is the confinement as a charter record writes it down — the address a package was
// installed at, empty for a charter that may write anywhere.
//
// It is the kinded-path spelling (`demo.pr`) rather than the ref one, because it names a
// SUBTREE rather than an entity, and the two grammars already split that way: a colon address
// names a thing, a dotted path names a place.
func (s Subtree) Stamp() string {
	if !s.Confined() {
		return ""
	}
	return s.KPath() // the kinded path, quoting where a segment needs it
}

// The two tags, and the payload-path key they share.
const (
	GetPathTag   = "get-path"
	ListPathsTag = "list-paths"
	PathKey      = "path"
)

// readText is a subtree as a refusal names it — the address prefix a read landed in.
func (s Subtree) ReadText() string {
	if !s.Confined() {
		return "anywhere (a read with no system names every entity there is)"
	}
	return s.String()
}

// Overlaps reports whether two subtrees can name one address — which is the question a read
// graph asks: package P depends on package Q exactly when what P reads meets what Q may write.
//
// Level by level, where an empty level is a wildcard: `demo` overlaps `demo.pr` because one
// contains the other, and `demo.pr` and `demo.issue` overlap nowhere.
func (s Subtree) Overlaps(o Subtree) bool {
	// SEGMENT BY SEGMENT, as far as the shorter goes, each asked of kpath (entity.Overlap,
	// entity.KPathDisjoint): `demo` meets `demo.pr` because one extends the other, `demo.pr`
	// misses `demo.issue`, and `demo.*.x` meets `*.pr.x` at `demo.pr.x` — which neither is a
	// prefix of, so asking MatchesPrefix each way would miss it. Parsing rather than splitting is
	// what keeps a quoted segment (`demo."a.b"`) one segment.
	mine, err := kpath.Parse(s.kp)
	if err != nil {
		return false
	}
	theirs, err := kpath.Parse(o.kp)
	if err != nil {
		return false
	}
	return entity.Overlap(entity.KPathSegments(mine), entity.KPathSegments(theirs), entity.KPathDisjoint,
		func(kp *kpath.KPath) bool { return kp.Descend })
}

// Matches is a UNION of match patterns — "this stratum owns any of these".
//
// It is a list rather than a Match carrying an operator because a Match cannot carry one at the
// root: `system` and `kind` are refused an operator on purpose (they become a watch path and a
// store prefilter, and neither can be a predicate — see Match.Validate), and a stratum spanning
// five systems is the ordinary case rather than the exotic one. A single pattern may be written
// bare; the list form is the general one.
type Matches []Match

// ToTonyIR writes a single pattern bare and a union as a list, so a round trip gives back what
// was written rather than expanding one match into a list of one.
func (ms Matches) ToTonyIR(opts ...gomap.MapOption) (*ir.Node, error) {
	if len(ms) == 0 {
		return ir.Null(), nil
	}
	if len(ms) == 1 {
		return ms[0].ToTonyIR(opts...)
	}
	out := make([]*ir.Node, len(ms))
	for i, m := range ms {
		n, err := m.ToTonyIR(opts...)
		if err != nil {
			return nil, fmt.Errorf("match[%d]: %w", i, err)
		}
		out[i] = n
	}
	return ir.FromSlice(out), nil
}

// FromTonyIR accepts either spelling: one match (an address string or the object form), or a
// list of them.
func (ms *Matches) FromTonyIR(node *ir.Node, opts ...gomap.UnmapOption) error {
	node = ir.Uncomment(node)
	if node == nil || node.Type == ir.NullType {
		*ms = nil
		return nil
	}
	// A TAGGED ARRAY IS ONE MATCH, not a union of its steps, and the tag is what says so —
	// `!viff-path [viff-dev, drift, finding]` is an address, and its three steps are not three
	// matches. ViffPathTag's own doc comment below names this hazard ("the union form a stratum's
	// `match` takes is already one"), and reading it wrong is not a parse error: each step reads
	// as a bare name, which matches a system and so matches nearly everything.
	//
	// It cost a restart. A stratum written down as a path came back as a union that overlapped
	// its neighbour, so restore refused it — and then refused every rule whose derive needed the
	// level it named. The charter SHRANK across a restart, silently, in the store's own copy of
	// itself: `viff-dev.drift` lost `ledger` and `comment-drift`, `viff-dev.merge` lost `train`
	// and the two rules that run on it.
	if node.Type == ir.ArrayType && TagName(node) == ViffPathTag {
		var m Match
		if err := m.FromTonyIR(node, opts...); err != nil {
			return err
		}
		*ms = Matches{m}
		return nil
	}
	if node.Type == ir.ArrayType {
		out := make(Matches, 0, len(node.Values))
		for i, v := range node.Values {
			var m Match
			if err := m.FromTonyIR(v, opts...); err != nil {
				return fmt.Errorf("match[%d]: %w", i, err)
			}
			out = append(out, m)
		}
		*ms = out
		return nil
	}
	var m Match
	if err := m.FromTonyIR(node, opts...); err != nil {
		return err
	}
	*ms = Matches{m}
	return nil
}

// contains reports whether every entity the inner match can pick is one this union owns.
//
// CONTAINMENT, not intersection, and the difference is the whole point of check #1: a rule whose
// subject is `{kind: pr}` selects prs in every system, so a stratum owning only `gh` does not
// contain it even though the two plainly overlap. Answering "do they overlap" there would admit
// a rule that acts outside its own level.
func (ms Matches) Contains(inner Match) bool {
	for _, m := range ms {
		if Contains(m, inner) {
			return true
		}
	}
	return false
}

// overlaps reports whether any entity could satisfy both unions — the disjointness check, read
// positively.
func (ms Matches) Overlaps(other []Match) bool {
	for _, a := range ms {
		for _, b := range other {
			if Overlap(a, b) {
				return true
			}
		}
	}
	return false
}

// matchContains reports whether outer picks everything inner can: its path is no longer than the
// inner's, and at each position it admits every name the inner one does (segContains).
func Contains(outer, inner Match) bool {
	return entity.Under(outer.SegNodes(), inner.SegNodes(), segContains)
}

// segContains reports whether every name the inner segment admits, the outer one admits too.
//
// SEGMENT BY SEGMENT, and the outer path may be SHORTER: `[viff-dev, drift]` contains
// `[viff-dev, drift, head]` (entity.Under). An outer `*` contains anything at its position. An
// inner literal is contained by an outer segment that admits it — the same name, or an operator
// that matches it. An inner `*` or operator admits names nobody listed, so only an outer `*` can
// contain it: `!glob "a*"` does not contain a `*` that could be `b`.
func segContains(outer, inner *ir.Node) bool {
	if IsAnySeg(outer) {
		return true
	}
	if lit, ok := entity.PathLiteral(inner); ok {
		return entity.SegMatches(outer, lit)
	}
	return false
}

// Overlaps reports whether some address could satisfy both matches' paths.
func (m Match) Overlaps(o Match) bool { return Overlap(m, o) }

// matchOverlap reports whether some address could satisfy both paths.
func Overlap(a, b Match) bool {
	return entity.Overlap(a.SegNodes(), b.SegNodes(), segDisjoint, entity.PathIsDescend)
}

// segDisjoint reports whether two segments admit no common name. It PROVES, and answers false
// whenever it cannot: two literals are disjoint unless equal, a literal and an operator are when
// the operator does not match the literal, and anything with a `*` or two operators may meet.
func segDisjoint(a, b *ir.Node) bool {
	al, aLit := entity.PathLiteral(a)
	bl, bLit := entity.PathLiteral(b)
	switch {
	case aLit && bLit:
		return al != bl
	case aLit:
		return !entity.SegMatches(b, al)
	case bLit:
		return !entity.SegMatches(a, bl)
	}
	return false
}

// isAnySeg reports whether a segment is the bare wildcard, which admits every name.
func IsAnySeg(n *ir.Node) bool {
	return n != nil && n.Tag == "" && n.Type == ir.StringType && n.String == "*"
}

// ToTonyIR emits the kinded path when the match is an address and nothing else — every segment a
// name or `*`, no predicate — and the object form `{path, value}` otherwise. `subject: demo.pr.*`
// is how a charter is written by hand, and a round trip gives it back.
func (m Match) ToTonyIR(opts ...gomap.MapOption) (*ir.Node, error) {
	if m == nil {
		return ir.Null(), nil
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if addr, ok := m.Address(); ok {
		return ir.FromString(addr), nil
	}
	var kvs []ir.KeyVal
	if addr, ok := m.pathString(); ok {
		kvs = append(kvs, ir.KeyVal{Key: ir.FromString(KeyPath), Val: ir.FromString(addr)})
	}
	// The predicate goes back out as the node it is, operators and all.
	if node, ok := predicateNode(m[KeyValue]); ok {
		// A copy: the document built here adopts what is put into it, and the predicate is
		// the match's own, read by whoever else holds the match.
		kvs = append(kvs, ir.KeyVal{Key: ir.FromString(KeyValue), Val: node.Clone()})
	}
	return ir.FromKeyVals(kvs), nil // {} for the empty match, which matches everything
}

// address renders the match as the kinded path alone, when it is an address and nothing else: a
// path, with no predicate beside it. With one, the path is a key of the object form and this
// answers no.
func (m Match) Address() (string, bool) {
	if m.HasPredicate() {
		return "", false
	}
	return m.pathString()
}

// pathString renders the match's path as the kinded path it is — the one spelling an address
// has. A `*` is bare, a `..` is the descent, and a name that would read as either carries the
// quotes that make it a name (`demo.pr."*"`), which is how it was written and how it is read
// back.
func (m Match) pathString() (string, bool) {
	segs := m.SegNodes()
	if len(segs) == 0 {
		return "", false
	}
	steps := make([]string, 0, len(segs))
	for _, n := range segs {
		switch {
		case n.Tag != "":
			// The one match a path segment can hold: the name a quoted `"*"` or `".."` spells,
			// which PatternNodes compiles to `!or [name]` because a bare string of those
			// characters is the query segment.
			lit, ok := quotedName(n)
			if !ok {
				return "", false
			}
			steps = append(steps, `"`+lit+`"`)
		default:
			t, ok := StepText(n)
			if !ok {
				return "", false
			}
			steps = append(steps, t)
		}
	}
	out, err := entity.KPathOf(steps)
	if err != nil {
		return "", false
	}
	return out, true
}

// quotedName reads the one-name match a quoted segment compiles to, and answers false for any
// other operator — nothing else can be written in a path now that it is a kinded path.
func quotedName(n *ir.Node) (string, bool) {
	if TagName(n) != "or" || n.Type != ir.ArrayType || len(n.Values) != 1 {
		return "", false
	}
	v := ir.Uncomment(n.Values[0])
	if v == nil || v.Type != ir.StringType {
		return "", false
	}
	return v.String, true
}

// FromTonyIR accepts the address string or the object form — the same two shapes the JSON
// codec takes, since this is one grammar in two syntaxes.
func (m *Match) FromTonyIR(node *ir.Node, opts ...gomap.UnmapOption) error {
	node = ir.Uncomment(node)
	if node == nil || node.Type == ir.NullType {
		*m = nil
		return nil
	}
	// A `!match` tag is accepted and never emitted: the match atom is written unwrapped, but
	// someone may spell it explicitly.
	if TagName(node) == ViffPathTag {
		return fmt.Errorf("match: !%s is not a spelling of an address — write the kinded path "+
			"(`demo.pr.*`) or `path: \"demo.pr.*\"`", ViffPathTag)
	}
	if tag := TagName(node); tag != "" && tag != string(ReqMatch) {
		return fmt.Errorf("match: unexpected tag %q", node.Tag)
	}
	switch node.Type {
	case ir.StringType:
		parsed, err := ParseExpr(node.String)
		if err != nil {
			return err
		}
		*m = parsed
		return nil
	case ir.ArrayType:
		return fmt.Errorf("match: a list is not an address — write the kinded path (`demo.pr.*`) " +
			"or `path: \"demo.pr.*\"`")
	case ir.ObjectType:
		parsed, err := matchFromObject(node)
		if err != nil {
			return err
		}
		*m = parsed
		return m.Validate()
	}
	return fmt.Errorf("match: want an object or a kinded path string, got %v", node.Type)
}

// matchFromObject reads the object form dimension by dimension, rather than flattening the
// whole node with gomap.
//
// The difference is TAGS. gomap decodes into map[string]any, which has nowhere to put one,
// so `{stage: !or [open, merged]}` used to arrive as the list ["open","merged"] — silently a
// different predicate. Reading each dimension in its own terms means a tag either lands
// somewhere that can hold it or is reported, never dropped.
func matchFromObject(node *ir.Node) (Match, error) {
	out := Match{}
	for i, key := range node.Fields {
		k := key.String
		val := ir.Uncomment(node.Values[i])
		switch k {
		case KeyPath:
			// A KINDED PATH, which is the one spelling an address has: `demo.pr.*`, the same
			// grammar `viff data -at` takes. A list of segments was the other one, and it
			// existed to carry a match on a segment; a predicate on the payload says what those
			// said, and says it where a reader looks for it.
			if val == nil || val.Type != ir.StringType {
				return nil, fmt.Errorf("match: `%s` is a kinded path (`\"demo.pr.*\"`); got %v",
					KeyPath, valType(val))
			}
			got, err := ParseExpr(val.String)
			if err != nil {
				return nil, err
			}
			out[KeyPath] = got[KeyPath]

		case KeyValue:
			// Kept as the NODE, not decoded to a map: a payload predicate is a tony match
			// evaluated at the payload root, so any operator it carries has to survive to
			// tony.Match.
			out[k] = val

		default:
			// Unknown or removed: decode it so Validate can name it, rather than dropping it
			// here and reporting a match that constrains less than it says.
			var v any
			if val != nil {
				if err := gomap.FromTonyIR(val, &v); err != nil {
					return nil, fmt.Errorf("match %q: %w", k, err)
				}
			}
			out[k] = v
		}
	}
	return out, nil
}

// ToTonyIR emits the match UNWRAPPED, so a `when` reads back the way it was written.
func (f Formula) ToTonyIR(opts ...gomap.MapOption) (*ir.Node, error) {
	if f.Req == nil {
		return ir.Null(), nil
	}
	return f.Req.Facts.ToTonyIR(opts...)
}

// FromTonyIR reads a formula: a match, in any spelling a match takes — an address string, a
// steps list, an object of dimensions, a tagged operator such as `!and [...]` — and the
// explicit `!match` tag. The temporal grammar that used to stand here (`!until [...]`,
// `!quorum 2`, and the JSON spelling `{"quorum": 2}`) is refused by name: a gate's threshold
// and deadline are `need:` and `deadline:` on the gate, and waiting for a fact is a
// condition's own match.
func (f *Formula) FromTonyIR(node *ir.Node, opts ...gomap.UnmapOption) error {
	node = ir.Uncomment(node)
	if node == nil || node.Type == ir.NullType {
		*f = Formula{}
		return nil
	}
	if tag := TagName(node); RetiredFormulaTags[tag] {
		return retiredFormula("!" + tag)
	}
	var m Match
	if err := m.FromTonyIR(node); err != nil {
		return err
	}
	*f = *MatchWhen(m)
	return nil
}

// stepText is a step's text, whatever scalar it was written as. It is scalarText's question
// asked of an ADDRESS rather than of an interpolation, and it answers no for a composite for
// the same reason: a step is a name, and a list is not one.
func StepText(n *ir.Node) (string, bool) {
	if n == nil {
		return "", false
	}
	return ScalarText(n)
}

// scalarText renders a leaf as the text of an address segment. A composite has none, and
// neither has null: a key is a name, and `null` is not one (keyText).
func ScalarText(n entity.Payload) (string, bool) {
	// PAST THE COMMENT WRAPPER, for the reason the walks around it do it: a head comment makes
	// the value under it a wrapper node, and asking a wrapper for its type answers CommentType —
	// so a scalar somebody wrote a note above rendered as "no text at all".
	n = ir.Uncomment(n)
	if n == nil {
		return "", false
	}
	switch n.Type {
	case ir.StringType:
		return n.String, true
	case ir.BoolType:
		return strconv.FormatBool(n.Bool), true
	case ir.NumberType:
		switch {
		case n.Int64 != nil:
			return strconv.FormatInt(*n.Int64, 10), true
		case n.Float64 != nil:
			return strconv.FormatFloat(*n.Float64, 'g', -1, 64), true
		}
		return n.Number, n.Number != ""
	case ir.NullType:
		return "", true
	}
	return "", false
}

// retiredFormula is the refusal for the temporal grammar, naming what replaced it.
func retiredFormula(what string) error {
	return fmt.Errorf("%s is no longer a formula: nothing composes a condition over time. A "+
		"gate's threshold is `need: N` and its clock is `deadline: {within: \"24h\", default: "+
		"deny}` on the gate; waiting for a fact is the condition's own match", what)
}

// tagName is a node's semantic tag without the "!", ignoring the layout hints a parser
// attaches to record how the source was written.
func TagName(n *ir.Node) string {
	tag := ir.TagRemove(ir.TagRemove(n.Tag, "!bracket"), "!literal")
	if tag == "" {
		return ""
	}
	head, _ := ir.HeadTag(tag)
	return strings.TrimPrefix(head, "!")
}

// valType names a node's type for a message, and says "nothing" for an absent one.
func valType(n *ir.Node) string {
	if n == nil {
		return "nothing"
	}
	return n.Type.String()
}

// ViffPathTag marks an address written as STEPS: `!viff-path [demo pr 1]`.
//
// The tag is required rather than inferred from the array. A bare list where an address belongs
// would be a second thing a bare list can mean — the union form a stratum's `match` takes is
// already one — and an address is exactly the place where guessing wrong is expensive.
const ViffPathTag = "viff-path"
