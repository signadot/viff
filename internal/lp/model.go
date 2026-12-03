package lp

import (
	"fmt"
	"slices"
	"sort"
)

// Model is one concern: its state, where each part of it lives, what may
// happen to it, and what is always true of it.
type Model[S comparable] struct {
	Name   string
	Init   S
	Facts  []AnyFact[S]
	Steps  []*Step[S]
	Always []Statement[S]

	// Assumes is steps that are not this concern's to take. They say what it
	// supposes others may do to the facts it shares with them, and nothing
	// about how. Alone, the model is explored with them. Joined to the
	// concern that does those things, they are not taken: each thing the
	// other does to a shared fact must be one of them (Join).
	Assumes []*Step[S]

	// Creates is the step by which one of what this model is about comes to
	// be: a firing, for a run of a task. What the step is taken from is
	// nothing: the model's Init. A recording of the code is cut at it.
	Creates *Step[S]

	// Given is statements this concern does not show and rests on: another
	// concern's to keep true. Alone, the model is explored only through
	// states where they hold. Joined to that concern, they are checked, with
	// nothing assumed (Join).
	Given []Statement[S]

	// Requires is what a step's caller owes where it enters: by the step's
	// name, a statement that whoever calls the code of the step has made
	// true, and that the code of the step does not look at. The code of a
	// step is asked to take it only where the model can from the states
	// where this holds, and is not required to elsewhere (Must). Exploring
	// does not show it: it is a premise of whatever is found (Premises). A
	// run shows it where the run takes the step: Follow finds a step taken
	// where what its caller owes cannot hold.
	Requires map[string]Statement[S]

	// Dies says what a process's death takes with it beyond its own memory: a
	// task that ran inside it, say. Its memory need not be mentioned.
	Dies map[*Process]func(*S)

	// Said, where it is set, is the names of steps that are only ever taken
	// when something says so: a run that does not mark one did not take it.
	// A driver sets it to what it brings about itself (Drive), so that what
	// the code does cannot be explained by a thing that was not done to it.
	Said []string

	// As is who this model is, to a concern that supposes things of a party
	// by name (AssumedOf): the task a firing starts, the charter a rule is of.
	As *Party

	// Only, where it is set, is the names of the steps that can happen, the
	// ones the facts imply included (Crash and New of a process): the rest
	// are left out. It is for a world narrower than the model's, where a
	// partition, say, cannot be brought about (Drive).
	Only []string
}

// AllSteps is the model's steps and the ones its facts imply: for each
// process, a crash that may happen whenever it holds anything, and loses all
// of it. Nobody writes that step, so nobody leaves a fact out of it.
func (m Model[S]) AllSteps() []*Step[S] {
	var alive []AnyFact[S]
	for _, f := range m.Facts {
		if f.Kind() == KindAlive {
			alive = append(alive, f)
		}
	}
	var out []*Step[S]
	for _, st := range append(append([]*Step[S]{}, m.Steps...), m.Assumes...) {
		// A step runs only while its process is alive, and the one that is in.
		var needs []AnyFact[S]
		for _, f := range alive {
			if st.proc != nil && st.proc.within(f.Process()) {
				needs = append(needs, f)
			}
		}
		if len(needs) == 0 {
			out = append(out, st)
			continue
		}
		do := st.Do
		out = append(out, &Step[S]{Name: st.Name, By: st.By, proc: st.proc, Do: func(s *S) bool {
			up := true
			for _, f := range needs {
				up = up && !f.IsZero(s)
			}
			return do(s) && up
		}})
	}
	for _, p := range m.processes() {
		var mine []AnyFact[S]
		for _, f := range m.Facts {
			if f.Kind().InMemory() && f.Process().within(p) {
				mine = append(mine, f)
			}
		}
		also := m.Dies[p]
		for _, f := range mine {
			if f.Kind() == KindAlive && f.Process() == p {
				alive := f
				out = append(out, &Step[S]{Name: "New(" + p.Name + ")", By: "world", Do: func(s *S) bool {
					was := alive.IsZero(s)
					alive.assign(s, true)
					return was
				}})
			}
		}
		out = append(out, &Step[S]{Name: "Crash(" + p.Name + ")", By: "world", Do: func(s *S) bool {
			holds := false
			for _, f := range mine {
				holds = holds || !f.IsZero(s)
				f.Zero(s)
			}
			if also != nil {
				also(s)
			}
			return holds
		}})
	}
	if m.Only != nil {
		kept := out[:0]
		for _, st := range out {
			if slices.Contains(m.Only, st.Name) {
				kept = append(kept, st)
			}
		}
		out = kept
	}
	return out
}

