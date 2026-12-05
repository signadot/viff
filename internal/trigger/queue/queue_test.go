package queue

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// Every test here is against the real store, and says beforehand what the answer is.
// docs/platform/engine.md is the design; "What the queue promises" is the promises, by number.

const (
	ana = "user:ana@example.com"
	ben = "user:ben@example.com"
)

// world is a store with the queue's places, and a processor whose check says what refuse
// says: a reason by who asked, by request number, or none.
type world struct {
	t      *testing.T
	system entity.Store
	q      *Queue
	refuse map[any]string
	mu     sync.Mutex
	saw    map[int64]Checking // what the check was given, by request
	// What the engine says of itself: it has looked up to the head unless unlooked, and could
	// step this many firings. now is the processor's clock.
	steppable int
	// ofN, where set, is the firings the engine could step by the request that made their
	// revisions stand; where nil, every one of steppable is the last apply's.
	ofN      map[int64]int
	unlooked bool
	now      time.Time
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, system: entity.As(entitytest.OpenStore(t), entity.SystemDefault), refuse: map[any]string{}, saw: map[int64]Checking{}}
	// Twice, as at a restart: the second changes nothing.
	for i := 0; i < 2; i++ {
		if err := Init(w.system); err != nil {
			t.Fatal(err)
		}
	}
	w.q = w.processor()
	return w
}

func (w *world) processor() *Queue {
	return &Queue{System: w.system,
		Check: func(c Checking) error {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.saw[c.N] = c
			for _, k := range []any{c.N, c.By} {
				if why := w.refuse[k]; why != "" {
					return errors.New(why)
				}
			}
			return nil
		},
		Pace: func() Pace {
			if w.unlooked {
				return Pace{Steppable: w.steppable, Of: w.of}
			}
			return Pace{Looked: w.system.(interface{ Rev() int64 }).Rev(), Steppable: w.steppable, Of: w.of}
		},
		Now: func() time.Time { return w.now },
	}
}

func says(s string) entity.Payload { return entity.Obj{"action": s}.Payload() }

// charter is rules by name, each saying one thing.
func charter(rules map[string]string) Charter {
	c := Charter{Rules: map[string]entity.Payload{}}
	for name, s := range rules {
		c.Rules[name] = says(s)
	}
	return c
}

func apply(at string, rules map[string]string) Request {
	return Request{Kind: Apply, At: at, Charters: map[string]Charter{at: charter(rules)}}
}

func (w *world) add(by string, req Request) int64 {
	w.t.Helper()
	n, err := Add(w.system, by, req)
	if err != nil {
		w.t.Fatalf("adding %+v: %v", req, err)
	}
	return n
}

// step processes the next request, which must be n, and answers what it was.
func (w *world) step(n int64) Answer {
	w.t.Helper()
	got, did, waiting, err := w.q.Step()
	if err != nil || !did || got != n {
		w.t.Fatalf("processing request %d: n=%d did=%v waiting=%q err=%v", n, got, did, waiting, err)
	}
	return w.answer(n)
}

func (w *world) answer(n int64) Answer {
	w.t.Helper()
	a, ok, err := Answered(w.system, n)
	if err != nil || !ok {
		w.t.Fatalf("request %d has no answer: %v", n, err)
	}
	return a
}

// applied adds a request and processes it, and it must be applied.
func (w *world) applied(by string, req Request) int64 {
	w.t.Helper()
	n := w.add(by, req)
	if a := w.step(n); a.Outcome != Applied {
		w.t.Fatalf("request %d: %+v, want it applied", n, a)
	}
	return n
}

func (w *world) head(at string) Head {
	w.t.Helper()
	hs, err := Heads(w.system)
	if err != nil {
		w.t.Fatal(err)
	}
	return hs[at]
}

func (w *world) wantRules(at string, want map[string]int64) {
	w.t.Helper()
	if got := w.head(at).Rules; !maps.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
		w.t.Fatalf("the head at %q names %v, want %v", at, got, want)
	}
}

func (w *world) standing() []string {
	w.t.Helper()
	revs, err := Standing(w.system)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, r := range revs {
		out = append(out, r.String())
	}
	return out
}

func (w *world) processed() int64 {
	w.t.Helper()
	n, err := Processed(w.system)
	if err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *world) rev() int64 { return w.system.(interface{ Rev() int64 }).Rev() }

// touch is a commit by the world: a subject changes.
func (w *world) touch(subject string) int64 {
	w.t.Helper()
	_, rev, err := w.system.Write(entity.Write{At: entity.RefAt("demo", "pr", subject).At(), Value: entity.Obj{"at": w.rev()}.Payload()})
	if err != nil {
		w.t.Fatal(err)
	}
	return rev
}

func (w *world) stoodAt(commit int64) []string {
	w.t.Helper()
	snap, err := w.system.AsOf(commit, Slices()...)
	if err != nil {
		w.t.Fatal(err)
	}
	revs, err := Standing(snap)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, r := range revs {
		out = append(out, r.String())
	}
	return out
}

func no() (bool, error)  { return false, nil }
func yes() (bool, error) { return true, nil }

// Adding: the caller's one commit. Requests are numbered in the order they land, each number
// used once, whoever adds and however many at once.
func TestRequestsAreNumberedInTheOrderTheyLand(t *testing.T) {
	w := newWorld(t)
	for want := int64(1); want <= 3; want++ {
		if n := w.add(ana, apply("sdlc", map[string]string{"review": fmt.Sprint(want)})); n != want {
			t.Fatalf("request = %d, want %d", n, want)
		}
	}
	var mu sync.Mutex
	var got []int64
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				n, err := Add(w.system, ben, Request{Kind: Uninstall, At: fmt.Sprintf("a%d", i)})
				mu.Lock()
				if err != nil {
					t.Errorf("adding at once: %v", err)
				}
				got = append(got, n)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	slices.Sort(got)
	for i, n := range got {
		if n != int64(4+i) {
			t.Fatalf("24 requests added at once got the numbers %v, want 4 to 27, each once", got)
		}
	}
	// Nothing was processed by adding.
	if n := w.processed(); n != 0 {
		t.Fatalf("processed = %d after adding, want 0", n)
	}
	for name, c := range map[string]struct {
		by  string
		req Request
	}{
		"nobody asking":                 {"", apply("sdlc", nil)},
		"no kind":                       {ana, Request{At: "sdlc"}},
		"a charter outside its address": {ana, Request{Kind: Apply, At: "sdlc", Charters: map[string]Charter{"other": {}}}},
		"a remove of nothing":           {ana, Request{Kind: Remove, At: "sdlc"}},
		"a remove of two things":        {ana, Request{Kind: Remove, At: "sdlc", Rule: "a", Level: "b"}},
	} {
		if n, err := Add(w.system, c.by, c.req); err == nil {
			t.Errorf("%s: added as request %d, want it refused", name, n)
		}
	}
	if _, _, ok, _ := request(w.system, 28); ok {
		t.Error("a refused request left a record")
	}
}

