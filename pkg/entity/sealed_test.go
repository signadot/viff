package entity_test

import (
	"errors"
	"testing"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// What the store and the permissions offer the charter queue and the firing obligation
// (docs/platform/engine.md, "The queue"). Each test's answers are known beforehand, the refusals
// included.

const (
	ana = "user:ana@example.com"
	ben = "user:ben@example.com"
)

var queue = entity.ViffRef("trigger", "request")

func request(n string) entity.Ref { return entity.ViffRef("trigger", "request", n) }

// sealedWorld is an open viff with a queue place of the system's, and a request sealed for ana.
func sealedWorld(t *testing.T) entity.Store {
	t.Helper()
	system := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	entitytest.Set(t, system, queue, entity.Obj{}.Payload())
	ok, _, err := entity.CreateSealed(system, request("1"), ana,
		entity.Obj{"kind": "apply", "rules": entity.Obj{"review": entity.Obj{"action": "one"}}}.Payload(), []entity.Grant{})
	if err != nil || !ok {
		t.Fatalf("sealing request 1: %v %v", ok, err)
	}
	return system
}

func refused(t *testing.T, what string, ok bool, err error) {
	t.Helper()
	if !errors.Is(err, entity.ErrForbidden) || ok {
		t.Errorf("%s: committed=%v err=%v, want it refused", what, ok, err)
	}
}

func stands(t *testing.T, s entity.Store, ref entity.Ref) map[string]any {
	t.Helper()
	e, ok, err := s.Get(ref)
	if err != nil || !ok {
		t.Fatalf("%s: there=%v err=%v", ref, ok, err)
	}
	return entity.ToObj(e.Payload)
}

// A sealed node is its owner's, who reads it, and nobody but the system changes or removes it:
// not the owner, not a stranger, by no route.
func TestASealedNodeIsChangedOnlyByTheSystem(t *testing.T) {
	system := sealedWorld(t)
	ref := request("1")
	if owner, err := entity.OwnerOf(system, ref); err != nil || owner != ana {
		t.Fatalf("owner = %q, %v; want ana", owner, err)
	}
	if sealed, err := entity.Sealed(system, ref.At("rules", "review").Ref); err != nil || !sealed {
		t.Fatalf("sealed beneath = %v, %v; want true", sealed, err)
	}
	if sealed, err := entity.Sealed(system, queue); err != nil || sealed {
		t.Fatalf("the place above is sealed = %v, %v; want false", sealed, err)
	}
	before := stands(t, system, ref)

	asAna, asBen := entity.As(system, ana), entity.As(system, ben)
	if got := stands(t, asAna, ref); got["kind"] != "apply" {
		t.Fatalf("ana reads %v, want her request", got)
	}
	if _, ok, err := asBen.Get(ref); err == nil && ok {
		t.Error("ben read a request held out to nobody")
	}
	for who, s := range map[string]entity.Store{"ana, its owner": asAna, "ben": asBen} {
		ok, _, err := s.Write(entity.Write{At: ref.At(), Value: entity.Obj{"kind": "uninstall"}.Payload()})
		refused(t, who+" changing a field", ok, err)
		ok, _, err = s.Write(entity.Write{At: ref.At("rules", "review", "action"), Value: entity.Val("two")})
		refused(t, who+" changing a value inside it", ok, err)
		ok, _, err = s.Write(entity.Write{At: ref.At("extra"), Value: entity.Obj{"x": 1}.Payload()})
		refused(t, who+" adding beneath it", ok, err)
		ok, _, err = s.Write(entity.Write{At: ref.At()})
		refused(t, who+" removing it", ok, err)
		ok, _, err = s.Write(entity.Write{At: ref.At("rules")})
		refused(t, who+" removing part of it", ok, err)
	}
	if got := stands(t, system, ref); !entity.Equal(entity.Obj(got).Payload(), entity.Obj(before).Payload()) {
		t.Fatalf("the request = %v, want it as it was sealed: %v", got, before)
	}

	// The system changes it: the processor writes a request's answer beside what was asked.
	if ok, _, err := system.Write(entity.Write{At: ref.At(), Value: entity.Obj{"answer": "applied"}.Payload()}); err != nil || !ok {
		t.Fatalf("the system writing its answer: %v %v", ok, err)
	}
	if got := stands(t, system, ref); got["answer"] != "applied" || got["kind"] != "apply" {
		t.Fatalf("the request = %v, want the answer beside what was asked", got)
	}
}

// Sealing is a creation: it does not land over a node that stands, and it lands only if its
// conditions hold, with nothing left behind where it does not.
func TestSealingIsACreationUnderItsConditions(t *testing.T) {
	system := sealedWorld(t)
	ok, _, err := entity.CreateSealed(system, request("1"), ben, entity.Obj{"kind": "uninstall"}.Payload(), []entity.Grant{})
	if err != nil || ok {
		t.Fatalf("sealing over a request that stands: %v %v, want it not to land", ok, err)
	}
	if owner, _ := entity.OwnerOf(system, request("1")); owner != ana {
		t.Fatalf("owner = %q after a second sealing, want ana still", owner)
	}
	if got := stands(t, system, request("1")); got["kind"] != "apply" {
		t.Fatalf("request 1 = %v, want it unchanged", got)
	}

	// The next request lands only behind the one before it.
	behind := func(n string) entity.Require { return entity.Require{At: request(n).At(), Pattern: entity.Present()} }
	ok, _, err = entity.CreateSealed(system, request("3"), ben, entity.Obj{"kind": "apply"}.Payload(), []entity.Grant{}, behind("2"))
	if err != nil || ok {
		t.Fatalf("request 3 with no request 2: %v %v, want it not to land", ok, err)
	}
	if _, there, _ := system.Get(request("3")); there {
		t.Fatal("request 3 stands")
	}
	if recorded, err := entity.Recorded(system, request("3")); err != nil || recorded {
		t.Fatalf("request 3 has a record = %v, %v; want none", recorded, err)
	}
	ok, _, err = entity.CreateSealed(system, request("2"), ben, entity.Obj{"kind": "apply"}.Payload(), []entity.Grant{}, behind("1"))
	if err != nil || !ok {
		t.Fatalf("request 2 behind request 1: %v %v", ok, err)
	}
	if owner, _ := entity.OwnerOf(system, request("2")); owner != ben {
		t.Fatalf("owner of request 2 = %q, want ben", owner)
	}
	okW, _, err := entity.As(system, ben).Write(entity.Write{At: request("2").At(), Value: entity.Obj{"kind": "x"}.Payload()})
	refused(t, "ben changing his own request", okW, err)
}

// A sealed node inside a place its owner owns is not changed through the place either: by a
// value that reaches it, by replacing the place whole, or by removing the place. What does not
// reach it is the owner's to write as ever.
func TestASealedNodeIsNotChangedFromAbove(t *testing.T) {
	for name, tracked := range map[string]bool{"the records read from the store": false, "the records kept in memory": true} {
		t.Run(name, func(t *testing.T) { notChangedFromAbove(t, tracked) })
	}
}

func notChangedFromAbove(t *testing.T, tracked bool) {
	system := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	if tracked {
		if err := entity.Track(t.Context(), system); err != nil {
			t.Fatal(err)
		}
	}
	asAna := entity.As(system, ana)
	place := entity.RefAt("spaces", "ana")
	if ok, _, err := asAna.Write(entity.Write{At: place.At(), Value: entity.Obj{"note": "mine"}.Payload()}); err != nil || !ok {
		t.Fatalf("ana making her place: %v %v", ok, err)
	}
	kept := entity.RefAt("spaces", "ana", "kept")
	if ok, _, err := entity.CreateSealed(system, kept, ana, entity.Obj{"v": 1}.Payload(), nil); err != nil || !ok {
		t.Fatalf("sealing: %v %v", ok, err)
	}
	ok, _, err := asAna.Write(entity.Write{At: place.At(), Value: entity.Obj{"kept": entity.Obj{"v": 2}}.Payload()})
	refused(t, "a value that reaches it", ok, err)
	ok, _, err = asAna.Write(entity.Write{At: place.At(), Value: entity.Obj{"kept": entity.Removed()}.Payload()})
	refused(t, "a value that removes it", ok, err)
	ok, _, err = asAna.Write(entity.Write{At: place.At(), Value: entity.Val("flat")})
	refused(t, "replacing the place whole", ok, err)
	ok, _, err = asAna.Write(entity.Write{At: place.At()})
	refused(t, "removing the place", ok, err)
	ok, _, err = asAna.Write(entity.Write{At: entity.RefAt("spaces").At(), Value: entity.Obj{"ana": entity.Obj{"kept": entity.Obj{"v": 3}}}.Payload()})
	refused(t, "a value that reaches it from two above", ok, err)
	if got := stands(t, system, kept); got["v"] != int64(1) {
		t.Fatalf("the sealed node = %v, want v 1", got)
	}
	// Nor is its record edited: what it holds out is as it was made.
	if err := entity.CheckTake(system, ana, kept, "setting its record"); !errors.Is(err, entity.ErrForbidden) {
		t.Errorf("ana setting the sealed node's record: %v, want it refused", err)
	}
	if err := entity.CheckTake(system, ana, place, "setting its record"); err != nil {
		t.Errorf("ana setting her place's record: %v", err)
	}
	if ok, _, err := asAna.Write(entity.Write{At: place.At(), Value: entity.Obj{"note": "still mine"}.Payload()}); err != nil || !ok {
		t.Fatalf("ana writing beside it: %v %v", ok, err)
	}
	if ok, _, err := asAna.Write(entity.Write{At: place.At("other"), Value: entity.Obj{"v": 1}.Payload()}); err != nil || !ok {
		t.Fatalf("ana creating beside it: %v %v", ok, err)
	}
}

// A place beneath a sealed node acts as the node's owner, so a rule revision, which is a place
// inside the request that carried it, acts as whoever asked: it writes where they may and
// nowhere else. A place beneath a node that is not sealed acts as nobody, as before.
func TestAPlaceBeneathASealedNodeActsAsItsOwner(t *testing.T) {
	system := sealedWorld(t)
	if ok, _, err := entity.CreateSealed(system, request("2"), ben,
		entity.Obj{"kind": "apply", "rules": entity.Obj{"review": entity.Obj{"action": "ben's"}}}.Payload(), []entity.Grant{},
	); err != nil || !ok {
		t.Fatalf("sealing request 2: %v %v", ok, err)
	}
	rev1 := request("1").At("rules", "review").Ref
	rev2 := request("2").At("rules", "review").Ref
	for ref, want := range map[entity.Ref]string{rev1: ana, rev2: ben, request("1"): ana} {
		if who, err := entity.ActsAs(system, ref); err != nil || who != want {
			t.Errorf("%s acts as %q, %v; want %s", ref, who, err, want)
		}
	}
	// Ana's place, which only she writes.
	notes := entity.RefAt("notes", "ana")
	if ok, err := createWith(system, ana, notes, entity.Obj{"n": 0}); err != nil || !ok {
		t.Fatalf("ana making her notes: %v %v", ok, err)
	}
	as1, as2 := entity.As(system, entity.Via(rev1)), entity.As(system, entity.Via(rev2))
	if ok, _, err := as1.Write(entity.Write{At: notes.At(), Value: entity.Obj{"n": 1}.Payload()}); err != nil || !ok {
		t.Fatalf("ana's rule revision writing her notes: %v %v", ok, err)
	}
	ok, _, err := as2.Write(entity.Write{At: notes.At(), Value: entity.Obj{"n": 2}.Payload()})
	refused(t, "ben's rule revision writing ana's notes", ok, err)
	if got := stands(t, system, notes); got["n"] != int64(1) {
		t.Fatalf("notes = %v, want n 1", got)
	}
	// And it does not change the request it is in.
	ok, _, err = as1.Write(entity.Write{At: request("1").At(), Value: entity.Obj{"kind": "x"}.Payload()})
	refused(t, "a rule revision changing its own request", ok, err)

	// Not sealed: a place beneath a rule's record that has no record of its own acts as nobody.
	rule := entity.ViffRef("trigger", "rule", "old")
	entitytest.Set(t, system, rule, entity.Obj{"spec": entity.Obj{}}.Payload())
	if err := entity.Establish(system, rule, ana, entity.Ref{}, []entity.Grant{}); err != nil {
		t.Fatal(err)
	}
	if who, err := entity.ActsAs(system, rule); err != nil || who != ana {
		t.Fatalf("the rule acts as %q, %v; want ana", who, err)
	}
	if who, err := entity.ActsAs(system, rule.At("spec").Ref); err != nil || who != "" {
		t.Fatalf("a place beneath a node that is not sealed acts as %q, %v; want nobody", who, err)
	}
}

// A grant to a rule revision's own principal lets the engine, acting as it, put a condition on
// a record of the system's, and gives the revision's owner nothing in person, nor another
// revision anything.
func TestAGrantToARuleRevisionIsNotItsOwners(t *testing.T) {
	system := sealedWorld(t)
	if ok, _, err := entity.CreateSealed(system, request("2"), ben,
		entity.Obj{"kind": "apply", "rules": entity.Obj{"review": entity.Obj{}}}.Payload(), []entity.Grant{}); err != nil || !ok {
		t.Fatalf("sealing request 2: %v %v", ok, err)
	}
	rev1 := entity.Via(request("1").At("rules", "review").Ref)
	rev2 := entity.Via(request("2").At("rules", "review").Ref)

	// A firing obligation record of the system's, read by revision 1's principal alone.
	firing := entity.ViffRef("trigger", "firing", "f1")
	if ok, _, err := system.Write(entity.Write{At: firing.At(), Value: entity.Obj{"at": "review", "pending": true}.Payload(),
		Grants: []entity.Grant{{At: firing.Segs(), To: map[entity.Level][]string{entity.Read: {rev1}}}}}); err != nil || !ok {
		t.Fatalf("the system making the record: %v %v", ok, err)
	}
	// The suspensions place, read by every rule revision.
	susp := entity.ViffRef("trigger", "suspension")
	if ok, _, err := system.Write(entity.Write{At: susp.At(), Value: entity.Obj{"s1": entity.Obj{"rule": "x"}}.Payload(),
		Grants: []entity.Grant{{At: susp.Segs(), To: map[entity.Level][]string{entity.Read: {"via:mirror.trigger.request.*"}}}}}); err != nil || !ok {
		t.Fatalf("the system making the suspensions place: %v %v", ok, err)
	}
	place, _, err := system.Get(susp)
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{ana, ben} {
		if ok, err := createWith(system, who, entity.RefAt(who, "notes"), entity.Obj{"n": 0}); err != nil || !ok {
			t.Fatalf("%s making notes: %v %v", who, ok, err)
		}
	}
	owing := entity.Require{At: firing.At(), Pattern: entity.Obj{"at": "review", "pending": true}.Payload()}
	asRead := entity.Require{At: susp.At(), Pattern: entity.Exactly(place.Payload)}
	write := func(as, notesOf string, when ...entity.Require) (bool, error) {
		ok, _, err := entity.As(system, as).Write(entity.Write{At: entity.RefAt(notesOf, "notes").At(), Value: entity.Obj{"n": 1}.Payload(), When: when})
		return ok, err
	}

	// Revision 1, as itself: its condition on the record and on the suspensions is asked, and
	// decides.
	if ok, err := write(rev1, ana, owing, asRead); err != nil || !ok {
		t.Fatalf("revision 1 writing with its conditions: %v %v", ok, err)
	}
	notOwing := entity.Require{At: firing.At(), Pattern: entity.Obj{"pending": false}.Payload()}
	if ok, err := write(rev1, ana, notOwing); err != nil || ok {
		t.Fatalf("revision 1 writing with a condition that does not hold: %v %v, want it not to land and no refusal", ok, err)
	}
	// Its owner in person reads neither place.
	ok, err := write(ana, ana, owing)
	refused(t, "ana, in person, asking about the firing record", ok, err)
	ok, err = write(ana, ana, asRead)
	refused(t, "ana, in person, asking about the suspensions", ok, err)
	if _, there, err := entity.As(system, ana).Get(firing); err == nil && there {
		t.Error("ana, in person, read the firing record")
	}
	// Another revision reads the suspensions, and not this record.
	ok, err = write(rev2, ben, owing)
	refused(t, "revision 2 asking about revision 1's record", ok, err)
	if ok, err := write(rev2, ben, asRead); err != nil || !ok {
		t.Fatalf("revision 2 writing with a condition on the suspensions: %v %v", ok, err)
	}
	// And the grant is to read: the revision writes neither.
	okW, _, err := entity.As(system, rev1).Write(entity.Write{At: firing.At(), Value: entity.Obj{"pending": false}.Payload()})
	refused(t, "revision 1 writing its record", okW, err)
	okW, _, err = entity.As(system, rev1).Write(entity.Write{At: susp.At("s2"), Value: entity.Obj{"rule": "y"}.Payload()})
	refused(t, "revision 1 writing a suspension", okW, err)
}

// What stood at a past commit is read as it stood, several places at one commit; and where the
// store no longer keeps that commit the read says so, and is not answered from another.
func TestAPastCommitIsReadAsItStoodOrNotAtAll(t *testing.T) {
	s, compact := entitytest.CompactingStore(t)
	head, subject := entity.ViffRef("trigger", "head", "sdlc"), entity.RefAt("demo", "pr", "7")
	entitytest.Set(t, s, head, entity.Obj{"review": 4}.Payload())
	entitytest.Set(t, s, subject, entity.Obj{"stage": "open"}.Payload())
	then := s.Rev()
	entitytest.Set(t, s, head, entity.Obj{"review": 7}.Payload())
	entitytest.Set(t, s, subject, entity.Obj{"stage": "merged"}.Payload())

	snap, err := s.AsOf(then, head.Segs()[:3], subject.Segs()[:2])
	if err != nil {
		t.Fatalf("reading at commit %d: %v", then, err)
	}
	if e, ok, err := snap.Get(head); err != nil || !ok || entity.ToObj(e.Payload)["review"] != int64(4) {
		t.Fatalf("the head at commit %d = %v, %v, %v; want review 4", then, entity.ToObj(e.Payload), ok, err)
	}
	if e, ok, err := snap.Get(subject); err != nil || !ok || entity.Str(e.Payload, "stage") != "open" {
		t.Fatalf("the subject at commit %d = %v, %v, %v; want stage open", then, entity.ToObj(e.Payload), ok, err)
	}
	compact()
	if _, err := s.AsOf(then, head.Segs()[:3], subject.Segs()[:2]); !errors.Is(err, entity.ErrReplayTooOld) {
		t.Fatalf("reading at commit %d after its history is gone = %v; want ErrReplayTooOld", then, err)
	}
	if e, ok, err := s.Get(subject); err != nil || !ok || entity.Str(e.Payload, "stage") != "merged" {
		t.Fatalf("the subject now = %v, %v, %v; want stage merged", entity.ToObj(e.Payload), ok, err)
	}
}
