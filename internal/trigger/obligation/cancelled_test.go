package obligation

import (
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
)

// asked counts what a rule revision is asked it matched.
type asked struct {
	Rules
	n map[queue.Rev]int
}

func (a *asked) Matched(rev queue.Rev, commit int64) ([]entity.Ref, error) {
	a.n[rev]++
	return a.Rules.Matched(rev, commit)
}

// A revision cancelled is not asked what it matched at a commit made while it stood: that
// question is a read of everything the rule reads, and nothing is taken under it whatever the
// answer. The commit is taken whole all the same, so the cursor may pass it.
func TestACancelledRevisionIsNotAskedWhatItMatched(t *testing.T) {
	w := newWorld(t)
	gone := w.install(ana, "gone", "rule", modelShape())
	stays := w.install(ana, "stays", "rule", modelShape())
	commit := w.touch(entity.RefAt(chartersSubjects("gone"), "a"), true)
	kept := w.touch(entity.RefAt(chartersSubjects("stays"), "a"), true)
	if _, err := queue.Cancel(w.system, gone, ben); err != nil {
		t.Fatal(err)
	}
	e := w.engine()
	clock := time.Now()
	e.Now = func() time.Time { return clock }
	rules := &asked{Rules: e.Rules, n: map[queue.Rev]int{}}
	e.Rules = rules
	took, whole, err := e.take(commit)
	if err != nil || took || !whole {
		t.Fatalf("the commit the cancelled rule matched: took=%v whole=%v err=%v", took, whole, err)
	}
	if rules.n[gone] != 0 {
		t.Errorf("the cancelled revision was asked what it matched %d time(s)", rules.n[gone])
	}
	if rules.n[stays] != 1 {
		t.Errorf("the revision that stands was asked %d time(s) at a commit, and it is asked once", rules.n[stays])
	}
	if took, whole, err := e.take(kept); err != nil || !took || !whole {
		t.Fatalf("the commit the standing rule matched: took=%v whole=%v err=%v", took, whole, err)
	}
	if rules.n[gone] != 0 {
		t.Errorf("the cancelled revision was asked at a later commit, %d time(s)", rules.n[gone])
	}
}

// The marks are read once for the commits looked at within goneFor, not once for each: a
// revision cancelled meanwhile is asked what it matched until they are read again, and nothing
// is taken under it either way.
func TestTheCancelMarksAreNotReadForEveryCommit(t *testing.T) {
	w := newWorld(t)
	rev := w.install(ana, "gone", "rule", modelShape())
	first := w.touch(entity.RefAt(chartersSubjects("gone"), "a"), false)
	second := w.touch(entity.RefAt(chartersSubjects("gone"), "b"), true)
	third := w.touch(entity.RefAt(chartersSubjects("gone"), "c"), true)
	e := w.engine()
	clock := time.Now()
	e.Now = func() time.Time { return clock }
	rules := &asked{Rules: e.Rules, n: map[queue.Rev]int{}}
	e.Rules = rules
	if _, _, err := e.take(first); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.Cancel(w.system, rev, ben); err != nil {
		t.Fatal(err)
	}
	// Within goneFor of the read: the revision is asked, and nothing is taken under it.
	if took, whole, err := e.take(second); err != nil || took || !whole || rules.n[rev] != 2 {
		t.Fatalf("a commit looked at before the marks are read again: took=%v whole=%v asked=%d err=%v", took, whole, rules.n[rev], err)
	}
	clock = clock.Add(goneFor)
	if took, whole, err := e.take(third); err != nil || took || !whole || rules.n[rev] != 2 {
		t.Fatalf("a commit looked at once the marks are read again: took=%v whole=%v asked=%d err=%v", took, whole, rules.n[rev], err)
	}
}
