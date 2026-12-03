package entity_test

import (
	"errors"
	"fmt"
	"testing"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// merged is the trees as one, for a write at the root.
func merged(trees ...entity.Obj) entity.Obj {
	out := entity.Obj{}
	var into func(dst, src entity.Obj)
	into = func(dst, src entity.Obj) {
		for k, v := range src {
			if sub, ok := v.(entity.Obj); ok {
				d, _ := dst[k].(entity.Obj)
				if d == nil {
					d = entity.Obj{}
					dst[k] = d
				}
				into(d, sub)
				continue
			}
			dst[k] = v
		}
	}
	for _, t := range trees {
		into(out, t)
	}
	return out
}

// A grant is given, and one taken back, in the commit that writes something else: both land
// or neither does, a line given in place of one held does not stack, what the place held out
// besides is kept, and a record that moved since the edit was worked out refuses the commit.
func TestAGrantEditLandsWithTheCommitThatCarriesIt(t *testing.T) {
	const ana, io, other = "user:ana@example.com", "user:io@example.com", "user:other@example.com"
	system := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	box := entity.RefAt("demo", "out")
	if _, _, err := entity.As(system, ana).Write(entity.Write{At: box.At(), Value: entity.Obj{"n": 0}.Payload()}); err != nil {
		t.Fatal(err)
	}
	mine := entity.Grant{At: box.Segs(), To: map[entity.Level][]string{entity.ReadWrite: {"user:carol@example.com"}}}
	if err := entity.AddGrant(system, box, mine); err != nil {
		t.Fatal(err)
	}
	holds := func(who string, level entity.Level, at entity.Ref) bool {
		t.Helper()
		ok, err := entity.Holds(system, who, level, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	// makes is whether who may make a node beneath the outbox, which is what an outbox holds
	// out to the io that reads it: asked by making one.
	made := 0
	makes := func(who string) bool {
		t.Helper()
		made++
		_, _, err := entity.As(system, who).Write(entity.Write{At: entity.RefAt("demo", "out", fmt.Sprintf("m%d", made)).At(), Value: entity.Obj{"n": made}.Payload()})
		if err != nil && !errors.Is(err, entity.ErrForbidden) {
			t.Fatal(err)
		}
		return err == nil
	}
	levels := entity.Levels{entity.Read: {io}, entity.OwnerLevel: {io}}
	give := []entity.Grant{{At: box.Segs(), Below: true, To: levels}}
	if makes(io) {
		t.Fatal("the io makes a node beneath the outbox before anything is given")
	}
	commit := func(e entity.PermsEdit, n int) (bool, error) {
		t.Helper()
		ok, _, err := system.Write(entity.Write{At: entity.Path{}, When: []entity.Require{e.When},
			Value: merged(entity.Obj{"demo": entity.Obj{"marker": entity.Obj{"n": n}}}, e.Nested()).Payload()})
		if ok && err == nil {
			e.Landed(system)
		}
		return ok, err
	}
	marker := func() int64 {
		t.Helper()
		e, _, err := system.Get(entity.RefAt("demo", "marker"))
		if err != nil {
			t.Fatal(err)
		}
		n := entity.Get(e.Payload, "n")
		if n == nil || n.Int64 == nil {
			return 0
		}
		return *n.Int64
	}
	// Given, twice: the second changes nothing, so there is nothing to write.
	e, changes, err := entity.GrantEdit(system, box, levels, give)
	if err != nil || !changes {
		t.Fatalf("the edit that gives: changes=%v err=%v", changes, err)
	}
	if ok, err := commit(e, 1); err != nil || !ok {
		t.Fatalf("the commit that gives: %v %v", ok, err)
	}
	if !makes(io) || !holds("user:carol@example.com", entity.ReadWrite, box) || makes(other) || marker() != 1 {
		t.Errorf("after giving: the io makes a node beneath=%v, carol writes the box=%v, another makes one=%v, marker=%v",
			makes(io), holds("user:carol@example.com", entity.ReadWrite, box), makes(other), marker())
	}
	if _, changes, err := entity.GrantEdit(system, box, levels, give); err != nil || changes {
		t.Errorf("giving what is held: changes=%v err=%v, want nothing to write", changes, err)
	}
	// A record that moved since the edit was worked out: the commit does not land, and what
	// it carried besides is not written.
	e, changes, err = entity.GrantEdit(system, box, levels, nil)
	if err != nil || !changes {
		t.Fatalf("the edit that takes back: changes=%v err=%v", changes, err)
	}
	if err := entity.AddGrant(system, box, entity.Grant{At: box.Segs(), To: map[entity.Level][]string{entity.ReadWrite: {other}}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := commit(e, 2); err != nil || ok {
		t.Fatalf("a commit carrying an edit of a record that moved: landed=%v err=%v", ok, err)
	}
	if marker() != 1 || !makes(io) {
		t.Errorf("after the commit that did not land: marker=%v, the io makes a node beneath=%v", marker(), makes(io))
	}
	// Worked out again, it takes back the io's line and nobody else's.
	e, changes, err = entity.GrantEdit(system, box, levels, nil)
	if err != nil || !changes {
		t.Fatalf("the edit that takes back, again: changes=%v err=%v", changes, err)
	}
	if ok, err := commit(e, 3); err != nil || !ok {
		t.Fatalf("the commit that takes back: %v %v", ok, err)
	}
	if makes(io) || !holds("user:carol@example.com", entity.ReadWrite, box) || !holds(other, entity.ReadWrite, box) || marker() != 3 {
		t.Errorf("after taking back: the io makes a node beneath=%v, carol writes the box=%v, the other writes it=%v, marker=%v",
			makes(io), holds("user:carol@example.com", entity.ReadWrite, box), holds(other, entity.ReadWrite, box), marker())
	}
	// A place with no record: giving makes one, and taking from none is nothing to write.
	bare := entity.RefAt("demo", "bare")
	if _, changes, err := entity.GrantEdit(system, bare, levels, nil); err != nil || changes {
		t.Errorf("taking from a place with no record: changes=%v err=%v", changes, err)
	}
}

// The owner record of a node is written in the commit that makes the node: it is its
// principal's from the first moment, and nobody else's to write. Without it a node the system
// makes in a place held out to everyone is anybody's.
func TestAnOwnerEditLandsWithTheCommitThatMakesTheNode(t *testing.T) {
	const ana, mallory = "user:ana@example.com", "user:mallory@example.com"
	system := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	open := entity.RefAt("commons")
	if _, _, err := system.Write(entity.Write{At: open.At(), Value: entity.Obj{}.Payload(),
		Grants: []entity.Grant{{At: open.Segs(), Below: true, To: map[entity.Level][]string{entity.OwnerLevel: {entity.Everyone}}}}}); err != nil {
		t.Fatal(err)
	}
	write := func(who string, at entity.Ref) error {
		_, _, err := entity.As(system, who).Write(entity.Write{At: at.At("touched"), Value: entity.Val(who)})
		return err
	}
	// Made by the system with no record: anybody's.
	loose := entity.RefAt("commons", "loose")
	if _, _, err := system.Write(entity.Write{At: loose.At(), Value: entity.Obj{"every": "1h"}.Payload()}); err != nil {
		t.Fatal(err)
	}
	if err := write(mallory, loose); err != nil {
		t.Fatalf("a node the system made with no record refuses a stranger (%v): this test shows nothing", err)
	}
	// Made with its owner's record in the one commit.
	kept := entity.RefAt("commons", "kept")
	e, changes, err := entity.OwnerEdit(system, kept, ana)
	if err != nil || !changes {
		t.Fatalf("the owner edit: changes=%v err=%v", changes, err)
	}
	if ok, _, err := system.Write(entity.Write{At: entity.Path{}, When: []entity.Require{e.When},
		Value: merged(entity.Obj{"commons": entity.Obj{"kept": entity.Obj{"every": "1h"}}}, e.Nested()).Payload()}); err != nil || !ok {
		t.Fatalf("the commit that makes the node and its record: %v %v", ok, err)
	}
	e.Landed(system)
	if owner, err := entity.OwnerOf(system, kept); err != nil || owner != ana {
		t.Errorf("the node's owner is %q (%v), want %s", owner, err, ana)
	}
	if err := write(mallory, kept); !errors.Is(err, entity.ErrForbidden) {
		t.Errorf("a stranger's write to the node: %v, want it refused", err)
	}
	if err := write(ana, kept); err != nil {
		t.Errorf("its owner's write: %v", err)
	}
	// A record stands: nothing to write, whoever asks.
	for _, who := range []string{ana, entity.SystemDefault} {
		if _, changes, err := entity.OwnerEdit(system, kept, who); err != nil || changes {
			t.Errorf("an owner edit by %s where a record stands: changes=%v err=%v", who, changes, err)
		}
	}
	// A place its principal may not take is refused, as Claim refuses it.
	if _, _, err := entity.OwnerEdit(system, kept, mallory); !errors.Is(err, entity.ErrForbidden) {
		t.Errorf("an owner edit by a stranger at somebody's node: %v, want it refused", err)
	}
	// Two commits carrying the record of one node: the second does not land.
	twice := entity.RefAt("commons", "twice")
	first, _, err := entity.OwnerEdit(system, twice, ana)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := entity.OwnerEdit(system, twice, mallory)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range []entity.PermsEdit{first, second} {
		ok, _, err := system.Write(entity.Write{At: entity.Path{}, When: []entity.Require{e.When},
			Value: merged(entity.Obj{"commons": entity.Obj{"twice": entity.Obj{"n": i}}}, e.Nested()).Payload()})
		if err != nil || ok != (i == 0) {
			t.Errorf("commit %d carrying the node's record: landed=%v err=%v", i, ok, err)
		}
		if ok {
			e.Landed(system)
		}
	}
	if owner, err := entity.OwnerOf(system, twice); err != nil || owner != ana {
		t.Errorf("the node made twice is %q's (%v), want %s", owner, err, ana)
	}
}

// The perms records at a node and beneath it leave in the commit that removes the node, and no
// others do: the next maker there takes a place that is nobody's. Left standing, the record
// refuses them.
func TestForgetEditsLeaveWithTheCommitThatRemovesTheNode(t *testing.T) {
	const ana, ben = "user:ana@example.com", "user:ben@example.com"
	system := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	open := entity.RefAt("commons")
	if _, _, err := system.Write(entity.Write{At: open.At(), Value: entity.Obj{}.Payload(),
		Grants: []entity.Grant{{At: open.Segs(), Below: true, To: map[entity.Level][]string{entity.OwnerLevel: {entity.Everyone}}}}}); err != nil {
		t.Fatal(err)
	}
	make := func(who string, at entity.Ref) error {
		_, _, err := entity.As(system, who).Write(entity.Write{At: at.At(), Value: entity.Obj{"by": who}.Payload()})
		return err
	}
	gone, beneath, beside := entity.RefAt("commons", "gone"), entity.RefAt("commons", "gone", "part"), entity.RefAt("commons", "gone2")
	for _, at := range []entity.Ref{gone, beside} {
		if err := make(ana, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := entity.Claim(system, gone, ana); err != nil {
		t.Fatal(err)
	}
	if err := make(ana, beneath); err != nil {
		t.Fatal(err)
	}
	if err := entity.Claim(system, beneath, ana); err != nil {
		t.Fatal(err)
	}
	removal := func(edits []entity.PermsEdit) entity.Write {
		trees := []entity.Obj{{"commons": entity.Obj{"gone": entity.Removed()}}}
		var when []entity.Require
		for _, e := range edits {
			trees = append(trees, e.Nested())
			when = append(when, e.When)
		}
		return entity.Write{At: entity.Path{}, Value: merged(trees...).Payload(), When: when}
	}
	// Removed with its records left: ben is refused the place.
	if _, _, err := system.Write(removal(nil)); err != nil {
		t.Fatal(err)
	}
	if err := make(ben, gone); !errors.Is(err, entity.ErrForbidden) {
		t.Fatalf("making a node where a record was left standing: %v; want it refused, or this test shows nothing", err)
	}
	// Removed with them: two records leave, the one beside stays, and the place is ben's to take.
	edits, err := entity.ForgetEdits(system, gone)
	if err != nil || len(edits) != 2 {
		t.Fatalf("the edits that forget %s: %d of them (%v), want 2", gone, len(edits), err)
	}
	if ok, _, err := system.Write(removal(edits)); err != nil || !ok {
		t.Fatalf("the commit that removes the node and its records: %v %v", ok, err)
	}
	for _, e := range edits {
		e.Landed(system)
	}
	if err := make(ben, gone); err != nil {
		t.Errorf("making a node where the records left with it: %v", err)
	}
	if owner, err := entity.OwnerOf(system, gone); err != nil || owner != ben {
		t.Errorf("the node made again is %q's (%v), want %s", owner, err, ben)
	}
	if owner, err := entity.OwnerOf(system, beside); err != nil || owner != ana {
		t.Errorf("the node beside is %q's (%v), want %s still", owner, err, ana)
	}
	if edits, err := entity.ForgetEdits(system, entity.RefAt("commons", "never")); err != nil || len(edits) != 0 {
		t.Errorf("forgetting a node with no records: %d edits (%v)", len(edits), err)
	}
}

// A place with no perms record is taken for its principal and holds a line out besides, in one
// record and so one commit; where a record stands the line is added to it and whose the place
// is does not change; and a principal who may not take the place is refused.
func TestAnOwnerGrantEditIsOneRecord(t *testing.T) {
	const ana, ben, io = "user:ana@example.com", "user:ben@example.com", "user:io@example.com"
	system := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	if _, _, err := entity.As(system, ana).Write(entity.Write{At: entity.RefAt("demo").At(), Value: entity.Obj{}.Payload()}); err != nil {
		t.Fatal(err)
	}
	if err := entity.Claim(system, entity.RefAt("demo"), ana); err != nil {
		t.Fatal(err)
	}
	levels := entity.Levels{entity.Read: {io}, entity.OwnerLevel: {io}}
	line := func(box entity.Ref) []entity.Grant {
		return []entity.Grant{{At: box.Segs(), Below: true, To: levels}}
	}
	makes := func(who string, at entity.Ref) bool {
		t.Helper()
		_, _, err := entity.As(system, who).Write(entity.Write{At: at.At(), Value: entity.Obj{"by": who}.Payload()})
		if err != nil && !errors.Is(err, entity.ErrForbidden) {
			t.Fatal(err)
		}
		return err == nil
	}
	commit := func(e entity.PermsEdit) {
		t.Helper()
		if ok, _, err := system.Write(entity.Write{At: entity.Path{}, When: []entity.Require{e.When}, Value: e.Nested().Payload()}); err != nil || !ok {
			t.Fatalf("the commit carrying the edit: %v %v", ok, err)
		}
		e.Landed(system)
	}
	// No record: taken for ana, and held out to the io beneath.
	fresh := entity.RefAt("demo", "out")
	if _, stands, _ := system.Get(entity.PermsRef(fresh)); stands {
		t.Fatal("the place has a record before anything is asked: this test shows nothing")
	}
	e, changes, err := entity.OwnerGrantEdit(system, fresh, ana, levels, line(fresh))
	if err != nil || !changes {
		t.Fatalf("the edit at a place with no record: changes=%v err=%v", changes, err)
	}
	commit(e)
	if owner, err := entity.OwnerOf(system, fresh); err != nil || owner != ana {
		t.Errorf("the place is %q's (%v), want %s", owner, err, ana)
	}
	if !makes(io, entity.RefAt("demo", "out", "m1")) || makes(ben, entity.RefAt("demo", "out", "m2")) {
		t.Error("beneath the outbox: the io is refused, or a stranger is not")
	}
	// A record stands, ben's: the line is added, and it is still ben's.
	theirs := entity.RefAt("commons2")
	if _, _, err := entity.As(system, ben).Write(entity.Write{At: theirs.At(), Value: entity.Obj{}.Payload()}); err != nil {
		t.Fatal(err)
	}
	if err := entity.Claim(system, theirs, ben); err != nil {
		t.Fatal(err)
	}
	e, changes, err = entity.OwnerGrantEdit(system, theirs, ana, levels, line(theirs))
	if err != nil || !changes {
		t.Fatalf("the edit at a place with a record: changes=%v err=%v", changes, err)
	}
	commit(e)
	if owner, err := entity.OwnerOf(system, theirs); err != nil || owner != ben {
		t.Errorf("the place with a record is %q's (%v), want %s still", owner, err, ben)
	}
	if !makes(io, entity.RefAt("commons2", "m1")) {
		t.Error("the io is refused beneath a place whose record gained its line")
	}
	// ben may not take a place under ana's.
	if _, _, err := entity.OwnerGrantEdit(system, entity.RefAt("demo", "out2"), ben, levels, line(entity.RefAt("demo", "out2"))); !errors.Is(err, entity.ErrForbidden) {
		t.Errorf("taking a place under somebody else's: %v, want it refused", err)
	}
}
