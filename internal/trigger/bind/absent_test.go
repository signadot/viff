package bind

import (
	"errors"
	"testing"

	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/entity"
)

// A RULE WHOSE CONDITION READS A PLACE WHERE NOTHING STANDS NAMES NOBODY, at each commit where
// that is so, and is told once for each; the commit is not an error, which would be asked about
// again for ever and hold every commit after it. Once the place stands, the rule names its
// subject; and a subject it named no longer matches when the place has gone again.
func TestAConditionReadingAnAbsentPlaceNamesNobody(t *testing.T) {
	w := newCharterWorld(t)
	type told struct {
		rev    queue.Rev
		commit int64
	}
	var unread []told
	r := &Rules{System: w.system, Unread: func(rev queue.Rev, commit int64, err error) {
		if !errors.Is(err, refs.ErrAbsent) {
			t.Errorf("told of %v, want an absent place", err)
		}
		unread = append(unread, told{rev, commit})
	}}
	_, stood := w.apply(map[string]string{"same": `condition:
  subject:
    path: "demo.pr.*"
    value: {sha: !get-path {at: "demo.head", path: sha}}
action:
  patch: {seen: true}
`})
	rev := queue.Rev{At: "demo", Rule: "same", N: 1}
	pr := entity.RefAt("demo", "pr", "1")

	// Standing, with a subject written and nothing at demo.head.
	if got, err := r.Matched(rev, stood); err != nil || len(got) != 0 {
		t.Fatalf("at the commit that made it stand: %q, %v; want nobody and no error", names(got), err)
	}
	c1 := w.write(ana, "demo.pr.1", "{sha: abc}")
	if got, err := r.Matched(rev, c1); err != nil || len(got) != 0 {
		t.Fatalf("with nothing at demo.head: %q, %v; want nobody and no error", names(got), err)
	}
	if want := []told{{rev, stood}, {rev, c1}}; len(unread) != 2 || unread[0] != want[0] || unread[1] != want[1] {
		t.Fatalf("told of %v, want %v", unread, want)
	}
	if ok, err := r.Matches(rev, pr); err != nil || ok {
		t.Errorf("the subject matches %v (%v) with nothing at demo.head, want no match and no error", ok, err)
	}

	// The place stands, saying the same: the rule names the subject, and nothing more is told.
	c2 := w.write(ana, "demo.head", "{sha: abc}")
	if got, err := r.Matched(rev, c2); err != nil || names(got) != "demo.pr.1" {
		t.Fatalf("with demo.head standing: %q, %v; want demo.pr.1", names(got), err)
	}
	if ok, err := r.Matches(rev, pr); err != nil || !ok {
		t.Errorf("the subject matches %v (%v) with demo.head standing, want a match", ok, err)
	}
	if len(unread) != 2 {
		t.Errorf("told %d times, want the two commits where nothing stood", len(unread))
	}

	// Gone again: no match, and no error.
	if _, _, err := entity.As(w.system, ana).Write(entity.Write{At: entity.RefAt("demo", "head").At()}); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.Matches(rev, pr); err != nil || ok {
		t.Errorf("the subject matches %v (%v) once demo.head has gone, want no match and no error", ok, err)
	}
}

// A NODE THAT STANDS WITHOUT THE PATH THE CONDITION READS is the same: nobody is named at that
// commit, the rule is told, and the commit is no error. Read as an error it was asked about
// again for ever, and no commit after it was looked at.
func TestAConditionReadingAPathItsNodeDoesNotHoldNamesNobody(t *testing.T) {
	w := newCharterWorld(t)
	told := 0
	r := &Rules{System: w.system, Unread: func(_ queue.Rev, _ int64, err error) {
		if !errors.Is(err, refs.ErrAbsent) {
			t.Errorf("told of %v, want an absent place", err)
		}
		told++
	}}
	w.write(ana, "demo.head", "{branch: main}") // it stands, and says no sha
	w.apply(map[string]string{"same": `condition:
  subject:
    path: "demo.pr.*"
    value: {sha: !get-path {at: "demo.head", path: sha}}
action:
  patch: {seen: true}
`})
	rev := queue.Rev{At: "demo", Rule: "same", N: 1}
	pr := entity.RefAt("demo", "pr", "1")
	c1 := w.write(ana, "demo.pr.1", "{sha: abc}")
	if got, err := r.Matched(rev, c1); err != nil || len(got) != 0 {
		t.Fatalf("with demo.head saying no sha: %q, %v; want nobody and no error", names(got), err)
	}
	if told != 1 {
		t.Errorf("told %d times, want once", told)
	}
	if ok, err := r.Matches(rev, pr); err != nil || ok {
		t.Errorf("the subject matches %v (%v), want no match and no error", ok, err)
	}
	c2 := w.write(ana, "demo.head", "{branch: main, sha: abc}")
	if got, err := r.Matched(rev, c2); err != nil || names(got) != "demo.pr.1" {
		t.Fatalf("once demo.head says the sha: %q, %v; want demo.pr.1", names(got), err)
	}
}

