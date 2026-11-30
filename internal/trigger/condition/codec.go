package condition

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

	"github.com/signadot/tony-format/go-tony/ir"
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
