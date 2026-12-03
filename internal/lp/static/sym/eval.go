package sym

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
	"strings"

	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"
)

// Hook is asked about every call before anything else is tried. It says
// whether it handled the call, and what the call answers.
type Hook func(e *Eval, st *State, at ssa.Instruction, call *ssa.CallCommon, args []Value) (Value, bool)

// Loops is what is done with a loop.
type Loops int

const (
	// LoopHavoc reads the body once, from a state in which everything a
	// turn of the loop could have changed is unknown: the values the loop
	// carries round, and all of memory. What comes out covers every turn
	// and every number of turns.
	LoopHavoc Loops = iota
	// LoopRefuse answers ErrLoop.
	LoopRefuse
)

// Unfollowed is a call the evaluation did not go into: it has no body for
// it, or does not know what is called, or is deep enough. What it answers
// is an input, what it was handed has escaped, and what else it does is
// not known here: whoever uses the evaluation decides what to make of it.
type Unfollowed struct {
	At   ssa.Instruction
	Cond z.Lit
	Why  string
	// Go is a call started as a goroutine: it runs beside this evaluation
	// and is no part of it.
	Go bool
	// Coarse is a call whose body is at hand and that was not gone into
	// because nobody has yet needed it to be (Eval.Follow): going into it
	// is a refinement.
	Coarse bool
}

// Eval evaluates functions into one circuit.
type Eval struct {
	C    *logic.C
	Hook Hook
	// Width is how many bits an integer is given: see Int.
	Width int
	// Depth is how deep calls are inlined; past it a call is Unfollowed.
	Depth int
	Loops Loops
	// Follow, where set, says whether a call whose body is at hand is to
	// be gone into. One it says no to is Unfollowed, and Coarse: its answer
	// is an input and what it was handed is let go, which is sound, and
	// less is known. It is how a reading starts coarse and is made finer
	// only where a question turned on what was left out.
	Follow func(at ssa.Instruction, callee *ssa.Function) bool
	// OnLoop, where set, is called where a loop begins, after memory has
	// been forgotten: for whoever keeps something of their own in the
	// state to forget what a turn of the loop could have changed of it.
	// It is handed the loop's blocks, to see what a turn can do.
	OnLoop func(st *State, pos token.Pos, blocks []*ssa.BasicBlock)
	// NewInput, where set, makes each input the evaluation needs, in place
	// of a fresh input of the circuit: for a circuit read over time, in
	// which an input has to keep its value from one moment to the next.
	NewInput func() z.Lit
	// OnGo, where set, is called at a go statement, with what it starts and
	// what it hands over, before what is handed over is let go.
	OnGo func(st *State, at *ssa.Go, fn Value, args []Value)
	// LazyHavoc, where a loop begins, leaves memory as Unknown in place of
	// a fresh input for every cell: an input is made only where something
	// asks of a cell, one each time it is asked. Less is known (two asks of
	// one cell may differ), and far fewer inputs are made.
	LazyHavoc bool
	// Keep is objects a loop does not forget: the user's own, kept in the
	// state beside the code's (what the code has written of the facts).
	Keep map[*Obj]bool

	// Inputs is every value the evaluation could not see into, with where
	// and why. Calls is every call it did not go into. LoopsAt is every
	// loop it read as any number of turns.
	Inputs  []Input
	Calls   []Unfollowed
	LoopsAt []token.Pos

	dropped []*Obj
	ctx     string
	// letGo is, for an object, the call that it was first handed to and
	// not followed into; letting is the call doing so now.
	letGo   map[*Obj]token.Pos
	letting token.Pos
	running int
}

// New makes an evaluator that builds in c.
func New(c *logic.C) *Eval { return &Eval{C: c, Depth: 12, Width: 8} }

// Start is a state that holds unconditionally and has written nothing.
func (e *Eval) Start() *State {
	return &State{Cond: e.C.T, mem: map[cell]Value{}, esc: map[*Obj]z.Lit{}, live: map[*Obj]bool{}}
}

// LoopCtx names the loops the instruction being evaluated is inside, here
// and in every caller it was inlined into: equal for two instructions in
// the same turn of the same loops, and empty outside every loop.
func (e *Eval) LoopCtx() string { return e.ctx }

// ErrLoop is a function with a loop in it, where loops are refused.
type ErrLoop struct{ Pos token.Pos }

func (ErrLoop) Error() string { return "a loop: not followed" }

