package prove

import (
	"github.com/go-air/gini/z"

	"fmt"
	"math/rand"
	"reflect"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/sym"
)

// Agrees sets each step's circuit beside the step run in Go, on the state
// the model starts in and on n states made at random, and answers how many
// comparisons were made. A circuit that says a step can be taken where the
// Go says it cannot, or the other way, or that leaves a different state,
// is an error: the translation is wrong, and nothing shown with it stands.
//
// It is what a replayed trace cannot show: a circuit that does less than
// the Go would give no trace to replay.
func (sys *System[S]) Agrees(n int) (int, error) {
	steps := map[string]*lp.Step[S]{}
	for _, st := range sys.Model.AllSteps() {
		steps[st.Name] = st
	}
	rng := rand.New(rand.NewSource(1))
	states := []S{sys.Model.Init}
	for i := 0; i < n; i++ {
		var s S
		rv := reflect.ValueOf(&s).Elem()
		for k, c := range sys.cells {
			if c.isInt {
				setInt(rv.Field(k), int64(rng.Intn(6)))
			} else {
				rv.Field(k).SetBool(rng.Intn(2) == 1)
			}
		}
		states = append(states, s)
	}
	compared := 0
	for _, s := range states {
		vals := sys.valuation(s)
		for _, sc := range sys.steps {
			st := steps[sc.name]
			if st == nil {
				return compared, fmt.Errorf("%s: in the circuit and not in the model", sc.name)
			}
			t := s
			can := st.Do(&t)
			en, known := sys.eval(sc.en, vals)
			if !known {
				continue // it turns on something not followed
			}
			compared++
			if en != can {
				return compared, fmt.Errorf("%s in %+v: the Go says it can be taken: %v; the circuit: %v", sc.name, s, can, en)
			}
			if !can {
				continue
			}
			rt := reflect.ValueOf(t)
			for k, c := range sys.cells {
				var got int64
				ok := true
				switch x := sc.next[k].(type) {
				case sym.Bool:
					b, kn := sys.eval(x.L, vals)
					ok = kn
					if b {
						got = 1
					}
				case sym.Int:
					x = sys.Ev.Resize(x, len(c.lits))
					got = signed(x.Bits, func(l z.Lit) bool {
						b, kn := sys.eval(l, vals)
						ok = ok && kn
						return b
					})
					lo, k1 := sys.eval(x.Lo, vals)
					hi, k2 := sys.eval(x.Hi, vals)
					ok = ok && k1 && k2
					if ok && (lo || hi) {
						// outside what the width says: so must the Go be
						w := uint(len(c.lits))
						if n := intOf(rt.Field(k)); (lo && n >= -(1<<(w-1))) || (hi && n <= 1<<(w-1)-1) {
							return compared, fmt.Errorf("%s from %+v: the Go leaves %s = %d; the circuit says it is outside %d bits", sc.name, s, c.name, n, w)
						}
						continue
					}
				}
				if !ok {
					continue
				}
				want := int64(0)
				if c.isInt {
					want = intOf(rt.Field(k))
				} else if rt.Field(k).Bool() {
					want = 1
				}
				if got != want {
					return compared, fmt.Errorf("%s from %+v: the Go leaves %s = %d; the circuit %d", sc.name, s, c.name, want, got)
				}
			}
		}
	}
	return compared, nil
}
