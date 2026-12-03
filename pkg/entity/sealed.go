package entity

import (
	"fmt"

	"github.com/signadot/tony-format/go-tony/ir"
)

// A SEALED NODE is one that only the system changes or removes: not its owner, not an owner
// above it, and nobody by grant. Its record says so (SealedField), and names its owner as any
// record does, so the node is still somebody's: they read it, and a place acting beneath it
// acts as them (resolve).
//
// It is how a thing is written once for somebody and then stands as written. A charter request
// is one (internal/trigger/RULE-REVISIONS.md): what it asks, and who asked, are fixed from its
// first commit, which is what makes a rule revision's content and owner immutable.
//
// THE SEAL COVERS WHAT WOULD CHANGE THE NODE BY ANY ROUTE: a write at it or beneath it, its
// removal, a write at a node above it whose value reaches it or replaces it whole, and an edit
// of its record or of one beneath it. Reading is as the record's grants say, which are set
// when it is made.

// SealedField is the field of a perms record that says its node is sealed.
const SealedField = "sealed"

// CreateSealed creates the node at ref with its record, in one commit: the node is owner's, it
// holds out grants (nil is the default above it), and it is sealed. The commit is conditional
// on nothing standing at ref, on no record standing for it, and on when, where a require
// naming no place is about ref. It reports whether it landed.
//
// It is the system's act, made for owner: the caller has decided that owner may have this
// made, and nothing here asks whether owner could have written at ref themselves.
func CreateSealed(s Store, ref Ref, owner string, value Payload, grants []Grant, when ...Require) (bool, int64, error) {
	a, ok := s.(*attributed)
	if !ok {
		// A store that attributes nothing keeps no records, and seals nothing.
		return s.Write(Write{At: ref.At(), Value: value, When: append(append([]Require{}, when...), Created()), Principal: owner})
	}
	if len(ref.Segs()) == 0 || ref.Under(ViffRoot, PermsSystem) {
		return false, 0, fmt.Errorf("%w: %s holds the perms records, and nothing there is sealed", ErrBadGrants, ref)
	}
	if grants == nil {
		var err error
		if grants, err = a.childGrants(ref); err != nil {
			return false, 0, fmt.Errorf("sealing %s: %w", ref, err)
		}
	}
	if err := checkGrants(grants); err != nil {
		return false, 0, fmt.Errorf("%w: %w", ErrBadGrants, err)
	}
	rec := &permsRecord{owner: owner, grants: grants, sealed: true}
	w := withRecord(Write{At: ref.At(), Value: value, When: when, Principal: owner}, ref, rec)
	// In the check's view before the commit, as a node created with grants is (write): until
	// the commit says whose it is, the system's.
	a.attr.enter(ref.String(), &permsRecord{owner: SystemDefault, grants: grants, sealed: true})
	committed, rev, err := a.Store.Write(w)
	if err != nil || !committed {
		a.invalidate(ref.String())
		return false, rev, err
	}
	a.decide(ref, rec)
	return true, rev, nil
}

// Sealed reports whether the node at ref is sealed: by its own record, or by one above it.
func Sealed(s Store, ref Ref) (bool, error) {
	a, ok := s.(*attributed)
	if !ok {
		return false, nil
	}
	at, err := a.sealedAbove(ref.Segs())
	return at != nil, err
}

// sealedAbove is the sealed node at or above segs, nearest first, nil where none is.
func (a *attributed) sealedAbove(segs []string) ([]string, error) {
	for i := len(segs); i >= 1; i-- {
		rec, err := a.recordAt(RefAt(segs[:i]...).String(), false)
		if err != nil {
			return nil, err
		}
		if rec != nil && rec.sealed {
			return segs[:i], nil
		}
	}
	return nil, nil
}

// unsealed refuses a write by anybody but the system that would change a sealed node: one at or
// beneath it, one that removes or replaces a node above it, and one whose value reaches it from
// a node above. A nil value is a removal.
func (a *attributed) unsealed(principal string, at Path, v Payload) error {
	if err := a.sealedAt(principal, at.Ref); err != nil {
		return err
	}
	if at.Access != "" || a.bySystem(principal) {
		// An access is a place inside the node that an address of names cannot spell, an array
		// element: no node stands beneath one, so no sealed node does.
		return nil
	}
	ref, segs := at.Ref, at.Ref.Segs()
	places, err := a.places()
	if err != nil {
		a.attr.noteUnreadable()
		return fmt.Errorf("checking %s beneath %s: %w", principal, ref, err)
	}
	if hit := sealedIn(places.at(segs), segs, v, v == nil); hit != nil {
		return a.sealedRefusal(principal, ref, hit)
	}
	return nil
}

// sealedAt refuses anybody but the system where ref is a sealed node or beneath one. It is the
// whole check for an edit of ref's record (mayTake): a record at or beneath a sealed node is as
// it was made, and one above it says nothing about the sealed node, which a grant from above
// does not reach through.
func (a *attributed) sealedAt(principal string, ref Ref) error {
	if a.bySystem(principal) {
		return nil
	}
	hit, err := a.sealedAbove(ref.Segs())
	if err != nil {
		a.attr.noteUnreadable()
		return fmt.Errorf("checking %s at %s: %w", principal, ref, err)
	}
	if hit != nil {
		return a.sealedRefusal(principal, ref, hit)
	}
	return nil
}

// bySystem reports whether a write as principal is the system's: in its own name, or as a place
// the system owns.
func (a *attributed) bySystem(principal string) bool {
	if IsSystem(principal) {
		return true
	}
	who, err := a.resolve(principal)
	return err == nil && IsSystem(who)
}

func (a *attributed) sealedRefusal(principal string, ref Ref, at []string) error {
	a.attr.noteRefusal(OwnerLevel)
	return fmt.Errorf("%w: %s may not write %s: %s is sealed, and only the system changes or removes what is sealed",
		ErrForbidden, principal, ref, JoinSegs(at))
}

// sealedIn is the sealed node a value written at segs would change, given the places at and
// beneath segs: any beneath it where the write takes the node whole, and otherwise any the
// value's own fields lead to.
func sealedIn(t *placeTrie, segs []string, v Payload, whole bool) []string {
	if t == nil {
		return nil
	}
	obj := ir.Uncomment(v)
	if whole || obj == nil || obj.Type != ir.ObjectType || replaces(obj) {
		return t.sealedBeneath(segs)
	}
	for i, f := range obj.Fields {
		name := fieldName(f)
		sub := t.children[name]
		if sub == nil {
			continue
		}
		child := append(append(make([]string, 0, len(segs)+1), segs...), name)
		if sub.sealed {
			return child
		}
		if hit := sealedIn(sub, child, obj.Values[i], false); hit != nil {
			return hit
		}
	}
	return nil
}

// sealedBeneath is a sealed node strictly beneath the trie's own, nil where none is.
func (t *placeTrie) sealedBeneath(segs []string) []string {
	for name, sub := range t.children {
		child := append(append(make([]string, 0, len(segs)+1), segs...), name)
		if sub.sealed {
			return child
		}
		if hit := sub.sealedBeneath(child); hit != nil {
			return hit
		}
	}
	return nil
}
