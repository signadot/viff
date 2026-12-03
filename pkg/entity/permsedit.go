package entity

import (
	"fmt"
	"strings"
)

// PermsEdit is one change to a node's perms record, worked out and not written: for a caller
// whose own commit is to carry it, so that what the commit does and what the node holds out
// land together or not at all. AddGrant, Revoke and Claim each make a commit of their own,
// and a caller that writes a record and then calls one of them leaves a moment, or for good
// if it stops there, when the record stands held out as nobody meant.
//
// The caller writes Value at At under When, among whatever else its commit writes: at At
// itself, or nested under At's segments in a write above it (Nested). It must write as the
// system, since the mirror is the system's. When the commit has landed it says so (Landed),
// so that what this process checks next is the record as it now stands.
type PermsEdit struct {
	Node  Ref     // the node the record is about
	At    Path    // the record's place
	Value Payload // what is written there
	When  Require // the record as it was read, or its absence
}

// Nested is the edit's value under its record's segments: what a write at the root carries.
func (e PermsEdit) Nested() Obj {
	segs := e.At.Ref.Segs()
	out := Obj{segs[len(segs)-1]: e.Value}
	for i := len(segs) - 2; i >= 0; i-- {
		out = Obj{segs[i]: out}
	}
	return out
}

// Landed is said once the commit carrying the edit has landed: what this process cached about
// the node is dropped.
func (e PermsEdit) Landed(s Store) {
	if a, ok := s.(*attributed); ok {
		a.invalidate(e.Node.String())
	}
}

// GrantEdit is the change to ref's perms record that takes the named grantees off its lines at
// the named levels (as Revoke does) and then adds the lines of give (as AddGrant does): one
// change, so a line given in place of one held before does not stack a second. changes is
// false where the record would be as it stands, and there is then nothing to write. A store
// that attributes nothing keeps no mirror, and changes nothing.
func GrantEdit(s Store, ref Ref, take Levels, give []Grant) (edit PermsEdit, changes bool, err error) {
	a, ok := s.(*attributed)
	if !ok {
		return PermsEdit{}, false, nil
	}
	for _, g := range give {
		if err := g.check(); err != nil {
			return PermsEdit{}, false, err
		}
	}
	rec := PermsRef(ref)
	cur, exists, err := a.Store.Get(rec)
	if err != nil {
		return PermsEdit{}, false, fmt.Errorf("the grants at %s: %w", ref, err)
	}
	var before []Grant
	var standing Payload
	when := Require{At: rec.At(), Absent: true}
	if exists {
		before, _ = readGrants(SegsOf(ref), cur.Payload)
		standing = cur.Payload
		when = Require{At: rec.At(), Pattern: Exactly(cur.Payload)}
	}
	after := append(withoutGrantees(before, take), give...)
	if Equal(GrantsPayload(SegsOf(ref), before), GrantsPayload(SegsOf(ref), after)) {
		return PermsEdit{}, false, nil
	}
	return PermsEdit{Node: ref, At: rec.At(), When: when,
		Value: Obj{GrantsField: GrantsOver(SegsOf(ref), after, standing)}.Payload()}, true, nil
}

// withoutGrantees is grants less the named grantees at the named levels; a line left holding
// out nothing goes.
func withoutGrantees(grants []Grant, levels Levels) []Grant {
	kept := make([]Grant, 0, len(grants))
	for _, g := range grants {
		to := map[Level][]string{}
		for level, names := range g.To {
			gone := map[string]bool{}
			for _, n := range levels[level] {
				gone[n] = true
			}
			var rest []string
			for _, n := range names {
				if !gone[n] {
					rest = append(rest, n)
				}
			}
			if len(rest) > 0 {
				to[level] = rest
			}
		}
		if len(to) > 0 {
			kept = append(kept, Grant{At: g.At, Below: g.Below, To: to})
		}
	}
	return kept
}