// ErrInstr is an instruction the evaluation has no reading of at all.
type ErrInstr struct {
	Pos  token.Pos
	Kind string
}

func (e ErrInstr) Error() string { return "an instruction with no reading: " + e.Kind }

// --- running a function

type frame struct {
	e      *Eval
	fn     *ssa.Function
	vals   map[ssa.Value]Value
	depth  int
	defers []deferred
	edges  map[[2]*ssa.BasicBlock]*State // the state on each edge taken
	rets   []ret
	shape  *shape
	outer  string // the loops of the callers
	cur    *ssa.BasicBlock
}

type deferred struct {
	at   ssa.Instruction
	call *ssa.CallCommon
	fn   Value
	args []Value
	cond z.Lit
}

type ret struct {
	st  *State
	val Value
}

// shape is a function's blocks in an order each comes after all that lead
// to it but for the edges that close a loop, and which blocks begin loops.
type shape struct {
	order  []*ssa.BasicBlock
	back   map[[2]*ssa.BasicBlock]bool
	header map[*ssa.BasicBlock]bool
	in     map[*ssa.BasicBlock][]int // the loops (by header's index) a block is in
}

func shapeOf(fn *ssa.Function) *shape {
	const (
		white = iota
		grey
		black
	)
	sh := &shape{back: map[[2]*ssa.BasicBlock]bool{}, header: map[*ssa.BasicBlock]bool{}, in: map[*ssa.BasicBlock][]int{}}
	color := map[*ssa.BasicBlock]int{}
	var visit func(b *ssa.BasicBlock)
	visit = func(b *ssa.BasicBlock) {
		color[b] = grey
		for _, s := range b.Succs {
			switch color[s] {
			case grey:
				sh.back[[2]*ssa.BasicBlock{b, s}] = true
				sh.header[s] = true
			case white:
				visit(s)
			}
		}
		color[b] = black
		sh.order = append(sh.order, b)
	}
	visit(fn.Blocks[0])
	for i, j := 0, len(sh.order)-1; i < j; i, j = i+1, j-1 {
		sh.order[i], sh.order[j] = sh.order[j], sh.order[i]
	}
	// A block is in the loop of header h closed by t -> h if it reaches t
	// without passing h.
	for e := range sh.back {
		t, h := e[0], e[1]
		seen := map[*ssa.BasicBlock]bool{h: true}
		work := []*ssa.BasicBlock{t}
		for len(work) > 0 {
			b := work[len(work)-1]
			work = work[:len(work)-1]
			if seen[b] {
				continue
			}
			seen[b] = true
			work = append(work, b.Preds...)
		}
		for b := range seen {
			sh.in[b] = append(sh.in[b], h.Index)
		}
	}
	for b, hs := range sh.in {
		sort.Ints(hs)
		out := hs[:0]
		for i, h := range hs {
			if i == 0 || h != hs[i-1] {
				out = append(out, h)
			}
		}
		sh.in[b] = out
	}
	return sh
}

func (f *frame) loopCtx() string {
	hs := f.shape.in[f.cur]
	if len(hs) == 0 {
		return f.outer
	}
	var b strings.Builder
	b.WriteString(f.outer)
	fmt.Fprintf(&b, "/%s%v", f.fn.Name(), hs)
	return b.String()
}

// Run evaluates fn on args from the state st, and answers the state it
// leaves and what it returns. st is not changed.
//
// What it answers is of one activation of fn run alone, to its return:
// for every way Go can run it, there are values of the Inputs under which
// the circuit says what Go does. Where no input was made, the circuit says
// exactly what Go does. Other goroutines, and a panic, are not in it.
func (e *Eval) Run(fn *ssa.Function, args []Value, st *State) (*State, Value, error) {
	st = st.clone()
	for _, a := range args {
		st.know(a)
	}
	// Which call let an object go is a matter of this run alone, unless
	// this run is made from inside another (a marker reading a view).
	if e.running == 0 {
		e.letGo = nil
	}
	e.running++
	was := e.ctx
	defer func() { e.ctx = was; e.running-- }()
	return e.run(fn, args, nil, st, 0, "")
}