// Promise 4, content never changes: a request's record is sealed for whoever asked. They read
// it; nobody but the system changes or removes it; and a rule revision's content and owner are
// what the request carried, before it is processed and after.
func TestARequestIsSealedForWhoeverAsked(t *testing.T) {
	w := newWorld(t)
	n := w.add(ana, apply("sdlc", map[string]string{"review": "one"}))
	rev := Rev{At: "sdlc", Rule: "review", N: n}
	check := func(when string) {
		t.Helper()
		content, owner, ok, err := Content(w.system, rev)
		if err != nil || !ok || owner != ana || !entity.Equal(content, says("one")) {
			t.Fatalf("%s: %s is %v by %q (%v, %v); want what ana's request carried", when, rev, entity.ToObj(content), owner, ok, err)
		}
		if who, err := entity.ActsAs(w.system, rev.Ref()); err != nil || who != ana {
			t.Fatalf("%s: %s acts as %q, %v; want ana", when, rev, who, err)
		}
	}
	check("queued")
	asAna, asBen := entity.As(w.system, ana), entity.As(w.system, ben)
	if _, ok, err := asAna.Get(requestRef(n)); err != nil || !ok {
		t.Errorf("ana reading her request: %v %v", ok, err)
	}
	if _, ok, err := asBen.Get(requestRef(n)); err == nil && ok {
		t.Error("ben read ana's request")
	}
	for who, s := range map[string]entity.Store{"ana": asAna, "ben": asBen} {
		for what, wr := range map[string]entity.Write{
			"changing a rule": {At: rev.Ref().At(), Value: says("two")},
			"adding a rule":   {At: requestRef(n).At("charters", "sdlc", "rules", "extra"), Value: says("x")},
			"answering it":    {At: requestRef(n).At(), Value: entity.Obj{"answer": entity.Obj{"outcome": "applied"}}.Payload()},
			"removing it":     {At: requestRef(n).At()},
		} {
			if ok, _, err := s.Write(wr); !errors.Is(err, entity.ErrForbidden) || ok {
				t.Errorf("%s %s: committed=%v err=%v, want it refused", who, what, ok, err)
			}
		}
	}
	if _, ok, _ := Answered(w.system, n); ok {
		t.Fatal("the request has an answer nobody but the processor could have written")
	}
	w.step(n)
	check("applied")
	if _, _, ok, _ := Content(w.system, Rev{At: "sdlc", Rule: "nosuch", N: n}); ok {
		t.Error("a rule the request did not carry has content")
	}
}

// Promises 1, 2 and 9: requests are processed in order, each answered exactly once, and each
// is checked against the heads as the requests before it left them.
func TestRequestsAreProcessedInOrderEachOnce(t *testing.T) {
	w := newWorld(t)
	one := w.add(ana, apply("sdlc", map[string]string{"review": "one"}))
	two := w.add(ben, apply("sdlc", map[string]string{"deploy": "x"}))
	three := w.add(ana, apply("sdlc", map[string]string{"review": "three"}))
	w.refuse[ben] = "reads a package that is not installed"

	if a := w.step(one); a != (Answer{Outcome: Applied}) {
		t.Fatalf("request 1: %+v", a)
	}
	if a := w.step(two); a != (Answer{Outcome: Rejected, Why: "reads a package that is not installed"}) {
		t.Fatalf("request 2: %+v", a)
	}
	// Request 2 was checked against the head as request 1 left it, and request 3 against the
	// same, since a rejected request changes nothing.
	for _, n := range []int64{two, three} {
		if n == three {
			w.step(three)
		}
		c := w.saw[n]
		if got := c.Heads["sdlc"].Rules; !maps.Equal(got, map[string]int64{"review": 1}) {
			t.Fatalf("request %d was checked against %v, want review@1 alone", n, got)
		}
	}
	if got, want := w.saw[two].After["sdlc"].Rules, (map[string]int64{"review": 1, "deploy": 2}); !maps.Equal(got, want) {
		t.Fatalf("request 2's check was shown %v as what it would leave, want %v", got, want)
	}
	if w.saw[two].By != ben || w.saw[three].By != ana {
		t.Fatalf("the check was told %q and %q asked, want ben and ana", w.saw[two].By, w.saw[three].By)
	}
	w.wantRules("sdlc", map[string]int64{"review": 3})
	h := w.head("sdlc")
	if h.Revision != 3 || h.LastError != "reads a package that is not installed" || h.LastErrorRevision != 2 {
		t.Fatalf("the charter says %+v; want revision 3, and request 2's error", h)
	}
	if n := w.processed(); n != 3 {
		t.Fatalf("processed = %d, want 3", n)
	}
	// Each once: there is nothing more to process, and every answer stands as it was given.
	if n, did, _, err := w.q.Step(); err != nil || did {
		t.Fatalf("a step with nothing queued: n=%d did=%v err=%v", n, did, err)
	}
	for n, want := range map[int64]Outcome{one: Applied, two: Rejected, three: Applied} {
		if a := w.answer(n); a.Outcome != want {
			t.Errorf("request %d: %+v, want %s", n, a, want)
		}
	}
	if _, ok, _ := Answered(w.system, 4); ok {
		t.Error("a request nobody made has an answer")
	}
}

// Promise 3, all or nothing: a request changes every head it means to in one commit, or none.
func TestARequestIsAllOrNothing(t *testing.T) {
	w := newWorld(t)
	dir := Request{Kind: Apply, At: "sdlc", Charters: map[string]Charter{
		"sdlc":       charter(map[string]string{"review": "a"}),
		"sdlc.drift": charter(map[string]string{"watch": "b"}),
	}}
	w.refuse[int64(1)] = "the second charter is wrong"
	n := w.add(ana, dir)
	if a := w.step(n); a.Outcome != Rejected {
		t.Fatalf("request 1: %+v, want it rejected", a)
	}
	w.wantRules("sdlc", nil)
	w.wantRules("sdlc.drift", nil)
	if got := w.standing(); len(got) != 0 {
		t.Fatalf("after a rejected request %v stand, want nothing", got)
	}
	if h := w.head("sdlc"); h.LastError != "the second charter is wrong" || h.LastErrorRevision != 1 || h.Revision != 0 {
		t.Fatalf("the charter at the request's address says %+v; want the error, and no revision applied", h)
	}

	n = w.add(ana, dir)
	before := w.rev()
	if a := w.step(n); a.Outcome != Applied {
		t.Fatalf("request 2: %+v, want it applied", a)
	}
	if got := w.rev() - before; got != 1 {
		t.Fatalf("applying two charters took %d commits, want 1", got)
	}
	if got, want := w.standing(), []string{"sdlc.review@2", "sdlc.drift.watch@2"}; !slices.Equal(got, want) {
		t.Fatalf("standing = %v, want %v", got, want)
	}
	// And at the commit before it, neither stood: no commit has one without the other.
	if got := w.stoodAt(before); len(got) != 0 {
		t.Fatalf("at the commit before, %v stood", got)
	}
}

// A request that changes nothing changes nothing: a rule keeps its revision unless its content
// or its owner is new, or the revision it had is cancelled.
func TestAnApplyGivesItsRevisionToWhatIsNewOrChanged(t *testing.T) {
	w := newWorld(t)
	w.applied(ana, apply("sdlc", map[string]string{"a": "1", "b": "1"}))
	w.wantRules("sdlc", map[string]int64{"a": 1, "b": 1})

	// The same, one edited, one new: by the same person.
	w.applied(ana, apply("sdlc", map[string]string{"a": "1", "b": "edited", "c": "new"}))
	w.wantRules("sdlc", map[string]int64{"a": 1, "b": 2, "c": 2})

	// A file that leaves rules out, without prune: they stand as they did.
	w.applied(ana, apply("sdlc", map[string]string{"a": "1"}))
	w.wantRules("sdlc", map[string]int64{"a": 1, "b": 2, "c": 2})
	if h := w.head("sdlc"); h.Revision != 3 {
		t.Fatalf("revision = %d, want 3: the request was applied, and changed no rule", h.Revision)
	}

	// The same content by somebody else is a new revision, which acts as them.
	w.applied(ben, apply("sdlc", map[string]string{"a": "1"}))
	w.wantRules("sdlc", map[string]int64{"a": 4, "b": 2, "c": 2})
	if _, owner, _, _ := Content(w.system, Rev{At: "sdlc", Rule: "a", N: 4}); owner != ben {
		t.Fatalf("a@4 acts as %q, want ben", owner)
	}

	// A cancelled revision does not count as there: the same file over it is a new revision.
	if landed, err := Cancel(w.system, Rev{At: "sdlc", Rule: "a", N: 4}, ana); err != nil || !landed {
		t.Fatalf("cancel: %v %v", landed, err)
	}
	w.applied(ben, apply("sdlc", map[string]string{"a": "1"}))
	w.wantRules("sdlc", map[string]int64{"a": 5, "b": 2, "c": 2})
	if got, want := w.standing(), []string{"sdlc.a@5", "sdlc.b@2", "sdlc.c@2"}; !slices.Equal(got, want) {
		t.Fatalf("standing = %v, want %v", got, want)
	}
}

