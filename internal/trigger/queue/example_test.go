package queue

import (
	"context"
	"slices"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
)

// exampleWorld is where the worked example of the queue's design starts: charter `sdlc`, `review@4`
// standing, `processed` 6. Ben's requests fail their check.
func exampleWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.refuse[ben] = "reads a package that is not installed"
	for n := int64(1); n <= 6; n++ {
		by := ben
		if n == 4 {
			by = ana
		}
		w.add(by, apply("sdlc", map[string]string{"review": "as request 4 wrote it"}))
		w.step(n)
	}
	w.wantRules("sdlc", map[string]int64{"review": 4})
	return w
}

// taken stands in for the engine's take: a firing obligation record under the one revision
// that stood at the commit matched, in a write conditional on that revision not being
// cancelled. It answers the revision, and whether the record landed.
func (w *world) taken(name string, matched int64) (Rev, bool) {
	w.t.Helper()
	snap, err := w.system.AsOf(matched, Slices()...)
	if err != nil {
		w.t.Fatal(err)
	}
	stood, err := Standing(snap)
	if err != nil || len(stood) != 1 {
		w.t.Fatalf("at commit %d %v stood (%v), want one revision", matched, stood, err)
	}
	ok, _, err := w.system.Write(entity.Write{At: entity.RefAt("records", name).At(), Value: entity.Obj{"revision": stood[0].String()}.Payload(),
		When: []entity.Require{stood[0].NotCancelled()}})
	if err != nil {
		w.t.Fatal(err)
	}
	return stood[0], ok
}