// AllStatements is the model's statements and the ones its facts imply: a
// fact that is Owed is never set without the fact that carries it.
func (m Model[S]) AllStatements() []Statement[S] {
	out := append([]Statement[S]{}, m.Always...)
	for _, f := range m.Facts {
		if c := f.Carrier(); f.Kind() == KindOwed && c != nil {
			out = append(out, Statement[S]{Name: "Carried(" + f.Name() + ")", Holds: func(s S) bool {
				return Implies(!f.IsZero(&s), !c.IsZero(&s))
			}})
		}
	}
	return out
}

func (m Model[S]) processes() []*Process {
	seen := map[*Process]bool{}
	var out []*Process
	// A process a fact is in, and the one that process runs inside: a viffd
	// that goes takes its engines, whether or not this model keeps anything
	// in viffd's own memory.
	for _, f := range m.Facts {
		for p := f.Process(); p != nil && !seen[p]; p = p.In {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Hop is one step taken in a trace.
type Hop[S any] struct {
	Step, By string
	To       S
}

// Verdict is what exploring found for one statement.
type Verdict[S any] struct {
	Name  string
	Holds bool
	Trace []Hop[S] // a shortest way to break it, when it does not hold
}

// Result is what one exploration of a model found.
type Result[S comparable] struct {
	States   int
	Verdicts []Verdict[S]
	Writes   map[string][]string // fact -> "by: step", for every step seen to change it
	Dead     []string            // steps that were never possible
	Ruled    int                 // steps not taken because a Given would not hold after
	Premises []string            // what the verdicts rest on and do not show (Model.Premises)
	reach    []S
	next     map[S][]edge[S]
}

// Reached is every state the model reaches, in the order first reached.
func (r Result[S]) Reached() []S { return r.reach }

// Move is a step that can be taken, and the state it leads to.
type Move[S any] struct {
	Step string
	To   S
}

// Moves is every step that can be taken from s, as m names them.
func (r Result[S]) Moves(m Model[S], s S) []Move[S] {
	steps := m.AllSteps()
	var out []Move[S]
	for _, e := range r.next[s] {
		out = append(out, Move[S]{steps[e.step].Name, e.to})
	}
	return out
}

type edge[S any] struct {
	to   S
	step int
}

// Explore visits every state the model reaches, breadth first, so a trace to
// a broken statement is a shortest one.
func Explore[S comparable](m Model[S]) Result[S] {
	m.checkRequires()
	steps, always := m.AllSteps(), m.AllStatements()
	res := Result[S]{Writes: map[string][]string{}, next: map[S][]edge[S]{}}
	type from struct {
		s    S
		step int
	}
	came := map[S]*from{m.Init: nil}
	queue := []S{m.Init}
	broke := map[string]S{}
	found := map[string]bool{}
	taken := make([]bool, len(steps))
	writes := map[string]map[string]bool{}
	check := func(s S) {
		for _, a := range always {
			if !found[a.Name] && !a.Holds(s) {
				found[a.Name], broke[a.Name] = true, s
			}
		}
	}
	given := func(s S) bool {
		for _, g := range m.Given {
			if !g.Holds(s) {
				return false
			}
		}
		return true
	}
	check(m.Init)
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		res.reach = append(res.reach, s)
		for i, st := range steps {
			t := s
			if !st.Do(&t) || t == s {
				continue
			}
			if !given(t) {
				res.Ruled++ // somebody else's to keep from happening
				continue
			}
			taken[i] = true
			res.next[s] = append(res.next[s], edge[S]{t, i})
			for _, f := range m.Facts {
				if !f.Same(&s, &t) {
					if writes[f.Name()] == nil {
						writes[f.Name()] = map[string]bool{}
					}
					writes[f.Name()][st.By+": "+st.Name] = true
				}
			}
			if _, seen := came[t]; !seen {
				came[t] = &from{s, i}
				queue = append(queue, t)
				check(t)
			}
		}
	}
	res.States = len(came)
	for i, st := range steps {
		if !taken[i] {
			res.Dead = append(res.Dead, st.Name)
		}
	}
	for f, by := range writes {
		for k := range by {
			res.Writes[f] = append(res.Writes[f], k)
		}
		sort.Strings(res.Writes[f])
	}
	for _, a := range always {
		v := Verdict[S]{Name: a.Name, Holds: !found[a.Name]}
		if !v.Holds {
			for s := broke[a.Name]; came[s] != nil; s = came[s].s {
				st := steps[came[s].step]
				v.Trace = append([]Hop[S]{{st.Name, st.By, s}}, v.Trace...)
			}
		}
		res.Verdicts = append(res.Verdicts, v)
	}
	res.Premises = m.Premises()
	if res.Ruled > 0 {
		res.Premises = append(res.Premises, fmt.Sprintf("%s: %d steps not taken, because a Given would not hold after them", m.Name, res.Ruled))
	}
	return res
}

// Processes is the processes the model's facts are in, and the ones those
// run inside: what can die. For whoever builds the model in another form.
func (m Model[S]) Processes() []*Process { return m.processes() }
