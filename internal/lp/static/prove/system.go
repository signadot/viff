// Package prove shows things of a model and of the code marked against it,
// without running the code. It builds the model as a sequential circuit,
// its facts the latches, and asks go-air/reach whether a bad state can be
// reached; and it reads the code of each step into the same form and asks
// whether the code can do what the step does not.
package prove

import (
	"fmt"
	"go/token"
	"go/types"
	"reflect"
	"strings"

	"github.com/go-air/gini"
	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/sym"
)

// System is a model as a circuit.
type System[S comparable] struct {
	Model lp.Model[S]
	Prog  *load.Program
	S     *logic.S
	Ev    *sym.Eval

	named   *types.Named     // the model's state type, in the program read
	reqs    map[string]z.Lit // by step: what its caller owes at entry
	own     *ownPass[S]      // set while Owed reads
	sat     *gini.Gini       // the solver Owed asks, and what it has been given
	marks   []int8
	goNote  func(st *sym.State, at *ssa.Go) // called at each go statement, where set
	lastRet sym.Value                       // what the function last read answers
	touch   map[*ssa.Function]bool          // for Owed: what can come to a marker or a seam
	early   map[token.Pos]string            // by read marker: why it is not the moment its value was read, where it is not
	state   *sym.Obj                        // the state: each cell a fact's latches
	cells   []cellInfo[S]                   // by cell index
	steps   []*stepC
	sel     []z.Lit // inputs: which step is tried
	watch   z.Lit   // a literal to read at each moment of a trace, or none
	// onSaw, where set, answers what the k-th read of the function being
	// read sees of a cell: its value at that read's own moment.
	onSaw func(k, cell int) sym.Value

	// OneByOne asks each thing of a taking as a question of its own from the
	// start, and not first whether any of them can go wrong.
	OneByOne bool
	// Shallow reads only the functions that take a step themselves, and
	// not the ways into the package: quicker, and blind to a change made
	// outside every step.
	Shallow bool
	// Unread is the functions that could not be read, and why.
	Unread []string
	// Marked, where it is set, is the names of the facts the code is held
	// to: the ones it marks. A fact not named is the model's alone: the
	// code is not asked what it leaves there.
	Marked []string
	// From, where it is set, is the names of the functions to read from,
	// in place of every way into the package.
	From []string

	// Invariants is what was found of each lp.Invariant in the code read
	// (Code).
	Invariants []Invariant
	// Reads is how many places the code says a value it holds is a fact by
	// the short form (Saw, SawAs): invariants of the second standing,
	// which no reading can show.
	Reads   int
	sawAt   map[token.Pos]bool
	stated  []stated // the invariants the reading in hand came to
	collect bool     // whether the reading in hand is to note them

	// Coarse reads the code at its coarsest: a call is gone into only if it
	// can come to one of lp's markers, or is in Followed. Anything else the
	// code calls is not read: what it answers is unknown. Followed is the
	// calls a question turned on, and is what Refine adds to.
	Coarse   bool
	Followed map[token.Position]bool
	reaches  map[*ssa.Function]bool
	// Outward is the functions read from their callers and not alone.
	Outward map[*ssa.Function]bool
	callers map[*ssa.Function][]*ssa.Function
	// ways is the ways in the last Code read from, after Outward: Between
	// reads from the same, where From does not name them.
	ways  []*ssa.Function
	found func(k Kind, step, fact string, pos token.Position) bool
	// Takings is where each taking Code read begins.
	Takings map[token.Pos]bool

	// inline: a goroutine the code starts with lp.Go is read on from
	// where it is started, its takings after those before (Atomic).
	inline bool

	// code, in a reading of one goroutine beside the model (Thread), names
	// the moment the code came past, from the latches before and after.
	code func(before, after func(z.Lit) bool) string

	// outOf is, by cell, that the step tried leaves there an integer the
	// cell's latches cannot say: below or above their width.
	outOf []z.Lit
}

// Width is how many bits an integer fact is given: what it can say is
// -2^(Width-1) to 2^(Width-1)-1. A step that leaves a fact outside that is
// found, as a statement of its own that fails (Statements), and is not
// wrapped round. More bits is the refinement.
var Width = 8

type cellInfo[S any] struct {
	name  string
	fact  lp.AnyFact[S] // nil for a field that is no declared fact
	isInt bool
	lits  []z.Lit // the latches, least significant first
}

type stepC struct {
	name string
	en   z.Lit       // it can be taken
	up   z.Lit       // its process, and the one that is in, are running
	next []sym.Value // by cell: what each holds after
	fn   *ssa.Function
}

