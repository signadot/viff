package bind

import (
	"bytes"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/causal"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
)

const goRound = `condition:
  subject: {path: "demo.pr.*", value: {a: %s}}
action:
  patch: {a: %s}
`

// throttled is an engine over real rules with the cycle throttle, at the pace the test says,
// and everything the throttle said.
func throttled(t *testing.T, pace *time.Duration) (*charterWorld, *obligation.Engine, *Chains, *bytes.Buffer) {
	w, e, r := newEngineWorld(t)
	said := &bytes.Buffer{}
	c := NewChains(r, func() time.Duration { return *pace })
	c.Tracker.Logger = slog.New(slog.NewTextHandler(said, nil))
	c.Tracker.Trace = func(format string, a ...any) { fmt.Fprintf(said, format+"\n", a...) }
	e.Chains = c
	return w, e, c, said
}

// chainsOf is the chain of every write the throttle has recorded, as "<depth> <rule>", in the
// order the writes were made.
func chainsOf(c *Chains) []string {
	links := c.Tracker.Links()
	var revs []int64
	for r := range links {
		revs = append(revs, r)
	}
	slices.Sort(revs)
	var out []string
	for _, r := range revs {
		out = append(out, fmt.Sprintf("%d %s", links[r].Depth, links[r].Chain))
	}
	return out
}

// Two rules that each write what the other matches, and the pace at zero. With two rules
// standing a chain may be three writes long: ping, pong, ping. The firing of pong that the
// third write wakes is the first that must repeat a rule, and it does not run. The report
// names the four firings. A write from outside begins a chain of its own, of the same length.
func TestTwoRulesThatFireEachOtherAreStoppedWhereOneMustHaveRepeated(t *testing.T) {
	pace := time.Duration(0)
	w, e, c, said := throttled(t, &pace)
	w.write(ana, "demo.pr.zero", "{x: 1}")
	w.applyAs(ana, "demo", map[string]string{"ping": fmt.Sprintf(goRound, "ping", "pong"), "pong": fmt.Sprintf(goRound, "pong", "ping")})
	w.settle(e)
	if got := chainsOf(c); len(got) != 0 {
		t.Fatalf("before anything matched the throttle holds %v", got)
	}
	first := w.merge(ana, "demo.pr.one", "{a: ping}")
	w.settle(e)
	want := []string{"1 ping", "2 pong", "3 ping"}
	if got := chainsOf(c); !slices.Equal(got, want) {
		t.Fatalf("the writes recorded are %v, want %v", got, want)
	}
	if got := w.text("demo.pr.one"); got != "{a: pong}" {
		t.Errorf("at rest the subject is %s, want {a: pong}", got)
	}
	if recs, err := obligation.Records(w.system); err != nil || len(recs) != 0 {
		t.Errorf("%d firings stand at rest (%v), want none", len(recs), err)
	}
	if c.Tracker.TripCount() != 1 {
		t.Errorf("%d trips, want 1", c.Tracker.TripCount())
	}
	// The chain's first write is the fourth commit after the one that began it: the take, the
	// cursor's pass, the move from the gate, and then the write.
	for _, part := range []string{`cycle="ping → pong → ping → pong"`, "subject=demo.pr.one", "depth=3", "cap=2", fmt.Sprintf("from=%d ", first+4), "complete=true"} {
		if !strings.Contains(said.String(), part) {
			t.Errorf("the report does not say %s:\n%s", part, said)
		}
	}
	// A write from outside is a new beginning.
	w.merge(ana, "demo.pr.one", "{a: ping}")
	w.settle(e)
	if got := chainsOf(c); !slices.Equal(got, append(want, want...)) {
		t.Errorf("after a write from outside the writes recorded are %v, want the three twice", got)
	}
	if c.Tracker.TripCount() != 2 {
		t.Errorf("%d trips, want 2", c.Tracker.TripCount())
	}
}

// The same two rules at a pace of a second, by a clock the test moves: once tripped, the two
// go round one write for each second that passes, and not one before it has.
func TestTwoRulesThatFireEachOtherGoRoundAtThePace(t *testing.T) {
	pace := time.Second
	w, e, c, _ := throttled(t, &pace)
	now := time.Unix(1000, 0)
	e.Now = func() time.Time { return now }
	w.write(ana, "demo.pr.zero", "{x: 1}")
	w.applyAs(ana, "demo", map[string]string{"ping": fmt.Sprintf(goRound, "ping", "pong"), "pong": fmt.Sprintf(goRound, "pong", "ping")})
	w.merge(ana, "demo.pr.one", "{a: ping}")
	w.settle(e)
	if got := w.text("demo.pr.one"); got != "{a: pong}" || c.Tracker.TripCount() != 1 {
		t.Fatalf("tripped: the subject is %s after %d trips, want {a: pong} after 1", got, c.Tracker.TripCount())
	}
	for lap, want := range []string{"{a: ping}", "{a: pong}", "{a: ping}"} {
		before := w.text("demo.pr.one")
		now = now.Add(time.Second - time.Millisecond)
		if w.settle(e); w.text("demo.pr.one") != before {
			t.Fatalf("lap %d: the subject changed a millisecond before the pace had passed", lap)
		}
		now = now.Add(time.Millisecond)
		w.settle(e)
		if got := w.text("demo.pr.one"); got != want {
			t.Fatalf("lap %d: the subject is %s, want %s", lap, got, want)
		}
		if got := len(chainsOf(c)); got != 4+lap {
			t.Fatalf("lap %d: %d writes recorded, want %d", lap, got, 4+lap)
		}
		if c.Tracker.TripCount() != 2+lap {
			t.Fatalf("lap %d: %d trips, want %d", lap, c.Tracker.TripCount(), 2+lap)
		}
	}
}

