package charterflow

import (
	"slices"
	"strings"

	"github.com/signadot/tony-format/go-tony/encode"
	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
)

// known is what a charter alone says about a value: a constant it writes or requires, a value it
// only says is there, a value it says is not, or nothing.
type known struct {
	state  knownState
	scalar *ir.Node
	fields map[string]*known
	whole  bool // an object with no fields but these
	wrote  bool // a rule writes it, where the others are only what its condition asks for
}

type knownState int

const (
	unknown  knownState = iota
	absent              // there is no such value
	present             // there is one, and the charter does not say what
	constant            // scalar is the value
	object              // fields are some of it, or all of it where whole
)

func (k *known) field(name string) *known {
	switch {
	case k == nil || k.state == unknown || k.state == present:
		return &known{}
	case k.state != object:
		return &known{state: absent}
	}
	if f := k.fields[name]; f != nil {
		return f
	}
	if k.whole {
		return &known{state: absent}
	}
	return &known{}
}

// written is k after a patch: a constant is itself, an expression or a read is a value nobody can
// say yet, and an object is merged field by field.
func (k *known) written(patch *ir.Node) *known {
	patch = codec.Unwrap(patch)
	if patch == nil {
		return k
	}
	switch op := operator(patch); {
	case op == "delete":
		return &known{state: absent, wrote: true}
	case op != "":
		return &known{state: present, wrote: true}
	case patch.Type == ir.ObjectType:
		out := &known{state: object, fields: map[string]*known{}}
		if k != nil && k.state == object {
			out.whole = k.whole
			for name, f := range k.fields {
				out.fields[name] = f
			}
		}
		for i, key := range patch.Fields {
			out.fields[key.String] = k.field(key.String).written(patch.Values[i])
		}
		return out
	case patch.Type == ir.ArrayType, isExpression(patch):
		return &known{state: present, wrote: true}
	}
	return &known{state: constant, scalar: patch, wrote: true}
}

// aged is k once a task has run: another rule may have changed whatever this one did not write.
func (k *known) aged() *known {
	switch {
	case k == nil || k.state != object && !k.wrote:
		return &known{}
	case k.state != object:
		return k
	}
	out := &known{state: object, fields: map[string]*known{}}
	for name, f := range k.fields {
		out.fields[name] = f.aged()
	}
	return out
}

// required is what a value that satisfies pattern is known to be. An operator that leaves more
// than one value open says nothing here.
func required(pattern *ir.Node) *known {
	pattern = codec.Unwrap(pattern)
	if pattern == nil {
		return &known{}
	}
	switch op := operator(pattern); {
	case op == "":
	case op == "and" && pattern.Type == ir.ArrayType:
		out := &known{}
		for _, v := range pattern.Values {
			out = out.and(required(v))
		}
		return out
	case op == "not" || op == "not.has-path":
		return refused(pattern)
	default:
		return &known{}
	}
	switch pattern.Type {
	case ir.NullType:
		return &known{state: present}
	case ir.ObjectType:
		out := &known{state: object, fields: map[string]*known{}}
		for i, key := range pattern.Fields {
			f := required(pattern.Values[i])
			if f.state == unknown {
				f = &known{state: present} // no pattern is satisfied by a field that is not there
			}
			out.fields[key.String] = f
		}
		return out
	case ir.ArrayType:
		return &known{state: present}
	}
	return &known{state: constant, scalar: pattern}
}

// refused reads the two spellings of a field that is not there: `!not {field: null}`, and
// `!not.has-path field`.
func refused(pattern *ir.Node) *known {
	name, ok := refusedField(pattern)
	if !ok {
		return &known{}
	}
	return &known{state: object, fields: map[string]*known{name: {state: absent}}}
}

func refusedField(pattern *ir.Node) (string, bool) {
	if segs := hasPath(pattern); operator(pattern) == "not.has-path" && len(segs) == 1 {
		return segs[0], true
	}
	if operator(pattern) != "not" || pattern.Type != ir.ObjectType || len(pattern.Fields) != 1 {
		return "", false
	}
	v := codec.Unwrap(pattern.Values[0])
	return pattern.Fields[0].String, v != nil && v.Type == ir.NullType && operator(v) == ""
}

// hasPath is the path a `!has-path`, or a `!not.has-path`, asks about; nil for any other pattern.
func hasPath(pattern *ir.Node) []string {
	if op := operator(pattern); op != "has-path" && op != "not.has-path" || pattern.Type != ir.StringType {
		return nil
	}
	segs, err := entity.PathSegs(pattern.String)
	if err != nil || len(segs) == 0 {
		return nil
	}
	return segs
}

func (k *known) and(o *known) *known {
	switch {
	case k.state == unknown || (k.state == present && o.state != unknown):
		return o
	case k.state != object || o.state != object:
		return k
	}
	out := &known{state: object, whole: k.whole || o.whole, fields: map[string]*known{}}
	for n, f := range k.fields {
		out.fields[n] = f
	}
	for n, f := range o.fields {
		if have := out.fields[n]; have != nil {
			f = have.and(f)
		}
		out.fields[n] = f
	}
	return out
}

// verdict is whether a known value satisfies a pattern. The order is the order of `and`'s least.
type verdict int

const (
	no verdict = iota
	maybe
	yes
)