// Levels and the declaration stand on the head as the last apply wrote them, whole.
func TestLevelsAndTheDeclarationStandAsLastApplied(t *testing.T) {
	w := newWorld(t)
	level := func(v entity.Obj) Charter {
		return Charter{Levels: map[string]entity.Payload{"gold": v.Payload()}, Declare: entity.Obj{"reads": v}.Payload()}
	}
	w.applied(ana, Request{Kind: Apply, At: "sdlc", Charters: map[string]Charter{"sdlc": level(entity.Obj{"min": 2, "who": "leads"})}})
	w.applied(ana, Request{Kind: Apply, At: "sdlc", Charters: map[string]Charter{"sdlc": level(entity.Obj{"min": 3})}})
	h := w.head("sdlc")
	if got := entity.ToObj(h.Levels["gold"]); len(got) != 1 || got["min"] != int64(3) {
		t.Fatalf("the level = %v, want it as the second apply wrote it, with nothing of the first", got)
	}
	if got := entity.ToObj(entity.Get(h.Declare, "reads")); len(got) != 1 || got["min"] != int64(3) {
		t.Fatalf("the declaration = %v, want it as the second apply wrote it", entity.ToObj(h.Declare))
	}
	// An apply that carries no declaration leaves the one that stands.
	w.applied(ana, apply("sdlc", map[string]string{"review": "r"}))
	if h := w.head("sdlc"); h.Declare == nil || len(h.Levels) != 1 {
		t.Fatalf("after an apply of rules alone the head is %+v; want the level and the declaration still", h)
	}
	n := w.add(ana, Request{Kind: Remove, At: "sdlc", Level: "gold"})
	if a := w.step(n); a.Outcome != Applied || len(w.head("sdlc").Levels) != 0 {
		t.Fatalf("removing the level: %+v, levels %v", a, w.head("sdlc").Levels)
	}
	w.wantRules("sdlc", map[string]int64{"review": 3})
}

// Section 5's table: prune, remove, uninstall, uninstall and cancel.
func TestPruneRemoveAndUninstall(t *testing.T) {
	w := newWorld(t)
	w.applied(ana, Request{Kind: Apply, At: "", Charters: map[string]Charter{
		"sdlc":       charter(map[string]string{"a": "1", "b": "1"}),
		"sdlc.drift": charter(map[string]string{"watch": "1"}),
		"other":      charter(map[string]string{"keep": "1"}),
	}})
	// Prune at sdlc: what the files do not mention under it leaves; what is elsewhere stays.
	w.applied(ana, Request{Kind: Apply, At: "sdlc", Prune: true, Charters: map[string]Charter{"sdlc": charter(map[string]string{"a": "1"})}})
	w.wantRules("sdlc", map[string]int64{"a": 1})
	w.wantRules("sdlc.drift", nil)
	w.wantRules("other", map[string]int64{"keep": 1})

	// Remove: the head without the rule; a rule that is not there is a rejection that says so.
	w.applied(ana, apply("sdlc", map[string]string{"b": "back"}))
	n := w.add(ana, Request{Kind: Remove, At: "sdlc", Rule: "a"})
	if a := w.step(n); a.Outcome != Applied {
		t.Fatalf("remove: %+v", a)
	}
	w.wantRules("sdlc", map[string]int64{"b": 3})
	n = w.add(ana, Request{Kind: Remove, At: "sdlc", Rule: "a"})
	if a := w.step(n); a.Outcome != Rejected || a.Why != `the charter at "sdlc" has no rule "a"` {
		t.Fatalf("removing a rule that is not there: %+v", a)
	}
	n = w.add(ana, Request{Kind: Remove, At: "nowhere", Rule: "a"})
	if a := w.step(n); a.Outcome != Rejected {
		t.Fatalf("removing from no charter: %+v", a)
	}

	// Uninstall: every head at or under the address, empty; nothing cancelled.
	w.applied(ana, apply("sdlc.drift", map[string]string{"watch": "2"}))
	n = w.add(ben, Request{Kind: Uninstall, At: "sdlc"})
	if a := w.step(n); a.Outcome != Applied {
		t.Fatalf("uninstall: %+v", a)
	}
	w.wantRules("sdlc", nil)
	w.wantRules("sdlc.drift", nil)
	w.wantRules("other", map[string]int64{"keep": 1})
	for _, rev := range []Rev{{At: "sdlc", Rule: "b", N: 3}, {At: "sdlc.drift", Rule: "watch", N: 7}} {
		if gone, err := Cancelled(w.system, rev); err != nil || gone {
			t.Errorf("after a plain uninstall %s is cancelled (%v, %v)", rev, gone, err)
		}
	}
	if h := w.head("sdlc"); h.Revision != n {
		t.Fatalf("the charter's revision = %d, want the uninstall's, %d", h.Revision, n)
	}

	// Uninstall and cancel: and every rule revision that stood there is marked, in the same
	// commit.
	w.applied(ana, Request{Kind: Apply, At: "sdlc", Charters: map[string]Charter{
		"sdlc":       charter(map[string]string{"a": "x"}),
		"sdlc.drift": charter(map[string]string{"watch": "x"}),
	}})
	n = w.add(ben, Request{Kind: Uninstall, At: "sdlc", Cancel: true})
	before := w.rev()
	if a := w.step(n); a.Outcome != Applied {
		t.Fatalf("uninstall and cancel: %+v", a)
	}
	if got := w.rev() - before; got != 1 {
		t.Fatalf("uninstall and cancel took %d commits, want 1", got)
	}
	for _, rev := range []Rev{{At: "sdlc", Rule: "a", N: 9}, {At: "sdlc.drift", Rule: "watch", N: 9}} {
		if gone, err := Cancelled(w.system, rev); err != nil || !gone {
			t.Errorf("after uninstall and cancel %s is not cancelled (%v, %v)", rev, gone, err)
		}
	}
	if gone, _ := Cancelled(w.system, Rev{At: "other", Rule: "keep", N: 1}); gone {
		t.Error("a rule outside the address was cancelled")
	}
	if got, want := w.standing(), []string{"other.keep@1"}; !slices.Equal(got, want) {
		t.Fatalf("standing = %v, want %v", got, want)
	}
}

// Promise 8: a cancel is a mark, written at once and for good, of an applied
// revision only. It is not in the queue, and it touches no head.
func TestCancelIsAMarkOnAnAppliedRevision(t *testing.T) {
	w := newWorld(t)
	w.refuse[int64(2)] = "no"
	one := w.applied(ana, apply("sdlc", map[string]string{"review": "1"}))
	two := w.add(ana, apply("sdlc", map[string]string{"review": "2"}))
	w.step(two)
	three := w.add(ana, apply("sdlc", map[string]string{"review": "3"})) // left queued
	rev := func(n int64) Rev { return Rev{At: "sdlc", Rule: "review", N: n} }

	for what, r := range map[string]Rev{
		"a revision whose request was rejected":    rev(two),
		"a revision whose request is still queued": rev(three),
		"a request nobody made":                    rev(9),
		"a rule its request did not carry":         {At: "sdlc", Rule: "deploy", N: one},
		"a charter its request did not carry":      {At: "other", Rule: "review", N: one},
	} {
		if landed, err := Cancel(w.system, r, ben); err == nil || landed {
			t.Errorf("cancelling %s: landed=%v err=%v, want it refused", what, landed, err)
		}
		if gone, _ := Cancelled(w.system, r); gone {
			t.Errorf("%s is marked cancelled", what)
		}
	}

	// With a request still queued behind it, the cancel lands at once.
	before := w.rev()
	if landed, err := Cancel(w.system, rev(one), ben); err != nil || !landed {
		t.Fatalf("cancel: %v %v", landed, err)
	}
	if got := w.rev() - before; got != 1 {
		t.Fatalf("a cancel took %d commits, want 1", got)
	}
	if n := w.processed(); n != two {
		t.Fatalf("processed = %d after a cancel, want %d still: a cancel is not in the queue", n, two)
	}
	w.wantRules("sdlc", map[string]int64{"review": one}) // the head still names it
	if got := w.standing(); len(got) != 0 {
		t.Fatalf("standing = %v, want nothing: a cancelled revision does not stand, whatever its head says", got)
	}
	if rep, err := w.q.Report("sdlc"); err != nil || !slices.Equal(rep.Cancelled, []string{"review"}) {
		t.Fatalf("the report says cancelled %v (%v), want review", rep.Cancelled, err)
	}
	// Again: nothing is done, and it stays cancelled.
	if landed, err := Cancel(w.system, rev(one), ana); err != nil || landed {
		t.Fatalf("a second cancel: landed=%v err=%v, want nothing done", landed, err)
	}
	// And no request brings it back: the next one gives the rule a new revision.
	w.step(three)
	w.wantRules("sdlc", map[string]int64{"review": three})
	if gone, _ := Cancelled(w.system, rev(one)); !gone {
		t.Fatal("the mark is gone")
	}
}

