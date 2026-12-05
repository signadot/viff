package obligation

import (
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/trigger/design/kind"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
)

// kindReached is every state the model reaches, searched once for the tests here.
var kindReached = sync.OnceValue(func() []kind.Firing { return lp.Explore(kind.Model()).Reached() })

// WHAT A STEP READS IS WHAT THE MODEL SAYS IT READS. A step's proof takes each read the code
// marks (Saw) to be the model's fact, whatever expression the code hands in. Here that is
// checked: every state of the model, as far as a read of the record and its outside records
// can tell states apart, is written to a store as records, read by the engine's own view, and
// each accessor a step reads through must answer what the model's fact is there.
//
// No engine runs and nothing is waited for: the records are written by hand, as the flows
// listing's test writes them.
func TestWhatAViewSaysAtEveryStateOfTheModel(t *testing.T) {
	began := time.Now()
	// The states, as a view can tell them apart.
	seen := map[kind.Firing]bool{}
	var states []kind.Firing
	for _, s := range kindReached() {
		if !s.Rec {
			continue
		}
		p := kind.Firing{Rec: true, At: s.At, InHook: s.InHook, Canc: s.Canc, Pending: s.Pending, Out: s.Out, Runner: s.Runner,
			RNew: s.RNew, ROpen: s.ROpen, RHeld: s.RHeld, ROK: s.ROK, RBad: s.RBad, RCanc: s.RCanc, Susp: s.Susp, Cancelled: s.Cancelled}
		if !seen[p] {
			seen[p] = true
			states = append(states, p)
		}
	}

	// In an order that changes the suspensions and the outside records seldom.
	key := func(s kind.Firing) string {
		return fmt.Sprint(s.Cancelled, s.Susp, s.At, s.Out, s.Runner, s.RNew, s.ROpen, s.RHeld, s.ROK, s.RBad, s.RCanc, s.Canc, s.InHook, s.Pending)
	}
	sort.Slice(states, func(i, j int) bool { return key(states[i]) < key(states[j]) })
	t.Logf("%d states of the model, as a view can tell them apart; the search took %s", len(states), time.Since(began).Round(time.Millisecond))
	// Each part of them against a store of its own, together: a store's commits are most of
	// the time this takes.
	const parts = 8
	for i := 0; i < parts; i++ {
		part := states[i*len(states)/parts : (i+1)*len(states)/parts]
		t.Run(fmt.Sprint("part", i), func(t *testing.T) {
			t.Parallel()
			viewsSay(t, part)
		})
	}
}