// Section 11, as written: the ten steps, and the rows of "what else can happen" that are this
// package's. The firing obligation records are a stand-in (taken); the engine's hold, steps 6
// to 8, is the reconciler's and is not here.
func TestTheWorkedExample(t *testing.T) {
	w := exampleWorld(t)
	review := func(n int64) Rev { return Rev{At: "sdlc", Rule: "review", N: n} }
	carried := func(names ...string) func() (bool, error) {
		return func() (bool, error) {
			for _, name := range names {
				if _, ok, err := w.system.Get(entity.RefAt("records", name)); err != nil || ok {
					return ok, err
				}
			}
			return false, nil
		}
	}

	// 1. review@4 fires about pr.7. The take lands: review@4 stood at the commit matched.
	if rev, ok := w.taken("A", w.touch("7")); !ok || rev != review(4) {
		t.Fatalf("step 1: A taken under %s, landed=%v; want review@4", rev, ok)
	}
	// 2 and 3. Ana's request is recorded, then Ben's. Nothing else changes.
	if n := w.add(ana, apply("sdlc", map[string]string{"review": "edited"})); n != 7 {
		t.Fatalf("step 2: request %d, want 7", n)
	}
	if n := w.add(ben, apply("sdlc", map[string]string{"audit": "reads a package"})); n != 8 {
		t.Fatalf("step 3: request %d, want 8", n)
	}
	w.wantRules("sdlc", map[string]int64{"review": 4})
	// Between 2 and 4, somebody runs `viff c` on sdlc: revision 4, and pending 7 and 8.
	rep, err := w.q.Report("sdlc")
	if err != nil || rep.Revision != 4 || !slices.Equal(rep.Pending, []Pending{{7, Apply, "sdlc", ana}, {8, Apply, "sdlc", ben}}) {
		t.Fatalf("between 2 and 4 the report says %+v (%v)", rep, err)
	}
	// Between 2 and 4, a commit at which review@4 matches about pr.9. Its take comes later.
	nine := w.touch("9")
	// Between 2 and 4, the engine crashes: the next reads `processed`, 6, and goes on.
	w.q = w.processor()
	if n := w.processed(); n != 6 {
		t.Fatalf("processed = %d before step 4, want 6", n)
	}

	// 4. The processor checks 7 against the heads; it passes. One commit.
	before := w.rev()
	if a := w.step(7); a.Outcome != Applied || w.rev()-before != 1 {
		t.Fatalf("step 4: %+v in %d commits", a, w.rev()-before)
	}
	if h := w.head("sdlc"); h.Rules["review"] != 7 || h.Revision != 7 || w.processed() != 7 {
		t.Fatalf("step 4: head %+v, processed %d", h, w.processed())
	}
	// pr.9's take lands after step 4, and is under review@4, which stood at the commit matched.
	if rev, ok := w.taken("pr9", nine); !ok || rev != review(4) {
		t.Fatalf("pr.9, matched before step 4 and taken after: under %s, landed=%v; want review@4", rev, ok)
	}

	// 5. The processor checks 8 against the heads as 7 left them; it fails. One commit.
	if a := w.step(8); a.Outcome != Rejected || a.Why != "reads a package that is not installed" {
		t.Fatalf("step 5: %+v", a)
	}
	if got := w.saw[8].Heads["sdlc"].Rules["review"]; got != 7 {
		t.Fatalf("step 5: request 8 was checked against review@%d, want 7", got)
	}
	h := w.head("sdlc")
	if h.Rules["review"] != 7 || h.Revision != 7 || h.LastError != "reads a package that is not installed" || h.LastErrorRevision != 8 || w.processed() != 8 {
		t.Fatalf("step 5: head %+v, processed %d", h, w.processed())
	}
	// Ana's tool, waiting on 7, answers installed; Ben's, waiting on 8, the error.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if a, err := Wait(ctx, w.system, 7, time.Millisecond); err != nil || a.Outcome != Applied {
		t.Fatalf("ana's tool: %+v %v", a, err)
	}
	if a, err := Wait(ctx, w.system, 8, time.Millisecond); err != nil || a.Outcome != Rejected {
		t.Fatalf("ben's tool: %+v %v", a, err)
	}

	// 6. pr.7 changes: what stands at that commit, and would fire, is review@7.
	if got := w.stoodAt(w.touch("7")); !slices.Equal(got, []string{"sdlc.review@7"}) {
		t.Fatalf("step 6: %v stood", got)
	}
	// 7. A's task ends, and A moves to review@4's onDone as @4 wrote it: retired, and read.
	if content, owner, ok, err := Content(w.system, review(4)); err != nil || !ok || owner != ana || !entity.Equal(content, says("as request 4 wrote it")) {
		t.Fatalf("step 7: review@4 reads %v by %q (%v, %v)", entity.ToObj(content), owner, ok, err)
	}
	// 8. pr.7 changes. review@7 fires; its take lands.
	if rev, ok := w.taken("B", w.touch("7")); !ok || rev != review(7) {
		t.Fatalf("step 8: B taken under %s, landed=%v; want review@7", rev, ok)
	}
	// 9. The operator cancels review@4: one mark, at once, not in the queue.
	if done, err := Done(w.system, review(4), w.rev(), carried("A", "pr9")); err != nil || done {
		t.Fatalf("before step 9, review@4 done = %v, %v: A carries it", done, err)
	}
	before = w.rev()
	if landed, err := Cancel(w.system, review(4), "user:operator@example.com"); err != nil || !landed || w.rev()-before != 1 {
		t.Fatalf("step 9: landed=%v err=%v in %d commits", landed, err, w.rev()-before)
	}
	if h := w.head("sdlc"); h.Rules["review"] != 7 || w.processed() != 8 {
		t.Fatalf("step 9 changed the head or the queue: %+v, processed %d", h, w.processed())
	}
	// 10. A's task ends cancelled, and A is removed. review@4 is done; review@7 stands.
	for _, name := range []string{"A", "pr9"} {
		if _, _, err := w.system.Write(entity.Write{At: entity.RefAt("records", name).At()}); err != nil {
			t.Fatal(err)
		}
	}
	if done, err := Done(w.system, review(4), w.rev(), carried("A", "pr9")); err != nil || !done {
		t.Fatalf("step 10: review@4 done = %v, %v", done, err)
	}
	if got := w.standing(); !slices.Equal(got, []string{"sdlc.review@7"}) {
		t.Fatalf("at the end %v stand, want review@7", got)
	}
}

// "Before 4, the operator cancels review@4 while it still stands": it stops firing at once,
// the head still names it until step 4, and Ana's request applies review@7 as before.
func TestTheWorkedExampleWithACancelBeforeTheApply(t *testing.T) {
	w := exampleWorld(t)
	r4 := Rev{At: "sdlc", Rule: "review", N: 4}
	matched := w.touch("9") // review@4 matches about pr.9, and is not yet taken
	w.add(ana, apply("sdlc", map[string]string{"review": "edited"}))
	if landed, err := Cancel(w.system, r4, "user:operator@example.com"); err != nil || !landed {
		t.Fatal(landed, err)
	}
	if got := w.standing(); len(got) != 0 {
		t.Fatalf("after the cancel %v stand, want nothing", got)
	}
	// The take of the commit matched before the cancel does not land.
	if rev, ok := w.taken("pr9", matched); ok || rev != r4 {
		t.Fatalf("a take under review@4 after its cancel: under %s, landed=%v; want it not to land", rev, ok)
	}
	w.wantRules("sdlc", map[string]int64{"review": 4})
	if a := w.step(7); a.Outcome != Applied {
		t.Fatalf("request 7: %+v", a)
	}
	w.wantRules("sdlc", map[string]int64{"review": 7})
	if got := w.standing(); !slices.Equal(got, []string{"sdlc.review@7"}) {
		t.Fatalf("at the end %v stand, want review@7", got)
	}
}