// Written wrong, "an answer not conditional on how far the processor had got": a commit worked
// out from what a processor read does not land once the queue has moved, by another processor
// or by a cancel of a revision it read. The request is then answered once, by whoever landed.
func TestACommitWorkedOutFromWhatHasChangedDoesNotLand(t *testing.T) {
	w := newWorld(t)
	n := w.add(ana, apply("sdlc", map[string]string{"review": "1"}))
	req, _, _, _ := request(w.system, n)
	stale, err := w.q.decide(n, req)
	if err != nil || stale.answer.Outcome != Applied {
		t.Fatalf("deciding: %+v %v", stale, err)
	}
	// Another processor answers it first, the other way.
	w.refuse[n] = "the other processor says no"
	if a := w.step(n); a.Outcome != Rejected {
		t.Fatalf("the other processor: %+v", a)
	}
	if ok, _, err := w.system.Write(stale.write(n, n-1)); err != nil || ok {
		t.Fatalf("the first processor's commit: committed=%v err=%v, want it not to land", ok, err)
	}
	if a := w.answer(n); a.Outcome != Rejected {
		t.Fatalf("request %d is now %+v: it was answered twice", n, a)
	}
	w.wantRules("sdlc", nil)
	if got := w.processed(); got != n {
		t.Fatalf("processed = %d, want %d", got, n)
	}

	// A cancel mark read: the same file applied over a standing revision keeps it, and the
	// commit that says so does not land if the revision is cancelled meanwhile.
	delete(w.refuse, n)
	first := w.applied(ana, apply("sdlc", map[string]string{"review": "1"}))
	again := w.add(ana, apply("sdlc", map[string]string{"review": "1"}))
	req, _, _, _ = request(w.system, again)
	keep, err := w.q.decide(again, req)
	if err != nil {
		t.Fatal(err)
	}
	if landed, err := Cancel(w.system, Rev{At: "sdlc", Rule: "review", N: first}, ben); err != nil || !landed {
		t.Fatalf("cancel: %v %v", landed, err)
	}
	if ok, _, err := w.system.Write(keep.write(again, again-1)); err != nil || ok {
		t.Fatalf("a commit that read the revision as not cancelled: committed=%v err=%v, want it not to land", ok, err)
	}
	if _, ok, _ := Answered(w.system, again); ok {
		t.Fatal("the request was answered by a commit that did not land")
	}
	w.step(again)
	w.wantRules("sdlc", map[string]int64{"review": again})
}

// Promise 6, and "a take under a revision whatever stood at the commit matched" written wrong:
// what a firing is taken under is the revision that stood at the commit it matched, which the
// store answers for any commit its history reaches, and refuses for one it does not.
func TestWhatStoodAtACommit(t *testing.T) {
	raw, compact := entitytest.CompactingStore(t)
	entitytest.OpenRoot(t, raw)
	w := &world{t: t, system: entity.As(raw, entity.SystemDefault), refuse: map[any]string{}, saw: map[int64]Checking{}}
	if err := Init(w.system); err != nil {
		t.Fatal(err)
	}
	w.q = w.processor()
	before := w.touch("7")
	w.applied(ana, apply("sdlc", map[string]string{"review": "1"}))
	under1 := w.touch("7")
	w.applied(ana, apply("sdlc", map[string]string{"review": "2"}))
	under2 := w.touch("7")
	if landed, err := Cancel(w.system, Rev{At: "sdlc", Rule: "review", N: 2}, ben); err != nil || !landed {
		t.Fatal(landed, err)
	}
	cancelled := w.touch("7")
	w.applied(ana, Request{Kind: Uninstall, At: "sdlc"})
	after := w.touch("7")
	for _, c := range []struct {
		commit int64
		want   []string
	}{
		{before, nil},
		{under1, []string{"sdlc.review@1"}},
		{under2, []string{"sdlc.review@2"}}, // not review@1, which had been applied and was retired
		{cancelled, nil},
		{after, nil},
	} {
		if got := w.stoodAt(c.commit); !slices.Equal(got, c.want) {
			t.Errorf("at commit %d: %v stood, want %v", c.commit, got, c.want)
		}
	}
	// The apply's own commit is where the new revision begins: the old one up to the commit
	// before, the new one from it.
	if got := w.stoodAt(under2 - 1); !slices.Equal(got, []string{"sdlc.review@2"}) {
		t.Errorf("at the apply's own commit %v stood, want review@2", got)
	}
	if got := w.stoodAt(under2 - 2); !slices.Equal(got, []string{"sdlc.review@1"}) {
		t.Errorf("at the commit before the apply %v stood, want review@1", got)
	}
	compact()
	if _, err := w.system.AsOf(under1, Slices()...); !errors.Is(err, entity.ErrReplayTooOld) {
		t.Fatalf("what stood at a commit history no longer reaches: %v, want ErrReplayTooOld", err)
	}
}

