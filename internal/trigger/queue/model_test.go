package queue

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/trigger/design/revisions"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// THE CODE DOES WHAT THE MODEL DOES. The model of docs/platform/engine.md (design/revisions) is
// searched whole, and every step it can take from every state it can reach is taken here
// against the real store, by the code where the step is the code's and by the test where it is
// the world's. After each step the store is read back and must say what the model's state
// says. And in every state reached, what the model does not allow is asked of the code, which
// must refuse it.
//
// What the model has that this package does not is the engine's cursor and its firing
// obligation records. A stand-in plays them with this package's own reads: a commit is matched
// under whatever Standing says stood at it, and a record is taken under that revision in a
// write conditional on NotCancelled. So the join the design names, "the revision a firing is
// taken under, and whether that revision is cancelled", is what is exercised.

// run is one charter driven along one path of the model.
type run struct {
	t      *testing.T
	system entity.Store
	q      *Queue // nil while the engine is down
	pass   bool   // what the check says of the next request
	at     string
	base   int64 // the queue's requests before this run's
	// matchedAt is a commit at which the rule matched and which the cursor is still behind,
	// 0 where there is none; cursor is the last commit it has passed.
	matchedAt int64
	// taken says that commit is taken for the rule and subject: with the engine's record of
	// the two, which this package does not have.
	taken bool
}

func (r *run) rev(n uint8) Rev { return Rev{At: r.at, Rule: "review", N: r.base + int64(n)} }

func (r *run) record(n uint8) entity.Ref { return entity.RefAt("records", r.at, fmt.Sprint(n)) }

func (r *run) content(n int) entity.Payload {
	return entity.Obj{"action": fmt.Sprintf("as request %d wrote it", n)}.Payload()
}

// stoodAt is which of the run's two revisions stood at a commit, 0 for neither.
func (r *run) stoodAt(commit int64) uint8 {
	r.t.Helper()
	snap, err := r.system.AsOf(commit, Slices()...)
	if err != nil {
		r.t.Fatal(err)
	}
	stood, err := Standing(snap)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, rev := range stood {
		if rev.At == r.at {
			return uint8(rev.N - r.base)
		}
	}
	return 0
}

// take brings a step of the model about, and reports whether it happened.
func (r *run) take(step string) bool {
	r.t.Helper()
	t := r.t
	add := func(req Request) bool {
		n, err := Add(r.system, ana, req)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return n > r.base
	}
	process := func(pass bool) bool {
		if r.q == nil {
			return false
		}
		r.pass = pass
		_, did, _, err := r.q.Step()
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return did
	}
	cancel := func(n uint8) bool {
		landed, err := Cancel(r.system, r.rev(n), ben)
		return err == nil && landed
	}
	ends := func(n uint8) bool {
		if _, ok, _ := r.system.Get(r.record(n)); !ok {
			return false
		}
		entitytest.Set(t, r.system, r.record(n), nil)
		return true
	}
	added, _ := r.added()
	switch step {
	case "Add":
		return add(Request{Kind: Apply, At: r.at, Charters: map[string]Charter{r.at: {Rules: map[string]entity.Payload{"review": r.content(added + 1)}}}})
	case "AddUninstall":
		return add(Request{Kind: Uninstall, At: r.at})
	case "AddUninstallCancel":
		return add(Request{Kind: Uninstall, At: r.at, Cancel: true})
	case "ApplyNext":
		return process(true)
	case "RejectNext":
		return process(false)
	case "Match":
		// A commit lands at which the rule matches: a write of a subject, by the world.
		_, rev, err := r.system.Write(entity.Write{At: entity.RefAt("subjects", r.at).At(), Value: entity.Obj{"touched": r.system.(interface{ Rev() int64 }).Rev()}.Payload()})
		if err != nil {
			t.Fatal(err)
		}
		r.matchedAt = rev
		return true
	case "Take":
		// A record under the revision that stood at the commit matched, where the commit is
		// not taken already and the revision is not cancelled. The cursor stays behind it.
		if r.q == nil || r.matchedAt == 0 || r.taken {
			return false
		}
		n := r.stoodAt(r.matchedAt)
		if n == 0 {
			t.Fatalf("Take: nothing stood at the commit matched")
		}
		if committed, _, err := r.system.Write(entity.Write{At: r.record(n).At(), Value: entity.Obj{"revision": r.rev(n).String()}.Payload(),
			When: []entity.Require{r.rev(n).NotCancelled()}}); err != nil {
			t.Fatal(err)
		} else if !committed {
			return false
		}
		r.taken = true
		return true
	case "Pass":
		// The cursor passes the commit, once it is taken or its revision is cancelled.
		if r.q == nil || r.matchedAt == 0 {
			return false
		}
		if !r.taken {
			if gone, err := Cancelled(r.system, r.rev(r.stoodAt(r.matchedAt))); err != nil || !gone {
				return false
			}
		}
		r.matchedAt, r.taken = 0, false
		return true
	case "Cancel1":
		return cancel(1)
	case "Cancel2":
		return cancel(2)
	case "Ends1":
		return ends(1)
	case "Ends2":
		return ends(2)
	case "See":
		return true // an observation: checked in every state (see)
	case "Crash(engine)":
		r.q = nil
		return true
	case "New(engine)":
		r.q = &Queue{System: r.system, Check: func(Checking) error {
			if r.pass {
				return nil
			}
			return errors.New("the check says no")
		}}
		return true
	}
	t.Fatalf("the model has a step %q that the test does not know how to bring about", step)
	return false
}

