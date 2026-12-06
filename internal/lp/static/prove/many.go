package prove

import (
	"fmt"
	"go/types"
	"strings"
	"time"

	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
	"github.com/go-air/reach"
	"github.com/go-air/reach/iic"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/sym"
)

// ManyVerdict is what was found of one statement, of every one of many.
type ManyVerdict struct {
	Claim        string
	Holds, Known bool
	Clauses      int
	Took         time.Duration
}

// Many checks a model's statements of n things at once: n copies of its
// state, each taking the model's steps for itself, all in the same
// processes, so that one that dies takes what it held of every one.
//
// It is the question a model of one thing leaves open: whether what holds
// of one holds of each of many that share a process. Searched state by
// state, the states are as many as those of one, raised to the n.
func Many[S comparable](prog *load.Program, m lp.Model[S], n int) (latches int, out []ManyVerdict, err error) {
	s := logic.NewS()
	ev := sym.New(&s.C)
	ev.Width = Width
	var copies []*System[S]
	shared := map[string]sym.Value{}
	for i := 0; i < n; i++ {
		sys, err := newSystem(prog, m, s, ev)
		if err != nil {
			return 0, nil, err
		}
		if err := sys.buildState(shared); err != nil {
			return 0, nil, err
		}
		for _, f := range m.Facts { // that a process is up is one fact for all
			if f.Kind() == lp.KindAlive {
				shared[f.Name()] = sys.cur(sys.cellOf(f))
			}
		}
		if err := sys.buildSteps(false); err != nil {
			return 0, nil, err
		}
		copies = append(copies, sys)
	}
	fieldType := func(i int) types.Type { return copies[0].named.Underlying().(*types.Struct).Field(i).Type() }
	same := func(c *System[S]) []sym.Value {
		next := make([]sym.Value, len(c.cells))
		for i := range next {
			next[i] = c.cur(i)
		}
		return next
	}
	// Every step of every copy; and for each process one coming-up and one
	// dying, for all of them together.
	type step struct {
		en   z.Lit
		of   int // which copy; -1 for all
		next [][]sym.Value
	}
	var steps []step
	for i, c := range copies {
		for _, sc := range c.steps {
			steps = append(steps, step{en: sc.en, of: i, next: [][]sym.Value{sc.next}})
		}
	}
	for _, p := range m.Processes() {
		if m.Dies[p] != nil {
			return 0, nil, fmt.Errorf("%s: says what dies with %s beyond its memory (Dies): not built", m.Name, p.Name)
		}
		crash := step{en: s.F, of: -1}
		for _, c := range copies {
			next := same(c)
			for _, f := range m.Facts {
				if f.Kind().InMemory() && f.Process().Within(p) {
					i := c.cellOf(f)
					crash.en = s.Or(crash.en, c.nonzero(c.cur(i)))
					next[i] = ev.Zero(fieldType(i))
				}
			}
			crash.next = append(crash.next, next)
		}
		steps = append(steps, crash)
		for _, f := range m.Facts {
			if f.Kind() == lp.KindAlive && f.Process() == p {
				up := step{of: -1}
				for _, c := range copies {
					i := c.cellOf(f)
					up.en = c.nonzero(c.cur(i)).Not()
					next := same(c)
					next[i] = sym.Bool{L: s.T}
					up.next = append(up.next, next)
				}
				steps = append(steps, up)
			}
		}
	}
	bits := 1
	for 1<<bits < len(steps) {
		bits++
	}
	sel := make([]z.Lit, bits)
	for i := range sel {
		sel[i] = s.Lit()
	}
	chosen := func(i int) z.Lit {
		c := s.T
		for k, l := range sel {
			if i>>uint(k)&1 == 0 {
				l = l.Not()
			}
			c = s.And(c, l)
		}
		return c
	}
	for ci, c := range copies {
		for i, cell := range c.cells {
			if shared[cell.name] != nil && ci > 0 {
				continue // wired with the first copy
			}
			v := c.cur(i)
			for si, st := range steps {
				var nx []sym.Value
				switch {
				case st.of == ci:
					nx = st.next[0]
				case st.of == -1:
					nx = st.next[ci]
				default:
					continue
				}
				v = ev.Mux(s.And(chosen(si), st.en), nx[i], v)
			}
			switch x := v.(type) {
			case sym.Bool:
				c.setNext(cell.lits[0], x.L)
			case sym.Int:
				x = ev.Resize(x, len(cell.lits))
				for k, l := range cell.lits {
					c.setNext(l, x.Bits[k])
				}
			}
		}
	}
	for _, st := range m.AllStatements() {
		bad := s.F
		for _, c := range copies {
			h, err := c.holds(st.Name)
			if err != nil {
				return 0, nil, err
			}
			bad = s.Or(bad, h.Not())
		}
		began := time.Now()
		mc := iic.New(s.Copy(), bad)
		mc.Options().Duration = Budget
		mc.Options().Seed = Seed
		v := ManyVerdict{Claim: st.Name}
		switch mc.Try() {
		case -1:
			v.Holds, v.Known = true, true
			o := &reach.Output{}
			mc.FillOutput(o)
			for _, r := range o.Results() {
				for _, l := range r.Invariant {
					if l == z.LitNull {
						v.Clauses++
					}
				}
			}
		case 1:
			v.Known = true
		}
		v.Took = time.Since(began)
		out = append(out, v)
	}
	return len(s.Latches), out, nil
}

// ManyExplicit searches the same thing state by state, and answers how
// many states it saw and whether it saw them all before it reached max.
func ManyExplicit[S comparable](m lp.Model[S], n, max int) (states int, all bool, took time.Duration) {
	began := time.Now()
	var own, global []*lp.Step[S]
	for _, st := range m.AllSteps() {
		if strings.HasPrefix(st.Name, "Crash(") || strings.HasPrefix(st.Name, "New(") {
			global = append(global, st)
		} else {
			own = append(own, st)
		}
	}
	type key string
	enc := func(ss []S) key { return key(fmt.Sprint(ss)) }
	init := make([]S, n)
	for i := range init {
		init[i] = m.Init
	}
	seen := map[key]bool{enc(init): true}
	queue := [][]S{init}
	for len(queue) > 0 {
		if len(seen) >= max {
			return len(seen), false, time.Since(began)
		}
		cur := queue[0]
		queue = queue[1:]
		push := func(next []S) {
			if k := enc(next); !seen[k] {
				seen[k] = true
				queue = append(queue, next)
			}
		}
		for i := range cur {
			for _, st := range own {
				t := cur[i]
				if st.Do(&t) && t != cur[i] {
					next := append([]S{}, cur...)
					next[i] = t
					push(next)
				}
			}
		}
		for _, st := range global {
			next := append([]S{}, cur...)
			any := false
			for i := range next {
				any = st.Do(&next[i]) || any
			}
			if any {
				push(next)
			}
		}
	}
	return len(seen), true, time.Since(began)
}

var _ = logic.NewS