func (e *Eval) run(fn *ssa.Function, args, free []Value, st *State, depth int, outer string) (*State, Value, error) {
	if len(fn.Blocks) == 0 {
		return nil, nil, fmt.Errorf("%s: no body", fn)
	}
	f := &frame{e: e, fn: fn, vals: map[ssa.Value]Value{}, depth: depth, edges: map[[2]*ssa.BasicBlock]*State{}, shape: shapeOf(fn), outer: outer}
	for i, p := range fn.Params {
		if i < len(args) {
			f.vals[p] = args[i]
		} else {
			f.vals[p] = Unknown{}
		}
	}
	for i, p := range fn.FreeVars {
		if i < len(free) {
			f.vals[p] = free[i]
		} else {
			f.vals[p] = Unknown{}
		}
	}
	if len(f.shape.header) > 0 && e.Loops == LoopRefuse {
		for h := range f.shape.header {
			pos := token.NoPos
			if len(h.Instrs) > 0 {
				pos = h.Instrs[0].Pos()
			}
			return nil, nil, ErrLoop{pos}
		}
	}
	for _, b := range f.shape.order {
		var in *State
		if b == fn.Blocks[0] {
			in = st.clone()
		} else {
			var from []*State
			for _, p := range b.Preds {
				if s := f.edges[[2]*ssa.BasicBlock{p, b}]; s != nil {
					from = append(from, s)
				}
			}
			if len(from) == 0 {
				continue // not reached
			}
			in = e.Merge(from)
		}
		f.cur = b
		if f.shape.header[b] {
			pos := fn.Pos()
			for _, in := range b.Instrs {
				if in.Pos() != token.NoPos {
					pos = in.Pos()
					break
				}
			}
			e.LoopsAt = append(e.LoopsAt, pos)
			e.havoc(in, pos)
			if e.OnLoop != nil {
				var blocks []*ssa.BasicBlock
				for _, c := range fn.Blocks {
					for _, h := range f.shape.in[c] {
						if h == b.Index {
							blocks = append(blocks, c)
						}
					}
				}
				e.OnLoop(in, pos, blocks)
			}
		}
		if err := f.block(b, in); err != nil {
			return nil, nil, err
		}
	}
	if len(f.rets) == 0 {
		out := e.Start()
		out.Cond = e.C.F
		return out, Unknown{}, nil
	}
	var sts []*State
	for _, r := range f.rets {
		sts = append(sts, r.st)
	}
	out := e.Merge(sts)
	val := f.rets[len(f.rets)-1].val
	for i := len(f.rets) - 2; i >= 0; i-- {
		val = e.Mux(f.rets[i].st.Cond, f.rets[i].val, val)
	}
	e.absorb(out)
	return out, val, nil
}

func (f *frame) get(v ssa.Value) Value {
	if x, ok := f.vals[v]; ok {
		return x
	}
	e := f.e
	switch v := v.(type) {
	case *ssa.Const:
		if v.Value == nil {
			return e.Zero(v.Type())
		}
		switch v.Value.Kind() {
		case constant.Bool:
			return e.Const(constant.BoolVal(v.Value))
		case constant.Int:
			if _, ok := kindOf(v.Type()); !ok {
				return Unknown{}
			}
			if n, ok := constant.Int64Val(v.Value); ok {
				return e.IntConst(n, e.Width)
			}
			// past what an int64 says: an unsigned constant above it
			c := e.IntConst(0, e.Width)
			c.Hi = e.C.T
			return c
		}
		return Unknown{}
	case *ssa.Global:
		return Glob{G: v, Addr: true}
	case *ssa.Function:
		return v
	case *ssa.Builtin:
		return v
	}
	return Unknown{}
}

// cond is v as a condition: itself where it is a truth value, and an input
// otherwise.
func (f *frame) cond(v ssa.Value, pos token.Pos) z.Lit {
	if c, ok := f.get(v).(Bool); ok {
		return c.L
	}
	return f.e.Fresh(types.Typ[types.Bool], pos, "a condition not followed").(Bool).L
}

// lose is for an instruction that is not followed: what it yields is an
// input, and any address among what it was given is let go of.
func (f *frame) lose(st *State, in ssa.Instruction, what string) {
	var ops [16]*ssa.Value
	for _, op := range in.Operands(ops[:0]) {
		if *op != nil {
			f.e.Escape(st, f.get(*op))
		}
	}
	if v, ok := in.(ssa.Value); ok {
		f.vals[v] = f.e.Fresh(v.Type(), in.Pos(), what)
	}
}