func (r *run) added() (int, revisions.Kind) {
	r.t.Helper()
	n, kind2 := 0, revisions.Apply
	for i := int64(1); i <= 2; i++ {
		req, _, ok, err := request(r.system, r.base+i)
		if err != nil {
			r.t.Fatal(err)
		}
		if !ok {
			break
		}
		n++
		if i == 2 && req.Kind == Uninstall {
			kind2 = revisions.Uninstall
			if req.Cancel {
				kind2 = revisions.UninstallCancel
			}
		}
	}
	return n, kind2
}

// read is the model's state as the store says it: every fact the model keeps that is not a
// ghost.
func (r *run) read() revisions.Charter {
	r.t.Helper()
	t := r.t
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var s revisions.Charter
	s.Up = r.q != nil
	added, kind2 := r.added()
	s.Added, s.Kind2 = uint8(added), kind2
	done, err := Processed(r.system)
	must(err)
	s.Processed = uint8(done - r.base)
	out := func(n uint8) revisions.Outcome {
		a, ok, err := Answered(r.system, r.base+int64(n))
		must(err)
		switch {
		case !ok:
			return revisions.Unprocessed
		case a.Outcome == Applied:
			return revisions.Applied
		}
		return revisions.Rejected
	}
	s.Out1, s.Out2 = out(1), out(2)
	hs, err := Heads(r.system)
	must(err)
	if n, ok := hs[r.at].Rules["review"]; ok {
		s.Head = uint8(n - r.base)
	}
	s.C1, err = Cancelled(r.system, r.rev(1))
	must(err)
	s.C2, err = Cancelled(r.system, r.rev(2))
	must(err)
	_, s.R1, err = r.system.Get(r.record(1))
	must(err)
	_, s.R2, err = r.system.Get(r.record(2))
	must(err)
	s.Taken = r.taken
	if r.matchedAt != 0 {
		s.Matched = r.stoodAt(r.matchedAt)
	}
	return s
}

// facts is a model state without its ghosts, which say what has been seen and are not kept.
func facts(s revisions.Charter) revisions.Charter {
	return revisions.Charter{Up: s.Up, Added: s.Added, Processed: s.Processed, Kind2: s.Kind2, Out1: s.Out1, Out2: s.Out2,
		Head: s.Head, C1: s.C1, C2: s.C2, R1: s.R1, R2: s.R2, Matched: s.Matched, Taken: s.Taken}
}

// see asks the code what the model's observer notes, in the state s, and what the model does
// not allow there.
func (r *run) see(s revisions.Charter) {
	r.t.Helper()
	t := r.t
	// The cursor: behind the commit matched where there is one, and at the head otherwise.
	cursor := r.system.(interface{ Rev() int64 }).Rev()
	if r.matchedAt != 0 {
		cursor = r.matchedAt - 1
	}
	stood, err := Standing(r.system)
	if err != nil {
		t.Fatal(err)
	}
	for n := uint8(1); n <= 2; n++ {
		rev := r.rev(n)
		standing := false
		for _, st := range stood {
			standing = standing || st == rev
		}
		if standing != s.Standing(n) {
			t.Errorf("%s standing = %v, and the model says %v", rev, standing, s.Standing(n))
		}
		carried := s.R1
		if n == 2 {
			carried = s.R2
		}
		was := s.C1
		if n == 2 {
			was = s.C2
		}
		want := s.Ruled(n) && !s.Standing(n) && !carried && (s.Matched != n || was) // as the model's See
		if done, err := Done(r.system, rev, cursor, func() (bool, error) { return carried, nil }); err != nil || done != want {
			t.Errorf("%s done = %v, %v; the model says %v, in %+v", rev, done, err, want, s)
		}
		// A cancel the model does not allow: of a revision whose request did not apply the
		// rule, which is refused, or of one cancelled already, which changes nothing.
		if !s.Ruled(n) {
			if landed, err := Cancel(r.system, rev, ben); err == nil || landed {
				t.Errorf("cancelling %s, which was not applied: landed=%v err=%v, want it refused", rev, landed, err)
			}
		} else if was {
			if landed, err := Cancel(r.system, rev, ben); err != nil || landed {
				t.Errorf("cancelling %s again: landed=%v err=%v, want nothing done", rev, landed, err)
			}
		}
	}
	// A processor with nothing queued does nothing.
	if r.q != nil && s.Processed == s.Added {
		if _, did, _, err := r.q.Step(); err != nil || did {
			t.Errorf("a step with nothing queued: did=%v err=%v", did, err)
		}
	}
}