// satisfies asks pattern of k, as entity.SafeMatch asks it of a value. ifs says, where the answer is
// maybe, what it turns on.
func satisfies(pattern *ir.Node, k *known, at string) (v verdict, ifs []string) {
	pattern = codec.Unwrap(pattern)
	switch {
	case k.state == absent:
		return no, nil // whatever the pattern says, a `!not` included
	case pattern == nil:
		return yes, nil
	case k.state == constant:
		if ok, err := entity.SafeMatch(k.scalar, pattern); err == nil {
			return map[bool]verdict{true: yes, false: no}[ok], nil
		}
	}
	open := func() (verdict, []string) { return maybe, []string{say(pattern, at)} }
	op := operator(pattern)
	switch {
	case op == "":
	case op == "and" && pattern.Type == ir.ArrayType:
		v = yes
		for _, p := range pattern.Values {
			pv, pi := satisfies(p, k, at)
			v, ifs = min(v, pv), append(ifs, pi...)
		}
		return v, ifs
	case op == "or" && pattern.Type == ir.ArrayType:
		v = no
		for _, p := range pattern.Values {
			pv, pi := satisfies(p, k, at)
			if pv > no {
				ifs = append(ifs, strings.Join(pi, " and "))
			}
			v = max(v, pv)
		}
		if v == yes {
			return yes, nil
		}
		return v, orOf(ifs)
	case op == "not" || strings.HasPrefix(op, "not."):
		if v, _ = satisfies(negated(pattern), k, at); v == maybe {
			return open()
		}
		return yes - v, nil
	case op == "has-path" && hasPath(pattern) != nil:
		for _, seg := range hasPath(pattern) {
			k = k.field(seg)
		}
		switch k.state {
		case absent:
			return no, nil
		case unknown:
			return open()
		}
		return yes, nil
	default:
		return open()
	}
	switch {
	case pattern.Type == ir.NullType:
		if k.state == unknown {
			return open()
		}
		return yes, nil
	case pattern.Type == ir.ObjectType && k.state == object:
		v = yes
		for i, key := range pattern.Fields {
			pv, pi := satisfies(pattern.Values[i], k.field(key.String), join(at, key.String))
			v, ifs = min(v, pv), append(ifs, pi...)
		}
		if v == no {
			return no, nil
		}
		return v, ifs
	case k.state == object:
		return no, nil
	}
	return open()
}

func orOf(ifs []string) []string {
	var some []string
	for _, s := range ifs {
		if s != "" {
			some = append(some, s)
		}
	}
	if len(some) == 0 {
		return nil
	}
	return []string{strings.Join(some, " or ")}
}

// say is a pattern in words, about the value at `at`.
func say(pattern *ir.Node, at string) string {
	pattern = codec.Unwrap(pattern)
	if pattern == nil {
		return at
	}
	it := at
	if it == "" {
		it = "it"
	}
	each := func(sep string) string {
		var out []string
		for _, v := range pattern.Values {
			out = append(out, say(v, at))
		}
		return strings.Join(out, sep)
	}
	if name, ok := refusedField(pattern); ok {
		return "no " + join(at, name) + " yet"
	}
	switch op := operator(pattern); {
	case op == "":
	case op == "and" && pattern.Type == ir.ArrayType:
		return each(" and ")
	case op == "or" && pattern.Type == ir.ArrayType:
		if scalars := scalarTexts(pattern); scalars != nil {
			return it + " is " + strings.Join(scalars, " or ")
		}
		return each(" or ")
	case op == "not" || strings.HasPrefix(op, "not."):
		return "not (" + say(negated(pattern), at) + ")"
	case op == "has-path" && hasPath(pattern) != nil:
		return "has " + join(at, pattern.String)
	case op == "glob":
		return it + " is like " + text(pattern)
	default:
		return it + " matches " + compact(pattern)
	}
	switch pattern.Type {
	case ir.NullType:
		return "has " + it
	case ir.ObjectType:
		var out []string
		for i, key := range pattern.Fields {
			out = append(out, say(pattern.Values[i], join(at, key.String)))
		}
		return strings.Join(out, " and ")
	case ir.ArrayType:
		return it + " matches " + compact(pattern)
	}
	return it + " is " + text(pattern)
}

func scalarTexts(n *ir.Node) []string {
	var out []string
	for _, v := range n.Values {
		v = codec.Unwrap(v)
		if v == nil || operator(v) != "" || v.Type == ir.ObjectType || v.Type == ir.ArrayType || v.Type == ir.NullType {
			return nil
		}
		out = append(out, text(v))
	}
	return out
}

func join(at, name string) string {
	if at == "" {
		return name
	}
	return at + "." + name
}

// operator is the match or merge operator a node is tagged with, "" for a plain value. A tag that
// only says how the node is laid out is none.
func operator(n *ir.Node) string {
	var ops []string
	for _, t := range match.SemTags(n.Tag) {
		switch name := strings.TrimPrefix(t, "!"); name {
		case "raw", "quoted", "lit", "folded":
		default:
			ops = append(ops, name)
		}
	}
	return strings.Join(ops, ".")
}

// negated is a pattern without the `!not` it opens with.
func negated(n *ir.Node) *ir.Node {
	bare := *n
	bare.Tag = ""
	tags := match.SemTags(n.Tag)
	if i := slices.Index(tags, "!not"); i >= 0 && i+1 < len(tags) {
		bare.Tag = "!" + strings.ReplaceAll(strings.Join(tags[i+1:], "."), "!", "")
	}
	return &bare
}

func isExpression(n *ir.Node) bool {
	return n.Type == ir.StringType && (strings.HasPrefix(n.String, ".[") || strings.Contains(n.String, "$["))
}

func text(n *ir.Node) string {
	if n.Type == ir.StringType {
		return n.String
	}
	bare := *n
	bare.Tag = ""
	return compact(&bare)
}

func compact(n *ir.Node) string {
	var b strings.Builder
	if err := encode.Encode(n, &b, encode.EncodeWire(true)); err != nil {
		return "?"
	}
	return strings.TrimSpace(b.String())
}
