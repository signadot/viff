package lp

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Driving is running the code from its model: the model says what the world
// may do and in what order, each of those things is brought about in a real
// world built for the purpose, and what the code then does, as its markers
// report it, must be what the model allows.
//
// Only what comes from outside is brought about. The code takes its own
// steps, through its own dispatch: a driver that called the function a step
// is marked in would skip whatever decides to call it, which is where the
// step's condition often is.

// Entry is one way the world comes into the code: a step of the model's that
// is not the code's own, and how to bring it about in a world W.
type Entry[W any, K comparable] struct {
	Name string // the model's step
	// Do brings it about for the thing named by key. It answers false where
	// it cannot be, the world being as it is: the path is then left there.
	Do   func(w W, key K) bool
	mark func(key K) // says the step was taken, where bringing it about is all there is to it
	must []string    // steps the code must not be left able to take, once it has gone quiet after this
}

// Musts is steps of the code's own that must follow something brought about.
type Musts []string

// Must says what must follow an entry: once the entry is brought about and
// the code has gone quiet, the code is not to be found able to take any of
// these steps and not having taken it. "The subject comes to match: the rule
// fires." It is said of the entry, where a test would say it, and it binds
// only where the model says the step can be taken: a rule whose claim stands
// is not required to fire, and is required to once the claim comes off, by
// whichever entry leaves it so.
//
// A step is required where it can be taken in every state the model may be
// in, and what its caller owes (Model.Requires) holds in each. Where what
// the code has not reported leaves that open, nothing is required: what the
// model may suppose done silently weakens what it can demand
// (Driver.Silent).
func Must[S any, K comparable](steps ...StepOf[S, K]) Musts {
	var out Musts
	for _, st := range steps {
		out = append(out, st.Name)
	}
	return out
}

func musts(ms []Musts) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m...)
	}
	return out
}

// Enter is an entry for a step of the world's: bringing it about is the step.
func Enter[S any, K comparable, W any](step StepOf[S, K], do func(w W, key K) bool, must ...Musts) Entry[W, K] {
	return Entry[W, K]{Name: step.Name, Do: do, mark: func(key K) { step.Begin(key).End() }, must: musts(must)}
}

// Cause is an entry for a step of the code's own that waits on something from
// outside, which the model does not have as a step: a rule fires because its
// subject came to match. Bringing that about is not the step; the code takes
// the step, and marks it.
func Cause[S any, K comparable, W any](step StepOf[S, K], do func(w W, key K) bool, must ...Musts) Entry[W, K] {
	return Entry[W, K]{Name: step.Name, Do: do, must: musts(must)}
}

// EnterAs is an entry for a step nobody writes, by its name: the Crash or the
// New of a process. Do says it happened, with Gone or with what the new one
// says of itself.
func EnterAs[W any, K comparable](name string, do func(w W, key K) bool, must ...Musts) Entry[W, K] {
	return Entry[W, K]{Name: name, Do: do, must: musts(must)}
}

// Driver drives the code of one model in worlds of one kind.
type Driver[S comparable, K comparable, W any] struct {
	Model   Model[S]
	Marked  []AnyFact[S] // the facts the code marks
	Entries []Entry[W, K]
	// Also is the steps that happen in this world with nobody bringing them
	// about, besides the steps of the model's own processes: an engine that
	// starts loads its rules and opens. Every other step of the world's, and
	// every other assumed one, cannot happen here and is left out.
	Also []string
	// Silent is the steps of the model's own processes that the code does
	// not mark. Every other such step is taken only when the code says so:
	// a run that does not report one did not take it. So a step that is
	// marked cannot be supposed done to excuse the code, and one listed here
	// can, and cannot be required (Must).
	Silent []string
	// NoMust leaves out what the entries say must follow them: the run is
	// then checked only for doing nothing the model does not allow.
	NoMust bool
	// Idle, where it is set, is how the code is known to have done all it
	// will: nothing is held and nothing is on a line (lp.Hold, Line.Put),
	// and Idle says the rest of this world is still too: say, that the
	// store has handed its watchers everything written. A package that
	// sets it has said where its work is taken up and put down.
	Idle func(w W) bool
	// Patience is how long the code is waited for to be idle before the
	// path is failed, saying what is still out. Five seconds if not set.
	Patience time.Duration
	// Quiet, where Idle is not set, is how long nothing must be reported
	// for the code to be taken to have done all it will: a guess.
	Quiet time.Duration
}

