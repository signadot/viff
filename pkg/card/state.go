package card

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/entity"
)

// A card may depend on the `state` it carries, by json-render's expressions: a value from it, words with
// values in them, an element that is there when something holds, and one whose children are drawn for each
// of a list. This is json-render's own reading of those that need no page that stays open
// (testdata/expressions.json holds what it answers). A path steps over nothing for free: what is looked
// through is charged as read.

// scope is what an expression may name.
type scope struct {
	state, item *ir.Node
	index       int // of item, and -1 outside a repeat
}

// depends is whether n holds an expression.
func depends(n *ir.Node) bool {
	if n = ir.Uncomment(n); n == nil {
		return false
	}
	for i, v := range n.Values {
		if n.Type == ir.ObjectType && strings.HasPrefix(n.Fields[i].String, "$") || depends(v) {
			return true
		}
	}
	return false
}

// at is what a path names in n: `/a/b`, or `a/b`.
func (w *writer) at(n *ir.Node, path string) *ir.Node {
	if path == "" || path == "/" {
		return n
	}
	for step := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		n = ir.Uncomment(n)
		if w.read -= 1 + len(step); n == nil || w.read < 0 {
			return nil
		}
		switch step = strings.ReplaceAll(strings.ReplaceAll(step, "~1", "/"), "~0", "~"); n.Type {
		case ir.ArrayType:
			i, err := strconv.Atoi(step)
			if err != nil || i < 0 || i >= len(n.Values) {
				return nil
			}
			n = n.Values[i]
		case ir.ObjectType:
			w.read -= len(n.Fields)
			n = field(n, step)
		default:
			return nil
		}
	}
	return ir.Uncomment(n)
}

var (
	bare = regexp.MustCompile(`\$\{[^/}]`)
)

// value is n with its expressions worked out, and nil for what names nothing.
func (w *writer) value(n *ir.Node) *ir.Node {
	n = ir.Uncomment(n)
	if w.read--; n == nil || w.read < 0 {
		return nil
	}
	switch n.Type {
	case ir.ArrayType:
		out := make([]*ir.Node, len(n.Values))
		for i, v := range n.Values {
			if out[i] = w.value(v); out[i] == nil {
				out[i] = ir.Null()
			}
		}
		return ir.FromSlice(out)
	case ir.ObjectType:
	default:
		return n
	}
	// What is bound to the state for somebody to change is shown as it stands.
	for _, k := range []string{"$state", "$bindState"} {
		if p, ok := str(n, k); ok {
			return w.at(w.scope.state, p)
		}
	}
	for _, k := range []string{"$item", "$bindItem"} {
		if p, ok := str(n, k); ok {
			return w.at(w.scope.item, p)
		}
	}
	if field(n, "$index") != nil {
		return w.index()
	}
	if c := field(n, "$cond"); c != nil {
		if w.holds(c) {
			return w.value(field(n, "$then"))
		}
		return w.value(field(n, "$else"))
	}
	if t, ok := str(n, "$template"); ok {
		if w.read -= len(t); w.read < 0 {
			return nil
		}
		var b strings.Builder
		for {
			before, path, after, ok := named(t)
			b.WriteString(before)
			if t = after; !ok {
				return ir.FromString(b.String())
			}
			var v *ir.Node
			if !strings.HasPrefix(path, "/") {
				v = w.at(w.scope.item, path)
			}
			if v == nil || v.Type == ir.NullType {
				v = w.at(w.scope.state, path)
			}
			if b.WriteString(w.words(v)); w.read < 0 {
				return ir.FromString(b.String())
			}
		}
	}
	if field(n, "$computed") != nil { // a function that the card does not hold
		w.lost = true
		return nil
	}
	out := map[string]*ir.Node{}
	for i, f := range n.Fields {
		if v := w.value(n.Values[i]); v != nil {
			out[f.String] = v
		}
	}
	return ir.FromMap(out)
}

// longestPath is the most characters that name a value in a template. What is longer is words.
const longestPath = 500

// named is the first ${path} of t: what stands before it, the path, and what is after.
func named(t string) (before, path, after string, ok bool) {
	for at := 0; ; {
		i := strings.Index(t[at:], "${")
		if i < 0 {
			return t, "", "", false
		}
		from := at + i + 2
		n := strings.IndexByte(t[from:], '}')
		if n < 0 {
			return t, "", "", false
		}
		if n > 0 && n <= longestPath {
			return t[:from-2], t[from : from+n], t[from+n+1:], true
		}
		at = from
	}
}

// words is a value among others: a list is its members, and what has members of its own is only said to be
// there. Blank, it would read as nothing.
func (w *writer) words(v *ir.Node) string {
	if v == nil || v.Type != ir.ArrayType && v.Type != ir.ObjectType {
		return w.scalar(v)
	}
	if v.Type == ir.ObjectType {
		return "…"
	}
	var out []string
	for _, x := range w.list(v) {
		if x != nil && (x.Type == ir.ArrayType || x.Type == ir.ObjectType) {
			out = append(out, "…")
		} else {
			out = append(out, w.scalar(x))
		}
	}
	return strings.Join(out, ", ")
}

func (w *writer) index() *ir.Node {
	if w.scope.index < 0 {
		return nil
	}
	return ir.FromInt(int64(w.scope.index))
}