// Compile builds m as a circuit, reading its steps' methods from prog.
func Compile[S comparable](prog *load.Program, m lp.Model[S]) (*System[S], error) {
	s := logic.NewS()
	ev := sym.New(&s.C)
	ev.Width = Width
	sys, err := newSystem(prog, m, s, ev)
	if err != nil {
		return nil, err
	}
	if err := sys.buildState(nil); err != nil {
		return nil, err
	}
	if err := sys.buildSteps(true); err != nil {
		return nil, err
	}
	sys.wire()
	return sys, nil
}

func newSystem[S comparable](prog *load.Program, m lp.Model[S], s *logic.S, ev *sym.Eval) (*System[S], error) {
	rt := reflect.TypeFor[S]()
	sys := &System[S]{Model: m, Prog: prog, S: s, Ev: ev, watch: z.LitNull}
	for _, p := range prog.SSA.AllPackages() {
		if p.Pkg.Path() != rt.PkgPath() {
			continue
		}
		if t := p.Type(rt.Name()); t != nil {
			sys.named, _ = t.Type().(*types.Named)
		}
	}
	if sys.named == nil {
		return nil, fmt.Errorf("%s: not found in the program read", rt)
	}
	if _, ok := sys.named.Underlying().(*types.Struct); !ok {
		return nil, fmt.Errorf("%s: not a struct", rt)
	}
	if len(m.Given) > 0 {
		return nil, fmt.Errorf("%s: rests on another model's statements (Given): not built", m.Name)
	}
	return sys, nil
}

// buildState makes the state: a latch for each bit of each field. A field
// named in shared is not made: it is the value given, which another copy
// of the model has too.
func (sys *System[S]) buildState(shared map[string]sym.Value) error {
	rt := reflect.TypeFor[S]()
	m := sys.Model
	st := sys.named.Underlying().(*types.Struct)
	facts := map[string]lp.AnyFact[S]{}
	for _, f := range m.Facts {
		facts[f.Name()] = f
	}
	init := reflect.ValueOf(m.Init)
	sys.cells = make([]cellInfo[S], st.NumFields())
	var err error
	sys.state = sys.Ev.NewObj(sys.named, func(o *sym.Obj, i int, f *types.Var) sym.Value {
		ci := cellInfo[S]{name: f.Name(), fact: facts[f.Name()]}
		iv := init.Field(i)
		b, basic := f.Type().Underlying().(*types.Basic)
		var v sym.Value
		switch {
		case shared[f.Name()] != nil:
			v = shared[f.Name()]
			switch x := v.(type) {
			case sym.Bool:
				ci.lits = []z.Lit{x.L}
			case sym.Int:
				ci.isInt, ci.lits = true, x.Bits
			}
		case basic && b.Info()&types.IsBoolean != 0:
			l := sys.latch(iv.Bool())
			ci.lits, v = []z.Lit{l}, sym.Bool{L: l}
		case basic && b.Info()&types.IsInteger != 0:
			w := sys.Ev.Width
			n := intOf(iv)
			if n < -(1<<uint(w-1)) || n > 1<<uint(w-1)-1 {
				err = fmt.Errorf("%s.%s starts at %d: outside what %d bits say", rt.Name(), f.Name(), n, w)
			}
			x := sym.Int{Bits: make([]z.Lit, w), Lo: sys.S.F, Hi: sys.S.F}
			for k := range x.Bits {
				x.Bits[k] = sys.latch(uint64(n)>>uint(k)&1 == 1)
			}
			ci.isInt, ci.lits, v = true, x.Bits, x
		default:
			err = fmt.Errorf("%s.%s: a %s is not followed", rt.Name(), f.Name(), f.Type())
		}
		sys.cells[i] = ci
		return v
	})
	return err
}

// latch makes a latch that starts as init says, and answers the literal
// that is its value. (Needs reach v0.1.4: before it, a bounded trace had a
// latch that starts true as false at the start.)
func (sys *System[S]) latch(init bool) z.Lit {
	return sys.S.Latch(sys.lit(init))
}

// setNext sets what a value made by latch is at the next moment.
func (sys *System[S]) setNext(val, next z.Lit) {
	sys.S.SetNext(val, next)
}

func (sys *System[S]) lit(b bool) z.Lit {
	if b {
		return sys.S.T
	}
	return sys.S.F
}

func (sys *System[S]) cur(i int) sym.Value { return sys.state.Init[i] }

