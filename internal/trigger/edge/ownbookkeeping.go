package edge

import (
	"github.com/signadot/tony-format/go-tony/ir"
	"github.com/signadot/tony-format/go-tony/ir/kpath"

	"go.viff.dev/viff/internal/trigger/apply"
	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
)

// NO RULE IS WOKEN BY A FIRING'S MARKS. A firing marks each write it made on the subject, at
// @sys.charter.<rule>.made (charter.MadeKey), whether or not the write changed anything. Were
// a mark a cause, two rules that both still match a subject after acting on it would wake each
// other for ever: each one's mark a change to the other, with nothing else changing. So a
// commit whose only change to what a rule reads is marks, any rule's, fires nobody. Decided
// 2026-12-03: found with the reconciler in viffd, where it also kept the queue from applying
// anything (OBLIGATION-RECORD.md, section 18).
//
// A RULE IS NOT WOKEN BY ITS OWN BOOKKEEPING. What the engine records about a rule on a subject,
// @sys.charter.<rule> (a sequence's progress, a failed hook's record), is a fact about the
// rule's running, not a change to the subject the rule is about. A commit whose only change to
// what the rule reads is there does not fire that rule. Another rule may match on it ("when
// fix's hook is lost, ask a person"), and is woken by it as by any change.
//
// It matters because nothing else stops the loop it would make. A rule whose spawn has no patch
// beside it is not latched by its own action: the subject still matches when its task ends. When
// that task's hook fails, the failure is written on the subject (recordHookTrouble); were that
// commit a cause, the rule would fire again, spawn again (the old task is retired, so `working`
// no longer holds), fail again and write again, for as long as the hook fails.

// onlyOwnBookkeeping reports whether every change commit c made to what t reads is under
// @sys.charter.<t> on some entity, or is a firing's marks, any rule's, so the rule has nothing
// new to evaluate. now is the rule's
// snapshot at c.
//
// The commit's delta cannot answer this alone: a subject is written whole (entity.Modify), so a
// delta that records a hook's failure also names every field the subject already had. So the
// delta only says whether the question is worth asking, and the answer is the rule's reads at
// the commit before, compared with now, the rule's own bookkeeping left out. A commit that does
// not reach @sys.charter.<t> costs nothing more; one that does costs a read at the commit
// before, and being written whole, every write of a subject with t's bookkeeping on it does. A
// scoped watch's commit carries its delta as the root watch's does (entity's pump), so the cost
// is the same under either observation. Where that read is refused (history the store no longer holds), the commit is taken
// for a change, as it was before this check.
func onlyOwnBookkeeping(t rules.Trigger, book string, c entity.Commit, store entity.Store, at [][]string, now entity.Snapshot) bool {
	if c.Net() {
		return false // a picture of the whole slice (an opening, a resync), a change to all of it
	}
	kp := bookkeepingPattern(t, book)
	if kp == nil || !(c.Touches(kp) || c.Touches(marksPattern(t))) {
		return false
	}
	before, err := store.AsOf(c.Rev-1, at...)
	if err != nil {
		return false
	}
	for _, p := range at {
		b, _, berr := before.ReadAt(p)
		a, _, aerr := now.ReadAt(p)
		if berr != nil || aerr != nil {
			return false
		}
		if !sameBesides(b, a, p, book) {
			return false
		}
	}
	return true
}

// wroteOnlyBookkeeping is onlyOwnBookkeeping answered from the commit alone, where it can be:
// with what the commit wrote under @sys.charter.<book> and under firings' marks left out, it
// touches nothing the rule reads, so the rule's reads before and after are the same besides
// those. It is what a firing's mark is, placed or removed: a write at the mark, beside the
// engine's own records, which every rule reading the subject would otherwise read the store
// twice to learn. false is not an answer of "something else changed": a subject written whole
// names every field it had, and is asked about by its reads.
func wroteOnlyBookkeeping(t rules.Trigger, book string, c entity.Commit) bool {
	if c.Net() {
		return false
	}
	kp := bookkeepingPattern(t, book)
	if kp == nil || !(c.Touches(kp) || c.Touches(marksPattern(t))) {
		return false
	}
	rest, ok := c.Without(func(path []string) bool { return bookkeepingAt(path, book) })
	return ok && !t.Touches(rest)
}