func (f *frame) block(b *ssa.BasicBlock, st *State) error {
	e := f.e
	for _, in := range b.Instrs {
		switch in := in.(type) {
		case *ssa.Phi:
			if f.shape.header[b] {
				// what the loop carries round: any value
				f.vals[in] = e.Fresh(in.Type(), in.Pos(), "a value a loop carries round")
				for i, p := range b.Preds {
					if f.edges[[2]*ssa.BasicBlock{p, b}] != nil {
						e.dropped = refs(e.dropped, f.get(in.Edges[i]))
					}
				}
				break
			}
			var v Value
			first := true
			for i, p := range b.Preds {
				es := f.edges[[2]*ssa.BasicBlock{p, b}]
				if es == nil {
					continue
				}
				x := f.get(in.Edges[i])
				if first {
					v, first = x, false
				} else {
					v = e.Mux(es.Cond, x, v)
				}
			}
			if first {
				v = Unknown{}
			}
			f.vals[in] = v
		case *ssa.Alloc:
			t := in.Type().Underlying().(*types.Pointer).Elem()
			r := Ref{O: e.NewObj(t, nil), Cell: whole(t)}
			st.know(r)
			f.vals[in] = r
		case *ssa.FieldAddr:
			f.vals[in] = f.fieldAddr(f.get(in.X), in.Field)
		case *ssa.Field:
			f.vals[in] = f.field(st, f.get(in.X), in.Field, in)
		case *ssa.UnOp:
			f.vals[in] = f.unop(st, in)
		case *ssa.BinOp:
			f.vals[in] = f.binop(in)
		case *ssa.Store:
			f.store(st, f.get(in.Addr), f.get(in.Val))
		case *ssa.Call:
			v, err := f.invoke(st, in, in.Common(), f.get(in.Common().Value), f.args(in.Common()))
			if err != nil {
				return err
			}
			f.vals[in] = v
		case *ssa.Defer:
			f.defers = append(f.defers, deferred{in, in.Common(), f.get(in.Common().Value), f.args(in.Common()), st.Cond})
		case *ssa.RunDefers:
			for i := len(f.defers) - 1; i >= 0; i-- {
				if err := f.runDeferred(st, f.defers[i]); err != nil {
					return err
				}
			}
		case *ssa.Go:
			c := in.Common()
			if e.OnGo != nil {
				e.OnGo(st, in, f.get(c.Value), f.args(c))
			}
			e.Escape(st, f.get(c.Value))
			for _, a := range f.args(c) {
				e.Escape(st, a)
			}
			e.Calls = append(e.Calls, Unfollowed{At: in, Cond: st.Cond, Why: "started as a goroutine", Go: true})
		case *ssa.Extract:
			if t, ok := f.get(in.Tuple).(Tuple); ok && in.Index < len(t) {
				f.vals[in] = t[in.Index]
			} else {
				f.vals[in] = e.Fresh(in.Type(), in.Pos(), "part of a result not followed")
			}
		case *ssa.Convert:
			x := f.get(in.X)
			if v, ok := x.(Int); ok {
				f.vals[in] = e.Convert(v, in.X.Type(), in.Type(), in.Pos())
			} else if _, ok := x.(Bool); ok {
				f.vals[in] = x
			} else {
				f.lose(st, in, "a conversion not followed")
			}
		case *ssa.ChangeType, *ssa.MakeInterface, *ssa.ChangeInterface:
			var ops [1]*ssa.Value
			f.vals[in.(ssa.Value)] = f.get(*in.Operands(ops[:0])[0])
		case *ssa.MakeClosure:
			cl := Closure{Fn: in.Fn.(*ssa.Function)}
			for _, b := range in.Bindings {
				cl.Free = append(cl.Free, f.get(b))
			}
			f.vals[in] = cl
		case *ssa.If:
			c := f.cond(in.Cond, in.Pos())
			t, el := st.clone(), st.clone()
			t.Cond, el.Cond = e.C.And(st.Cond, c), e.C.And(st.Cond, c.Not())
			f.edge(b, b.Succs[0], t)
			f.edge(b, b.Succs[1], el)
			return nil
		case *ssa.Jump:
			f.edge(b, b.Succs[0], st)
			return nil
		case *ssa.Return:
			var v Value = Unknown{}
			switch len(in.Results) {
			case 0:
			case 1:
				v = f.get(in.Results[0])
			default:
				t := make(Tuple, len(in.Results))
				for i, r := range in.Results {
					t[i] = f.get(r)
				}
				v = t
			}
			f.rets = append(f.rets, ret{st, v})
			return nil
		case *ssa.Panic:
			return nil // this way does not return: it is in nothing answered
		case *ssa.DebugRef:
		case *ssa.Send:
			e.Escape(st, f.get(in.X))
		case *ssa.MapUpdate:
			e.Escape(st, f.get(in.Key))
			e.Escape(st, f.get(in.Value))
		case *ssa.TypeAssert:
			f.lose(st, in, "a type assertion")
		case *ssa.Index, *ssa.IndexAddr, *ssa.Lookup, *ssa.Slice, *ssa.SliceToArrayPointer:
			f.lose(st, in, "an element of an array, slice, map or string")
		case *ssa.MakeMap, *ssa.MakeChan, *ssa.MakeSlice:
			f.lose(st, in, "a map, channel or slice")
		case *ssa.Range, *ssa.Next:
			f.lose(st, in, "a turn of a range over a map or string")
		case *ssa.Select:
			f.lose(st, in, "a select")
		case *ssa.MultiConvert:
			f.lose(st, in, "a conversion not followed")
		default:
			return ErrInstr{in.Pos(), fmt.Sprintf("%T", in)}
		}
		e.absorb(st)
	}
	return nil
}