// Premises is what a driven run rests on and does not show: the model's, as
// this world can run it, and what the driver supposes of the code. How deep
// the paths went (Paths, Orders) is the caller's, and the caller says it.
func (d Driver[S, K, W]) Premises() []string {
	out := d.here().Premises()
	if len(d.Silent) > 0 {
		out = append(out, "supposed done where the code does not say, since it does not mark them: "+strings.Join(d.Silent, ", "))
	}
	if d.NoMust {
		out = append(out, "nothing is required to follow what is brought about: a run is checked only for doing nothing the model does not allow")
	}
	if d.Idle == nil {
		out = append(out, fmt.Sprintf("the code is taken to have done all it will after %v of saying nothing: a guess", d.Quiet))
	}
	return out
}

// here is the model as this world can run it.
func (d Driver[S, K, W]) here() Model[S] {
	m := d.Model
	m.Only = append([]string{}, d.Also...)
	for _, e := range d.Entries {
		m.Only = append(m.Only, e.Name)
		if e.mark != nil {
			m.Said = append(m.Said, e.Name) // it happens when it is brought about, and not otherwise
		}
	}
	for _, st := range append(append([]*Step[S]{}, d.Model.Steps...), d.Model.Assumes...) {
		if st.proc != nil && st.proc != World {
			m.Only = append(m.Only, st.Name)
			if !slices.Contains(d.Silent, st.Name) {
				m.Said = append(m.Said, st.Name)
			}
		}
	}
	return m
}

// Path is entries in an order the model allows.
type Path []int

// Paths is, for every different place the model can be brought to by at most
// depth entries, one shortest way of bringing it there. A place is the set of
// states the model may be in once the code has done what it will.
//
// Two orders of the same entries that leave the model in one place are one
// path here, and are not one thing to the code: a subject that comes to match
// again before its task is launched, and after. Orders is every order.
func (d Driver[S, K, W]) Paths(depth int) []Path { return d.paths(depth, false) }

// Orders is every order of at most depth entries that the model allows. It
// is many more than Paths, and is what to ask for where the order things
// arrive in is what is in question.
func (d Driver[S, K, W]) Orders(depth int) []Path { return d.paths(depth, true) }

func (d Driver[S, K, W]) paths(depth int, every bool) []Path {
	m := d.here()
	r := Explore(m)
	steps := m.AllSteps()
	entry := map[int]int{} // a step's index -> its entry's
	for i, st := range steps {
		for j, e := range d.Entries {
			if e.Name == st.Name {
				entry[i] = j
			}
		}
	}
	settle := func(c map[S]bool) map[S]bool { // what the code may do with nothing brought about
		out, work := map[S]bool{}, []S{}
		for s := range c {
			out[s] = true
			work = append(work, s)
		}
		for len(work) > 0 {
			s := work[len(work)-1]
			work = work[:len(work)-1]
			for _, ed := range r.next[s] {
				if _, is := entry[ed.step]; !is && !out[ed.to] {
					out[ed.to] = true
					work = append(work, ed.to)
				}
			}
		}
		return out
	}
	name := func(c map[S]bool) string {
		var ss []string
		for s := range c {
			ss = append(ss, fmt.Sprint(s))
		}
		sort.Strings(ss)
		return strings.Join(ss, "|")
	}
	type at struct {
		path Path
		set  map[S]bool
	}
	start := settle(map[S]bool{m.Init: true})
	seen := map[string]bool{name(start): true}
	level := []at{{nil, start}}
	var out []Path
	for n := 0; n < depth; n++ {
		var next []at
		for _, a := range level {
			for j := range d.Entries {
				to := map[S]bool{}
				for s := range a.set {
					for _, ed := range r.next[s] {
						if entry[ed.step] == j && d.Entries[j].Name == steps[ed.step].Name {
							to[ed.to] = true
						}
					}
				}
				if len(to) == 0 {
					continue
				}
				to = settle(to)
				if k := name(to); every || !seen[k] {
					seen[k] = true
					p := append(append(Path{}, a.path...), j)
					next = append(next, at{p, to})
					out = append(out, p)
				}
			}
		}
		level = next
	}
	return out
}

