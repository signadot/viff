package prove

import (
	"reflect"

	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
)

// valuation is each latch's value in a state of the model.
func (sys *System[S]) valuation(s S) map[z.Var]bool {
	vals := map[z.Var]bool{}
	rv := reflect.ValueOf(s)
	for i, c := range sys.cells {
		if c.isInt {
			n := intOf(rv.Field(i))
			for k, l := range c.lits {
				vals[l.Var()] = (n>>uint(k)&1 == 1) == l.IsPos()
			}
			continue
		}
		vals[c.lits[0].Var()] = rv.Field(i).Bool() == c.lits[0].IsPos()
	}
	return vals
}

// eval is a literal's value given the latches', and whether it has one:
// it has none where it turns on an input.
func (sys *System[S]) eval(m z.Lit, vals map[z.Var]bool) (val, known bool) {
	type tri struct{ v, k bool }
	memo := map[z.Var]tri{}
	var at func(m z.Lit) tri
	at = func(m z.Lit) tri {
		v := m.Var()
		r, ok := memo[v]
		if !ok {
			switch sys.S.Type(m) {
			case logic.SConst:
				r = tri{v == sys.S.T.Var() && sys.S.T.IsPos(), true}
			case logic.SLatch:
				b, has := vals[v]
				r = tri{b, has}
			case logic.SInput:
				r = tri{false, false}
			default:
				a, b := sys.S.Ins(v.Pos())
				x, y := at(a), at(b)
				switch {
				case x.k && !x.v, y.k && !y.v:
					r = tri{false, true}
				case x.k && y.k:
					r = tri{true, true}
				default:
					r = tri{false, false}
				}
			}
			memo[v] = r
		}
		if !m.IsPos() {
			r.v = !r.v
		}
		return r
	}
	r := at(m)
	return r.v, r.k
}