// edge records the state in which b goes on to s. An edge that closes a
// loop is not followed: the loop's first block was read from a state that
// covers coming round.
func (f *frame) edge(b, s *ssa.BasicBlock, st *State) {
	if f.shape.back[[2]*ssa.BasicBlock{b, s}] {
		return
	}
	f.edges[[2]*ssa.BasicBlock{b, s}] = st
}

func (f *frame) args(c *ssa.CallCommon) []Value {
	args := make([]Value, len(c.Args))
	for i, a := range c.Args {
		args[i] = f.get(a)
	}
	return args
}

func whole(t types.Type) int {
	if _, ok := t.Underlying().(*types.Struct); ok {
		return -1
	}
	return 0
}

func (f *frame) fieldAddr(x Value, i int) Value {
	r, ok := x.(Ref)
	if !ok || r.Cell >= 0 || i >= len(r.O.Init) {
		f.e.dropped = refs(f.e.dropped, x)
		return Unknown{}
	}
	if r.O.Sub[i] != nil {
		return Ref{O: r.O.Sub[i], Cell: -1}
	}
	return Ref{O: r.O, Cell: i}
}

func (f *frame) field(st *State, x Value, i int, at ssa.Instruction) Value {
	o, ok := x.(*Obj)
	if !ok || i >= len(o.Init) {
		return f.e.Fresh(at.(ssa.Value).Type(), at.Pos(), "a field of something not followed")
	}
	if o.Sub[i] != nil {
		return o.Sub[i]
	}
	return st.Load(o, i) // a struct held by value is nobody else's
}

// snapshot is a copy of o as it stands in st: a struct taken by value.
func (f *frame) snapshot(st *State, o *Obj, pos token.Pos) *Obj {
	return f.snap(st, o, pos, nil)
}

func (f *frame) snap(st *State, o *Obj, pos token.Pos, root *Obj) *Obj {
	c := &Obj{Type: o.Type, Init: make([]Value, len(o.Init)), Sub: make([]*Obj, len(o.Sub)), names: o.names, cellT: o.cellT, root: root}
	if root == nil {
		c.root = c
	}
	for i := range o.Init {
		if o.Sub[i] != nil {
			c.Sub[i] = f.snap(st, o.Sub[i], pos, c.root)
			c.Init[i] = Unknown{}
			continue
		}
		c.Init[i] = f.e.Load(st, o, i, pos)
	}
	return c
}

func (f *frame) store(st *State, addr, v Value) {
	e := f.e
	r, ok := addr.(Ref)
	if !ok {
		e.Escape(st, v) // into memory this does not see
		return
	}
	if st.Escaped(e, r.O) != e.C.F {
		e.Escape(st, v) // into memory other code reads
	}
	st.know(v)
	if r.Cell >= 0 {
		st.Store(r.O, r.Cell, v)
		return
	}
	src, ok := v.(*Obj) // a whole struct assigned
	if !ok {
		// a struct this does not have the value of: every cell unknown
		e.eachCell(r.O, func(p *Obj, i int) { st.Store(p, i, Unknown{}) })
		return
	}
	f.copyInto(st, r.O, src)
}

