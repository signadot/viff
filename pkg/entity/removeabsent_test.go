package entity

import "testing"

// A removal of what does not stand writes nothing. It is a patch at the address, and a patch
// builds the path to its leaf before it applies it: unguarded, removing a field of a row that
// never stood left the row standing as an empty object. It is still no error and no refusal:
// nothing is what stands there.
func TestARemovalOfWhatDoesNotStandWritesNothing(t *testing.T) {
	s := openStore(t)
	for _, at := range []Path{
		RefAt("demo", "pr", "9").At(),          // a row that never stood
		RefAt("demo", "pr", "9", "title").At(), // a field of one
	} {
		ok, _, err := s.Write(Write{At: at})
		if err != nil {
			t.Fatalf("removing %s: %v", at, err)
		}
		if !ok {
			t.Errorf("removing %s, where nothing stands, was answered as a refusal", at)
		}
		if es := s.List(nil); len(es) != 0 {
			t.Fatalf("removing %s, where nothing stands, left %v standing", at, es)
		}
	}

	// An element of an array that does not stand is the store's own refusal, as it was: an
	// array must exist before an element of it is named. It builds nothing either.
	if ok, _, err := s.Write(Write{At: Path{Ref: RefAt("demo", "pr", "9"), Access: "votes[0]"}}); err == nil || ok {
		t.Errorf("removing an element of no array: committed=%v err=%v", ok, err)
	}
	if es := s.List(nil); len(es) != 0 {
		t.Fatalf("removing an element of no array left %v standing", es)
	}

	// The same of a row that stood and was removed: its fields are not there to remove.
	row := RefAt("demo", "pr", "1")
	if ok, _, err := s.Write(Write{At: row.At(), Value: Obj{"title": "a", "t": Obj{"u": 1}}.Payload()}); err != nil || !ok {
		t.Fatalf("writing the row: committed=%v err=%v", ok, err)
	}
	if ok, _, err := s.Write(Write{At: RefAt("demo", "pr", "1", "t", "u").At()}); err != nil || !ok {
		t.Fatalf("removing a field that stands: committed=%v err=%v", ok, err)
	}
	if ok, _, err := s.Write(Write{At: row.At()}); err != nil || !ok {
		t.Fatalf("removing a row that stands: committed=%v err=%v", ok, err)
	}
	if ok, _, err := s.Write(Write{At: RefAt("demo", "pr", "1", "title").At()}); err != nil || !ok {
		t.Fatalf("removing a field of the removed row: committed=%v err=%v", ok, err)
	}
	if _, stands, err := s.Get(row); err != nil || stands {
		t.Fatalf("the removed row stands again: stands=%v err=%v", stands, err)
	}

	// Spelled as a value, it is the same removal.
	if ok, _, err := s.Write(Write{At: RefAt("demo", "pr", "8").At(), Value: Removed()}); err != nil || !ok {
		t.Fatalf("Removed() where nothing stands: committed=%v err=%v", ok, err)
	}
	if _, stands, _ := s.Get(RefAt("demo", "pr", "8")); stands {
		t.Fatal("Removed() where nothing stood left the row standing")
	}
}

// Scratch is the same: a removal of what does not stand writes nothing, where it left the
// address standing as an empty object.
func TestAScratchRemovalOfWhatDoesNotStandWritesNothing(t *testing.T) {
	s := openStore(t)
	stands := func(ref Ref) bool {
		t.Helper()
		n, err := s.ScratchRead(ref)
		if err != nil {
			t.Fatalf("scratch read %s: %v", ref, err)
		}
		return n != nil
	}
	if err := s.ScratchWrite(RefAt("mirror", "iods", "github", "out"), nil); err != nil {
		t.Fatalf("removing a report that never stood: %v", err)
	}
	if stands(RefAt("mirror")) {
		t.Fatal("removing a report that never stood left its address standing in scratch")
	}

	report := RefAt("mirror", "iods", "git", "out")
	if err := s.ScratchWrite(report, Obj{"passed": "now", "did": Obj{"n": 1}}.Payload()); err != nil {
		t.Fatalf("writing a report: %v", err)
	}
	if err := s.ScratchWrite(report, nil); err != nil || stands(report) {
		t.Fatalf("removing a report that stands: err=%v stands=%v", err, stands(report))
	}
	if err := s.ScratchWrite(RefAt("mirror", "iods", "git", "out", "did", "n"), nil); err != nil {
		t.Fatalf("removing a field of the removed report: %v", err)
	}
	if stands(report) {
		t.Fatal("removing a field of a removed report wrote the report back")
	}
}