// bookkeepingAt is whether path is where a rule's bookkeeping stands on an entity, the rule
// named book's, or where a firing's marks do, any rule's.
func bookkeepingAt(path []string, book string) bool {
	if n := len(path); n > 3 && path[n-3] == apply.ViffRoot && path[n-2] == apply.CharterKey && path[n-1] == book {
		return true
	}
	if n := len(path); n > 4 && path[n-4] == apply.ViffRoot && path[n-3] == apply.CharterKey && path[n-1] == charter.MadeKey {
		return true // a firing's marks, any rule's
	}
	return false
}

// ownBookkeepingPattern is where the rule's bookkeeping stands on its subjects:
// <subject path>.@sys.charter.<rule>. nil where the rule has no subject path to put it under.
//
// Built from the subject's segments as patterns, so each keeps what it is: a `..` is a descent
// (a subject at any depth beneath it), a `*` or any other operator a field of any name, and a
// name itself. Read as names, a `..` would be a field called `..`, which no address has, and the
// check would never answer for a rule whose subject descends.
func OwnBookkeepingPattern(t rules.Trigger) *kpath.KPath { return bookkeepingPattern(t, t.Name) }

func bookkeepingPattern(t rules.Trigger, book string) *kpath.KPath {
	return under(t, &kpath.KPath{Field: &book})
}

// marksPattern is where any rule's firings mark their writes on t's subjects:
// <subject path>.@sys.charter.<any rule>.made.
func marksPattern(t rules.Trigger) *kpath.KPath {
	made := charter.MadeKey
	return under(t, &kpath.KPath{FieldAll: true}, &kpath.KPath{Field: &made})
}

// under is <subject path>.@sys.charter and then tail.
func under(t rules.Trigger, rest ...*kpath.KPath) *kpath.KPath {
	nodes := t.Condition.Subject.SegNodes()
	if len(nodes) == 0 {
		return nil
	}
	var head, tail *kpath.KPath
	add := func(seg *kpath.KPath) {
		if head == nil {
			head, tail = seg, seg
		} else {
			tail.Next, tail = seg, seg
		}
	}
	for _, n := range nodes {
		lit, ok := entity.PathLiteral(n)
		switch {
		case entity.PathIsDescend(n):
			add(&kpath.KPath{Descend: true})
		case !ok || lit == "*":
			add(&kpath.KPath{FieldAll: true})
		default:
			add(&kpath.KPath{Field: &lit})
		}
	}
	for _, name := range []string{apply.ViffRoot, apply.CharterKey} {
		name := name
		add(&kpath.KPath{Field: &name})
	}
	for _, seg := range rest {
		add(seg)
	}
	return head
}

// sameBesides reports whether two nodes at path are the same, leaving out every
// @sys.charter.<rule> beneath an entity, and every rule's marks, @sys.charter.<any>.made. An object holding nothing but what is left out is the
// same as no object: removing a rule's record can leave its empty parents behind, or not.
func sameBesides(a, b *ir.Node, path []string, rule string) bool {
	if bookkeepingAt(path, rule) {
		return true
	}
	objectOrNone := func(n *ir.Node) bool { return n == nil || (n.Type == ir.ObjectType && n.Tag == "") }
	if (a != nil || b != nil) && objectOrNone(a) && objectOrNone(b) {
		keys, ok := fieldKeys(a, b)
		if !ok {
			return a != nil && b != nil && a.DeepEqual(b)
		}
		for _, k := range keys {
			next := append(append(make([]string, 0, len(path)+1), path...), k)
			if !sameBesides(childOf(a, k), childOf(b, k), next, rule) {
				return false
			}
		}
		return true
	}
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.DeepEqual(b)
}

// fieldKeys is the union of two objects' field names; false where a key is not a plain name.
func fieldKeys(a, b *ir.Node) ([]string, bool) {
	seen := map[string]bool{}
	var out []string
	for _, n := range [2]*ir.Node{a, b} {
		if n == nil {
			continue
		}
		for _, k := range n.Fields {
			if k == nil || k.Type != ir.StringType {
				return nil, false
			}
			if !seen[k.String] {
				seen[k.String] = true
				out = append(out, k.String)
			}
		}
	}
	return out, true
}

// childOf is an object's field by name; nil where it has none.
func childOf(n *ir.Node, name string) *ir.Node {
	if n == nil {
		return nil
	}
	for i, k := range n.Fields {
		if k != nil && k.Type == ir.StringType && k.String == name {
			return n.Values[i]
		}
	}
	return nil
}