func (f *frame) copyInto(st *State, dst, src *Obj) {
	for i := range dst.Init {
		if i >= len(src.Init) {
			st.Store(dst, i, Unknown{})
			continue
		}
		if dst.Sub[i] != nil && src.Sub[i] != nil {
			f.copyInto(st, dst.Sub[i], src.Sub[i])
			continue
		}
		if dst.Sub[i] != nil {
			f.e.eachCell(dst.Sub[i], func(p *Obj, j int) { st.Store(p, j, Unknown{}) })
			continue
		}
		st.Store(dst, i, st.Load(src, i))
	}
}

func (f *frame) unop(st *State, in *ssa.UnOp) Value {
	e := f.e
	x := f.get(in.X)
	switch in.Op {
	case token.MUL: // a load
		switch r := x.(type) {
		case Ref:
			if r.Cell < 0 {
				return f.snapshot(st, r.O, in.Pos())
			}
			return e.Load(st, r.O, r.Cell, in.Pos())
		case Glob:
			return Glob{G: r.G}
		}
		return e.Fresh(in.Type(), in.Pos(), "a load from memory not followed")
	case token.NOT:
		if b, ok := x.(Bool); ok {
			return Bool{b.L.Not()}
		}
	case token.SUB:
		if v, ok := x.(Int); ok {
			return e.Arith(e.IntConst(0, len(v.Bits)), v, true, in.Type(), in.Pos())
		}
	}
	return e.Fresh(in.Type(), in.Pos(), "an operation not followed")
}

func (f *frame) binop(in *ssa.BinOp) Value {
	e := f.e
	x, y := f.get(in.X), f.get(in.Y)
	if a, ok := x.(Bool); ok {
		if b, ok := y.(Bool); ok {
			switch in.Op {
			case token.EQL:
				return Bool{e.C.Xor(a.L, b.L).Not()}
			case token.NEQ, token.XOR:
				return Bool{e.C.Xor(a.L, b.L)}
			case token.AND:
				return Bool{e.C.And(a.L, b.L)}
			case token.OR:
				return Bool{e.C.Or(a.L, b.L)}
			}
		}
	}
	if a, ok := x.(Int); ok {
		if b, ok := y.(Int); ok {
			switch in.Op {
			case token.EQL:
				return e.EqInt(a, b, in.Pos())
			case token.NEQ:
				return Bool{e.EqInt(a, b, in.Pos()).L.Not()}
			case token.LSS:
				return e.Less(a, b, in.Pos())
			case token.GTR:
				return e.Less(b, a, in.Pos())
			case token.LEQ:
				return Bool{e.Less(b, a, in.Pos()).L.Not()}
			case token.GEQ:
				return Bool{e.Less(a, b, in.Pos()).L.Not()}
			case token.ADD:
				return e.Arith(a, b, false, in.Type(), in.Pos())
			case token.SUB:
				return e.Arith(a, b, true, in.Type(), in.Pos())
			}
		}
	}
	return e.Fresh(in.Type(), in.Pos(), "an operation not followed")
}

// runDeferred runs a deferred call where it was deferred, and leaves the
// state as it was where it was not.
func (f *frame) runDeferred(st *State, d deferred) error {
	e := f.e
	if d.cond == e.C.F {
		return nil
	}
	was := st.Cond
	sub := st.clone()
	sub.Cond = e.C.And(was, d.cond)
	if _, err := f.invoke(sub, d.at, d.call, d.fn, d.args); err != nil {
		return err
	}
	if sub.Cond == was { // deferred on every way here
		*st = *sub
		return nil
	}
	rest := st.clone()
	rest.Cond = e.C.And(was, d.cond.Not())
	*st = *e.Merge([]*State{sub, rest})
	return nil
}

