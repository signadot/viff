package lp

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Two concerns meet at the facts they share. Each is written alone, with
// steps that say what it assumes others do to those facts (Model.Assumes).
// Join runs the two together and checks that each does to the shared facts
// only what the other assumes, or what the other allows the world to do.
//
// A concern may also rest on a statement it cannot show: one that is true
// because of how the other works, in facts the other keeps (Model.Given).
// Alone it is taken as given. Join checks it of the two together.
//
// If all of that holds both ways, whatever was shown of either alone is true
// of the two together: alone, each was explored against everything the other
// might do, less only what the other does keep from happening. Where it does not hold, the two were written with different ideas of
// each other, and the finding says which step did what the other did not
// expect.

// Shared is one fact two concerns both speak of.
type Shared[A, B any] struct {
	A    AnyFact[A]
	B    AnyFact[B]
	view func(any) any // B sees less of it than A keeps, and does not change it
}

// Share says two declarations are one fact.
func Share[A, B any](a AnyFact[A], b AnyFact[B]) Shared[A, B] { return Shared[A, B]{A: a, B: b} }

// View says b is what the second concern sees of a, a fact of the first: a
// record's whole status is the task's, and "it says running" is all its
// package needs. The second concern may not change it.
func View[A any, KA comparable, B any, KB comparable, T, U comparable](a *Fact[A, KA, T], b *Fact[B, KB, U], see func(T) U) Shared[A, B] {
	return Shared[A, B]{A: a, B: b, view: func(v any) any { return see(v.(T)) }}
}

// Unexpected is a step of one concern that changes shared facts as the other
// assumes nobody does.
type Unexpected struct {
	Of, Step string   // whose step
	Changes  []string // the shared facts it changed, and to what
	To       string   // the concern that did not expect it
	Where    string   // that concern's state when it happened
	Trace    []string // a shortest way there
	States   int      // in how many states of the two it happens
}

// Broken is a statement of one concern that fails when the two run together.
type Broken struct {
	Of, Name string
	Trace    []string
}

// Joined is what running two concerns together found.
type Joined struct {
	States     int
	Unexpected []Unexpected
	Broken     []Broken
	NotGiven   []Broken // what one concern takes as given and the two together do not keep
	Unused     []string // assumed steps the other concern never needed
	Dead       []string // steps that are never possible together
	Premises   []string // what the two together rest on and do not show (Model.Premises)
}

const maxEach = 4

type joint[A, B comparable] struct {
	m [maxEach]A
	b B
}

// Join explores two models together.
func Join[A, B comparable](ma Model[A], mb Model[B], shared []Shared[A, B]) Joined {
	return JoinEach(ma, 1, mb, func(int) []Shared[A, B] { return shared })
}