// viewsSay writes each state as records, reads it by the engine's view, and asks every accessor.
func viewsSay(t *testing.T, states []kind.Firing) {
	w := newWorld(t)
	e := w.engine()
	shape := &Shape{Gates: []string{"a"}, Action: &Action{Writes: true}}
	live, dead := w.install(ana, "view-live", "review", shape), w.install(ana, "view-dead", "review", shape)
	if _, err := queue.Cancel(w.system, dead, ben); err != nil {
		t.Fatal(err)
	}
	suspended := map[queue.Rev]bool{}
	remove := func(ref entity.Ref) {
		if _, _, err := w.system.Write(entity.Write{At: ref.At(), Value: entity.Removed()}); err != nil {
			t.Fatal(err)
		}
	}
	put := func(ref entity.Ref, p entity.Payload) {
		remove(ref) // a write is laid over what stands
		entitytest.Set(t, w.system, ref, p)
	}
	// An ask's or a task's record is written only where it is not already as wanted: most
	// states differ from the one before in the firing's own record alone.
	stands := map[string]string{}
	outside := func(ref entity.Ref, want string, p entity.Payload) {
		at := ref.String()
		if was, ok := stands[at]; ok && was == want {
			return
		}
		stands[at] = want
		if p == nil {
			remove(ref)
			return
		}
		put(ref, p)
	}
	ask := map[kind.Out]string{kind.Created: "created", kind.InHand: "put", kind.Held: "held", kind.EndedOK: "proceed",
		kind.EndedBad: "deny", kind.EndedCancelled: "withdrawn"}
	status := map[kind.Out]string{kind.Created: "created", kind.InHand: "running", kind.EndedOK: "done", kind.EndedBad: "failed",
		kind.EndedCancelled: "cancelled"}

	// No record: nothing stands, and a step reads that.
	if v, ok, err := e.view(Record{Rev: live, Subject: entity.RefAt(chartersSubjects(live.At), "nobody"), Matched: 7}.ID()); err != nil || ok || v.stands(ok) {
		t.Errorf("no record: stands=%v err=%v", ok, err)
	}

	checked := 0
	for _, s := range states {
		rev := live
		if s.Cancelled {
			rev = dead
		}
		r := Record{Rev: rev, Subject: entity.RefAt(chartersSubjects(rev.At), "s"), Matched: 7, Holding: true, Pending: s.Pending}
		// Where it is.
		switch {
		case s.At == kind.Gate && !s.InHook && !s.Canc:
			r.At = Gate
		case s.At == kind.Gate:
			t.Errorf("the model has a record at its gate in a hook, which no record can say: %+v", s)
			continue
		case s.Canc && !s.InHook:
			t.Errorf("the model has a record at an onCancelled and not in a hook, which no record can say: %+v", s)
			continue
		case s.Canc:
			r.At = ".onCancelled"
		case s.InHook:
			r.At = ".onDone"
		}
		// What it names, and those records.
		if s.At == kind.Gate {
			if s.Runner {
				t.Errorf("the model has a runner named at a gate, which no record can say: %+v", s)
				continue
			}
			var all []kind.Out
			if s.Out != kind.None {
				all = append(all, s.Out)
			}
			for _, o := range []struct {
				is bool
				as kind.Out
			}{{s.RNew, kind.ToCreate}, {s.ROpen, kind.Created}, {s.RHeld, kind.Held}, {s.ROK, kind.EndedOK}, {s.RBad, kind.EndedBad}, {s.RCanc, kind.EndedCancelled}} {
				if o.is {
					all = append(all, o.as)
				}
			}
			for i, o := range all {
				id := fmt.Sprintf("view-%d-%d", rev.N, i)
				r.Outside = append(r.Outside, id)
				if o == kind.ToCreate {
					outside(askRef(id), "", nil)
				} else {
					outside(askRef(id), ask[o], entity.Obj{"status": ask[o]}.Payload())
				}
			}
		} else if s.Out != kind.None {
			if s.Out == kind.Held || s.RNew || s.ROpen || s.RHeld || s.ROK || s.RBad || s.RCanc {
				t.Errorf("the model has a task held as an ask is, or other asks at an action, which no record can say: %+v", s)
				continue
			}
			id := r.TaskID()
			r.Outside = []string{id}
			if s.Out == kind.ToCreate {
				if s.Runner {
					t.Errorf("the model has a runner named on a task not made: %+v", s)
					continue
				}
				outside(mirror.Ref(id), "", nil)
			} else {
				p := entity.Obj{"status": status[s.Out]}
				if s.Runner {
					p["runner"] = "r1"
				}
				outside(mirror.Ref(id), fmt.Sprint(status[s.Out], s.Runner), p.Payload())
			}
		} else if s.Runner {
			t.Errorf("the model has a runner named and no task: %+v", s)
			continue
		}
		entitytest.Set(t, w.system, r.Ref(), entity.Raw(r.payload()))
		if suspended[rev] != s.Susp {
			w.suspend(rev, s.Susp)
			suspended[rev] = s.Susp
		}

		v, ok, err := e.view(r.ID())
		if err != nil {
			t.Fatal(err)
		}
		if !v.stands(ok) {
			t.Errorf("%+v: the record does not stand", s)
			continue
		}
		checked++
		if got := v.firing(); got != s {
			t.Errorf("the store read as the model's facts is\n  %+v\nand the state written was\n  %+v", got, s)
			continue
		}
		type read struct {
			name      string
			got, want bool
		}
		reads := []read{
			{"isCancelled", v.isCancelled(), s.Cancelled},
			{"isCovered", v.isCovered(), s.Susp},
			{"atGate", v.atGate(), kind.AtGate(s.At)},
			{"pending", v.pending(), s.Pending},
			{"inHook", v.inHook(), s.InHook},
			{"atCanc", v.atCanc(), s.Canc},
			{"created", v.created(), kind.IsCreated(s.Out)},
			{"started", v.started(), !kind.IsNone(s.Out)},
			{"toCreate", v.toCreate(), kind.IsToCreate(s.Out)},
			{"open", v.open(), kind.IsOpen(s.Out)},
			{"heldBySuspension", v.heldBySuspension(), kind.IsHeld(s.Out)},
			{"ended", v.ended(), kind.HasEnded(s.Out)},
			{"endedOK", v.endedOK(), kind.IsEndedOK(s.Out)},
			{"endedBad", v.endedBad(), kind.IsEndedBad(s.Out)},
			{"endedCancelled", v.endedCancelled(), kind.IsEndedCancelled(s.Out)},
			{"restEnded", v.restEnded(), !s.RNew && !s.ROpen && !s.RHeld},
			{"restBad", v.restBad(), s.RBad},
			{"restOK", v.restOK(), !s.RBad && !s.RCanc},
			{"restOpen", v.restOpen(), s.ROpen},
			{"restAllowed", v.restAllowed(), s.ROK},
			{"restHeld", v.restHeld(), s.RHeld},
		}
		if len(v.out) > 0 { // read only of a record that names something
			reads = append(reads, read{"runnerNamed", v.runnerNamed(), s.Runner})
		}
		// Of one named other ask: so of some other, where it is so of this one; and where it
		// is so of some other, it is so of one that can be named.
		newAt, openAt := false, false
		for i := 0; i <= len(v.out); i++ {
			newAt, openAt = newAt || v.restNewAt(i), openAt || v.restOpenAt(i)
		}
		reads = append(reads, read{"restNewAt, of some one", newAt, s.RNew}, read{"restOpenAt, of some one", openAt, s.ROpen})
		for _, rd := range reads {
			if rd.got != rd.want {
				t.Errorf("%s reads %v where the model's fact is %v, at %+v", rd.name, rd.got, rd.want, s)
			}
		}
	}
	if checked != len(states) {
		t.Errorf("%d of %d states read", checked, len(states))
	}
}