// eq is whether two values of a cell are the same, where that can be said.
// An integer outside its width is the same as nothing.
func (sys *System[S]) eq(a, b sym.Value) (z.Lit, bool) {
	switch x := a.(type) {
	case sym.Bool:
		if y, ok := b.(sym.Bool); ok {
			return sys.S.Xor(x.L, y.L).Not(), true
		}
	case sym.Int:
		if y, ok := b.(sym.Int); ok {
			C := sys.S
			n := len(x.Bits)
			if len(y.Bits) > n {
				n = len(y.Bits)
			}
			x, y = sys.Ev.Resize(x, n), sys.Ev.Resize(y, n)
			eq := C.Ands(x.Lo.Not(), x.Hi.Not(), y.Lo.Not(), y.Hi.Not())
			for i := range x.Bits {
				eq = C.And(eq, C.Xor(x.Bits[i], y.Bits[i]).Not())
			}
			return eq, true
		}
	}
	return sys.S.F, false
}

// signed is the integer a cell's latches say, each read by val.
func signed(lits []z.Lit, val func(z.Lit) bool) int64 {
	n := int64(0)
	for k, l := range lits {
		if val(l) {
			n |= 1 << uint(k)
		}
	}
	if w := len(lits); w < 64 && n>>uint(w-1)&1 == 1 {
		n -= 1 << uint(w)
	}
	return n
}

func (sys *System[S]) cellOf(f lp.AnyFact[S]) int {
	for i, c := range sys.cells {
		if c.fact != nil && c.fact.Name() == f.Name() {
			return i
		}
	}
	return -1
}

// nonzero is whether a cell holds something other than its zero value.
func (sys *System[S]) nonzero(v sym.Value) z.Lit {
	switch x := v.(type) {
	case sym.Bool:
		return x.L
	case sym.Int:
		return sys.S.Ors(append([]z.Lit{x.Lo, x.Hi}, x.Bits...)...)
	}
	return sys.S.F
}

func (sys *System[S]) method(name string, value bool) *ssa.Function {
	var recv types.Type = types.NewPointer(sys.named)
	if value {
		recv = sys.named
	}
	sel := sys.Prog.SSA.MethodSets.MethodSet(recv).Lookup(sys.named.Obj().Pkg(), name)
	if sel == nil {
		return nil
	}
	return sys.Prog.SSA.MethodValue(sel)
}

// buildSteps reads the steps somebody wrote and, if generated says so,
// makes the ones the facts' places imply.
func (sys *System[S]) buildSteps(generated bool) error {
	m := sys.Model
	only := func(name string) bool {
		if m.Only == nil {
			return true
		}
		for _, n := range m.Only {
			if n == name {
				return true
			}
		}
		return false
	}
	var alive []lp.AnyFact[S]
	for _, f := range m.Facts {
		if f.Kind() == lp.KindAlive {
			alive = append(alive, f)
		}
	}
	same := func() []sym.Value {
		out := make([]sym.Value, len(sys.cells))
		for i := range out {
			out[i] = sys.cur(i)
		}
		return out
	}
	// The steps somebody wrote: each a method on the state.
	for _, st := range append(append([]*lp.Step[S]{}, m.Steps...), m.Assumes...) {
		if !only(st.Name) {
			continue
		}
		fn := sys.method(st.Name, false)
		if fn == nil {
			return fmt.Errorf("step %s: no method of that name on *%s", st.Name, sys.named.Obj().Name())
		}
		out, ret, err := sys.Ev.Run(fn, []sym.Value{sym.Ref{O: sys.state, Cell: -1}}, sys.Ev.Start())
		if err != nil {
			return fmt.Errorf("step %s: %w", st.Name, err)
		}
		can, ok := ret.(sym.Bool)
		if !ok {
			return fmt.Errorf("step %s: what it answers is not followed", st.Name)
		}
		sc := &stepC{name: st.Name, en: sys.S.And(out.Cond, can.L), up: sys.S.T, fn: fn, next: make([]sym.Value, len(sys.cells))}
		for i := range sys.cells {
			sc.next[i] = out.Load(sys.state, i)
		}
		// It runs only while its process is alive, and the one that is in.
		for _, f := range alive {
			if st.Proc() != nil && st.Proc().Within(f.Process()) {
				sc.up = sys.S.And(sc.up, sys.nonzero(sys.cur(sys.cellOf(f))))
			}
		}
		sc.en = sys.S.And(sc.en, sc.up)
		sys.steps = append(sys.steps, sc)
	}
	if !generated {
		return nil
	}
	// The ones the facts' places imply: for each process, coming up and dying.
	for _, p := range m.Processes() {
		if m.Dies[p] != nil {
			return fmt.Errorf("%s: says what dies with %s beyond its memory (Dies): not built", m.Name, p.Name)
		}
		var mine []int
		for _, f := range m.Facts {
			if f.Kind().InMemory() && f.Process().Within(p) {
				mine = append(mine, sys.cellOf(f))
			}
		}
		for _, f := range m.Facts {
			if f.Kind() == lp.KindAlive && f.Process() == p && only("New("+p.Name+")") {
				c := sys.cellOf(f)
				sc := &stepC{name: "New(" + p.Name + ")", en: sys.nonzero(sys.cur(c)).Not(), next: same()}
				sc.next[c] = sym.Bool{L: sys.S.T}
				sys.steps = append(sys.steps, sc)
			}
		}
		if !only("Crash(" + p.Name + ")") {
			continue
		}
		sc := &stepC{name: "Crash(" + p.Name + ")", en: sys.S.F, next: same()}
		for _, c := range mine {
			sc.en = sys.S.Or(sc.en, sys.nonzero(sys.cur(c)))
			sc.next[c] = sys.Ev.Zero(sys.named.Underlying().(*types.Struct).Field(c).Type())
		}
		sys.steps = append(sys.steps, sc)
	}
	return nil
}