// A COMMIT THAT WROTE ONLY BOOKKEEPING WAKES NO RULE, answered from the commit itself: a
// firing's mark, any rule's, and the rule's own trouble. A change beside the bookkeeping in the
// same commit wakes it, and so does another rule's trouble, which is a change like any other.
func TestACommitOfBookkeepingAloneNamesNobody(t *testing.T) {
	w := newCharterWorld(t)
	r := &Rules{System: w.system}
	w.apply(map[string]string{"watch": `condition:
  subject:
    path: "demo.pr.*"
    value: {stage: new}
action:
  patch: {seen: true}
`})
	rev := queue.Rev{At: "demo", Rule: "watch", N: 1}
	c := w.write(ana, "demo.pr.1", "{stage: new}")
	if got, err := r.Matched(rev, c); err != nil || names(got) != "demo.pr.1" {
		t.Fatalf("the subject written: %q, %v; want demo.pr.1", names(got), err)
	}
	for _, s := range []struct {
		what, merged, want string
	}{
		{"another rule's mark", `{"@sys": {charter: {"demo.other": {made: {"1.5": {".": {}}}}}}}`, ""},
		{"a mark and a field beside it", `{"@sys": {charter: {"demo.other": {made: {"1.6": {".": {}}}}}}, n: 2}`, "demo.pr.1"},
		{"a mark and the other rule's trouble", `{"@sys": {charter: {"demo.other": {made: {"1.7": {".": {}}}, trouble: {why: broke}}}}}`, "demo.pr.1"},
		{"the rule's own trouble", `{"@sys": {charter: {"demo.watch": {trouble: {why: broke}}}}}`, ""},
		{"a mark removed", `{"@sys": {charter: {"demo.other": {made: {"1.5": !delete null}}}}}`, ""},
	} {
		_, c, err := w.system.Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(), Value: node(t, s.merged)})
		if err != nil {
			t.Fatalf("%s: %v", s.what, err)
		}
		if got, err := r.Matched(rev, c); err != nil || names(got) != s.want {
			t.Errorf("%s: names %q, %v; want %q", s.what, names(got), err, s.want)
		}
	}
}

// unanswering is a store whose reads of a past state do not happen.
type unanswering struct{ entity.Store }

func (unanswering) AsOf(int64, ...[]string) (entity.Snapshot, error) {
	return nil, errors.New("the store did not answer")
}

// A store that does not answer is not an absent place: the commit is an error, to be asked
// about again, and nobody is told the rule's condition read nothing.
func TestAStoreThatDoesNotAnswerIsNotAnAbsentPlace(t *testing.T) {
	w := newCharterWorld(t)
	told := 0
	r := &Rules{System: w.system, Unread: func(queue.Rev, int64, error) { told++ },
		As: func(principal string) entity.Store { return unanswering{entity.As(w.system, principal)} }}
	_, stood := w.apply(map[string]string{"same": `condition:
  subject: {path: "demo.pr.*", value: {sha: abc}}
action:
  patch: {seen: true}
`})
	if got, err := r.Matched(queue.Rev{At: "demo", Rule: "same", N: 1}, stood); err == nil || told != 0 {
		t.Errorf("with a store that does not answer: %q, err %v, told %d times; want an error and nobody told", names(got), err, told)
	}
}

// What a condition reads of another entity changes, and a subject is selected before and after:
// the subject is named, since what it is asked changed and its firing may copy what was read.
// A proposal behind main is behind it again when main moves again.
func TestAChangeToWhatAConditionReadsNamesEverySubjectSelected(t *testing.T) {
	w := newCharterWorld(t)
	r := &Rules{System: w.system}
	w.write(ana, "demo.head", "{sha: aaa}")
	w.write(ana, "demo.pr.1", "{sha: zzz}")
	w.write(ana, "demo.pr.2", "{sha: bbb}")
	n, _ := w.apply(map[string]string{"behind": `condition:
  subject:
    path: "demo.pr.*"
    value: !not {sha: !get-path {at: "demo.head", path: sha}}
action:
  patch: {seen: true}
`})
	rev := queue.Rev{At: "demo", Rule: "behind", N: n}
	// main moves: one proposal is behind it still, and the other no longer is.
	c := w.write(ana, "demo.head", "{sha: bbb}")
	if got, err := r.Matched(rev, c); err != nil || names(got) != "demo.pr.1" {
		t.Fatalf("when what the condition reads changed: %q, %v; want demo.pr.1", names(got), err)
	}
	// A commit to something of demo.head's that the condition does not read names nobody.
	c = w.write(ana, "demo.head", "{sha: bbb, note: x}")
	if got, err := r.Matched(rev, c); err != nil || names(got) != "" {
		t.Fatalf("when what the condition reads is the same: %q, %v; want nobody", names(got), err)
	}
}

// unattributed is a store that cannot say what its principal may read.
type unattributed struct{ entity.Store }

// Whether a rule's owner may read what a commit changed, not answered: that is an error, and
// the commit is asked about again. Read as "may not", the rule is not matched there and the
// engine's cursor passes the commit.
func TestAReadCheckThatIsNotAnsweredIsNotAnAnswerOfNo(t *testing.T) {
	w := newCharterWorld(t)
	n, _ := w.apply(map[string]string{"seen": `condition:
  subject:
    path: "demo.pr.*"
action:
  patch: {seen: true}
`})
	rev := queue.Rev{At: "demo", Rule: "seen", N: n}
	c := w.write(ana, "demo.pr.1", "{sha: abc}")
	down := &Rules{System: w.system, As: func(principal string) entity.Store {
		return unattributed{entity.As(w.system, principal)}
	}}
	if got, err := down.Matched(rev, c); err == nil {
		t.Fatalf("with the check unanswered: %q and no error", names(got))
	}
	up := &Rules{System: w.system}
	if got, err := up.Matched(rev, c); err != nil || names(got) != "demo.pr.1" {
		t.Fatalf("asked again: %q, %v; want demo.pr.1", names(got), err)
	}
}