// A chain is one subject's. A third rule matches both the subject the two go round on and
// another; every commit of theirs wakes it about the other too, and none of those firings is
// tripped, because none of those commits changed the other subject.
func TestAChainIsOneSubjects(t *testing.T) {
	pace := time.Duration(0)
	w, e, c, said := throttled(t, &pace)
	w.write(ana, "demo.pr.zero", "{x: 1}")
	w.applyAs(ana, "demo", map[string]string{
		"ping":  fmt.Sprintf(goRound, "ping", "pong"),
		"pong":  fmt.Sprintf(goRound, "pong", "ping"),
		"watch": "condition:\n  subject: {path: \"demo.pr.*\", value: {kind: pr}}\naction:\n  patch: {seen: true}\n",
	})
	w.merge(ana, "demo.pr.two", "{kind: pr}")
	w.settle(e)
	for range 3 {
		w.merge(ana, "demo.pr.one", "{kind: pr, a: ping}")
		w.settle(e)
	}
	if c.Tracker.TripCount() == 0 {
		t.Fatal("nothing tripped: this shows nothing")
	}
	if strings.Contains(said.String(), "demo.pr.two") {
		t.Errorf("a firing about the subject nothing goes round on was tripped:\n%s", said)
	}
	if got := w.text("demo.pr.two"); got != "{kind: pr, seen: true}" {
		t.Errorf("the other subject is %s", got)
	}
}

// Where a firing's chain goes on from: the commit it matched at where that changed its
// subject and its rule has no gate that waits; nowhere otherwise.
func TestWhereAFiringsChainGoesOnFrom(t *testing.T) {
	pace := time.Duration(0)
	w, _, c, _ := throttled(t, &pace)
	w.write(ana, "demo.pr.zero", "{x: 1}")
	n := w.applyAs(ana, "demo", map[string]string{
		"plain": fmt.Sprintf(goRound, "ping", "pong"),
		"gated": "condition:\n  subject: {path: \"demo.pr.*\", value: {a: ping}}\ngates:\n- {mode: ask}\naction:\n  patch: {a: pong}\n",
	})
	one, two := entity.RefAt("demo", "pr", "one"), entity.RefAt("demo", "pr", "two")
	at := w.merge(ana, "demo.pr.one", "{a: ping}")
	rec := func(rule string, subject entity.Ref, matched int64) obligation.Record {
		return obligation.Record{Rev: queue.Rev{At: "demo", Rule: rule, N: n}, Subject: subject, Matched: matched}
	}
	// A commit no firing wrote: a chain goes on from it as it would begin, and nothing is read.
	if got := c.cause(rec("plain", one, at)); got != 0 {
		t.Errorf("a commit no firing wrote: the chain goes on from %d, want 0", got)
	}
	c.Tracker.Seed(at, causal.Link{Depth: 5, Chain: "before"})
	for _, k := range []struct {
		what string
		rec  obligation.Record
		want int64
	}{
		{"the commit changed the subject", rec("plain", one, at), at},
		{"the rule has a gate that waits", rec("gated", one, at), 0},
		{"the commit changed another subject", rec("plain", two, at), 0},
		{"the store cannot say what the commit changed", rec("plain", one, at+100), 0},
	} {
		if got := c.cause(k.rec); got != k.want {
			t.Errorf("%s: the chain goes on from %d, want %d", k.what, got, k.want)
		}
	}
	// A write goes one deeper than the commit its firing's chain goes on from; one made after
	// a task of the firing's ended begins a chain.
	c.Wrote(rec("plain", one, at), 9001, false)
	c.Wrote(rec("plain", one, at), 9002, true)
	c.Wrote(rec("gated", one, at), 9003, false)
	got := []string{}
	for _, r := range []int64{9001, 9002, 9003} {
		l, _ := c.Tracker.CauseOf(r)
		got = append(got, fmt.Sprintf("%d %s from %d", l.Depth, l.Chain, l.Parent))
	}
	sort.Strings(got)
	want := []string{"1 gated from 0", "1 plain from 0", fmt.Sprintf("6 plain from %d", at)}
	if !slices.Equal(got, want) {
		t.Errorf("recorded %v, want %v", got, want)
	}
}