// OwnerEdit is the owner record of ref for principal, where none stands: what Claim writes,
// holding out what the default above says, for a caller whose own commit MAKES the node. So,
// unlike Claim, it does not ask that something stand at a node in viff's half: the caller's
// commit is what stands there, and carries this with it. principal must hold `owner` at ref
// as a creation, or it is refused as Claim refuses it. changes is false where a record
// stands already, whoever's it is: the caller decides what that means (OwnerOf).
func OwnerEdit(s Store, ref Ref, principal string) (edit PermsEdit, changes bool, err error) {
	a, ok := s.(*attributed)
	if !ok {
		return PermsEdit{}, false, nil
	}
	acc, err := a.mayTake(principal, ref, "taking it")
	if err != nil {
		return PermsEdit{}, false, err
	}
	rec, err := a.recordAt(ref.String(), true)
	if err != nil {
		return PermsEdit{}, false, fmt.Errorf("the owner of %s: %w", ref, err)
	}
	if rec != nil {
		return PermsEdit{}, false, nil
	}
	grants, err := a.childGrants(ref)
	if err != nil {
		return PermsEdit{}, false, fmt.Errorf("the owner of %s: %w", ref, err)
	}
	at := PermsRef(ref).At()
	return PermsEdit{Node: ref, At: at, When: Require{At: at, Absent: true},
		Value: Obj{OwnerField: acc.who, GrantsField: GrantsPayload(SegsOf(ref), grants)}.Payload()}, true, nil
}

// ForgetEdits is the removal of every perms record at ref and beneath it, where any stands:
// what a whole delete of ref through an attributed store does after it (forget), for a caller
// whose own commit REMOVES the node. A record left standing for a node that is gone owns an
// address nothing stands at, and refuses the next maker there a place that is nobody's.
func ForgetEdits(s Store, ref Ref) ([]PermsEdit, error) {
	a, ok := s.(*attributed)
	if !ok {
		return nil, nil
	}
	recs, err := BelowErr(a.Store, func(r Ref) bool {
		return r.Name() == ref.String() || strings.HasPrefix(r.Name(), ref.String()+".")
	}, 1, ViffRoot, PermsSystem, PermsKind)
	if err != nil {
		return nil, fmt.Errorf("the perms records at %s: %w", ref, err)
	}
	var out []PermsEdit
	for _, rec := range recs {
		node, err := ParseAddr(rec.Ref.Name())
		if err != nil {
			return nil, fmt.Errorf("the perms record %s: %w", rec.Ref, err)
		}
		out = append(out, PermsEdit{Node: node, At: rec.Ref.At(), Value: Removed(),
			When: Require{At: rec.Ref.At(), Pattern: Exactly(rec.Payload)}})
	}
	return out, nil
}

// OwnerGrantEdit is GrantEdit at a node that may have no perms record yet, for a caller that
// would Claim it for principal first: where none stands, the one record names principal its
// owner, holds out what the default above says, and carries the lines of give besides. One
// record is one write, so the claim and the grant cannot be two edits in one commit. Where a
// record stands it is GrantEdit, and principal is not asked about. principal must be able to
// take the node, as for Claim; a caller that grants anyway asks GrantEdit.
func OwnerGrantEdit(s Store, ref Ref, principal string, take Levels, give []Grant) (edit PermsEdit, changes bool, err error) {
	a, ok := s.(*attributed)
	if !ok {
		return PermsEdit{}, false, nil
	}
	at := PermsRef(ref).At()
	if _, stands, err := a.Store.Get(PermsRef(ref)); err != nil {
		return PermsEdit{}, false, fmt.Errorf("the grants at %s: %w", ref, err)
	} else if stands {
		return GrantEdit(s, ref, take, give)
	}
	for _, g := range give {
		if err := g.check(); err != nil {
			return PermsEdit{}, false, err
		}
	}
	acc, err := a.mayTake(principal, ref, "taking it")
	if err != nil {
		return PermsEdit{}, false, err
	}
	grants, err := a.childGrants(ref)
	if err != nil {
		return PermsEdit{}, false, fmt.Errorf("the owner of %s: %w", ref, err)
	}
	grants = append(grants, give...)
	return PermsEdit{Node: ref, At: at, When: Require{At: at, Absent: true},
		Value: Obj{OwnerField: acc.who, GrantsField: GrantsPayload(SegsOf(ref), grants)}.Payload()}, true, nil
}
