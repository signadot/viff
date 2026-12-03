package sym

import (
	"go/token"
	"go/types"

	"github.com/go-air/gini/z"
)

type cell struct {
	o *Obj
	i int
}

// State is where an evaluation stands: the condition under which it got
// here, what it has written, and which objects it no longer has to itself.
type State struct {
	Cond z.Lit
	mem  map[cell]Value
	// esc is, for an object, the condition under which its address has
	// gone somewhere this does not follow. From then on other code may
	// write it at any time, and a load from it is an input.
	esc map[*Obj]z.Lit
	// live is the objects this evaluation has had the address of.
	live map[*Obj]bool
}

func (s *State) clone() *State {
	m := make(map[cell]Value, len(s.mem))
	for k, v := range s.mem {
		m[k] = v
	}
	x := make(map[*Obj]z.Lit, len(s.esc))
	for k, v := range s.esc {
		x[k] = v
	}
	l := make(map[*Obj]bool, len(s.live))
	for k := range s.live {
		l[k] = true
	}
	return &State{Cond: s.Cond, mem: m, esc: x, live: l}
}

// know notes the objects v refers to as ones this evaluation has the
// address of.
func (s *State) know(v Value) {
	for _, o := range refs(nil, v) {
		s.live[o] = true
	}
}

// Load is what a cell holds as far as this evaluation has written it. It
// does not ask whether the object is still its own: see Eval.Load.
func (s *State) Load(o *Obj, i int) Value {
	if v, ok := s.mem[cell{o, i}]; ok {
		return v
	}
	return o.Init[i]
}

// Store writes a cell.
func (s *State) Store(o *Obj, i int, v Value) { s.mem[cell{o, i}] = v }

// Escaped is the condition under which o is no longer this evaluation's
// own.
func (s *State) Escaped(e *Eval, o *Obj) z.Lit {
	if c, ok := s.esc[o.root]; ok {
		return c
	}
	return e.C.F
}

// NewObj makes an object of type t whose cells start as init says (by cell
// index), or as zero values where it says nothing.
func (e *Eval) NewObj(t types.Type, init func(o *Obj, i int, f *types.Var) Value) *Obj {
	return e.newObj(t, init, nil)
}

func (e *Eval) newObj(t types.Type, init func(o *Obj, i int, f *types.Var) Value, root *Obj) *Obj {
	o := &Obj{Type: t, root: root}
	if root == nil {
		o.root = o
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		o.Init, o.Sub, o.names, o.cellT = []Value{nil}, []*Obj{nil}, []string{""}, []types.Type{t}
		if init != nil {
			o.Init[0] = init(o, 0, nil)
		}
		if o.Init[0] == nil {
			o.Init[0] = e.Zero(t)
		}
		return o
	}
	n := st.NumFields()
	o.Init, o.Sub, o.names, o.cellT = make([]Value, n), make([]*Obj, n), make([]string, n), make([]types.Type, n)
	for i := 0; i < n; i++ {
		f := st.Field(i)
		o.names[i], o.cellT[i] = f.Name(), f.Type()
		if _, nested := f.Type().Underlying().(*types.Struct); nested {
			var sub func(o *Obj, i int, f *types.Var) Value
			if init != nil {
				sub = func(so *Obj, j int, sf *types.Var) Value { return init(so, j, sf) }
			}
			o.Sub[i] = e.newObj(f.Type(), sub, o.root)
			o.Init[i] = Unknown{}
			continue
		}
		if init != nil {
			o.Init[i] = init(o, i, f)
		}
		if o.Init[i] == nil {
			o.Init[i] = e.Zero(f.Type())
		}
	}
	return o
}

// Load is what a cell holds: what this evaluation last wrote there, unless
// the object has gone where other code can write it, and then an input.
func (e *Eval) Load(st *State, o *Obj, i int, pos token.Pos) Value {
	v := st.Load(o, i)
	esc := st.Escaped(e, o)
	if esc == e.C.F {
		return v
	}
	n := len(e.Inputs)
	fresh := e.Fresh(o.cellT[i], pos, "a load from memory other code can write")
	for k := n; k < len(e.Inputs); k++ {
		e.Inputs[k].By = e.letGo[o.root]
	}
	return e.Mux(esc, fresh, v)
}

// refs adds to dst the objects v is, or is the address of, or holds.
func refs(dst []*Obj, v Value) []*Obj {
	switch x := v.(type) {
	case Ref:
		dst = append(dst, x.O.root)
	case *Obj:
		dst = append(dst, x.root)
	case Closure:
		for _, f := range x.Free {
			dst = refs(dst, f)
		}
	case Tuple:
		for _, f := range x {
			dst = refs(dst, f)
		}
	}
	return dst
}

