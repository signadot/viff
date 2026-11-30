package trigger

// The charter's tony surface.
//
// The grammar this package implements is a TAGGED one — a formula's operator and a
// requirement's kind are tags, not field names:
//
//	when: !until [ !quorum 2, !fact motion:deadline ]
//	subject: demo:pr:*
//
// JSON has no tags, so the JSON codecs next door spell the same grammar with the tag as a
// single object key (`{"until": [...]}`). That was always an emulation of this; these
// methods are the thing itself. Both spellings decode here, so a charter written either way
// means the same, and codec.Detag renders a tagged document as JSON by producing exactly
// the key form the JSON codecs already accept.
//
// Hand-written rather than generated because a tag is not a field: no amount of struct
// tagging expresses "this value's TYPE is carried by its tag". tony-codegen is told so with
// codec=custom, so it resolves these types without generating over them.

import (
	"fmt"

	"github.com/signadot/tony-format/go-tony/gomap"
	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/internal/trigger/match"
)

// ── Match ────────────────────────────────────────────────────────────────────

// ── Formula ──────────────────────────────────────────────────────────────────

// ── helpers ──────────────────────────────────────────────────────────────────

// unwrap steps past a comment wrapper. A charter file is exactly where a human writes
// comments, and a commented value is a CommentType node holding the real one.
// headLines is the comment written above a value, or nil — the half of unwrap that unwrap
// throws away. A head comment WRAPS its value, so the lines live on the wrapper.
func headLines(n *ir.Node) []string {
	if n == nil || n.Type != ir.CommentType {
		return nil
	}
	return n.Lines
}

// lineLines is the comment written BESIDE a value — `subject: demo:pr:* # only PRs`. It rides
// the value itself rather than wrapping it, so it is read from INSIDE any head wrapper, which
// is the one asymmetry between the two positions.
func lineLines(n *ir.Node) []string {
	if v := ir.Uncomment(n); v != nil && v.Comment != nil {
		return v.Comment.Lines
	}
	return nil
}

func nodeInt(n *ir.Node) (int, error) {
	if n.Int64 != nil {
		return int(*n.Int64), nil
	}
	return 0, fmt.Errorf("want a whole number, got %q", n.Number)
}

// ── Condition ────────────────────────────────────────────────────────────────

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
