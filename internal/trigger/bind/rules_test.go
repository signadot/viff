package bind

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

const (
	ben = "user:ben@example.com"
	cy  = "user:cy@example.com"
)

// charterWorld is a real store with the queue's places, a queue that checks nothing, and the
// charter at `demo`, whose rules are cy's: cy owns nothing under `demo`, which is ana's, and
// reads what is held out to cy there.
type charterWorld struct {
	t      *testing.T
	system entity.Store
	q      *queue.Queue
}

func newCharterWorld(t *testing.T) *charterWorld {
	t.Helper()
	system := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	if err := entity.Track(t.Context(), system); err != nil {
		t.Fatal(err)
	}
	if err := queue.Init(system); err != nil {
		t.Fatal(err)
	}
	return &charterWorld{t: t, system: system, q: &queue.Queue{System: system}}
}

func (w *charterWorld) head() int64 { return w.system.(interface{ Rev() int64 }).Rev() }

// apply applies rules at demo for cy, and answers the request's number and the commit that
// applied it: the head once the queue has taken its step.
func (w *charterWorld) apply(rules map[string]string) (n, commit int64) {
	w.t.Helper()
	defs := map[string]entity.Payload{}
	for name, src := range rules {
		defs[name] = node(w.t, "name: "+name+"\n"+src)
	}
	n, err := queue.Add(w.system, cy, queue.Request{Kind: queue.Apply, At: "demo", Charters: map[string]queue.Charter{"demo": {Rules: defs}}})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, did, _, err := w.q.Step(); err != nil || !did {
		w.t.Fatalf("applying: did=%v err=%v", did, err)
	}
	if ans, ok, err := queue.Answered(w.system, n); err != nil || !ok || ans.Outcome != queue.Applied {
		w.t.Fatalf("applying: %+v ok=%v err=%v", ans, ok, err)
	}
	return n, w.head()
}

// write is one commit by who, of a value at a path, and answers its number.
func (w *charterWorld) write(who, at, src string) int64 {
	w.t.Helper()
	return w.writeAt(who, entity.RefAt(strings.Split(at, ".")...).At(), src)
}

func (w *charterWorld) writeAt(who string, at entity.Path, src string) int64 {
	w.t.Helper()
	_, rev, err := entity.As(w.system, who).Write(entity.Write{At: at, Value: entity.Raw(node(w.t, src))})
	if err != nil {
		w.t.Fatalf("writing %v as %s: %v", at, who, err)
	}
	return rev
}