// invoke is a call: handed to the hook, or one of the few builtins read,
// or gone into where its body is at hand, or else Unfollowed.
func (f *frame) invoke(st *State, at ssa.Instruction, c *ssa.CallCommon, fn Value, args []Value) (Value, error) {
	e := f.e
	if e.Hook != nil {
		e.ctx = f.loopCtx()
		if v, ok := e.Hook(e, st, at, c, args); ok {
			st.know(v)
			return v, nil
		}
	}
	res := c.Signature().Results()
	fresh := func(what string) Value {
		switch res.Len() {
		case 0:
			return Unknown{}
		case 1:
			return e.Fresh(res.At(0).Type(), at.Pos(), what)
		}
		return e.Fresh(res, at.Pos(), what)
	}
	if bi, ok := c.Value.(*ssa.Builtin); ok && !c.IsInvoke() {
		return f.builtin(st, at, bi, args, fresh), nil
	}
	var callee *ssa.Function
	var free []Value
	if !c.IsInvoke() {
		callee = c.StaticCallee()
		switch v := fn.(type) {
		case *ssa.Function:
			callee = v
		case Closure:
			callee, free = v.Fn, v.Free
		}
	}
	why := ""
	switch {
	case c.IsInvoke():
		why = "a method called through an interface"
	case callee == nil:
		why = "a call through a function value"
	case len(callee.Blocks) == 0:
		why = "a function with no body here"
	case f.depth >= e.Depth:
		why = "a call deeper than calls are followed"
	}
	coarse := false
	if why == "" && e.Follow != nil && !e.Follow(at, callee) {
		why, coarse = "a call not yet gone into", true
	}
	if why != "" {
		e.letting = at.Pos()
		e.Escape(st, fn)
		for _, a := range args {
			e.Escape(st, a)
		}
		e.letting = token.NoPos
		e.Calls = append(e.Calls, Unfollowed{At: at, Cond: st.Cond, Why: why, Coarse: coarse})
		return fresh("the result of " + why), nil
	}
	out, v, err := e.run(callee, args, free, st, f.depth+1, f.loopCtx())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", callee, err)
	}
	// What the callee wrote stands; where it did not return (a panic), the
	// caller does not go on.
	*st = *out
	return v, nil
}

// builtin is a call of one of Go's own functions. None of them touches
// what this follows but by what it is handed.
func (f *frame) builtin(st *State, at ssa.Instruction, bi *ssa.Builtin, args []Value, fresh func(string) Value) Value {
	e := f.e
	switch bi.Name() {
	case "min", "max":
		if len(args) == 0 {
			break
		}
		v, ok := args[0].(Int)
		for _, a := range args[1:] {
			x, isInt := a.(Int)
			if !ok || !isInt {
				ok = false
				break
			}
			lt := e.Less(x, v, at.Pos())
			if bi.Name() == "max" {
				lt = e.Less(v, x, at.Pos())
			}
			v = e.muxInt(lt.L, x, v)
		}
		if ok {
			return v
		}
	case "append", "copy":
		// what is appended or copied is from then on in a slice
		for _, a := range args {
			e.Escape(st, a)
		}
	}
	return fresh("the result of the builtin " + bi.Name())
}

// input is a value nothing is known of, as one bit.
func (e *Eval) input() z.Lit {
	if e.NewInput != nil {
		return e.NewInput()
	}
	return e.C.Lit()
}

// Continue is calling fn with args from the state st, as part of what the
// code does, read at the level the code around it is read at: for a hook
// that runs, where it is called, what a marker hands it (a goroutine's
// body read as following on from where it was started).
func (e *Eval) Continue(st *State, fn Value, args []Value) (*State, Value, error) {
	var callee *ssa.Function
	var free []Value
	switch v := fn.(type) {
	case *ssa.Function:
		callee = v
	case Closure:
		callee, free = v.Fn, v.Free
	default:
		return nil, nil, fmt.Errorf("not a function whose body is at hand: %T", fn)
	}
	was := e.ctx
	defer func() { e.ctx = was }()
	return e.run(callee, args, free, st.clone(), 1, e.ctx)
}

// Peek is what calling fn with args would answer from the state st, which
// it leaves as it is: for asking something of a state without the asking
// being part of what the code does.
func (e *Eval) Peek(st *State, fn Value, args []Value) (Value, error) {
	var callee *ssa.Function
	var free []Value
	switch v := fn.(type) {
	case *ssa.Function:
		callee = v
	case Closure:
		callee, free = v.Fn, v.Free
	default:
		return nil, fmt.Errorf("not a function whose body is at hand: %T", fn)
	}
	// What is peeked at is how a marker reads a value: it is read whole,
	// whatever level the code around it is read at.
	was, follow := e.ctx, e.Follow
	e.Follow = nil
	defer func() { e.ctx, e.Follow = was, follow }()
	_, v, err := e.run(callee, args, free, st.clone(), 1, e.ctx)
	return v, err
}