// drain answers whatever the run left queued, so that the next run starts with the queue
// processed.
func (r *run) drain() {
	r.t.Helper()
	q := &Queue{System: r.system, Check: func(Checking) error { return errors.New("left over") }}
	for {
		_, did, _, err := q.Step()
		if err != nil {
			r.t.Fatal(err)
		}
		if !did {
			break
		}
	}
	// And the run's charter is taken away, which nothing but a test does: every run then
	// reads a store of one charter, however many came before it.
	for _, ref := range []entity.Ref{headRef(r.at), r.rev(1).mark(), r.rev(2).mark(), r.record(1), r.record(2), entity.RefAt("subjects", r.at)} {
		if _, _, err := r.system.Write(entity.Write{At: ref.At()}); err != nil {
			r.t.Fatal(err)
		}
	}
}

type hop struct {
	step string
	to   revisions.Charter
}

func TestTheCodeDoesWhatTheModelDoes(t *testing.T) {
	m := revisions.Model()
	res := lp.Explore(m)
	// A shortest way to every state.
	way := map[revisions.Charter][]hop{m.Init: nil}
	order := []revisions.Charter{m.Init}
	for i := 0; i < len(order); i++ {
		s := order[i]
		for _, mv := range res.Moves(m, s) {
			if _, seen := way[mv.To]; !seen {
				way[mv.To] = append(append([]hop{}, way[s]...), hop{mv.Step, mv.To})
				order = append(order, mv.To)
			}
		}
	}
	type edge struct {
		from revisions.Charter
		step string
	}
	covered := map[edge]bool{}
	visited := map[revisions.Charter]bool{}
	var system entity.Store
	runs, steps, edges := 0, 0, 0
	began := time.Now()
	// Deepest first, so that a run to a far state covers the near ones on its way.
	for i := len(order) - 1; i >= 0; i-- {
		s := order[i]
		moves := res.Moves(m, s)
		edges += len(moves)
		if os.Getenv("VIFF_MODEL_EVERY_RUN") == "" {
			// Every state, and not every step from every state: the way to this one, where
			// no run has been through it. Every step from every state takes five minutes,
			// and is asked for by name: VIFF_MODEL_EVERY_RUN=1.
			moves = nil
			if !visited[s] {
				moves = []lp.Move[revisions.Charter]{{}}
			}
		}
		for _, mv := range moves {
			path := way[s]
			if mv.Step != "" {
				if covered[edge{s, mv.Step}] {
					continue
				}
				path = append(append([]hop{}, way[s]...), hop{mv.Step, mv.To})
			}
			if runs%20 == 0 {
				// A new store now and then: the test's requests are never removed, and a
				// store's commits slow as it grows (docs/platform/engine.md).
				system = entity.As(entitytest.OpenStore(t), entity.SystemDefault)
				// The permission records are kept in memory, as viffd keeps them.
				if err := entity.Track(t.Context(), system); err != nil {
					t.Fatal(err)
				}
				if err := Init(system); err != nil {
					t.Fatal(err)
				}
			}
			base, err := Processed(system)
			if err != nil {
				t.Fatal(err)
			}
			r := &run{t: t, system: system, at: fmt.Sprintf("m%d", runs), base: base}
			r.take("New(engine)") // the model starts with the engine up
			runs++
			from := m.Init
			visited[from] = true
			for i, h := range path {
				if !r.take(h.step) {
					t.Fatalf("run %d: %s could not be brought about at step %d of %v", runs, h.step, i, names(path))
				}
				if got, want := r.read(), facts(h.to); got != want {
					t.Fatalf("run %d: after %v the store says\n  %+v\nand the model\n  %+v", runs, names(path[:i+1]), got, want)
				}
				r.see(h.to)
				covered[edge{from, h.step}] = true
				from = h.to
				visited[from] = true
				steps++
			}
			r.drain()
			if t.Failed() {
				t.Fatalf("run %d: %v", runs, names(path))
			}
		}
	}
	if len(visited) != len(order) {
		t.Errorf("%d of %d states were reached against the store", len(visited), len(order))
	}
	t.Logf("%s", time.Since(began).Round(time.Second))
	t.Logf("%d states, %d steps between them; %d runs, %d steps taken against the store", len(order), edges, runs, steps)
	if len(order) != res.States {
		t.Errorf("reached %d states and the search found %d", len(order), res.States)
	}
}

func names(path []hop) []string {
	var out []string
	for _, h := range path {
		out = append(out, h.step)
	}
	return out
}
