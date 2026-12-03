package prove

import (
	"github.com/go-air/gini"
	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
)

// cone is the part of s a question is about: every latch with what its
// next value is made of, and what the roots are made of. What was built in
// s for other questions is left out, so that a question costs what it is
// about and not what has been read so far.
//
// It answers the smaller circuit and, for a literal of s, the literal it
// is there (or none, where it was left out).
func cone(s *logic.S, roots ...z.Lit) (*logic.S, func(z.Lit) z.Lit) {
	d := logic.NewS()
	to := make([]z.Lit, s.Len())
	done := make([]bool, s.Len())
	tr := func(m z.Lit) z.Lit {
		v := m.Var()
		if !done[v] {
			return z.LitNull
		}
		if m.IsPos() {
			return to[v]
		}
		return to[v].Not()
	}
	set := func(v z.Var, m z.Lit) { to[v], done[v] = m, true }
	set(s.T.Var(), d.T)
	if !s.T.IsPos() {
		set(s.T.Var(), d.F)
	}
	// Latches first, so that what refers to one finds it; in the order
	// they were made, which is the order a trace gives them in.
	for _, l := range s.Latches {
		init := s.Init(l)
		switch init {
		case s.T:
			init = d.T
		case s.F:
			init = d.F
		}
		set(l.Var(), d.Latch(init))
	}
	var build func(m z.Lit)
	build = func(m z.Lit) {
		v := m.Var()
		if done[v] {
			return
		}
		switch s.Type(m) {
		case logic.SInput:
			set(v, d.Lit())
		case logic.SAnd:
			a, b := s.Ins(v.Pos())
			build(a)
			build(b)
			set(v, d.And(tr(a), tr(b)))
		default:
			set(v, d.F) // a constant other than T's variable: there is none
		}
	}
	for _, l := range s.Latches {
		n := s.Next(l)
		build(n)
		d.SetNext(tr(l), tr(n))
	}
	for _, r := range roots {
		if r != z.LitNull {
			build(r)
		}
	}
	return d, tr
}

// possible is whether m is true under some values of the latches and
// inputs, whatever can be reached: one question of the solver, about only
// what m is made of. Where it is not, nothing need be asked of reach.
func (sys *System[S]) possible(m z.Lit) bool {
	switch m {
	case sys.S.F:
		return false
	case sys.S.T:
		return true
	}
	// Only what m is made of is given to the solver, numbered from one:
	// a solver costs what its largest variable is, and in sys.S that is
	// everything read so far.
	s := sys.S
	d := logic.NewC()
	to := map[z.Var]z.Lit{s.T.Var(): d.T}
	if !s.T.IsPos() {
		to[s.T.Var()] = d.F
	}
	var build func(m z.Lit) z.Lit
	build = func(m z.Lit) z.Lit {
		v := m.Var()
		r, ok := to[v]
		if !ok {
			if s.Type(m) == logic.SAnd {
				a, b := s.Ins(v.Pos())
				r = d.And(build(a), build(b))
			} else {
				r = d.Lit() // an input, or a latch: any value
			}
			to[v] = r
		}
		if !m.IsPos() {
			return r.Not()
		}
		return r
	}
	g := build(m)
	sat := gini.New()
	d.ToCnfFrom(sat, g)
	sat.Assume(g)
	return sat.Solve() != -1
}
