package entity

import (
	"testing"
)

// SCRATCH HOLDS WHAT IS WRITTEN AND NOTHING ELSE: a write merges as a patch does, a read answers
// what stands now and nil for nothing, and none of it reaches the document — no entity, no
// commit.
func TestScratchHoldsWhatIsWrittenAndNothingElse(t *testing.T) {
	s := openStore(t)
	ref := RefAt("probe", "iods", "x", "out")
	if n, err := s.ScratchRead(ref); err != nil || n != nil {
		t.Fatalf("a read before any write = %v, %v; want nothing", n, err)
	}
	before := s.Head()
	if err := s.ScratchWrite(ref, Obj{"lastPass": "t1", "delivered": 3}.Payload()); err != nil {
		t.Fatal(err)
	}
	if err := s.ScratchWrite(ref, Obj{"failed": 1}.Payload()); err != nil {
		t.Fatal(err)
	}
	n, err := s.ScratchRead(ref)
	if err != nil {
		t.Fatal(err)
	}
	got := ToObj(n)
	if Str(n, "lastPass") != "t1" || got["delivered"] == nil || got["failed"] == nil {
		t.Errorf("after two writes scratch reads %v, want both merged", got)
	}
	if h := s.Head(); h != before {
		t.Errorf("scratch writes committed to the document: head %d → %d", before, h)
	}
	if _, ok, _ := s.Get(ref); ok {
		t.Error("a scratch write landed in the document")
	}
	if err := s.ScratchWrite(ref, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ScratchRead(ref); err != nil || n != nil {
		t.Errorf("after a nil write scratch still reads %v, %v", n, err)
	}
}

// SCRATCH IS CHECKED AT ITS ADDRESS, as the document is: whoever may read a place may read its
// scratch and nobody else, whoever may write it may write its scratch, and the system is
// unchecked. The place here is a node the system creates holding out `read` to one person and
// `read-write` to another, and nothing to anybody else.
func TestScratchIsCheckedAtItsAddress(t *testing.T) {
	s := openStore(t)
	const reader, writer, nobody = "user:reader@example.com", "user:writer@example.com", "user:nobody@example.com"
	place := RefAt("probe", "iods", "y")
	if ok, _, err := As(s, SystemDefault).Write(Write{At: place.At(), Value: Obj{"name": "y"}.Payload(),
		Grants: []Grant{{Below: true, To: map[Level][]string{Read: {reader}, ReadWrite: {writer}}}}}); err != nil || !ok {
		t.Fatalf("creating the place with its grants: ok=%v err=%v", ok, err)
	}
	ref := RefAt("probe", "iods", "y", "out")
	face := func(who string) Scratch {
		t.Helper()
		sc, ok := ScratchOf(As(s, who))
		if !ok {
			t.Fatal("an attributed view has no scratch face")
		}
		return sc
	}
	if err := face(nobody).ScratchWrite(ref, Obj{"a": 1}.Payload()); err == nil {
		t.Error("somebody holding nothing at the place wrote its scratch")
	}
	if err := face(reader).ScratchWrite(ref, Obj{"a": 1}.Payload()); err == nil {
		t.Error("somebody holding read at the place wrote its scratch")
	}
	if err := face(writer).ScratchWrite(ref, Obj{"a": 1}.Payload()); err != nil {
		t.Fatalf("somebody holding read-write at the place could not write its scratch: %v", err)
	}
	if _, err := face(nobody).ScratchRead(ref); err == nil {
		t.Error("somebody holding nothing at the place read its scratch")
	}
	if n, err := face(reader).ScratchRead(ref); err != nil || n == nil {
		t.Errorf("somebody holding read at the place could not read its scratch: %v, %v", n, err)
	}
	if n, err := face(SystemDefault).ScratchRead(ref); err != nil || n == nil {
		t.Errorf("the system could not read scratch: %v, %v", n, err)
	}
}