// "A take that ignores a cancel", written wrong: a commit made under a revision carries the
// condition that it is not cancelled, and does not land once it is. The revision's own
// principal may ask it; its owner in person may not.
func TestNothingLandsUnderACancelledRevision(t *testing.T) {
	w := newWorld(t)
	n := w.applied(ana, apply("sdlc", map[string]string{"review": "1"}))
	rev := Rev{At: "sdlc", Rule: "review", N: n}
	notes := entity.RefAt("ana", "notes")
	if ok, _, err := entity.As(w.system, ana).Write(entity.Write{At: notes.At(), Value: entity.Obj{"n": 0}.Payload(), Grants: []entity.Grant{}}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	write := func(as entity.Store, v int) (bool, error) {
		ok, _, err := as.Write(entity.Write{At: notes.At(), Value: entity.Obj{"n": v}.Payload(), When: []entity.Require{rev.NotCancelled()}})
		return ok, err
	}
	asRule := entity.As(w.system, rev.Principal())
	for who, s := range map[string]entity.Store{"the system": w.system, "the revision's own principal": asRule} {
		if ok, err := write(s, 1); err != nil || !ok {
			t.Fatalf("%s writing under a standing revision: %v %v", who, ok, err)
		}
	}
	if ok, err := write(entity.As(w.system, ana), 2); !errors.Is(err, entity.ErrForbidden) || ok {
		t.Errorf("ana, in person, asking about the mark: committed=%v err=%v, want it refused", ok, err)
	}
	if _, ok, err := entity.As(w.system, ana).Get(rev.mark()); err == nil && ok {
		t.Error("ana read a mark that does not stand")
	}
	if landed, err := Cancel(w.system, rev, ben); err != nil || !landed {
		t.Fatal(landed, err)
	}
	for who, s := range map[string]entity.Store{"the system": w.system, "the revision's own principal": asRule} {
		if ok, err := write(s, 3); err != nil || ok {
			t.Fatalf("%s writing under a cancelled revision: committed=%v err=%v, want it not to land", who, ok, err)
		}
	}
	if e, _, _ := w.system.Get(notes); entity.ToObj(e.Payload)["n"] != int64(1) {
		t.Fatalf("notes = %v, want n 1", entity.ToObj(e.Payload))
	}
	// And the mark is the system's: the revision's principal reads it and does not write it.
	if ok, _, err := asRule.Write(entity.Write{At: rev.mark().At()}); !errors.Is(err, entity.ErrForbidden) || ok {
		t.Errorf("the revision removing its own mark: committed=%v err=%v, want it refused", ok, err)
	}
	other := Rev{At: "sdlc", Rule: "review", N: n + 1}
	if ok, _, err := asRule.Write(entity.Write{At: other.mark().At(), Value: entity.Obj{"by": "me"}.Payload()}); !errors.Is(err, entity.ErrForbidden) || ok {
		t.Errorf("a revision marking another cancelled: committed=%v err=%v, want it refused", ok, err)
	}
}

// "Calling a revision done while the cursor is behind a commit it matched at", written wrong.
// Done is retired, no record, and the cursor past the commit that retired it, or cancelled.
func TestDoneWaitsForTheCursor(t *testing.T) {
	w := newWorld(t)
	one := w.applied(ana, apply("sdlc", map[string]string{"review": "1"}))
	r1 := Rev{At: "sdlc", Rule: "review", N: one}
	matched := w.touch("7") // a commit r1 matched at
	done := func(rev Rev, cursor int64, carried func() (bool, error)) bool {
		t.Helper()
		is, err := Done(w.system, rev, cursor, carried)
		if err != nil {
			t.Fatalf("done(%s, %d): %v", rev, cursor, err)
		}
		return is
	}
	if done(r1, w.rev(), no) {
		t.Fatal("a standing revision is done")
	}
	two := w.applied(ana, apply("sdlc", map[string]string{"review": "2"}))
	r2 := Rev{At: "sdlc", Rule: "review", N: two}
	retired := w.rev() // the apply's commit
	for cursor, want := range map[int64]bool{matched - 1: false, matched: false, retired - 1: false, retired: true, w.touch("7"): true} {
		if got := done(r1, cursor, no); got != want {
			t.Errorf("review@1 with the cursor at %d (retired at %d): done=%v, want %v", cursor, retired, got, want)
		}
	}
	if done(r1, w.rev(), yes) {
		t.Error("a retired revision a record carries is done")
	}
	if done(r2, w.rev(), no) {
		t.Error("the standing revision is done")
	}
	// A cancelled revision takes nothing more, wherever the cursor is.
	if landed, err := Cancel(w.system, r2, ben); err != nil || !landed {
		t.Fatal(landed, err)
	}
	for _, cursor := range []int64{matched, retired, w.rev()} {
		if !done(r2, cursor, no) {
			t.Errorf("review@2, cancelled, with the cursor at %d: not done", cursor)
		}
	}
	if done(r2, w.rev(), yes) {
		t.Error("a cancelled revision a record carries is done")
	}
	// The record is asked about last: after the mark and the cursor's state are read.
	asked := 0
	if _, err := Done(w.system, r1, w.rev(), func() (bool, error) { asked++; return false, errors.New("unread") }); err == nil || asked != 1 {
		t.Errorf("an unread record: err=%v asked=%d, want the error", err, asked)
	}
	// What never stood is not done: a rejected request's rule, a queued one's, and no rule.
	w.refuse[int64(3)] = "no"
	three := w.add(ana, apply("sdlc", map[string]string{"review": "3"}))
	w.step(three)
	four := w.add(ana, apply("sdlc", map[string]string{"review": "4"}))
	for what, rev := range map[string]Rev{"a rejected request's rule": {At: "sdlc", Rule: "review", N: three},
		"a queued request's rule": {At: "sdlc", Rule: "review", N: four}, "a rule no request carried": {At: "sdlc", Rule: "nosuch", N: one}} {
		if done(rev, w.rev(), no) {
			t.Errorf("%s is done", what)
		}
	}
}

func (w *world) of(n int64) int {
	if w.ofN != nil {
		return w.ofN[n]
	}
	return w.steppable
}

// An apply waits for the firings of the revisions the last apply made stand, and for no
// others: with a million firings of older revisions to step it is taken up at once.
func TestAnApplyWaitsOnlyForTheLastApplysFirings(t *testing.T) {
	w := newWorld(t)
	w.now = time.Unix(1000, 0)
	one := w.applied(ana, apply("sdlc", map[string]string{"review": "1"}))
	two := w.applied(ana, apply("other", map[string]string{"x": "1"}))
	w.steppable, w.ofN = 1_000_003, map[int64]int{one: 1_000_000, two: 3}
	three := w.add(ana, apply("third", map[string]string{"x": "1"}))
	want := "waiting for the engine: 3 firings of the last charter applied that it could step now; taken up in 30ms at most"
	if n, did, waiting, err := w.q.Step(); err != nil || did || n != three || waiting != want {
		t.Fatalf("n=%d did=%v waiting=%q err=%v", n, did, waiting, err)
	}
	w.ofN[two] = 0
	if a := w.step(three); a.Outcome != Applied {
		t.Fatalf("with none of the last apply's left: %+v", a)
	}
}

// Section 3, pacing: an apply waits ten milliseconds for each firing the engine could step,
// counted from when it reached the front of the queue, and what is queued behind it waits with
// it. A remove or an uninstall at the front does not wait, and neither does a cancel, which is
// not in the queue. It is shown.
func TestOnlyAnApplyWaitsForTheEngine(t *testing.T) {
	w := newWorld(t)
	w.now = time.Unix(1000, 0)
	one := w.applied(ana, apply("sdlc", map[string]string{"review": "1", "deploy": "1"}))
	w.steppable = 41
	const waits = "waiting for the engine: 41 firings of the last charter applied that it could step now; taken up in "

	// A remove at the front is processed at once.
	rm := w.add(ana, Request{Kind: Remove, At: "sdlc", Rule: "deploy"})
	if a := w.step(rm); a.Outcome != Applied {
		t.Fatalf("a remove with the engine busy: %+v", a)
	}
	// An apply waits 410ms, and an uninstall behind it waits with it.
	ap := w.add(ana, apply("sdlc.drift", map[string]string{"watch": "1"}))
	un := w.add(ben, Request{Kind: Uninstall, At: ""})
	other := w.add(ben, apply("other", map[string]string{"x": "1"}))
	for _, c := range []struct {
		after time.Duration
		want  string
	}{{0, waits + "410ms at most"}, {0, waits + "410ms at most"}, {400 * time.Millisecond, waits + "10ms at most"}, {9 * time.Millisecond, waits + "1ms at most"}} {
		w.now = w.now.Add(c.after)
		n, did, waiting, err := w.q.Step()
		if err != nil || did || n != ap || waiting != c.want {
			t.Fatalf("with the engine busy: n=%d did=%v waiting=%q err=%v; want %q", n, did, waiting, err, c.want)
		}
	}
	if got := w.processed(); got != rm {
		t.Fatalf("processed = %d, want %d", got, rm)
	}
	// A cancel lands meanwhile.
	if landed, err := Cancel(w.system, Rev{At: "sdlc", Rule: "review", N: one}, ben); err != nil || !landed {
		t.Fatalf("a cancel with the queue waiting: %v %v", landed, err)
	}
	// What `viff c` says: the charter, and the requests that may change it, in order.
	for at, want := range map[string][]Pending{
		"sdlc.drift": {{N: ap, Kind: Apply, At: "sdlc.drift", By: ana}, {N: un, Kind: Uninstall, At: "", By: ben}},
		"sdlc":       {{N: un, Kind: Uninstall, At: "", By: ben}},
		"other":      {{N: un, Kind: Uninstall, At: "", By: ben}, {N: other, Kind: Apply, At: "other", By: ben}},
	} {
		rep, err := w.q.Report(at)
		if err != nil || !slices.Equal(rep.Pending, want) || rep.Waiting != waits+"1ms at most" {
			t.Errorf("the report at %q: pending %+v waiting %q (%v); want %+v", at, rep.Pending, rep.Waiting, err, want)
		}
	}
	if rep, _ := w.q.Report("sdlc"); rep.Revision != rm || !maps.Equal(rep.Rules, map[string]int64{"review": one}) || !slices.Equal(rep.Cancelled, []string{"review"}) {
		t.Errorf("the report at sdlc: %+v", rep)
	}
	// The 410ms are up: the apply is taken up, with the engine no less busy, and the
	// uninstall after it at once. The next apply's wait starts when it reaches the front.
	w.now = w.now.Add(time.Millisecond)
	w.step(ap)
	w.step(un)
	if n, did, waiting, err := w.q.Step(); err != nil || did || n != other || waiting != waits+"410ms at most" {
		t.Fatalf("the next apply: n=%d did=%v waiting=%q err=%v", n, did, waiting, err)
	}
	// The engine works through them: the wait is what is left of what it could step now.
	w.now, w.steppable = w.now.Add(100*time.Millisecond), 10
	w.step(other)
	if got, want := w.standing(), []string{"other.x@" + seg(other)}; !slices.Equal(got, want) {
		t.Fatalf("standing = %v, want %v", got, want)
	}
	if rep, _ := w.q.Report("sdlc"); len(rep.Pending) != 0 || rep.Waiting != "" {
		t.Errorf("with the queue empty the report says %+v", rep)
	}
}

// An apply waits thirty seconds at most for what the engine could step, however much that is
// and for however long: rules that set each other off for ever do not hold the queue. And it
// waits, for as long as it takes, until the engine has looked at the last apply's commit, so
// that what that one set off is counted; a processor that has just begun waits for the head.
func TestAnApplysWaitIsBoundedAndCountsWhatTheLastOneSetOff(t *testing.T) {
	w := newWorld(t)
	w.now = time.Unix(1000, 0)
	head := func() int64 { return w.system.(interface{ Rev() int64 }).Rev() }
	// A processor that has just begun: the engine is to look up to the head as it was.
	w.unlooked = true
	first := w.add(ana, apply("sdlc", map[string]string{"review": "1"}))
	began := head()
	w.now = w.now.Add(time.Hour)
	if n, did, waiting, err := w.q.Step(); err != nil || did || n != first || waiting != fmt.Sprintf("waiting for the engine: it has looked up to commit 0 of %d", began) {
		t.Fatalf("with an engine that has looked at nothing: did=%v waiting=%q err=%v", did, waiting, err)
	}
	w.unlooked = false
	w.step(first)
	applied := head()
	// The next apply waits for the engine to look at that commit, whatever the clock says.
	w.unlooked = true
	second := w.add(ana, apply("other", map[string]string{"x": "1"}))
	for range 2 {
		if _, did, waiting, err := w.q.Step(); err != nil || did || waiting != fmt.Sprintf("waiting for the engine: it has looked up to commit 0 of %d", applied) {
			t.Fatalf("before the engine has looked at the last apply: did=%v waiting=%q err=%v", did, waiting, err)
		}
		w.now = w.now.Add(time.Hour)
	}
	// It has looked, and could step a million firings. The request has been at the front for
	// two hours, which is more than the thirty seconds: it is taken up at once.
	w.unlooked, w.steppable = false, 1_000_000
	w.step(second)
	// A third reaches the front now, and waits thirty seconds and no more.
	third := w.add(ana, apply("third", map[string]string{"x": "1"}))
	for _, c := range []struct {
		after time.Duration
		want  string
	}{{0, "30s"}, {29*time.Second + 999*time.Millisecond, "1ms"}} {
		w.now = w.now.Add(c.after)
		want := "waiting for the engine: 1000000 firings of the last charter applied that it could step now; taken up in " + c.want + " at most"
		if _, did, waiting, err := w.q.Step(); err != nil || did || waiting != want {
			t.Fatalf("a million firings to step: did=%v waiting=%q err=%v; want %q", did, waiting, err, want)
		}
	}
	w.now = w.now.Add(time.Millisecond)
	w.step(third)
}

// Section 11's crash rows: the processor keeps nothing but `processed`. One that stops before
// its commit has written nothing, and the next processes the request; one that stops after it
// is followed by one that starts at the next request.
func TestAProcessorCarriesOnFromProcessed(t *testing.T) {
	w := newWorld(t)
	one := w.add(ana, apply("sdlc", map[string]string{"review": "1"}))
	two := w.add(ana, apply("sdlc", map[string]string{"review": "2"}))
	// Stopped before the commit: it had decided, and wrote nothing.
	req, _, _, _ := request(w.system, one)
	before := w.rev()
	if _, err := w.q.decide(one, req); err != nil {
		t.Fatal(err)
	}
	if w.rev() != before {
		t.Fatal("deciding wrote something")
	}
	w.q = w.processor()
	if a := w.step(one); a.Outcome != Applied {
		t.Fatalf("the next processor, on request 1: %+v", a)
	}
	// Stopped after the commit: the next starts at request 2.
	w.q = w.processor()
	if a := w.step(two); a.Outcome != Applied {
		t.Fatalf("the next processor, on request 2: %+v", a)
	}
	w.wantRules("sdlc", map[string]int64{"review": two})
	// And two processors at once answer each request once.
	var ns []int64
	for i := 0; i < 6; i++ {
		ns = append(ns, w.add(ana, apply("sdlc", map[string]string{"review": fmt.Sprint("v", i)})))
	}
	var wg sync.WaitGroup
	answered := make([]int, 2)
	for p := 0; p < 2; p++ {
		wg.Add(1)
		q := w.processor()
		go func() {
			defer wg.Done()
			for {
				n, did, _, err := q.Step()
				if err != nil {
					t.Error(err)
					return
				}
				if did {
					answered[p]++
				} else if done, _ := Processed(w.system); done >= ns[len(ns)-1] {
					return
				}
				_ = n
			}
		}()
	}
	wg.Wait()
	if answered[0]+answered[1] != len(ns) {
		t.Fatalf("two processors answered %d and %d of %d requests: each is answered once", answered[0], answered[1], len(ns))
	}
	w.wantRules("sdlc", map[string]int64{"review": ns[len(ns)-1]})
}

// The loop, and the wait a caller makes for its revision.
func TestRunProcessesAndACallerWaits(t *testing.T) {
	w := newWorld(t)
	w.refuse[ben] = "reads a package that is not installed"
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- w.q.Run(ctx, 5*time.Millisecond) }()
	seven := w.add(ana, apply("sdlc", map[string]string{"review": "1"}))
	eight := w.add(ben, apply("sdlc", map[string]string{"deploy": "1"}))
	within, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if a, err := Wait(within, w.system, eight, 5*time.Millisecond); err != nil || a.Outcome != Rejected || a.Why != "reads a package that is not installed" {
		t.Fatalf("ben's wait: %+v %v", a, err)
	}
	if a, err := Wait(within, w.system, seven, 5*time.Millisecond); err != nil || a.Outcome != Applied {
		t.Fatalf("ana's wait: %+v %v", a, err)
	}
	// A wait for a request nobody made ends with its context.
	short, cancel2 := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel2()
	if _, err := Wait(short, w.system, 99, 5*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a wait for no request: %v", err)
	}
	stop()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the loop ended with %v", err)
	}
}

