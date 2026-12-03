package prove

// What a caller owes where it enters a step (lp.Model's Requires) is about
// facts that are the caller's own: what it holds, which nobody else can
// change (lp.Result's Stable is where that is asked). So it can be followed
// through the caller's code alone, one activation at a time, with no model
// run beside it: the facts start as nothing held, each step the code takes
// sets them, and at each place a step is entered what it requires must
// hold on every way there.
//
// A seam is where one package hands what it holds to another through a
// function it was given: a field that holds a function. The two sides are
// read apart and meet at one statement. The side that calls must have made
// it true at the call, and holds nothing after. The function that is
// called starts from it, and must hold nothing when it returns.
//
// Every way in must also return holding nothing: what is held and not
// handed on or given up is lost.
//
// A PACKAGE IS READ ALONE. From a way in, only calls within its own package
// are gone into. A call into another package is one of two things. If the
// function called is the code of a step, it is taken as what that code was
// found to do, read once and alone: which steps it can take, what each
// leaves of the caller's own facts, and what it answers with each (its
// summary). Otherwise it is not gone into, and is taken to leave the
// caller's own facts as they are: it is a way in of its own package, held
// to returning with nothing there. So what one activation holds passes
// between packages only at a step or at a seam.
//
// Each way in is read in a circuit of its own, with one solver asked every
// question about it: what is read of one does not weigh on the next.