// holds is whether a condition does: of a value, or of all or any of several.
func (w *writer) holds(c *ir.Node) bool {
	c = ir.Uncomment(c)
	if w.read--; c == nil || w.read < 0 {
		return c == nil
	}
	switch {
	case c.Type == ir.BoolType:
		return c.Bool
	case c.Type == ir.ArrayType:
		return !slices.ContainsFunc(c.Values, func(v *ir.Node) bool { return !w.holds(v) })
	case c.Type != ir.ObjectType:
		w.lost = true
		return false
	}
	if all := field(c, "$and"); all != nil {
		return !slices.ContainsFunc(all.Values, func(v *ir.Node) bool { return !w.holds(v) })
	}
	if any := field(c, "$or"); any != nil {
		return slices.ContainsFunc(any.Values, w.holds)
	}
	var v *ir.Node
	if field(c, "$index") != nil {
		v = w.index()
	} else if p, ok := str(c, "$item"); ok {
		v = w.at(w.scope.item, p)
	} else if of := field(c, "$value"); of != nil {
		v = w.value(of)
	} else if p, ok := str(c, "$state"); ok {
		v = w.at(w.scope.state, p)
	} else {
		w.lost = true
	}
	ok := truthy(v)
	for _, op := range []string{"eq", "neq", "gt", "gte", "lt", "lte"} { // the first one said counts
		by := field(c, op)
		if by == nil {
			continue
		}
		by = w.value(by)
		a, isA := number(v)
		b, isB := number(by)
		switch both := isA && isB; op {
		case "eq":
			ok = same(v, by)
		case "neq":
			ok = !same(v, by)
		case "gt":
			ok = both && a > b
		case "gte":
			ok = both && a >= b
		case "lt":
			ok = both && a < b
		case "lte":
			ok = both && a <= b
		}
		break
	}
	if not := field(c, "not"); not != nil && not.Type == ir.BoolType && not.Bool {
		return !ok
	}
	return ok
}

// asking is the condition of an element, read once: what it asks of the element, and, where that repeats,
// what it asks of each of the list. Of a list in a list, that is of the inner one, as it reads. json-render
// alone asks it of the outer, and web/cards does as here.
type asking struct{ element, each []*ir.Node }

func askingOf(e *ir.Node) (a asking) {
	c := ir.Uncomment(entity.Get(e, "visible"))
	if c == nil {
		return a
	}
	if entity.Get(e, "repeat") == nil {
		a.element = []*ir.Node{c}
		return a
	}
	parts := []*ir.Node{c}
	if c.Type == ir.ArrayType {
		parts = c.Values
	} else if all := object(c); all != nil && field(all, "$and") != nil {
		parts = field(all, "$and").Values
	}
	for _, p := range parts {
		if ofItem(p) {
			a.each = append(a.each, p)
		} else {
			a.element = append(a.element, p)
		}
	}
	return a
}

// ofItem is whether a condition is of the item at hand. A bare name in a template is of the item first.
func ofItem(n *ir.Node) bool {
	if n = ir.Uncomment(n); n == nil {
		return false
	}
	for i, v := range n.Values {
		if n.Type == ir.ObjectType {
			switch f := n.Fields[i].String; f {
			case "$item", "$index":
				return true
			case "$template":
				if t, _ := str(n, f); bare.MatchString(t) {
					return true
				}
			}
		}
		if ofItem(v) {
			return true
		}
	}
	return false
}

// repeat has draw draw for each of the list that by names which each holds for.
func (w *writer) repeat(by *ir.Node, each []*ir.Node, draw func()) {
	var list *ir.Node
	path := field(by, "statePath")
	if p, ok := str(by, "statePath"); ok {
		list = w.at(w.scope.state, p)
	} else if p, ok := str(object(path), "$item"); ok {
		if w.scope.index < 0 {
			w.say(Faint, "(it repeats a list of an item, and is in no list)")
			return
		}
		list = w.at(w.scope.item, p)
	}
	if list != nil && list.Type != ir.ArrayType && list.Type != ir.NullType {
		w.say(Faint, "(what it repeats is not a list)")
		return
	}
	was := w.scope
	defer func() { w.scope = was }()
	for i, item := range w.list(list) {
		w.scope.item, w.scope.index = item, i
		if w.full || w.read < 0 {
			return
		}
		if !slices.ContainsFunc(each, func(c *ir.Node) bool { return !w.holds(c) }) {
			draw()
		}
	}
}

// str is a member that is words.
func str(n *ir.Node, name string) (string, bool) {
	if n == nil {
		return "", false
	}
	v := field(n, name)
	if v == nil || v.Type != ir.StringType {
		return "", false
	}
	return v.String, true
}

func number(n *ir.Node) (float64, bool) {
	switch {
	case n == nil || n.Type != ir.NumberType:
		return 0, false
	case n.Int64 != nil:
		return float64(*n.Int64), true
	case n.Float64 != nil:
		return *n.Float64, true
	}
	return 0, false
}

// truthy is as JavaScript has it.
func truthy(n *ir.Node) bool {
	if n == nil {
		return false
	}
	switch n.Type {
	case ir.NullType:
		return false
	case ir.BoolType:
		return n.Bool
	case ir.StringType:
		return n.String != ""
	case ir.NumberType:
		f, _ := number(n)
		return f != 0
	}
	return true
}

// same is JavaScript's ===, of values that are not lists or objects: those are never the same as another.
func same(a, b *ir.Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Type != b.Type {
		return false
	}
	switch a.Type {
	case ir.NullType:
		return true
	case ir.BoolType:
		return a.Bool == b.Bool
	case ir.StringType:
		return a.String == b.String
	case ir.NumberType:
		x, _ := number(a)
		y, _ := number(b)
		return x == y
	}
	return a == b
}