func names(refs []entity.Ref) string {
	var out []string
	for _, r := range refs {
		out = append(out, strings.Join(r.Segs(), "."))
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

// A history written out by hand, and what each rule's condition names at every commit of it:
// every number the store has given out is asked, of every rule, and all but those listed name
// nobody. Asked a second time in the other order by a Rules that has kept nothing, the answers
// are the same.
func TestWhatARuleMatchesAtEachCommit(t *testing.T) {
	w := newCharterWorld(t)
	w.write(ana, "demo.pr.1", "{stage: new}")
	w.write(ana, "demo.pr.2", "{stage: done}")
	w.write(ana, "demo.flag.go", "{up: false}")
	w.write(ana, "demo.flag.open", "{is: false}")
	// Everything of ana's under demo is held out to cy to read. What is somebody else's there
	// is not ana's to hold out.
	if err := entity.SetLevel(w.system, entity.RefAt("demo"), entity.Read, []string{cy}); err != nil {
		t.Fatal(err)
	}
	start := w.head()

	want := map[string]map[int64]string{"stage": {}, "go": {}, "open": {}, "done": {}}
	n1, installed := w.apply(map[string]string{
		// every pr that is new, at every commit that changes a pr
		"stage": "condition:\n  subject: {path: \"demo.pr.*\", value: {stage: new}}\naction:\n  patch: {seen: true}\n",
		// every pr, at the commit the flag goes up
		"go": "condition:\n  on: {path: \"demo.flag.go\", value: {up: true}}\n  subject: {path: \"demo.pr.*\"}\naction:\n  patch: {went: true}\n",
		// every pr, while the flag says open
		"open": "condition:\n  when: {path: \"demo.flag.open\", value: {is: true}}\n  subject: {path: \"demo.pr.*\"}\naction:\n  patch: {opened: true}\n",
	})
	stage, goRule, open := queue.Rev{At: "demo", Rule: "stage", N: n1}, queue.Rev{At: "demo", Rule: "go", N: n1}, queue.Rev{At: "demo", Rule: "open", N: n1}
	// The commit that made them stand is a change to everything they read: the backlog, for a
	// rule with no `on`; nothing for one whose `on` did not rise there.
	want["stage"][installed] = "demo.pr.1"

	// Every subject selected is named, not only the one the commit changed.
	want["stage"][w.write(ana, "demo.pr.3", "{stage: new}")] = "demo.pr.1 demo.pr.3"
	// A commit to what no rule reads.
	w.write(ana, "other.thing.1", "{a: 1}")
	// The flag goes up: an edge, and `stage` does not read the flag.
	want["go"][w.write(ana, "demo.flag.go", "{up: true}")] = "demo.pr.1 demo.pr.2 demo.pr.3"
	// The flag stays up: a level, not an edge.
	want["stage"][w.write(ana, "demo.pr.2", "{stage: done, note: x}")] = "demo.pr.1 demo.pr.3"
	// `when` comes to hold.
	want["open"][w.write(ana, "demo.flag.open", "{is: true}")] = "demo.pr.1 demo.pr.2 demo.pr.3"
	// No rule is woken by a firing's marks, its own or another rule's.
	w.writeAt(ana, entity.RefAt("demo", "pr", "1").At("@sys", "charter", obligation.Book(stage), charter.MadeKey), "{x: 1}")
	// A rule is not woken by the rest of its own bookkeeping; another rule is, as by any change.
	c := w.writeAt(ana, entity.RefAt("demo", "pr", "1").At("@sys", "charter", obligation.Book(stage), "trouble"), "{why: x}")
	want["open"][c] = "demo.pr.1 demo.pr.2 demo.pr.3"
	// A mark and another rule's other bookkeeping in one commit: the other rule is woken.
	c = w.writeAt(ana, entity.RefAt("demo", "pr", "1").At("@sys", "charter", obligation.Book(stage)), "{made: {x: 2}, trouble: {why: y}}")
	want["open"][c] = "demo.pr.1 demo.pr.2 demo.pr.3"
	// A field of the subject's own that is called `made` is the subject's, and a change.
	c = w.write(ana, "demo.pr.3", `{stage: new, made: 1, "@sys": {charter: {"`+obligation.Book(open)+`": {made: {y: 0}}}}}`)
	want["stage"][c], want["open"][c] = "demo.pr.1 demo.pr.3", "demo.pr.1 demo.pr.2 demo.pr.3"
	// A commit that changes the subject and a mark together is a change.
	c = w.write(ana, "demo.pr.3", `{stage: new, n: 1, "@sys": {charter: {"`+obligation.Book(open)+`": {made: {y: 1}}}}}`)
	want["stage"][c], want["open"][c] = "demo.pr.1 demo.pr.3", "demo.pr.1 demo.pr.2 demo.pr.3"
	// What the rule's owner may not read is not selected. A change to it still wakes the rule,
	// as today: it is beneath a place the owner reads, and that is how fine the question is.
	hidden := entity.RefAt("demo", "pr", "9")
	if err := entity.Establish(w.system, hidden, ben, entity.Ref{}, []entity.Grant{}); err != nil {
		t.Fatal(err)
	}
	c = w.write(ben, "demo.pr.9", "{stage: new}")
	want["stage"][c], want["open"][c] = "demo.pr.1 demo.pr.3", "demo.pr.1 demo.pr.2 demo.pr.3"
	c = w.write(ana, "demo.pr.3", "{stage: new, more: 1}")
	want["stage"][c], want["open"][c] = "demo.pr.1 demo.pr.3", "demo.pr.1 demo.pr.2 demo.pr.3"
	// A new revision of `stage`, under a new name here so both are asked: at the commit that
	// made it stand, every subject it selects in the state standing then.
	n2, replaced := w.apply(map[string]string{
		"done": "condition:\n  subject: {path: \"demo.pr.*\", value: {stage: done}}\naction:\n  patch: {seen: true}\n",
	})
	done := queue.Rev{At: "demo", Rule: "done", N: n2}
	want["done"][replaced] = "demo.pr.2"
	c = w.write(ana, "demo.pr.1", "{stage: done}")
	want["done"][c], want["open"][c] = "demo.pr.1 demo.pr.2", "demo.pr.1 demo.pr.2 demo.pr.3"
	want["stage"][c] = "demo.pr.3"
	end := w.head()

	revs := map[string]queue.Rev{"stage": stage, "go": goRule, "open": open, "done": done}
	since := map[string]int64{"stage": installed, "go": installed, "open": installed, "done": replaced}
	ask := func(r *Rules, c int64) {
		for name, rev := range revs {
			if c < since[name] {
				continue // not standing there: not asked
			}
			got, err := r.Matched(rev, c)
			if err != nil {
				t.Fatalf("%s at %d: %v", name, c, err)
			}
			if names(got) != want[name][c] {
				t.Errorf("%s at commit %d names %q, want %q", name, c, names(got), want[name][c])
			}
		}
	}
	up := &Rules{System: w.system}
	for c := start + 1; c <= end; c++ {
		ask(up, c)
	}
	for c := end; c > start; c-- {
		ask(&Rules{System: w.system}, c)
	}
	listed := 0
	for _, m := range want {
		listed += len(m)
	}
	t.Logf("%d commits asked of 4 rules; %d answers name somebody", end-start, listed)

	// A commit made after a Rules has read the store's commits is read too.
	c = w.write(ana, "demo.pr.3", "{stage: new, more: 2}")
	if got, err := up.Matched(stage, c); err != nil || names(got) != "demo.pr.3" {
		t.Errorf("stage at commit %d, made after the others were read, names %q (%v), want demo.pr.3", c, names(got), err)
	}

	// As things stand.
	r := &Rules{System: w.system}
	for _, c := range []struct {
		rev      queue.Rev
		standing string
		matches  map[string]bool
	}{
		{stage, "demo.pr.3", map[string]bool{"demo.pr.3": true, "demo.pr.1": false, "demo.pr.9": false}},
		{done, "demo.pr.1 demo.pr.2", map[string]bool{"demo.pr.1": true, "demo.pr.3": false}},
		// An `on` is an edge: it did not rise at the head, so nobody is named as things stand;
		// and a subject does not stop matching because the edge has passed.
		{goRule, "", map[string]bool{"demo.pr.1": true, "demo.pr.9": false}},
		{open, "demo.pr.1 demo.pr.2 demo.pr.3", map[string]bool{"demo.pr.2": true}},
	} {
		got, err := r.Standing(c.rev)
		if err != nil {
			t.Fatal(err)
		}
		if names(got) != c.standing {
			t.Errorf("%s names %q as things stand, want %q", c.rev, names(got), c.standing)
		}
		for at, yes := range c.matches {
			got, err := r.Matches(c.rev, entity.RefAt(strings.Split(at, ".")...))
			if err != nil {
				t.Fatal(err)
			}
			if got != yes {
				t.Errorf("%s matches %s: %v, want %v", c.rev, at, got, yes)
			}
		}
	}
	// `when` stops holding: nothing matches.
	w.write(ana, "demo.flag.open", "{is: false}")
	if got, err := r.Matches(open, entity.RefAt("demo", "pr", "2")); err != nil || got {
		t.Errorf("open matches demo.pr.2 with the flag down: %v (%v)", got, err)
	}
	if got, err := r.Standing(open); err != nil || len(got) != 0 {
		t.Errorf("open names %q with the flag down (%v)", names(got), err)
	}

	// A revision's shape is its rule's.
	if s, err := r.Shape(stage); err != nil || !s.Action.Writes || s.Action.Spawns {
		t.Errorf("the shape of %s: %+v (%v)", stage, s, err)
	}
	if _, err := r.Shape(queue.Rev{At: "demo", Rule: "nobody", N: n1}); err == nil {
		t.Error("a revision no request carried has a shape")
	}
}

// What looking at a commit costs: the store's commits are read once for a run of them, and a
// rule is asked of each. Reported, not asserted.
func TestWhatLookingAtCommitsCosts(t *testing.T) {
	if testing.Short() {
		t.Skip("a measurement")
	}
	w := newCharterWorld(t)
	w.write(ana, "demo.pr.0", "{stage: new}")
	if err := entity.SetLevel(w.system, entity.RefAt("demo"), entity.Read, []string{cy}); err != nil {
		t.Fatal(err)
	}
	n, _ := w.apply(map[string]string{
		"stage": "condition:\n  subject: {path: \"demo.pr.*\", value: {stage: new}}\naction:\n  patch: {seen: true}\n",
	})
	rev := queue.Rev{At: "demo", Rule: "stage", N: n}
	start := w.head()
	const subjects, elsewhere = 100, 400
	for i := 0; i < subjects; i++ {
		w.write(ana, fmt.Sprintf("demo.pr.%d", i+1), "{stage: new}")
	}
	for i := 0; i < elsewhere; i++ {
		w.write(ana, fmt.Sprintf("other.thing.%d", i%20), fmt.Sprintf("{n: %d}", i))
	}
	end := w.head()
	r := &Rules{System: w.system}
	t0 := time.Now()
	if _, err := r.Matched(rev, start+1); err != nil {
		t.Fatal(err)
	}
	first := time.Since(t0)
	t0 = time.Now()
	named := 0
	for c := start + 2; c <= start+subjects; c++ {
		got, err := r.Matched(rev, c)
		if err != nil {
			t.Fatal(err)
		}
		named += len(got)
	}
	touching := time.Since(t0) / (subjects - 1)
	t0 = time.Now()
	for c := start + subjects + 1; c <= end; c++ {
		if got, err := r.Matched(rev, c); err != nil || len(got) != 0 {
			t.Fatalf("at %d: %d named (%v)", c, len(got), err)
		}
	}
	untouching := time.Since(t0) / time.Duration(end-start-subjects)
	t.Logf("%d commits: reading them all from the store, once, %v; a commit that touches what the rule reads, %v (%d subjects named in all); one that does not, %v",
		end-start, first, touching, named, untouching)
}
