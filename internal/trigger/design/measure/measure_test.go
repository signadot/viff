// Package measure holds stage 0's measurements of the store (PLAN.md): how many commits a
// second it takes, by the kind of condition a commit carries and by how much else stands.
// The results are in OBLIGATION-RECORD.md, section 12.
package measure

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

func rate(t *testing.T, name string, n int, f func(i int)) {
	t.Helper()
	start := time.Now()
	for i := 0; i < n; i++ {
		f(i)
	}
	d := time.Since(start)
	t.Logf("%-58s %5d commits in %8s: %7.0f/s", name, n, d.Round(time.Millisecond), float64(n)/d.Seconds())
}

func must(t *testing.T, s entity.Store, w entity.Write) {
	t.Helper()
	ok, _, err := s.Write(w)
	if err != nil || !ok {
		t.Fatalf("write %s: committed=%v err=%v", w.At, ok, err)
	}
}

// noMark matches a subject that does not carry the mark f1 in the named field of rule r.
func noMark(field string) entity.Payload {
	return entity.Obj{"@sys": entity.Obj{"charter": entity.Obj{"r": entity.Obj{field: "f1"}}}}.Payload().WithTag("!not")
}

func TestCommitRates(t *testing.T) {
	if testing.Short() {
		t.Skip("a measurement")
	}
	s := entitytest.Store(t)
	susp := entity.ViffRef("trigger", "suspension")
	// Twenty suspensions standing, as records under one place.
	for i := 0; i < 20; i++ {
		must(t, s, entity.Write{At: entity.ViffRef("trigger", "suspension", fmt.Sprint("s", i)).At(),
			Value: entity.Obj{"rule": "r", "why": "measured"}.Payload()})
	}
	place, ok, err := s.Get(susp)
	if err != nil {
		t.Fatal(err)
	}
	var exact entity.Require
	if ok {
		exact = entity.Require{At: susp.At(), Pattern: entity.Exactly(place.Payload)}
	} else {
		t.Logf("the suspensions place does not read as one value here; measured without it")
	}
	sub := func(i int) entity.Ref { return entity.RefAt("demo", "pr", fmt.Sprint(i)) }
	const n = 300
	rate(t, "create, no condition", n, func(i int) {
		must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "open", "n": i}.Payload()})
	})
	rate(t, "patch, no condition", n, func(i int) {
		must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "a"}.Payload()})
	})
	rate(t, "patch, if a field of it is absent (a mark)", n, func(i int) {
		must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "b", "@sys": entity.Obj{"charter": entity.Obj{"r": entity.Obj{"made": "f1"}}}}.Payload(),
			When: []entity.Require{{Pattern: noMark("made")}}})
	})
	rate(t, "patch, if the entity is unchanged since read", n, func(i int) {
		cur, _, _ := s.Get(sub(i))
		must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "c"}.Payload(),
			When: []entity.Require{{Pattern: entity.Unchanged(cur.Payload)}}})
	})
	if ok {
		rate(t, "patch, if the mark is absent and 20 suspensions as read", n, func(i int) {
			must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "d", "@sys": entity.Obj{"charter": entity.Obj{"r": entity.Obj{"made2": "f1"}}}}.Payload(),
				When: []entity.Require{{Pattern: noMark("made2")}, exact}})
		})
	}
	rec := func(i int) entity.Ref { return entity.ViffRef("trigger", "firing", fmt.Sprint("r-", i)) }
	rate(t, "create a record, if absent", n, func(i int) {
		must(t, s, entity.Write{At: rec(i).At(), Value: entity.Obj{"at": "gate", "holding": true}.Payload(),
			When: []entity.Require{entity.Created()}})
	})
	if ok {
		rate(t, "move a record, if as read and 20 suspensions as read", n, func(i int) {
			must(t, s, entity.Write{At: rec(i).At(), Value: entity.Obj{"at": "review", "pending": true}.Payload(),
				When: []entity.Require{{Pattern: entity.Obj{"at": "gate"}.Payload()}, exact}})
		})
	}
}

// The same conditional commits with many entities already standing beside the ones written:
// a comment in pkg/io measured conditional writes at 3–24 a second and falling as the document
// grew, and a firing's commits are conditional.
func TestCommitRatesAsTheStoreGrows(t *testing.T) {
	if testing.Short() {
		t.Skip("a measurement")
	}
	s := entitytest.Store(t)
	body := strings.Repeat("x", 1000)
	for i := 0; i < 20; i++ {
		must(t, s, entity.Write{At: entity.ViffRef("trigger", "suspension", fmt.Sprint("s", i)).At(),
			Value: entity.Obj{"rule": "r", "why": "measured"}.Payload()})
	}
	susp := entity.ViffRef("trigger", "suspension")
	standing := 0
	for _, upto := range []int{0, 1000, 5000} {
		for ; standing < upto; standing++ {
			must(t, s, entity.Write{At: entity.RefAt("demo", "pr", fmt.Sprint("standing-", standing)).At(),
				Value: entity.Obj{"stage": "open", "body": body}.Payload()})
			must(t, s, entity.Write{At: entity.ViffRef("trigger", "firing", fmt.Sprint("standing-", standing)).At(),
				Value: entity.Obj{"at": "gate", "holding": true}.Payload()})
		}
		place, ok, err := s.Get(susp)
		if err != nil || !ok {
			t.Fatalf("the suspensions place: %v %v", ok, err)
		}
		exact := entity.Require{At: susp.At(), Pattern: entity.Exactly(place.Payload)}
		const n = 200
		sub := func(i int) entity.Ref { return entity.RefAt("demo", "pr", fmt.Sprint("at", upto, "-", i)) }
		rec := func(i int) entity.Ref { return entity.ViffRef("trigger", "firing", fmt.Sprint("at", upto, "-", i)) }
		for i := 0; i < n; i++ {
			must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "open", "body": body}.Payload()})
		}
		pre := fmt.Sprintf("%5d standing: ", upto)
		rate(t, pre+"take: create a record, if absent", n, func(i int) {
			must(t, s, entity.Write{At: rec(i).At(), Value: entity.Obj{"at": "gate", "holding": true}.Payload(),
				When: []entity.Require{entity.Created()}})
		})
		rate(t, pre+"move: record as read, suspensions as read", n, func(i int) {
			must(t, s, entity.Write{At: rec(i).At(), Value: entity.Obj{"at": "review", "pending": true}.Payload(),
				When: []entity.Require{{Pattern: entity.Obj{"at": "gate"}.Payload()}, exact}})
		})
		rate(t, pre+"write: no mark, record owing, suspensions", n, func(i int) {
			must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "d", "@sys": entity.Obj{"charter": entity.Obj{"r": entity.Obj{"made": "f1"}}}}.Payload(),
				When: []entity.Require{{Pattern: noMark("made")},
					{At: rec(i).At(), Pattern: entity.Obj{"at": "review", "pending": true}.Payload()}, exact}})
		})
		rate(t, pre+"patch, no condition", n, func(i int) {
			must(t, s, entity.Write{At: sub(i).At(), Value: entity.Obj{"stage": "e"}.Payload()})
		})
	}
}