import (
	"fmt"
	"go/token"
	"go/types"
	"sort"

	"github.com/go-air/gini"
	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/sym"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// Seam is a function-valued field one package calls and another fills.
type Seam struct {
	Field string // the field, as Type.Field: where it is called through; "" for a goroutine started by name
	Func  string // the function it is filled with, by name: read as starting from Holds
	Holds string // the statement, a method of the model's state, over the caller's own facts
}

// Owes is a place where what is owed is not shown.
type Owes struct {
	From string         // the way in
	Pos  token.Position // where
	What string
}

// OwedStat is what Owed read.
type OwedStat struct {
	Ways   []string // the ways in read, each alone
	Steps  int      // entries to a step that requires something, checked
	Seams  int      // calls through a seam, checked
	Summed int      // calls into another package's step, taken by its summary
	Whole  []string // steps' code gone into whole, having no summary, and why
	Unread []string
}

type ownPass[S comparable] struct {
	sys   *System[S]
	cells []int // the caller's own facts
	facts *sym.Obj
	start z.Lit // what holds where the way in begins
	seams map[string]Seam
	entry map[string]Seam // by the function a seam is filled with
	from  string
	pkg   *ssa.Package              // the package of the way in being read
	sums  map[*ssa.Function]*summed // by the code of a step: what it does
	whole map[*ssa.Function]bool    // the code of a step that has no summary
	stat  *OwedStat
	out   *[]Owes
	seen  map[string]bool
}

// summed is what the code of a step was found to do, read alone.
type summed struct {
	outs    []outcome
	results int // how many values it answers
	boolAt  int // which of them is the bool that says what happened; -1 for none
}

// outcome is one way a call of a step's code can go.
type outcome struct {
	steps []taken // the steps it takes, in the order the code comes to them; none where it takes none
	ans   int8    // what it answers: 1 true, 0 false, -1 not known
	hands *Seam   // the goroutine it starts and hands what is held to, if any
}

// taken is one step an outcome takes.
type taken struct {
	step string
	sets map[int]bool // by own cell: what the step leaves there
}

// Owed checks, for every way into the code read, that what each step
// requires of its caller holds where the code enters it, that each seam is
// called holding what it says, and that nothing is held at the end. own
// names the facts that are a caller's own.
func (sys *System[S]) Owed(voc *vocab.Vocabulary, own []string, seams []Seam) ([]Owes, OwedStat, error) {
	var stat OwedStat
	var out []Owes
	seamOf, entry := map[string]Seam{}, map[string]Seam{}
	for _, s := range seams {
		if s.Field != "" {
			seamOf[s.Field] = s
		}
		entry[s.Func] = s
	}
	var cells []int
	for _, n := range own {
		found := false
		for i, c := range sys.cells {
			if c.name == n {
				cells, found = append(cells, i), true
			}
		}
		if !found {
			return nil, stat, fmt.Errorf("%s: no such fact", n)
		}
	}
	stepNamed := func(of *System[S]) map[string]*stepC {
		m := map[string]*stepC{}
		for _, st := range of.steps {
			m[st.name] = st
		}
		return m
	}
	// What can come to a marker or a seam, and what nothing here calls.
	model := sys.named.Obj().Pkg()
	called := map[*ssa.Function]bool{}
	calls := map[*ssa.Function][]*ssa.Function{}
	touch := map[*ssa.Function]bool{}
	across := map[*ssa.Function]bool{} // called from another package
	for _, fn := range sys.Prog.Code {
		if fn.Pkg != nil && fn.Pkg.Pkg == model {
			continue
		}
		if sys.canMark(fn) {
			touch[fn] = true
		}
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				c, ok := in.(ssa.CallInstruction)
				if !ok {
					continue
				}
				if _, is := seamOf[seamField(c.Common())]; is {
					touch[fn] = true
				}
				if callee := c.Common().StaticCallee(); callee != nil {
					calls[fn] = append(calls[fn], callee)
					if _, isGo := in.(*ssa.Go); !isGo {
						called[callee] = true
						if callee.Pkg != nil && callee.Pkg != fn.Pkg {
							across[callee] = true
						}
					}
				}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for fn, cs := range calls {
			for _, c := range cs {
				if touch[c] && !touch[fn] {
					touch[fn], changed = true, true
				}
			}
		}
	}
	var roots, steps []*ssa.Function
	for _, fn := range sys.Prog.Code {
		if !touch[fn] || fn.Pkg == nil || fn.Pkg.Pkg == model {
			continue
		}
		// The code of a step, and whatever another package calls that
		// comes to one: what it requires at entry is its callers' to
		// bring, and is asked where they call it, by what a call of it
		// does (its summary). It is not a way in of its own.
		_, isEntry := entry[fn.Name()]
		if begins(fn, voc, stepNamed(sys)) || (across[fn] && !isEntry) {
			steps = append(steps, fn)
			continue
		}
		exported := fn.Object() != nil && fn.Object().Exported()
		if !called[fn] || exported || isEntry {
			roots = append(roots, fn)
		}
	}
	byName := func(fs []*ssa.Function) {
		sort.Slice(fs, func(i, j int) bool { return fs[i].String() < fs[j].String() })
	}
	byName(roots)
	byName(steps)

	// What the code of each step does, each read alone in a circuit of its
	// own.
	sums := map[*ssa.Function]*summed{}
	whole := map[*ssa.Function]bool{}
	for _, fn := range steps {
		sub, err := Compile(sys.Prog, sys.Model)
		if err != nil {
			return nil, stat, err
		}
		sm, why := sub.summarize(fn, voc, stepNamed(sub), cells, entry, seamOf)
		if sm == nil {
			stat.Whole = append(stat.Whole, fmt.Sprintf("%s: %s", fn, why))
			whole[fn] = true
			continue
		}
		sums[fn] = sm
	}

	seen := map[string]bool{}
	for _, fn := range roots {
		sub, err := Compile(sys.Prog, sys.Model)
		if err != nil {
			return nil, stat, err
		}
		p := &ownPass[S]{sys: sub, cells: cells, seams: seamOf, entry: entry, from: fn.String(), pkg: fn.Pkg, sums: sums, whole: whole, stat: &stat, out: &out, seen: seen}
		stat.Ways = append(stat.Ways, fn.String())
		ev := sub.Ev
		sub.Coarse, sub.touch, sub.own = true, touch, p
		sub.onSaw = func(k, c int) sym.Value {
			if p.isOwn(c) {
				return p.facts.Init[c]
			}
			return ev.Fresh(sub.named.Underlying().(*types.Struct).Field(c).Type(), token.NoPos, "a fact as it is at one read")
		}
		// The caller's own facts at the start: nothing held; or, for the
		// function a seam is filled with, anything the seam's statement
		// allows.
		s, isEntry := entry[fn.Name()]
		p.facts = ev.NewObj(sub.named, func(o *sym.Obj, i int, f *types.Var) sym.Value {
			if !p.isOwn(i) {
				return sub.cur(i)
			}
			if isEntry {
				return ev.Fresh(f.Type(), fn.Pos(), "what its caller holds, where a seam is entered")
			}
			return ev.Const(false)
		})
		p.start = sub.S.T
		if isEntry {
			h, err := sub.holdsOver(s.Holds, p.facts.Init)
			if err != nil {
				return nil, stat, err
			}
			p.start = h
		}
		if _, _, err := sub.readAs(fn, voc, stepNamed(sub), p.facts); err != nil {
			stat.Unread = append(stat.Unread, fmt.Sprintf("%s: %v", fn, err))
		}
	}
	return out, stat, nil
}

// summarize reads the code of a step alone and answers what a call of it
// can do: nil, and why, where that cannot be said in the form kept here,
// so that the code is gone into whole wherever it is called.
func (sys *System[S]) summarize(fn *ssa.Function, voc *vocab.Vocabulary, steps map[string]*stepC, own []int, entry map[string]Seam, seams map[string]Seam) (*summed, string) {
	type started struct {
		cond z.Lit
		seam Seam
	}
	var goes []started
	sys.Coarse = true
	sys.goNote = func(st *sym.State, at *ssa.Go) {
		var g *ssa.Function
		switch x := at.Common().Value.(type) {
		case *ssa.Function:
			g = x
		case *ssa.MakeClosure:
			g, _ = x.Fn.(*ssa.Function)
		}
		if g == nil {
			return
		}
		if s, ok := entry[g.Name()]; ok {
			goes = append(goes, started{st.Cond, s})
		}
	}
	regions, _, err := sys.readAs(fn, voc, steps, sys.state)
	sys.goNote = nil
	if err != nil {
		return nil, err.Error()
	}
	C := sys.S
	sm := &summed{boolAt: -1, results: fn.Signature.Results().Len()}
	var ans z.Lit = z.LitNull
	switch r := sys.lastRet.(type) {
	case sym.Bool:
		ans, sm.boolAt = r.L, 0
	case sym.Tuple:
		for i, v := range r {
			if b, ok := v.(sym.Bool); ok {
				ans, sm.boolAt = b.L, i
			}
		}
	}
	answers := func(c z.Lit) []int8 {
		if ans == z.LitNull {
			return []int8{-1}
		}
		var out []int8
		if sys.possible(C.And(c, ans)) {
			out = append(out, 1)
		}
		if sys.possible(C.And(c, ans.Not())) {
			out = append(out, 0)
		}
		return out
	}
	// Each taking: when it ends, and what it leaves of the caller's own.
	// An outcome's steps are kept in the order the takings were begun.
	// That is the order they are taken in on every way through the code
	// only where no taking can come round again and none is begun inside
	// another. Where that cannot be said, there is no summary.
	if why := unordered(fn, regions, seams); why != "" {
		return nil, why
	}
	if len(regions) > 4 {
		return nil, "it has more than four takings"
	}
	for _, r := range regions {
		if sys.possible(r.open) {
			return nil, fmt.Sprintf("it may return with %s under way", r.step)
		}
	}
	conds := make([]z.Lit, len(regions))
	each := make([]taken, len(regions))
	for ri, r := range regions {
		c := C.F
		sets := map[int]bool{}
		for _, e := range r.exits {
			if e.end {
				c = C.Or(c, e.cond)
			}
		}
		for _, cell := range own {
			var val, has, hasNot bool
			for _, e := range r.exits {
				if !e.end || !sys.possible(e.cond) {
					continue
				}
				switch e.wrote[cell] {
				case C.F:
					hasNot = true
					continue
				case C.T:
				default:
					return nil, fmt.Sprintf("%s sets %s on some ways and not on others", r.step, sys.cells[cell].name)
				}
				b, ok := e.facts[cell].(sym.Bool)
				if !ok || (b.L != C.T && b.L != C.F) {
					return nil, fmt.Sprintf("what %s sets %s to is not a constant", r.step, sys.cells[cell].name)
				}
				if has && val != (b.L == C.T) {
					return nil, fmt.Sprintf("%s sets %s differently on different ways", r.step, sys.cells[cell].name)
				}
				val, has = b.L == C.T, true
			}
			if has && hasNot {
				return nil, fmt.Sprintf("%s sets %s on some ways and not on others", r.step, sys.cells[cell].name)
			}
			if has {
				sets[cell] = val
			}
		}
		conds[ri], each[ri] = c, taken{r.step, sets}
	}
	// A call ends some of its takings and not others: every such choice
	// that can happen is an outcome, its steps in the order they are taken
	// (unordered, above, has said that this is the order they were begun).
	for mask := 0; mask < 1<<len(regions); mask++ {
		c := C.T
		var steps []taken
		for ri := range regions {
			if mask&(1<<ri) != 0 {
				c = C.And(c, conds[ri])
				steps = append(steps, each[ri])
			} else {
				c = C.And(c, conds[ri].Not())
			}
		}
		if !sys.possible(c) {
			continue
		}
		var hands *Seam
		for _, g := range goes {
			if sys.possible(C.And(c, g.cond)) {
				s := g.seam
				hands = &s
			}
		}
		for _, a := range answers(c) {
			sm.outs = append(sm.outs, outcome{steps: steps, ans: a, hands: hands})
		}
	}
	if len(sm.outs) == 0 {
		return nil, "nothing it does was found"
	}
	return sm, ""
}

// unordered says why the takings read in fn, in the order they were begun,
// are not the steps a call of fn takes in the order it takes them: "" where
// they are. They are where every taking is begun at a place the code comes
// to at most once in a call (not in a loop, not in a function called from
// one or calling itself) and none is begun while another is under way: the
// code is then read block by block in an order every way through it keeps.
//
// A call through a seam on the way is another reason there is no summary:
// what is owed at it is asked where the caller's own facts are known.
func unordered(fn *ssa.Function, regions []*region, seams map[string]Seam) string {
	seam := ""
	cyclic := func(b *ssa.BasicBlock) bool {
		seen := map[*ssa.BasicBlock]bool{}
		work := append([]*ssa.BasicBlock{}, b.Succs...)
		for len(work) > 0 {
			x := work[len(work)-1]
			work = work[:len(work)-1]
			if x == b {
				return true
			}
			if seen[x] {
				continue
			}
			seen[x] = true
			work = append(work, x.Succs...)
		}
		return false
	}
	// again: the functions a loop or a call of itself may bring the code
	// to more than once.
	again := map[*ssa.Function]bool{}
	seen := map[*ssa.Function]bool{}
	var onStack []*ssa.Function
	var visit func(f *ssa.Function, looped bool)
	visit = func(f *ssa.Function, looped bool) {
		for _, g := range onStack {
			if g == f {
				// It calls itself, by whatever way: everything on the way
				// round may come again.
				for i := len(onStack) - 1; i >= 0; i-- {
					again[onStack[i]] = true
					if onStack[i] == f {
						break
					}
				}
				return
			}
		}
		// A second call of f from another place is another reading of it,
		// with takings of its own, begun after the first's: only a loop or
		// a call of itself brings one taking round again.
		if (looped && again[f]) || (seen[f] && !looped) {
			return
		}
		seen[f] = true
		if looped {
			again[f] = true
		}
		onStack = append(onStack, f)
		for _, bl := range f.Blocks {
			lb := looped || cyclic(bl)
			for _, in := range bl.Instrs {
				if mc, ok := in.(*ssa.MakeClosure); ok {
					if g, ok := mc.Fn.(*ssa.Function); ok {
						visit(g, lb)
					}
				}
				if c, ok := in.(ssa.CallInstruction); ok {
					if _, is := seams[seamField(c.Common())]; is {
						seam = seamField(c.Common())
					}
					if g := c.Common().StaticCallee(); g != nil && len(g.Blocks) > 0 {
						visit(g, lb)
					}
				}
			}
		}
		onStack = onStack[:len(onStack)-1]
	}
	visit(fn, false)
	// A function found to come again after its callees were walked as
	// coming once: what it calls comes again too.
	for changed := true; changed; {
		changed = false
		for f := range seen {
			if !again[f] {
				continue
			}
			for _, bl := range f.Blocks {
				for _, in := range bl.Instrs {
					var g *ssa.Function
					if mc, ok := in.(*ssa.MakeClosure); ok {
						g, _ = mc.Fn.(*ssa.Function)
					} else if c, ok := in.(ssa.CallInstruction); ok {
						g = c.Common().StaticCallee()
					}
					if g != nil && seen[g] && !again[g] {
						again[g], changed = true, true
					}
				}
			}
		}
	}
	if seam != "" {
		return "it calls through the seam " + seam
	}
	for _, r := range regions {
		switch {
		case r.within:
			return fmt.Sprintf("%s is begun while another step is under way", r.step)
		case r.blk != nil && cyclic(r.blk):
			return fmt.Sprintf("%s is taken in a loop", r.step)
		case again[r.at]:
			return fmt.Sprintf("%s is taken in %s, which a call may come to more than once", r.step, r.at.Name())
		}
	}
	return ""
}

// sum is a call of a step's code in another package, taken by its summary:
// which of its outcomes happens is anybody's choice.
func (p *ownPass[S]) sum(st *sym.State, at ssa.Instruction, sm *summed) sym.Value {
	sys, ev := p.sys, p.sys.Ev
	C := sys.S
	p.stat.Summed++
	before := p.vals(st)
	left := C.T // none of the outcomes before this one was chosen
	after := make([]sym.Value, len(p.cells))
	for i, c := range p.cells {
		after[i] = before[c]
	}
	var ans sym.Value = sym.Unknown{}
	for k, o := range sm.outs {
		pick := left
		if k < len(sm.outs)-1 {
			ch := ev.Fresh(types.Typ[types.Bool], at.Pos(), "which way a call of a step's code goes").(sym.Bool).L
			pick, left = C.And(left, ch), C.And(left, ch.Not())
		}
		vals := append([]sym.Value{}, before...)
		for _, t := range o.steps {
			if req, ok := sys.Model.Requires[t.step]; ok {
				p.stat.Steps++
				if h, err := sys.holdsOver(req.Name, vals); err == nil {
					p.owes(at.Pos(), C.Ands(st.Cond, pick, h.Not()), fmt.Sprintf("%s is entered where %s may not hold", t.step, req.Name))
				}
			}
			for c, v := range t.sets {
				vals[c] = ev.Const(v)
			}
		}
		if o.hands != nil {
			p.stat.Seams++
			if h, err := sys.holdsOver(o.hands.Holds, vals); err == nil {
				p.owes(at.Pos(), C.Ands(st.Cond, pick, h.Not()), fmt.Sprintf("%s is started where %s may not hold", o.hands.Func, o.hands.Holds))
			}
			for _, c := range p.cells {
				vals[c] = ev.Const(false)
			}
		}
		for i, c := range p.cells {
			after[i] = ev.Mux(pick, vals[c], after[i])
		}
		if o.ans >= 0 {
			if b, ok := ans.(sym.Bool); ok {
				ans = ev.Mux(pick, ev.Const(o.ans == 1), b)
			} else {
				ans = ev.Const(o.ans == 1)
			}
		}
	}
	for i, c := range p.cells {
		st.Store(p.facts, c, after[i])
	}
	if sm.boolAt < 0 || sm.results == 0 {
		return sym.Unknown{}
	}
	if _, ok := ans.(sym.Bool); !ok {
		ans = ev.Fresh(types.Typ[types.Bool], at.Pos(), "what a step's code answers")
	}
	if sm.results == 1 {
		return ans
	}
	t := make(sym.Tuple, sm.results)
	for i := range t {
		t[i] = sym.Unknown{}
	}
	t[sm.boolAt] = ans
	return t
}

func (p *ownPass[S]) isOwn(c int) bool {
	for _, x := range p.cells {
		if x == c {
			return true
		}
	}
	return false
}

func (p *ownPass[S]) vals(st *sym.State) []sym.Value {
	out := make([]sym.Value, len(p.sys.cells))
	for i := range out {
		out[i] = st.Load(p.facts, i)
	}
	return out
}

func (p *ownPass[S]) owes(pos token.Pos, bad z.Lit, what string) {
	if !p.sys.ask(bad) {
		return
	}
	at := p.sys.pos(pos)
	key := p.from + "\x00" + at.String() + "\x00" + what
	if p.seen[key] {
		return
	}
	p.seen[key] = true
	*p.out = append(*p.out, Owes{From: p.from, Pos: at, What: what})
}

// begin is called where the code enters a step.
func (p *ownPass[S]) begin(st *sym.State, step string, pos token.Pos) {
	req, ok := p.sys.Model.Requires[step]
	if !ok {
		return
	}
	p.stat.Steps++
	h, err := p.sys.holdsOver(req.Name, p.vals(st))
	if err != nil {
		p.stat.Unread = append(p.stat.Unread, err.Error())
		return
	}
	p.owes(pos, p.sys.S.And(st.Cond, h.Not()), fmt.Sprintf("%s is entered where %s may not hold", step, req.Name))
}

// call is called at every call and every go statement: where it is through
// a seam, the seam's statement must hold, and the caller holds nothing after.
func (p *ownPass[S]) call(st *sym.State, at ssa.Instruction, call *ssa.CallCommon) (sym.Value, bool) {
	s, ok := p.seams[seamField(call)]
	if _, isGo := at.(*ssa.Go); !ok && isGo {
		// A goroutine started on a function a seam names is handed what the
		// starter holds, as a call through the seam's field is.
		var fn *ssa.Function
		switch x := call.Value.(type) {
		case *ssa.Function:
			fn = x
		case *ssa.MakeClosure:
			fn, _ = x.Fn.(*ssa.Function)
		}
		if fn != nil {
			s, ok = p.entry[fn.Name()]
		}
	}
	if !ok {
		// What another package has that comes to a step: by its summary,
		// where it has one. (Where it has none it is gone into: follows.)
		if callee := call.StaticCallee(); callee != nil && callee.Pkg != p.pkg {
			if sm := p.sums[callee]; sm != nil {
				return p.sum(st, at, sm), true
			}
		}
		return nil, false
	}
	what := s.Field
	if what == "" {
		what = s.Func
	}
	p.stat.Seams++
	h, err := p.sys.holdsOver(s.Holds, p.vals(st))
	if err != nil {
		p.stat.Unread = append(p.stat.Unread, err.Error())
		return sym.Unknown{}, true
	}
	p.owes(at.Pos(), p.sys.S.And(st.Cond, h.Not()), fmt.Sprintf("%s is called where %s may not hold", what, s.Holds))
	for _, c := range p.cells {
		st.Store(p.facts, c, p.sys.Ev.Const(false))
	}
	return sym.Unknown{}, true
}

// follows is whether a call is gone into from the way in being read: one
// within the way in's own package, or anything else that has no summary.
// (Only what can come to a mark or a seam is asked about at all.)
func (p *ownPass[S]) follows(callee *ssa.Function) bool {
	return callee.Pkg == p.pkg || p.sums[callee] == nil
}

// ask is whether m can be true, asked of the one solver this circuit has:
// what was given to it for an earlier question is not given again.
func (sys *System[S]) ask(m z.Lit) bool {
	switch m {
	case sys.S.F:
		return false
	case sys.S.T:
		return true
	}
	if sys.sat == nil {
		sys.sat = gini.New()
	}
	sys.marks, _ = sys.S.CnfSince(sys.sat, sys.marks, m)
	sys.sat.Assume(m)
	return sys.sat.Solve() != -1
}

// end is called with the state a way in returns in.
func (p *ownPass[S]) end(st *sym.State, pos token.Pos) {
	held := p.sys.S.F
	for _, c := range p.cells {
		if b, ok := st.Load(p.facts, c).(sym.Bool); ok {
			held = p.sys.S.Or(held, b.L)
		}
	}
	p.owes(pos, p.sys.S.And(st.Cond, held), "it may return still holding what it took")
}

// holdsOver is a statement of the model's state, asked of the values given
// for its cells.
func (sys *System[S]) holdsOver(name string, vals []sym.Value) (z.Lit, error) {
	fn := sys.method(name, true)
	if fn == nil {
		return z.LitNull, fmt.Errorf("statement %s: no method of that name on %s", name, sys.named.Obj().Name())
	}
	obj := sys.Ev.NewObj(sys.named, func(o *sym.Obj, i int, f *types.Var) sym.Value { return vals[i] })
	_, ret, err := sys.Ev.Run(fn, []sym.Value{obj}, sys.Ev.Start())
	if err != nil {
		return z.LitNull, fmt.Errorf("statement %s: %w", name, err)
	}
	b, ok := ret.(sym.Bool)
	if !ok {
		return z.LitNull, fmt.Errorf("statement %s: what it answers is not followed", name)
	}
	return b.L, nil
}

// seamField names the field a call is made through, as Type.Field, or ""
// where it is not through a field.
func seamField(call *ssa.CallCommon) string {
	u, ok := call.Value.(*ssa.UnOp)
	if !ok || u.Op != token.MUL {
		return ""
	}
	fa, ok := u.X.(*ssa.FieldAddr)
	if !ok {
		return ""
	}
	ptr, ok := fa.X.Type().Underlying().(*types.Pointer)
	if !ok {
		return ""
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok {
		return ""
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return ""
	}
	return named.Obj().Name() + "." + st.Field(fa.Field).Name()
}