// A rule's content is stored as it was given: the operators in it are the rule's to say, and
// the store carries none of them out on the request that holds it. A patch's `!delete` was
// once executed there, and the rule read back had lost the field.
func TestARulesContentIsReadBackAsGiven(t *testing.T) {
	w := newWorld(t)
	src := "name: tidy\ncondition:\n  subject:\n    path: \"demo.pr.*\"\n    value: {stage: !or [open, merged]}\naction:\n  patch: {tmp: !delete null, list: !replace [1]}\n"
	given, err := codec.ParseNode([]byte(src), codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	level, err := codec.ParseNode([]byte("name: work\nlevel: 10\nmatch:\n- path: \"demo\"\n  value: !not {closed: true}\n"), codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	n := w.applied(ana, Request{Kind: Apply, At: "demo", Charters: map[string]Charter{"demo": {
		Rules: map[string]entity.Payload{"tidy": given}, Levels: map[string]entity.Payload{"work": level}, Declare: level}}})
	got, _, ok, err := Content(w.system, Rev{At: "demo", Rule: "tidy", N: n})
	if err != nil || !ok {
		t.Fatalf("no content: ok=%v err=%v", ok, err)
	}
	// As one line, an object's fields in order of name, every tag kept.
	var text func(p entity.Payload) string
	text = func(p entity.Payload) string {
		n := ir.Uncomment(p)
		if n == nil {
			return "nil"
		}
		// How a value was laid out when it was written is not what it says.
		tag := strings.TrimSuffix(strings.Replace(n.Tag, "!bracket.", "!", 1), "!bracket")
		var parts []string
		switch n.Type {
		case ir.ObjectType:
			for i, k := range n.Fields {
				parts = append(parts, k.String+": "+text(n.Values[i]))
			}
			slices.Sort(parts)
			return tag + "{" + strings.Join(parts, ", ") + "}"
		case ir.ArrayType:
			for _, v := range n.Values {
				parts = append(parts, text(v))
			}
			return tag + "[" + strings.Join(parts, ", ") + "]"
		}
		b, err := codec.Marshal(n, codec.Tony)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	if text(got) != text(given) {
		t.Errorf("the rule read back is\n%s\nand was given as\n%s", text(got), text(given))
	}
	h := w.head("demo")
	if text(h.Levels["work"]) != text(level) || text(h.Declare) != text(level) {
		t.Errorf("the level read back is\n%s\nthe declaration\n%s\nand both were given as\n%s", text(h.Levels["work"]), text(h.Declare), text(level))
	}
}

// What a request's commit writes besides the heads lands with it or not at all: with an
// applied request, never with a rejected one; a condition of it that does not hold is a commit
// that does not land, and the request is decided again; an error rejects the request with its
// words. It is asked for every kind of request, with the request as it was added, its
// schedules included, and told once when its commit has landed.
func TestWhatARequestWritesBesidesTheHeadsLandsWithIt(t *testing.T) {
	w := newWorld(t)
	side := entity.RefAt("elsewhere", "arranged")
	var asked []Checking
	landed, refuse, stale := 0, "", false
	w.q.Beside = func(c Checking) (Beside, error) {
		asked = append(asked, c)
		if refuse != "" {
			return Beside{}, errors.New(refuse)
		}
		b := Beside{Write: entity.Obj{"elsewhere": entity.Obj{"arranged": entity.Obj{"by": seg(c.N)}}}, Landed: func() { landed++ }}
		if stale {
			b.When = []entity.Require{{At: side.At(), Pattern: entity.Obj{"by": "nobody"}.Payload()}}
		}
		return b, nil
	}
	arranged := func() string {
		t.Helper()
		e, ok, err := w.system.Get(side)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return ""
		}
		return entity.Str(e.Payload, "by")
	}
	// An apply, with a schedule: the hook is given it, and what it writes lands with the head.
	req := apply("sdlc", map[string]string{"review": "1"})
	c := req.Charters["sdlc"]
	c.Schedules = map[string]entity.Payload{"nightly": entity.Obj{"every": "24h"}.Payload()}
	req.Charters["sdlc"] = c
	one := w.applied(ana, req)
	if got := asked[len(asked)-1]; got.N != one || got.By != ana || entity.Str(got.Request.Charters["sdlc"].Schedules["nightly"], "every") != "24h" || got.After["sdlc"].Rules["review"] != one {
		t.Errorf("the hook was given %+v", got)
	}
	if arranged() != seg(one) || landed != 1 {
		t.Errorf("after an apply: arranged by %q, landed %d times; want by %d, once", arranged(), landed, one)
	}
	// A rejected request writes nothing beside, and is not told it landed: by the check, and
	// by the hook itself.
	w.refuse[ben] = "not ben's"
	two := w.add(ben, apply("sdlc", map[string]string{"review": "2"}))
	if a := w.step(two); a.Outcome != Rejected {
		t.Fatalf("the request the check refuses: %+v", a)
	}
	refuse = "the io it sends to is not registered"
	three := w.add(ana, apply("sdlc", map[string]string{"review": "3"}))
	if a := w.step(three); a.Outcome != Rejected || a.Why != refuse {
		t.Fatalf("the request the hook refuses: %+v", a)
	}
	if arranged() != seg(one) || landed != 1 || w.head("sdlc").Rules["review"] != one {
		t.Errorf("after two rejections: arranged by %q, landed %d times, review at %d", arranged(), landed, w.head("sdlc").Rules["review"])
	}
	// A condition of it that does not hold: the commit does not land, nothing is answered, and
	// the request is decided again when it is next looked at.
	refuse, stale = "", true
	four := w.add(ana, Request{Kind: Remove, At: "sdlc", Rule: "review"})
	for range 2 {
		if n, did, _, err := w.q.Step(); err != nil || did || n != four {
			t.Fatalf("a commit whose side condition does not hold: n=%d did=%v err=%v", n, did, err)
		}
	}
	if w.processed() != three || arranged() != seg(one) || landed != 1 || w.head("sdlc").Rules["review"] != one {
		t.Errorf("after a commit that did not land: processed %d, arranged by %q, landed %d, review at %d", w.processed(), arranged(), landed, w.head("sdlc").Rules["review"])
	}
	stale = false
	if a := w.step(four); a.Outcome != Applied {
		t.Fatalf("the remove, decided again: %+v", a)
	}
	// And an uninstall.
	five := w.add(ana, Request{Kind: Uninstall, At: "sdlc"})
	if a := w.step(five); a.Outcome != Applied {
		t.Fatalf("the uninstall: %+v", a)
	}
	if arranged() != seg(five) || landed != 3 {
		t.Errorf("after a remove and an uninstall: arranged by %q, landed %d times; want by %d, three times", arranged(), landed, five)
	}
	kinds := ""
	for _, c := range asked {
		kinds += string(c.Request.Kind) + " "
	}
	if kinds != "apply apply remove remove remove uninstall " {
		t.Errorf("the hook was asked for: %s", kinds)
	}
}

// An uninstall of the charter at an address alone leaves one under it, which is a charter of
// its own; without that it takes both. What it says of an expiry is kept for whoever reads it.
func TestAnUninstallOfOneAddressAloneLeavesWhatIsUnderIt(t *testing.T) {
	w := newWorld(t)
	w.applied(ana, apply("sdlc", map[string]string{"review": "1"}))
	under := w.applied(ana, apply("sdlc.drift", map[string]string{"watch": "1"}))
	var saw Request
	w.q.Beside = func(c Checking) (Beside, error) { saw = c.Request; return Beside{}, nil }
	n := w.add(ana, Request{Kind: Uninstall, At: "sdlc", Only: true, Cancel: true, Expires: "2026-12-03T10:00:00Z"})
	if a := w.step(n); a.Outcome != Applied {
		t.Fatalf("the uninstall of one address: %+v", a)
	}
	if !saw.Only || !saw.Cancel || saw.Expires != "2026-12-03T10:00:00Z" {
		t.Errorf("the request as it was read back: %+v", saw)
	}
	if got, want := w.standing(), []string{"sdlc.drift.watch@" + seg(under)}; !slices.Equal(got, want) {
		t.Errorf("standing after it = %v, want %v", got, want)
	}
	w.applied(ana, apply("sdlc", map[string]string{"review": "1"}))
	m := w.add(ana, Request{Kind: Uninstall, At: "sdlc"})
	if a := w.step(m); a.Outcome != Applied {
		t.Fatalf("the uninstall: %+v", a)
	}
	if got := w.standing(); len(got) != 0 {
		t.Errorf("standing after an uninstall of the address and under = %v, want nothing", got)
	}
}

// A request a task's tools made says so, and the stamp is beside the revisions it creates: a
// rule applied again with the same stamp is the same revision, and with another stamp, or with
// none, by the same owner and with the same content, a new one that carries what its own
// request said.
func TestATasksStampIsBesideTheRevisionsItsRequestCreates(t *testing.T) {
	w := newWorld(t)
	within := entity.Obj{"systems": entity.Obj{"network": entity.Obj{"mode": "open"}}}.Payload()
	stamped := func(task string, within entity.Payload) Request {
		r := apply("sdlc", map[string]string{"review": "1"})
		r.Task, r.Within = task, within
		return r
	}
	by := func(n int64) (string, entity.Payload) {
		t.Helper()
		task, in, err := InstalledBy(w.q.System, Rev{At: "sdlc", Rule: "review", N: n})
		if err != nil {
			t.Fatal(err)
		}
		return task, in
	}
	first := w.applied(ana, stamped("installer", within))
	if task, in := by(first); task != "installer" || !entity.Equal(in, within) {
		t.Fatalf("the revision's stamp: task %q within %v, want installer and what it could hand on", task, in)
	}
	w.applied(ana, stamped("installer", within))
	if got, want := w.standing(), []string{"sdlc.review@" + seg(first)}; !slices.Equal(got, want) {
		t.Fatalf("applied again with the same stamp, standing = %v, want %v", got, want)
	}
	narrower := w.applied(ana, stamped("installer", entity.Obj{"systems": entity.Obj{}}.Payload()))
	if got, want := w.standing(), []string{"sdlc.review@" + seg(narrower)}; !slices.Equal(got, want) {
		t.Fatalf("applied with what the task could hand on changed, standing = %v, want %v", got, want)
	}
	other := w.applied(ana, stamped("another", entity.Obj{"systems": entity.Obj{}}.Payload()))
	if got, want := w.standing(), []string{"sdlc.review@" + seg(other)}; !slices.Equal(got, want) {
		t.Fatalf("applied by another task, standing = %v, want %v", got, want)
	}
	person := w.applied(ana, stamped("", nil))
	if got, want := w.standing(), []string{"sdlc.review@" + seg(person)}; !slices.Equal(got, want) {
		t.Fatalf("applied by a person over the task's, standing = %v, want %v", got, want)
	}
	if task, in := by(person); task != "" || in != nil {
		t.Errorf("the person's revision's stamp: task %q within %v, want none", task, in)
	}
	if task, _ := by(first); task != "installer" {
		t.Errorf("the first revision's stamp became %q", task)
	}
}

// A pruning apply that says to cancel cancels every rule revision of a charter it leaves out,
// and not a rule it takes off a charter it still names; without that it cancels nothing.
func TestAPruneThatCancelsCancelsTheChartersItLeavesOut(t *testing.T) {
	cancelled := func(w *world, rev Rev) bool {
		t.Helper()
		gone, err := Cancelled(w.q.System, rev)
		if err != nil {
			t.Fatal(err)
		}
		return gone
	}
	for _, cancel := range []bool{true, false} {
		w := newWorld(t)
		first := w.applied(ana, apply("sdlc", map[string]string{"review": "1", "merge": "1"}))
		under := w.applied(ana, apply("sdlc.drift", map[string]string{"watch": "1"}))
		req := apply("sdlc", map[string]string{"review": "1"})
		req.Prune, req.Cancel = true, cancel
		w.applied(ana, req)
		if got, want := w.standing(), []string{"sdlc.review@" + seg(first)}; !slices.Equal(got, want) {
			t.Fatalf("cancel=%v: standing after the prune = %v, want %v", cancel, got, want)
		}
		if got := cancelled(w, Rev{At: "sdlc.drift", Rule: "watch", N: under}); got != cancel {
			t.Errorf("cancel=%v: the rule of the charter left out is cancelled = %v", cancel, got)
		}
		if cancelled(w, Rev{At: "sdlc", Rule: "merge", N: first}) {
			t.Errorf("cancel=%v: the rule taken off a charter the request names is cancelled", cancel)
		}
		if cancelled(w, Rev{At: "sdlc", Rule: "review", N: first}) {
			t.Errorf("cancel=%v: the rule that stands is cancelled", cancel)
		}
	}
}

// A request tried is answered as it would be were it added now and processed next, with the
// heads as they stand and as it would leave them, and nothing is written: the request then
// added is given the number said and leaves the heads said.
func TestARequestTriedIsAnsweredAsItWouldBeAndWritesNothing(t *testing.T) {
	w := newWorld(t)
	w.applied(ana, apply("sdlc", map[string]string{"a": "1", "b": "1"}))
	req := Request{Kind: Apply, At: "sdlc", Prune: true, Charters: map[string]Charter{"sdlc": charter(map[string]string{"a": "1", "c": "new"})}}
	head := w.rev()
	tr, err := w.q.Try(ana, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tr.N != 2 || tr.Answer.Outcome != Applied {
		t.Fatalf("tried: request %d, %+v; want request 2, applied", tr.N, tr.Answer)
	}
	if got, want := tr.Heads["sdlc"].Rules, map[string]int64{"a": 1, "b": 1}; !maps.Equal(got, want) {
		t.Errorf("the head as it stands: %v, want %v", got, want)
	}
	if got, want := tr.After["sdlc"].Rules, map[string]int64{"a": 1, "c": 2}; !maps.Equal(got, want) {
		t.Errorf("the head as it would be left: %v, want %v", got, want)
	}
	if w.rev() != head || w.processed() != 1 {
		t.Fatalf("trying wrote: %d commits, processed %d", w.rev()-head, w.processed())
	}
	w.wantRules("sdlc", map[string]int64{"a": 1, "b": 1})
	if saw := w.saw[2]; saw.By != ana || saw.N != 2 {
		t.Errorf("the check was given %+v, want request 2 by ana", saw)
	}
	if n := w.applied(ana, req); n != 2 {
		t.Fatalf("the request added after is %d, want 2", n)
	}
	w.wantRules("sdlc", tr.After["sdlc"].Rules)

	// What the check refuses is rejected with its reason; a check given in its place is the
	// one asked.
	w.refuse[ben] = "ben may not"
	if tr, err := w.q.Try(ben, apply("other", map[string]string{"x": "1"}), nil); err != nil || tr.Answer.Outcome != Rejected || tr.Answer.Why != "ben may not" {
		t.Errorf("tried by ben: %+v %v, want rejected: ben may not", tr.Answer, err)
	}
	if tr, err := w.q.Try(ben, apply("other", map[string]string{"x": "1"}), func(Checking) error { return nil }); err != nil || tr.Answer.Outcome != Applied {
		t.Errorf("tried by ben with a check that passes: %+v %v, want applied", tr.Answer, err)
	}
	if tr, err := w.q.Try(ana, apply("other", map[string]string{"x": "1"}), func(Checking) error { return errors.New("not this") }); err != nil || tr.Answer.Why != "not this" {
		t.Errorf("tried with a check that refuses: %+v %v", tr.Answer, err)
	}
	// A request that fails of itself is rejected as it would be.
	if tr, err := w.q.Try(ana, Request{Kind: Remove, At: "nowhere", Rule: "a"}, nil); err != nil || tr.Answer.Outcome != Rejected || !strings.Contains(tr.Answer.Why, `no charter is installed at "nowhere"`) {
		t.Errorf("a remove where nothing stands, tried: %+v %v", tr.Answer, err)
	}
	// It is numbered after every request that stands, processed or not.
	w.add(ana, apply("later", map[string]string{"x": "1"}))
	if tr, err := w.q.Try(ana, apply("sdlc", map[string]string{"d": "1"}), nil); err != nil || tr.N != 4 || tr.After["sdlc"].Rules["d"] != 4 {
		t.Errorf("tried behind a request not processed: request %d, d@%d, %v; want 4 and 4", tr.N, tr.After["sdlc"].Rules["d"], err)
	}
	if _, err := w.q.Try("", req, nil); err == nil {
		t.Error("a request tried for nobody is not refused")
	}
}