// JoinEach explores the first model together with one of the second, which
// holds n of it: a run of a task, and the package it is of with n places for
// runs. shared says what the member in place i shares with its holder. A fact
// of the holder's that every member shares (whether the engine is open) is
// one fact for all of them.
//
// One member is explored as its own model, in place 0. The others are what
// the holder assumes of a member: its assumed steps for the other places are
// taken, not only checked against. That is as good as n real members so long
// as the one real member does only what the holder assumes, which is what is
// checked of it, and the places are alike. It is also what keeps this small:
// n real members is the product of all their states.
//
// n stands for many, and is not many: what holds for two is not thereby
// shown for three.
func JoinEach[A, B comparable](ma Model[A], n int, mb Model[B], shared func(i int) []Shared[A, B]) Joined {
	if n < 1 || n > maxEach {
		panic(fmt.Sprintf("lp.JoinEach: %d members; 1 to %d are explored", n, maxEach))
	}
	ma.checkRequires()
	mb.checkRequires()
	type J = joint[A, B]
	type move struct {
		name string
		do   func(J) (J, bool)
	}
	shares := make([][]Shared[A, B], n)
	for i := range shares {
		shares[i] = shared(i)
	}
	// The holder's facts that are about the real member alone: those it
	// shares with place 0 and not with place 1.
	var own []AnyFact[B]
	if n > 1 {
		also := map[string]bool{}
		for _, sh := range shares[1] {
			also[sh.B.Name()] = true
		}
		for _, sh := range shares[0] {
			if !also[sh.B.Name()] {
				own = append(own, sh.B)
			}
		}
	}
	places := n
	n = 1 // the real members
	typed := func(ok bool, sh Shared[A, B]) {
		if !ok {
			panic(fmt.Sprintf("lp.Join: %s and %s are shared and are not of one type", sh.A.Name(), sh.B.Name()))
		}
	}
	toB := func(i int, a *A, b *B) {
		for _, sh := range shares[i] {
			v := sh.A.Value(a)
			if sh.view != nil {
				v = sh.view(v)
			}
			typed(sh.B.assign(b, v), sh)
		}
	}
	toA := func(i int, b *B, a *A) {
		for _, sh := range shares[i] {
			if sh.view != nil {
				if sh.view(sh.A.Value(a)) != sh.B.Value(b) {
					panic(fmt.Sprintf("lp.Join: %s changes %s, which it only sees", mb.Name, sh.B.Name()))
				}
				continue
			}
			typed(sh.A.assign(a, sh.B.Value(b)), sh)
		}
	}
	member := func(i int) string {
		if n == 1 {
			return ma.Name
		}
		return fmt.Sprintf("%s [%d]", ma.Name, i)
	}

	var out Joined
	stepsA, stepsB := ma.AllSteps(), mb.AllSteps()
	assumedA, assumedB := map[*Step[A]]bool{}, map[*Step[B]]bool{}
	// What each assumes of the other. What one assumes of a third party
	// (AssumedOf) is nobody's here to take: it goes on being supposed.
	for _, st := range ma.Assumes {
		if st.from == nil || st.from == mb.As {
			assumedA[st] = true
		}
	}
	for _, st := range mb.Assumes {
		if st.from == nil || st.from == ma.As {
			assumedB[st] = true
		}
	}
	usedA, usedB := map[string]bool{}, map[string]bool{}
	// expected reports whether a change another made is one this concern
	// assumes, or lets the world make.
	expectedA := func(was, now A) bool {
		ok := false
		for _, as := range stepsA {
			u := was
			if (assumedA[as] || as.By == "world") && as.Do(&u) && u == now {
				ok, usedA[as.Name] = true, true
			}
		}
		return ok
	}
	expectedB := func(was, now B) bool {
		ok := false
		for _, as := range stepsB {
			u := was
			if (assumedB[as] || as.By == "world") && as.Do(&u) && u == now {
				ok, usedB[as.Name] = true, true
			}
		}
		return ok
	}
	showA := func(was, now A) (changes []string, where string) {
		var all []string
		for _, f := range ma.Facts {
			if !f.Same(&was, &now) {
				changes = append(changes, fmt.Sprintf("%s=%v", f.Name(), f.Value(&now)))
			}
			if !f.IsZero(&was) {
				all = append(all, fmt.Sprintf("%s=%v", f.Name(), f.Value(&was)))
			}
		}
		return changes, strings.Join(all, " ")
	}
	showB := func(was, now B) (changes []string, where string) {
		var all []string
		for _, f := range mb.Facts {
			if !f.Same(&was, &now) {
				changes = append(changes, fmt.Sprintf("%s=%v", f.Name(), f.Value(&now)))
			}
			if !f.IsZero(&was) {
				all = append(all, fmt.Sprintf("%s=%v", f.Name(), f.Value(&was)))
			}
		}
		return changes, strings.Join(all, " ")
	}
	found := map[string]*Unexpected{}
	var trace func(J) []string
	unexpected := func(of, step, to string, changes []string, where string, at J) {
		k := of + "\x00" + step + "\x00" + to + "\x00" + strings.Join(changes, ",")
		u := found[k]
		if u == nil {
			u = &Unexpected{Of: of, Step: step, Changes: changes, To: to, Where: where, Trace: trace(at)}
			found[k] = u
		}
		u.States++
	}
	// others gives the rest of the members what the holder now has, and asks
	// each whether it expected that.
	others := func(but int, of, step string, t *J, at J) {
		for j := 0; j < n; j++ {
			if j == but {
				continue
			}
			was := t.m[j]
			toA(j, &t.b, &t.m[j])
			if t.m[j] != was && !expectedA(was, t.m[j]) {
				ch, where := showA(was, t.m[j])
				unexpected(of, step, member(j), ch, where, at)
			}
		}
	}

	// A step both have by one name that nobody writes, a process's crash or
	// its coming to be, is one event for all.
	both := map[string]*Step[B]{}
	for _, st := range stepsB {
		if strings.HasPrefix(st.Name, "Crash(") || strings.HasPrefix(st.Name, "New(") {
			both[st.Name] = st
		}
	}
	var moves []move
	for _, st := range stepsA {
		if assumedA[st] {
			continue
		}
		if other := both[st.Name]; other != nil {
			moves = append(moves, move{st.Name, func(j J) (J, bool) {
				t := j
				any := other.Do(&t.b)
				for i := 0; i < n; i++ {
					any = st.Do(&t.m[i]) || any
				}
				return t, any
			}})
			delete(both, st.Name)
			continue
		}
		for i := 0; i < n; i++ {
			moves = append(moves, move{member(i) + ": " + st.Name, func(j J) (J, bool) {
				t := j
				if !st.Do(&t.m[i]) {
					return j, false
				}
				was := t.b
				toB(i, &t.m[i], &t.b)
				if t.b != was {
					if !expectedB(was, t.b) {
						ch, where := showB(was, t.b)
						unexpected(member(i), st.Name, mb.Name, ch, where, j)
					}
					others(i, member(i), st.Name, &t, j)
				}
				return t, true
			}})
		}
	}
	for _, st := range stepsB {
		if assumedB[st] {
			continue
		}
		if (strings.HasPrefix(st.Name, "Crash(") || strings.HasPrefix(st.Name, "New(")) && both[st.Name] == nil {
			continue // taken with the members'
		}
		moves = append(moves, move{mb.Name + ": " + st.Name, func(j J) (J, bool) {
			t := j
			if !st.Do(&t.b) {
				return j, false
			}
			others(-1, mb.Name, st.Name, &t, j)
			return t, true
		}})
	}
	// The members that are not real: what the holder assumes of one, taken.
	notMine := map[string]bool{}
	for _, st := range stepsB {
		if !assumedB[st] || places == 1 {
			continue
		}
		who := "another " + strings.TrimPrefix(strings.TrimPrefix(ma.Name, "a "), "an ") + ", as assumed"
		moves = append(moves, move{who + ": " + st.Name, func(j J) (J, bool) {
			t := j
			if !st.Do(&t.b) {
				return j, false
			}
			for _, f := range own {
				if !f.Same(&j.b, &t.b) {
					notMine[who+": "+st.Name] = true
					return j, false // about the real member: its own to do
				}
			}
			usedB[st.Name] = true
			others(-1, who, st.Name, &t, j)
			return t, true
		}})
	}

	var init J
	init.b = mb.Init
	for i := 0; i < n; i++ {
		init.m[i] = ma.Init
		was := init.b
		toB(i, &init.m[i], &init.b)
		if init.b != was {
			panic("lp.Join: the two do not begin with the shared facts the same")
		}
	}
	index := map[J]int32{init: 0}
	states := []J{init}
	parent, by := []int32{-1}, []int16{-1}
	trace = func(j J) []string {
		var out []string
		for k := index[j]; parent[k] >= 0; k = parent[k] {
			out = append([]string{moves[by[k]].name}, out...)
		}
		return out
	}
	alwaysA, alwaysB := ma.AllStatements(), mb.AllStatements()
	broke := map[string]bool{}
	check := func(j J) {
		for i := 0; i < n; i++ {
			for _, s := range alwaysA {
				if k := ma.Name + "\x00" + s.Name; !broke[k] && !s.Holds(j.m[i]) {
					broke[k] = true
					out.Broken = append(out.Broken, Broken{ma.Name, s.Name, trace(j)})
				}
			}
			for _, s := range ma.Given {
				if k := "given\x00" + ma.Name + "\x00" + s.Name; !broke[k] && !s.Holds(j.m[i]) {
					broke[k] = true
					out.NotGiven = append(out.NotGiven, Broken{ma.Name, s.Name, trace(j)})
				}
			}
		}
		for _, s := range alwaysB {
			if k := mb.Name + "\x00" + s.Name; !broke[k] && !s.Holds(j.b) {
				broke[k] = true
				out.Broken = append(out.Broken, Broken{mb.Name, s.Name, trace(j)})
			}
		}
		for _, s := range mb.Given {
			if k := "given\x00" + mb.Name + "\x00" + s.Name; !broke[k] && !s.Holds(j.b) {
				broke[k] = true
				out.NotGiven = append(out.NotGiven, Broken{mb.Name, s.Name, trace(j)})
			}
		}
	}
	check(init)
	taken := make([]bool, len(moves))
	for at := 0; at < len(states); at++ {
		j := states[at]
		for i, m := range moves {
			t, ok := m.do(j)
			if !ok || t == j {
				continue
			}
			taken[i] = true
			if _, seen := index[t]; !seen {
				index[t] = int32(len(states))
				states = append(states, t)
				parent, by = append(parent, int32(at)), append(by, int16(i))
				check(t)
			}
		}
	}
	out.States = len(states)
	for i, m := range moves {
		if !taken[i] && !notMine[m.name] {
			out.Dead = append(out.Dead, m.name)
		}
	}
	for _, u := range found {
		out.Unexpected = append(out.Unexpected, *u)
	}
	sort.Slice(out.Unexpected, func(i, j int) bool {
		a, b := out.Unexpected[i], out.Unexpected[j]
		return a.Of+a.Step+a.To+strings.Join(a.Changes, "") < b.Of+b.Step+b.To+strings.Join(b.Changes, "")
	})
	// What the two together rest on: each one's Given is checked here, and
	// what each assumes of the other is checked against what the other does;
	// what either supposes of a third party is still supposed.
	out.Premises = append(ma.assumedPremises(func(st *Step[A]) bool { return !assumedA[st] }),
		mb.assumedPremises(func(st *Step[B]) bool { return !assumedB[st] })...)
	out.Premises = append(out.Premises, ma.owedPremises()...)
	out.Premises = append(out.Premises, mb.owedPremises()...)
	out.Premises = append(out.Premises, ma.onlyPremises()...)
	out.Premises = append(out.Premises, mb.onlyPremises()...)
	if places > 1 {
		out.Premises = append(out.Premises,
			fmt.Sprintf("one %s is explored; the other %d places are what %s assumes of one, and are alike", strings.TrimPrefix(strings.TrimPrefix(ma.Name, "a "), "an "), places-1, mb.Name),
			fmt.Sprintf("%d places stand for many: what holds for %d is not shown for more", places, places))
	}
	for _, st := range ma.Assumes {
		if assumedA[st] && !usedA[st.Name] {
			out.Unused = append(out.Unused, ma.Name+": "+st.Name)
		}
	}
	for _, st := range mb.Assumes {
		if assumedB[st] && !usedB[st.Name] {
			out.Unused = append(out.Unused, mb.Name+": "+st.Name)
		}
	}
	return out
}

// SeenBy is what the second of two concerns sees of what the first's code
// reported: the changes to the facts they share, named and valued as the
// second has them. The first's steps, and its other facts, are its own.
func SeenBy[A, B any](shared []Shared[A, B], events []Event) []Event {
	how := map[string]Shared[A, B]{}
	for _, sh := range shared {
		how[sh.A.Name()] = sh
	}
	var out []Event
	for _, e := range events {
		sh, ok := how[e.Name]
		if e.Kind != "set" || !ok {
			continue
		}
		var a A
		sh.A.put(&a, e.Value)
		v := sh.A.Value(&a)
		if sh.view != nil {
			v = sh.view(v)
		}
		e.Name = sh.B.Name()
		e.Value, _ = json.Marshal(v)
		out = append(out, e)
	}
	return out
}