// Escape records that v has gone, under st's condition, where this does
// not follow: handed to a call it has no body of, stored where it cannot
// see, sent, or captured by something that runs beside it. Every object v
// refers to, and every object those hold the address of, is from then on
// no longer this evaluation's own.
func (e *Eval) Escape(st *State, v Value) {
	work := refs(nil, v)
	seen := map[*Obj]bool{}
	for len(work) > 0 {
		o := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[o] {
			continue
		}
		seen[o] = true
		was := st.Escaped(e, o)
		st.esc[o] = e.C.Or(was, st.Cond)
		if e.letting != token.NoPos {
			if e.letGo == nil {
				e.letGo = map[*Obj]token.Pos{}
			}
			if _, ok := e.letGo[o]; !ok {
				e.letGo[o] = e.letting
			}
		}
		e.eachCell(o, func(p *Obj, i int) {
			work = refs(work, st.Load(p, i))
		})
	}
}

func (e *Eval) eachCell(o *Obj, f func(o *Obj, i int)) {
	for i := range o.Init {
		if o.Sub[i] != nil {
			e.eachCell(o.Sub[i], f)
			continue
		}
		f(o, i)
	}
}

// absorb takes into st the objects whose address was let go of since the
// last time: two different addresses merged into one value that is neither.
// A store through such a value cannot be followed, so the objects are no
// longer this evaluation's own.
func (e *Eval) absorb(st *State) {
	if len(e.dropped) == 0 {
		return
	}
	was := st.Cond
	st.Cond = e.C.T
	for _, o := range e.dropped {
		e.Escape(st, Ref{O: o, Cell: -1})
	}
	st.Cond = was
	e.dropped = e.dropped[:0]
}

// Merge is the state of having come by any of several ways.
func (e *Eval) Merge(from []*State) *State {
	if len(from) == 1 {
		return from[0].clone()
	}
	out := &State{Cond: e.C.F, mem: map[cell]Value{}, esc: map[*Obj]z.Lit{}, live: map[*Obj]bool{}}
	keys := map[cell]bool{}
	objs := map[*Obj]bool{}
	for _, s := range from {
		out.Cond = e.C.Or(out.Cond, s.Cond)
		for o := range s.live {
			out.live[o] = true
		}
		for k := range s.mem {
			keys[k] = true
		}
		for o := range s.esc {
			objs[o] = true
		}
	}
	for k := range keys {
		v := from[len(from)-1].Load(k.o, k.i)
		for i := len(from) - 2; i >= 0; i-- {
			v = e.Mux(from[i].Cond, from[i].Load(k.o, k.i), v)
		}
		out.mem[k] = v
	}
	for o := range objs {
		c := from[len(from)-1].Escaped(e, o)
		for i := len(from) - 2; i >= 0; i-- {
			c = e.C.Choice(from[i].Cond, from[i].Escaped(e, o), c)
		}
		out.esc[o] = c
	}
	e.absorb(out)
	return out
}

// havoc forgets what every cell of every object this evaluation has the
// address of holds: for where a loop begins, since any turn of it may have
// written any of them.
func (e *Eval) havoc(st *State, pos token.Pos) {
	// every object reachable from the ones known, by what cells hold
	work := make([]*Obj, 0, len(st.live))
	for o := range st.live {
		work = append(work, o)
	}
	seen := map[*Obj]bool{}
	var all []*Obj
	for len(work) > 0 {
		o := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[o] || e.Keep[o] {
			continue
		}
		seen[o] = true
		all = append(all, o)
		e.eachCell(o, func(p *Obj, i int) { work = refs(work, st.Load(p, i)) })
	}
	for _, o := range all {
		st.live[o] = true
		e.eachCell(o, func(p *Obj, i int) {
			// What the cell held may have been an address: after the
			// loop nothing says it still is, and nothing follows a store
			// through it. The object it was the address of is let go.
			if v := st.Load(p, i); len(refs(nil, v)) > 0 {
				was := st.Cond
				st.Cond = e.C.T
				e.Escape(st, v)
				st.Cond = was
			}
			if e.LazyHavoc {
				st.Store(p, i, Unknown{}) // an input where something asks of it
				return
			}
			st.Store(p, i, e.Fresh(p.cellT[i], pos, "memory as a loop leaves it"))
		})
	}
}