// The same of the mark that a position's writes were made, which a step reads beside the
// record (Engine.made): whether it stands, whether it carries a trouble or derives, and
// whether this engine has made the derives.
func TestWhatAViewSaysOfTheMarkAtEveryStateOfTheModel(t *testing.T) {
	seen := map[kind.Firing]bool{}
	var states []kind.Firing
	for _, s := range kindReached() {
		if !s.Rec {
			continue
		}
		p := kind.Firing{Rec: true, At: s.At, InHook: s.InHook, Canc: s.Canc, Pending: s.Pending, Acked: s.Acked, Skipped: s.Skipped, DNow: s.DNow}
		// What the derives are is the mark's to say, and a mark with a trouble carries none.
		p.Bare = s.Bare || !s.Acked || s.Skipped
		if !seen[p] {
			seen[p] = true
			states = append(states, p)
		}
	}
	w := newWorld(t)
	rev := w.install(ana, "view-mark", "review", &Shape{Gates: []string{"a"}, Action: &Action{Writes: true}})
	subject := entity.RefAt(chartersSubjects(rev.At), "s")
	w.touch(subject, true)
	for _, s := range states {
		r := Record{Rev: rev, Subject: subject, Matched: 7, Holding: true, Pending: s.Pending}
		switch {
		case s.At == kind.Gate:
			r.At = Gate
		case s.Canc:
			r.At = ".onCancelled"
		case s.InHook:
			r.At = ".onDone"
		}
		entitytest.Set(t, w.system, r.Ref(), entity.Raw(r.payload()))
		if _, _, err := w.system.Write(entity.Write{At: r.markAt(), Value: entity.Removed()}); err != nil {
			t.Fatal(err)
		}
		if s.Acked {
			mark := entity.Obj{}
			if s.Skipped {
				mark["trouble"] = "it could not be worked out"
			} else if !s.Bare {
				mark["derives"] = []any{entity.Obj{"at": derivedAt(r).String(), "value": 1}}
			}
			if _, _, err := w.system.Write(entity.Write{At: r.markAt(), Value: mark.Payload()}); err != nil {
				t.Fatal(err)
			}
		}
		e := w.engine() // what an engine has made is its own, and lost with it
		if s.DNow {
			e.derived = map[string]bool{e.derivedKey(r): true}
		}
		v, ok, err := e.view(r.ID())
		if err != nil || !ok {
			t.Fatalf("%+v: stands=%v err=%v", s, ok, err)
		}
		if err := e.made(v); err != nil {
			t.Fatal(err)
		}
		for _, rd := range []struct {
			name      string
			got, want bool
		}{
			{"acked", v.acked(), s.Acked},
			{"skipped", v.skipped(), s.Skipped},
			{"bare", v.bare(), s.Bare},
			{"derivedNow", v.derivedNow(), s.DNow},
		} {
			if rd.got != rd.want {
				t.Errorf("%s reads %v where the model's fact is %v, at %+v", rd.name, rd.got, rd.want, s)
			}
		}
	}
	t.Logf("%d states of the model, as a read of the mark can tell them apart", len(states))
}