// Name is a path as the names of its entries.
func (d Driver[S, K, W]) Name(p Path) string {
	var ns []string
	for _, j := range p {
		ns = append(ns, d.Entries[j].Name)
	}
	return strings.Join(ns, ", ")
}

// Driven is what came of driving one path.
type Driven struct {
	Outcome
	// Stopped is how many entries were brought about before one could not
	// be; it is the path's length where all were.
	Stopped int
	Events  []Event
}

// Run brings about a path's entries in w, one at a time, waiting each time
// for the code to go quiet, and sets what the markers reported of the thing
// named by key beside the model as this world can run it.
func (d Driver[S, K, W]) Run(w W, key K, p Path) Driven {
	var mu sync.Mutex
	var events []Event
	stop := Tap(func(e Event) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	})
	out := Driven{Stopped: len(p)}
	var stuck []string
	quiet := func() {
		if d.Idle == nil {
			for last, since := Seq(), time.Now(); time.Since(since) < d.Quiet; time.Sleep(time.Millisecond) {
				if now := Seq(); now != last {
					last, since = now, time.Now()
				}
			}
			return
		}
		// Nothing out, the world still, and nothing taken while it was
		// asked: then nothing is in hand and nothing can start by itself.
		patience := d.Patience
		if patience == 0 {
			patience = 5 * time.Second
		}
		for since := time.Now(); ; time.Sleep(100 * time.Microsecond) {
			idle, gen, held := Idle()
			if idle && d.Idle(w) {
				if again, gen2, _ := Idle(); again && gen2 == gen {
					return
				}
				continue
			}
			if time.Since(since) > patience {
				if len(held) == 0 {
					held = []string{"nothing is held; the world is not still"}
				}
				stuck = held
				return
			}
		}
	}
	m := d.here()
	r := Explore(m)
	steps := m.AllSteps()
	// stands is where the model may be, by what has been reported so far.
	stands := func() (Outcome, map[S]bool) {
		mu.Lock()
		so := slices.Clone(events)
		mu.Unlock()
		for _, run := range Sort(so).Runs {
			if run.Key == fmt.Sprint(key) {
				return r.follow(m, d.Marked, run.Events, ByTest)
			}
		}
		return Outcome{}, map[S]bool{m.Init: true}
	}
	var owed []Finding
	quiet()
	if stuck != nil {
		owed = append(owed, Finding{nil, "the code was not at rest before anything was brought about: " + strings.Join(stuck, "; ")})
		p = nil
	}
	for i, j := range p {
		e := d.Entries[j]
		mu.Lock()
		before := len(events)
		mu.Unlock()
		if e.mark != nil {
			e.mark(key) // ahead of what it brings about
		}
		if !e.Do(w, key) {
			mu.Lock()
			events = events[:before] // it was not brought about: it was not taken
			mu.Unlock()
			out.Stopped = i
			break
		}
		quiet()
		if stuck != nil {
			owed = append(owed, Finding{[]string{e.Name}, fmt.Sprintf(
				"the code did not come to rest after %s: %s", e.Name, strings.Join(stuck, "; "))})
			out.Stopped = i + 1
			break
		}
		if len(e.must) == 0 || d.NoMust {
			continue
		}
		so, at := stands()
		if len(so.Findings) > 0 || len(at) == 0 {
			continue // it has left the model: that is the finding
		}
		for _, st := range steps {
			if !slices.Contains(e.must, st.Name) {
				continue
			}
			// Nothing is required where its caller may not have made true
			// what it owes: the code is not asked to take it there.
			req, owes := m.Requires[st.Name]
			can := true
			for s := range at {
				t := s
				can = can && (!owes || req.Holds(s)) && st.Do(&t)
			}
			if can {
				owed = append(owed, Finding{[]string{st.Name}, fmt.Sprintf(
					"%s: can be taken and was not: the code went quiet after %s without it", st.Name, e.Name)})
			}
		}
	}
	stop()
	mu.Lock()
	defer mu.Unlock()
	out.Events = events
	for _, run := range Sort(slices.Clone(events)).Runs {
		if run.Key == fmt.Sprint(key) {
			out.Outcome = r.Follow(m, d.Marked, run.Events, ByTest)
		}
	}
	out.Findings = append(out.Findings, owed...)
	return out
}