// wire sets each latch's next value: what the step tried leaves there if
// it can be taken, and what was there if not.
func (sys *System[S]) wire() {
	n := 1
	for 1<<n < len(sys.steps) {
		n++
	}
	for i := 0; i < n; i++ {
		sys.sel = append(sys.sel, sys.S.Lit())
	}
	sys.outOf = make([]z.Lit, len(sys.cells))
	for ci := range sys.cells {
		sys.outOf[ci] = sys.S.F
		v := sys.cur(ci)
		for si, st := range sys.steps {
			v = sys.Ev.Mux(sys.S.And(sys.chosen(si), st.en), st.next[ci], v)
		}
		switch x := v.(type) {
		case sym.Bool:
			sys.setNext(sys.cells[ci].lits[0], x.L)
		case sym.Int:
			x = sys.Ev.Resize(x, len(sys.cells[ci].lits))
			sys.outOf[ci] = sys.S.Or(x.Lo, x.Hi)
			for k, l := range sys.cells[ci].lits {
				sys.setNext(l, x.Bits[k])
			}
		default:
			panic(fmt.Sprintf("%s: what a step leaves there is not followed", sys.cells[ci].name))
		}
	}
}

// chosen is whether the inputs name step i.
func (sys *System[S]) chosen(i int) z.Lit {
	c := sys.S.T
	for k, l := range sys.sel {
		if i>>uint(k)&1 == 0 {
			l = l.Not()
		}
		c = sys.S.And(c, l)
	}
	return c
}

// holds is the statement named, as a literal over the present state.
func (sys *System[S]) holds(name string) (z.Lit, error) {
	if rest, ok := strings.CutPrefix(name, "Carried("); ok {
		fname := strings.TrimSuffix(rest, ")")
		for _, f := range sys.Model.Facts {
			if f.Name() == fname && f.Carrier() != nil {
				owed := sys.nonzero(sys.cur(sys.cellOf(f)))
				carried := sys.nonzero(sys.cur(sys.cellOf(f.Carrier())))
				return sys.S.Implies(owed, carried), nil
			}
		}
		return z.LitNull, fmt.Errorf("%s: no such owed fact", name)
	}
	fn := sys.method(name, true)
	if fn == nil {
		return z.LitNull, fmt.Errorf("statement %s: no method of that name on %s", name, sys.named.Obj().Name())
	}
	_, ret, err := sys.Ev.Run(fn, []sym.Value{sys.state}, sys.Ev.Start())
	if err != nil {
		return z.LitNull, fmt.Errorf("statement %s: %w", name, err)
	}
	b, ok := ret.(sym.Bool)
	if !ok {
		return z.LitNull, fmt.Errorf("statement %s: what it answers is not followed", name)
	}
	return b.L, nil
}

// intOf is an integer field's value, signed or not.
func intOf(v reflect.Value) int64 {
	if v.CanUint() {
		return int64(v.Uint())
	}
	return v.Int()
}

// setInt sets an integer field, signed or not.
func setInt(v reflect.Value, n int64) {
	if v.CanUint() {
		v.SetUint(uint64(n))
		return
	}
	v.SetInt(n)
}
