package lp

import (
	"fmt"
	"sync"
)

// Carry is a statement of one concern, as another can take it as given.
//
// A concern that rests on something another keeps true should not write it
// out again in its own facts: two copies drift. It names the other's
// statement, and Carry says what that statement comes to in what this concern
// can see: the facts the two share, and those it has a view of.
//
// What it comes to: this concern's state is possible only if the facts it
// cannot see could stand some way that makes the statement true. A fact the
// statement does not depend on plays no part. A fact this concern sees part
// of may stand only as that part allows.
//
// The statement must hold of the model it comes from, alone, or there is
// nothing to carry. Join still checks the carried statement of the two
// together, as it does any Given.
func Carry[A, B comparable](from Model[A], st Statement[A], shared []Shared[A, B]) Statement[B] {
	type free struct {
		fact   AnyFact[A]
		values []any
		share  *Shared[A, B] // a view of it, or nil where it is not seen at all
	}
	var (
		once   sync.Once
		exact  []Shared[A, B] // shared whole
		frees  []free
		answer = map[B]bool{}
		mu     sync.Mutex
	)
	prepare := func() {
		r := Explore(from)
		for _, a := range r.reach {
			if !st.Holds(a) {
				panic(fmt.Sprintf("lp.Carry: %s does not hold of %s alone, so nobody may take it as given", st.Name, from.Name))
			}
		}
		how := map[string]*Shared[A, B]{}
		for i := range shared {
			how[shared[i].A.Name()] = &shared[i]
		}
		for _, f := range from.Facts {
			// The values the fact takes, and whether the statement depends on it.
			var values []any
			seen := map[any]bool{}
			for _, a := range r.reach {
				if v := f.Value(&a); !seen[v] {
					seen[v] = true
					values = append(values, v)
				}
			}
			depends := false
			for _, a := range r.reach {
				was := st.Holds(a)
				for _, v := range values {
					t := a
					f.assign(&t, v)
					if st.Holds(t) != was {
						depends = true
					}
				}
			}
			sh := how[f.Name()]
			switch {
			case sh != nil && sh.view == nil:
				exact = append(exact, *sh)
			case depends:
				frees = append(frees, free{f, values, sh})
			}
		}
	}
	holds := func(b B) bool {
		once.Do(prepare)
		mu.Lock()
		defer mu.Unlock()
		if ok, known := answer[b]; known {
			return ok
		}
		var a A
		for _, sh := range exact {
			sh.A.assign(&a, sh.B.Value(&b))
		}
		var try func(i int) bool
		try = func(i int) bool {
			if i == len(frees) {
				return st.Holds(a)
			}
			fr := frees[i]
			for _, v := range fr.values {
				if fr.share != nil && fr.share.view(v) != fr.share.B.Value(&b) {
					continue // not as this concern sees it
				}
				fr.fact.assign(&a, v)
				if try(i + 1) {
					return true
				}
			}
			return false
		}
		ok := try(0)
		answer[b] = ok
		return ok
	}
	return Statement[B]{Name: st.Name + ", of " + from.Name, Holds: holds}
}
