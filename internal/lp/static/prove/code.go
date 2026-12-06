package prove

import (
	"fmt"
	"go/token"
	"go/types"
	"os"
	"runtime/debug"
	"sort"
	"strings"

	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/pkglp"
	"go.viff.dev/viff/internal/lp/static/sym"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// Kind is a way the code and its step disagree.
type Kind int

const (
	// GoesOn: the code takes the step where the model's step cannot be taken.
	GoesOn Kind = iota + 1
	// Leaves: at the step's end the code has left a fact other than as the
	// model's step leaves it.
	Leaves
	// BacksOut: the code gives the step up where the model's step can be
	// taken, for no reason but the facts it read.
	BacksOut
	// Touches: the code gives the step up having changed a fact.
	Touches
	// Loose: the code changes a fact while taking no step.
	Loose
	// Unended: the code begins a step and returns without ending it.
	Unended
	// Never: no state the model reaches lets the code end the step: the
	// taking is dead, or it was misread, and nothing said of it means
	// anything.
	Never
	// Broken: something the code says is so where it is (lp.Invariant) is
	// not.
	Broken
	// Unkept: an invariant that holds if nothing happens between the reads
	// that lead to it and itself, and that another step, taken between
	// them, makes false.
	Unkept
	// Between: another step, taken between the code's reading and its
	// writing, makes it take the step where it cannot be, or leave a fact
	// other than as the step does.
	Between
	// Undecided: reach gave up in the time it had (Budget). Neither a
	// finding nor a proof.
	Undecided
)

// Finding is one place the code does what its step does not.
type Finding[S comparable] struct {
	Kind  Kind
	Step  string
	Fact  string         // for Leaves, Touches, Loose
	Pos   token.Position // where the code is
	Began token.Position // where the step was begun
	// Trace is a way the model comes to a state in which it happens.
	Trace []Moment[S]
	// Code and Want are the fact's value there as the code leaves it and
	// as the model's step would.
	Code, Want string
	// Unseen is what the code depended on that is not a fact.
	Unseen   []token.Position
	turns    []int            // the evaluation's inputs it depended on, by index
	root     *ssa.Function    // the way in it was found from
	asks     []token.Position // the calls passed over that it turned on
	Replayed bool
	// Text is the finding as Explain gives it, for a caller that does not
	// have the system it was found in (Thread).
	Text string
}

type region struct {
	step  string
	began token.Pos
	fn    *ssa.Function
	at    *ssa.Function   // the function it is begun in: fn, or one fn calls
	blk   *ssa.BasicBlock // and the block
	// within: it is begun, on some way, while another step is under way.
	within bool
	exits  []exit
	open   z.Lit // returns reached with the step neither ended nor cancelled
	// sites is its reads and writes of facts, and its end, in the order
	// the code comes to them, each with the mutexes held there. A read made
	// before the step is begun, on the way to it, is one of its reads.
	sites []siteRec
}

type readHow int

const (
	readPlain readHow = iota
	readNow
	readToo
)

// siteRec is one place a taking of a step reads or writes a fact, or ends.
type siteRec struct {
	read  int // which read of the function this is, in order; -1 if none
	write bool
	cell  int
	locks map[*types.Var]bool // the mutexes held there, each by the field it is
	pos   token.Pos
	now   bool // a read inside an invariant (Now): what the code says is so there
	too   bool // read at the moment of the read before it (SawToo)
}

// heldFrom is the mutexes held at site i and at every site after it.
func (r *region) heldFrom(i int) map[*types.Var]bool {
	out := map[*types.Var]bool{}
	if i >= len(r.sites) {
		return out
	}
	for m := range r.sites[i].locks {
		out[m] = true
	}
	for _, s := range r.sites[i:] {
		for m := range out {
			if !s.locks[m] {
				delete(out, m)
			}
		}
	}
	return out
}

// writeLocks is the mutexes held at every write of a fact in it; nil if it
// writes none.
func (r *region) writeLocks() map[*types.Var]bool {
	var out map[*types.Var]bool
	for _, s := range r.sites {
		if !s.write {
			continue
		}
		if out == nil {
			out = map[*types.Var]bool{}
			for m := range s.locks {
				out[m] = true
			}
			continue
		}
		for m := range out {
			if !s.locks[m] {
				delete(out, m)
			}
		}
	}
	return out
}

type exit struct {
	end   bool // not a cancel
	cond  z.Lit
	facts []sym.Value
	wrote []z.Lit // by cell: the code has written it by here
	pos   token.Pos
}

// span is what Begin answers: which taking of which step.
type span struct{ r *region }

// Code checks the code of every step of this model against the step: each
// function of the program that begins one.
func (sys *System[S]) Code(voc *vocab.Vocabulary) ([]Finding[S], int, error) {
	stepNamed := map[string]*stepC{}
	for _, st := range sys.steps {
		stepNamed[st.name] = st
	}
	var out []Finding[S]
	regions := 0
	// Every function nothing else in the program read calls: where its code
	// can be come into. What they call is followed from there, so a change
	// made outside any step is seen wherever it is made from.
	called := map[*ssa.Function]bool{}
	sys.callers = map[*ssa.Function][]*ssa.Function{}
	for _, fn := range sys.Prog.Code {
		for _, bl := range fn.Blocks {
			for _, in := range bl.Instrs {
				if _, spawned := in.(*ssa.Go); spawned {
					continue // what a go statement starts is read as a way in of its own
				}
				if c, ok := in.(ssa.CallInstruction); ok {
					if callee := c.Common().StaticCallee(); callee != nil {
						called[callee] = true
						top := fn
						for top.Parent() != nil {
							top = top.Parent()
						}
						if top != callee {
							sys.callers[callee] = append(sys.callers[callee], top)
						}
					}
				}
			}
		}
	}
	var fns []*ssa.Function
	for _, fn := range sys.Prog.Code {
		if sys.From != nil {
			for _, n := range sys.From {
				if fn.Name() == n && fn.Parent() == nil {
					fns = append(fns, fn)
				}
			}
			continue
		}
		if fn.Parent() == nil && ((!called[fn] && !sys.Shallow) || begins(fn, voc, stepNamed)) && marks(fn, map[*ssa.Function]bool{}) {
			fns = append(fns, fn)
		}
	}
	// A function a finding was made in, read alone, is read from what
	// calls it instead (Outward): what its callers have made sure of
	// before calling is then there. Its callers are ways in, unless they
	// are read from their own callers in turn.
	if len(sys.Outward) > 0 && sys.From == nil {
		is := map[*ssa.Function]bool{}
		var keep []*ssa.Function
		for _, fn := range fns {
			if !sys.Outward[fn] {
				keep, is[fn] = append(keep, fn), true
			}
		}
		for _, fn := range sys.Prog.Code {
			if !sys.Outward[fn] {
				continue
			}
			for _, c := range sys.callers[fn] {
				if !is[c] && !sys.Outward[c] {
					keep, is[c] = append(keep, c), true
				}
			}
		}
		fns = keep
	}
	// A function that takes a step itself is read first, alone, so that what
	// is found of the step is said of it as it stands; then the ways in.
	sort.SliceStable(fns, func(i, j int) bool {
		bi, bj := begins(fns[i], voc, stepNamed), begins(fns[j], voc, stepNamed)
		if bi != bj {
			return bi
		}
		return fns[i].Pos() < fns[j].Pos()
	})
	sys.ways = fns
	type key struct {
		k    Kind
		step string
		fact string
		pos  token.Position
	}
	seen := map[key]bool{}
	sys.found = func(k Kind, step, fact string, pos token.Position) bool {
		return seen[key{k, step, fact, pos}]
	}
	defer func() { sys.found = nil }()
	seenRegion := map[token.Pos]bool{}
	found := map[token.Position]int{} // an invariant's place in sys.Invariants
	sys.Invariants, sys.sawAt = nil, map[token.Pos]bool{}
	defer func() { sys.Reads = len(sys.sawAt) }()
	// What one way in gives.
	read := func(fn *ssa.Function) *rootRead[S] {
		rr := &rootRead[S]{}
		saws := map[token.Pos]bool{}
		was := sys.sawAt
		sys.sawAt = saws
		defer func() {
			sys.sawAt = was
			for p := range saws {
				rr.saws = append(rr.saws, p)
			}
			coarse := map[token.Pos]bool{}
			for _, c := range sys.Ev.Calls {
				if c.Coarse {
					coarse[c.At.Pos()] = true
				}
			}
			for i := range rr.findings {
				f := &rr.findings[i]
				f.root = fn
				for _, t := range f.turns {
					in := sys.Ev.Inputs[t]
					for _, p := range []token.Pos{in.Pos, in.By} {
						if p != token.NoPos && coarse[p] {
							f.asks = append(f.asks, sys.pos(p))
						}
					}
				}
				f.turns = nil
			}
		}()
		sys.stated, sys.collect = nil, true
		rs, loose, err := sys.tryRead(fn, voc, stepNamed)
		sys.collect = false
		if err != nil {
			rr.unread = fmt.Sprintf("%s: %v", fn, err)
			return rr
		}
		for _, in := range sys.stated {
			iv, v := sys.judge(in)
			rr.invariants = append(rr.invariants, iv)
			if iv.Standing == Refuted {
				rr.findings = append(rr.findings, Finding[S]{Kind: Broken, Step: in.step, Pos: iv.Pos, Trace: v.Trace, Replayed: sys.replay(v.Trace), Unseen: iv.Unseen, turns: sys.turnsOn(sys.S.And(in.cond, in.p))})
			}
		}
		for _, r := range rs {
			rr.regions = append(rr.regions, r.began)
			rr.findings = append(rr.findings, sys.against(r, stepNamed[r.step])...)
		}
		for _, l := range loose {
			if v := sys.reach("", l.cond); v.Known && !v.Holds {
				rr.findings = append(rr.findings, Finding[S]{Kind: Loose, Fact: l.fact, Pos: sys.pos(l.pos), Trace: v.Trace, Replayed: sys.replay(v.Trace)})
			}
		}
		return rr
	}
	{
		for _, fn := range fns {
			rr := read(fn)
			if rr.unread != "" {
				sys.Unread = append(sys.Unread, rr.unread)
				continue
			}
			// What the code says is so, at each place it says it. Come to
			// by several ways, it has the worst standing any of them gives.
			for _, iv := range rr.invariants {
				if at, ok := found[iv.Pos]; !ok {
					found[iv.Pos] = len(sys.Invariants)
					sys.Invariants = append(sys.Invariants, iv)
				} else if iv.Standing > sys.Invariants[at].Standing {
					sys.Invariants[at] = iv
				}
			}
			for _, p := range rr.regions {
				if !seenRegion[p] {
					seenRegion[p] = true
					regions++
				}
			}
			for _, p := range rr.saws {
				sys.sawAt[p] = true
			}
			for _, f := range rr.findings {
				k := key{f.Kind, f.Step, f.Fact, f.Pos}
				if !seen[k] {
					seen[k] = true
					out = append(out, f)
				}
			}
		}
	}
	sys.Takings = seenRegion
	return out, regions, nil
}

// rootRead is what reading the code from one way in gave.
type rootRead[S comparable] struct {
	findings   []Finding[S]
	invariants []Invariant
	regions    []token.Pos
	saws       []token.Pos
	unread     string
}

// marks reports whether fn, or anything it calls that was read, calls one
// of lp's markers.
func marks(fn *ssa.Function, seen map[*ssa.Function]bool) bool {
	if seen[fn] {
		return false
	}
	seen[fn] = true
	for _, bl := range fn.Blocks {
		for _, in := range bl.Instrs {
			c, ok := in.(ssa.CallInstruction)
			if !ok {
				continue
			}
			if _, ok := pkglp.Callee(c.Common()); ok {
				return true
			}
			if callee := c.Common().StaticCallee(); callee != nil && len(callee.Blocks) > 0 && !pkglp.In(callee) && marks(callee, seen) {
				return true
			}
		}
	}
	return false
}

func begins(fn *ssa.Function, voc *vocab.Vocabulary, steps map[string]*stepC) bool {
	for _, b := range fn.Blocks {
		for _, in := range b.Instrs {
			c, ok := in.(ssa.CallInstruction)
			if !ok {
				continue
			}
			if e, ok := pkglp.Callee(c.Common()); ok && e.Role == pkglp.BeginStep && len(c.Common().Args) > 0 {
				g := vocab.Global(c.Common().Args[0])
				if g == nil {
					return true
				}
				if st := voc.StepOf(g); st != nil && steps[st.Name()] != nil {
					return true
				}
			}
		}
	}
	return false
}

// tryRead is read, with a failure of the reading itself answered as an
// error: one function that cannot be read does not stop the rest.
func (sys *System[S]) tryRead(fn *ssa.Function, voc *vocab.Vocabulary, steps map[string]*stepC) (rs []*region, loose []looseSet, err error) {
	defer func() {
		if r := recover(); r != nil {
			sys.Ev.Hook, sys.Ev.OnLoop, sys.Ev.Follow = nil, nil, nil
			err = fmt.Errorf("could not be read: %v", r)
			if os.Getenv("LP_DEBUG") != "" {
				err = fmt.Errorf("%w\n%s", err, debug.Stack())
			}
		}
	}()
	return sys.read(fn, voc, stepNamed(steps))
}

func stepNamed(m map[string]*stepC) map[string]*stepC { return m }

type looseSet struct {
	fact  string
	cond  z.Lit
	pos   token.Pos
	locks map[*types.Var]bool
}

// read evaluates fn with the facts as the model's present state, and
// answers each taking of a step in it: under what condition it ends or is
// given up, and what the facts are then.
func (sys *System[S]) read(fn *ssa.Function, voc *vocab.Vocabulary, steps map[string]*stepC) ([]*region, []looseSet, error) {
	return sys.readAs(fn, voc, steps, sys.state)
}

// readAs is read with the facts the code reads taken from the object given:
// the model's present state, or a copy of it taken at an earlier moment.
func (sys *System[S]) readAs(fn *ssa.Function, voc *vocab.Vocabulary, steps map[string]*stepC, facts *sym.Obj) ([]*region, []looseSet, error) {
	ev := sys.Ev
	var regions []*region
	var loose []looseSet
	var cur *region // the step under way, as last begun
	wrote := make([]*sym.Obj, len(sys.cells))
	for i := range wrote {
		wrote[i] = ev.NewObj(types.Typ[types.Bool], nil)
	}
	held := map[*types.Var]*sym.Obj{} // each mutex: whether it is held
	var pending []siteRec             // sites come to while no step is under way
	reads := 0
	// in is one cell that says whether a step is under way on this path.
	in := ev.NewObj(types.Typ[types.Bool], nil)
	site := func(st *sym.State, read bool, write bool, c int, pos token.Pos, how readHow) siteRec {
		now := map[*types.Var]bool{}
		for m, o := range held {
			if b, ok := st.Load(o, 0).(sym.Bool); ok && b.L == ev.C.T {
				now[m] = true
			}
		}
		rec := siteRec{read: -1, write: write, cell: c, locks: now, pos: pos, now: how == readNow, too: how == readToo}
		if read {
			rec.read = reads
			reads++
		}
		// A site come to after a step has ended is not that step's: it is
		// the next one's, should one begin.
		under, _ := st.Load(in, 0).(sym.Bool)
		if cur == nil || under.L == ev.C.F {
			pending = append(pending, rec)
		} else {
			cur.sites = append(cur.sites, rec)
		}
		return rec
	}
	// saw is what a read of a cell answers: the fact as it stands, or, where
	// the reads are being placed in time (Between), as it stood at that
	// read's own moment, unless this code has written it since.
	saw := func(st *sym.State, c int, pos token.Pos, how readHow) sym.Value {
		k := site(st, true, false, c, pos, how).read
		if sys.onSaw == nil {
			return st.Load(facts, c)
		}
		w := st.Load(wrote[c], 0).(sym.Bool).L
		return ev.Mux(w, st.Load(facts, c), sys.onSaw(k, c))
	}
	cellFor := func(g *ssa.Global) int {
		if g == nil {
			return -1
		}
		f := voc.FactOf(g)
		if f == nil || f.Field == nil {
			return -1
		}
		for i, c := range sys.cells {
			if c.name == f.Field.Name() {
				return i
			}
		}
		return -1
	}
	snapshot := func(st *sym.State) ([]sym.Value, []z.Lit) {
		out, w := make([]sym.Value, len(sys.cells)), make([]z.Lit, len(sys.cells))
		for i := range out {
			out[i] = st.Load(facts, i)
			w[i] = st.Load(wrote[i], 0).(sym.Bool).L
		}
		return out, w
	}
	// A goroutine started here, where the reading goes on into it
	// (sys.inline): read from here, as a goroutine of its own, holding
	// nothing and in no step; the rest of this one is read after it.
	spawn := func(st *sym.State, fnv sym.Value, args []sym.Value) {
		saved := map[*types.Var]sym.Value{}
		for m, o := range held {
			saved[m] = st.Load(o, 0)
			st.Store(o, 0, ev.Const(false))
		}
		wasIn := st.Load(in, 0)
		st.Store(in, 0, ev.Const(false))
		wasCur, wasPending := cur, pending
		cur, pending = nil, nil
		if _, _, err := ev.Continue(st, fnv, args); err != nil {
			sys.Unread = append(sys.Unread, fmt.Sprintf("a goroutine started in %s: %v", fn.Name(), err))
		}
		cur, pending = wasCur, wasPending
		for m, v := range saved {
			st.Store(held[m], 0, v)
		}
		st.Store(in, 0, wasIn)
	}
	ev.Hook = func(e *sym.Eval, st *sym.State, at ssa.Instruction, call *ssa.CallCommon, args []sym.Value) (sym.Value, bool) {
		if sys.own != nil {
			if v, ok := sys.own.call(st, at, call); ok {
				return v, true
			}
		}
		if m, lock, ok := mutexOp(call); ok {
			if held[m] == nil {
				held[m] = e.NewObj(types.Typ[types.Bool], nil)
			}
			st.Store(held[m], 0, e.Const(lock))
			return sym.Unknown{}, true
		}
		ent, ok := pkglp.Callee(call)
		if !ok {
			return nil, false
		}
		switch ent.Role {
		case pkglp.Spawn:
			if sys.inline && len(args) > 0 {
				spawn(st, args[0], nil)
			}
			return sym.Unknown{}, true
		case pkglp.BeginStep:
			g := vocab.Global(call.Args[0])
			if gv, ok := args[0].(sym.Glob); ok && g == nil {
				g = gv.G // a step handed in, as the caller named it
			}
			if g == nil {
				sys.Unread = append(sys.Unread, fmt.Sprintf("%s: a step is begun that is handed in, not named (rule 2): which step is not known", sys.pos(at.Pos())))
				return sym.Unknown{}, true
			}
			s := voc.StepOf(g)
			if s == nil || steps[s.Name()] == nil {
				return sym.Unknown{}, true
			}
			r := &region{step: s.Name(), began: at.Pos(), open: e.C.F, fn: fn, at: at.Parent(), blk: at.Block()}
			if under, _ := st.Load(in, 0).(sym.Bool); under.L != e.C.F && sys.possible(e.C.And(st.Cond, under.L)) {
				r.within = true
			}
			regions = append(regions, r)
			cur = r
			r.sites, pending = pending, nil
			st.Store(in, 0, e.Const(true))
			if sys.own != nil {
				sys.own.begin(st, s.Name(), at.Pos())
			}
			return span{r}, true
		case pkglp.EndSpan, pkglp.CancelSpan:
			sp, ok := args[0].(span)
			endCond := st.Cond
			if !ok {
				// A span kept in a variable set on one way only
				// (`var fire lp.Span; if hooked { fire = ...Begin() }`)
				// is lost where the ways join. It is the step under way,
				// on the ways where one is.
				under, isB := st.Load(in, 0).(sym.Bool)
				if cur == nil || !isB || under.L == e.C.F {
					return sym.Unknown{}, true
				}
				sp, endCond = span{cur}, e.C.And(st.Cond, under.L)
			}
			if ent.Role == pkglp.EndSpan && cur != nil {
				site(st, false, false, -1, at.Pos(), readPlain)
			}
			fs, ws := snapshot(st)
			sp.r.exits = append(sp.r.exits, exit{end: ent.Role == pkglp.EndSpan, cond: endCond, facts: fs, wrote: ws, pos: at.Pos()})
			st.Store(in, 0, e.Const(false))
			// The step is taken: what the code wrote is the model's now, and
			// anybody may write after it. A read from here on is of the
			// facts as they then stand, not of what this code last wrote.
			// (A caller's own facts are followed through, and are kept.)
			if sys.own == nil && ent.Role == pkglp.EndSpan {
				for c := range sys.cells {
					st.Store(facts, c, facts.Init[c])
					st.Store(wrote[c], 0, e.Const(false))
				}
			}
			st.Store(in, 0, e.Const(false))
			// cur stands: the code is read a path at a time, and the paths on
			// which the step goes on are still to come.
			return sym.Unknown{}, true
		case pkglp.SawFact, pkglp.SawFactToo:
			c := cellFor(vocab.Global(call.Args[0]))
			if c < 0 {
				return nil, false
			}
			if sys.collect {
				sys.sawAt[at.Pos()] = true
			}
			sys.noteEarly(at, call)
			how := readPlain
			if ent.Role == pkglp.SawFactToo {
				how = readToo
			}
			return saw(st, c, at.Pos(), how), true
		case pkglp.NowFact:
			c := cellFor(vocab.Global(call.Args[0]))
			if c < 0 {
				return nil, false
			}
			return saw(st, c, at.Pos(), readNow), true
		case pkglp.InvariantOf:
			// What the expression comes to here, asked of the state and
			// leaving it as it is. It is noted, to be judged once the
			// reading is done, and relied on from here on: a way on which
			// it is false is not gone down. Should it be refuted, that is
			// a finding, and what was shown after it rests on nothing.
			v, err := e.Peek(st, args[0], nil)
			p, isBool := v.(sym.Bool)
			if err != nil || !isBool {
				p = e.Fresh(types.Typ[types.Bool], at.Pos(), "what an invariant comes to").(sym.Bool)
			}
			if sys.collect {
				in := stated{pos: at.Pos(), cond: st.Cond, p: p.L, last: reads - 1}
				if cur != nil {
					in.step, in.began = cur.step, cur.began
				}
				sys.stated = append(sys.stated, in)
			}
			st.Cond = e.C.And(st.Cond, p.L)
			return sym.Unknown{}, true
		case pkglp.SawFactAs:
			c := cellFor(vocab.Global(call.Args[0]))
			view, _ := args[2].(*ssa.Function)
			if c < 0 || view == nil {
				return nil, false
			}
			if sys.collect {
				sys.sawAt[at.Pos()] = true
			}
			sys.noteEarly(at, call)
			// A view is how the marker reads the fact: read whole.
			follow := e.Follow
			e.Follow = nil
			_, v, err := e.Run(view, []sym.Value{saw(st, c, at.Pos(), readPlain)}, st)
			e.Follow = follow
			if err != nil {
				return nil, false
			}
			return v, true
		case pkglp.SetFact:
			c := cellFor(vocab.Global(call.Args[0]))
			if c < 0 {
				return sym.Unknown{}, true
			}
			v := args[len(args)-1]
			switch v.(type) {
			case sym.Bool, sym.Int:
			default:
				v = e.Fresh(call.Args[len(call.Args)-1].Type(), at.Pos(), "what a fact is set to")
			}
			rec := site(st, false, true, c, at.Pos(), readPlain)
			if under, _ := st.Load(in, 0).(sym.Bool); under.L != e.C.T {
				loose = append(loose, looseSet{sys.cells[c].name, e.C.And(st.Cond, under.L.Not()), at.Pos(), rec.locks})
			}
			st.Store(facts, c, v)
			st.Store(wrote[c], 0, e.Const(true))
			return sym.Unknown{}, true
		}
		return sym.Unknown{}, true // lp's other markers say nothing here
	}
	// Where a loop begins, any number of turns may have gone before. What
	// this keeps of the code's doings is as unknown there as memory is: a
	// mutex may be held or not. A step is taken to begin and end within a
	// turn, so that at the loop's start none is under way and the facts
	// are the model's; on a way where one is under way, what it has left
	// in the facts is not known.
	ev.OnLoop = func(st *sym.State, pos token.Pos, blocks []*ssa.BasicBlock) {
		for _, o := range held {
			st.Store(o, 0, ev.Fresh(types.Typ[types.Bool], pos, "whether a mutex is held where a loop begins"))
		}
		under, _ := st.Load(in, 0).(sym.Bool)
		if !sys.possible(sys.S.And(st.Cond, under.L)) {
			return // on no way here is a step under way
		}
		if !setsIn(blocks, map[*ssa.Function]bool{}) {
			return // nothing a turn does sets a fact
		}
		for c := range sys.cells {
			v := ev.Fresh(sys.named.Underlying().(*types.Struct).Field(c).Type(), pos, "a fact as a loop inside a step leaves it")
			if _, no := v.(sym.Unknown); !no {
				st.Store(facts, c, ev.Mux(under.L, v, st.Load(facts, c)))
			}
		}
	}
	if sys.Coarse {
		ev.Follow = sys.follow
	}
	defer func() { ev.Hook, ev.OnLoop, ev.Follow, ev.OnGo = nil, nil, nil, nil }()
	args := make([]sym.Value, len(fn.Params))
	for i := range args {
		args[i] = sym.Unknown{}
	}
	start := ev.Start()
	if sys.own != nil {
		start.Cond = sys.own.start
		ev.OnGo = func(st *sym.State, at *ssa.Go, fnv sym.Value, args []sym.Value) { sys.own.call(st, at, at.Common()) }
	} else if sys.goNote != nil {
		ev.OnGo = func(st *sym.State, at *ssa.Go, fnv sym.Value, args []sym.Value) { sys.goNote(st, at) }
	}
	out, ret, err := ev.Run(fn, args, start)
	if err != nil {
		return nil, nil, err
	}
	sys.lastRet = ret
	if sys.own != nil {
		sys.own.end(out, fn.Pos())
	}
	if under, ok := out.Load(in, 0).(sym.Bool); ok && len(regions) > 0 {
		regions[len(regions)-1].open = sys.S.And(out.Cond, under.L)
	}
	return regions, loose, nil
}

// mutexOp reports whether a call locks or unlocks a mutex that is a field
// of a struct, and which: the field. Two mutexes that are the same field of
// different values are taken for one, which is an assumption.
func mutexOp(call *ssa.CallCommon) (m *types.Var, lock, ok bool) {
	callee := call.StaticCallee()
	if callee == nil || callee.Pkg == nil || callee.Pkg.Pkg.Path() != "sync" || len(call.Args) == 0 {
		return nil, false, false
	}
	switch callee.Name() {
	case "Lock", "RLock":
		lock = true
	case "Unlock", "RUnlock":
	default:
		return nil, false, false
	}
	fa, isField := call.Args[0].(*ssa.FieldAddr)
	if !isField {
		return nil, false, false
	}
	st, isStruct := fa.X.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Struct)
	if !isStruct {
		return nil, false, false
	}
	return st.Field(fa.Field), lock, true
}

// compared reports whether the code is held to what the model says of a
// cell: a fact the code keeps, in the store or in memory.
func (sys *System[S]) compared(i int) bool {
	f := sys.cells[i].fact
	if f == nil {
		return false
	}
	if sys.Marked != nil {
		found := false
		for _, n := range sys.Marked {
			found = found || n == f.Name()
		}
		if !found {
			return false
		}
	}
	switch f.Kind() {
	case lp.KindStore, lp.KindRebuilt, lp.KindDisposable, lp.KindOwed:
		return true
	}
	return false
}

func (sys *System[S]) against(r *region, st *stepC) []Finding[S] {
	var out []Finding[S]
	C := sys.S
	// Everything asked of a taking is first asked as one question: can any of it go wrong.
	// Where none can, that is the one question; only where some can is each asked alone,
	// to say which. together is that the first asking is under way, and all what it asks.
	together, all := false, C.F
	add := func(k Kind, pos token.Pos, bad z.Lit, cell int, code, want sym.Value) bool {
		// A step's code runs only while its process does.
		bad = C.And(bad, st.up)
		// What has been found already, of this step at this place, from
		// another way in or another way out, is not asked again.
		fact := ""
		if cell >= 0 {
			fact = sys.cells[cell].name
		}
		if sys.found != nil && sys.found(k, r.step, fact, sys.pos(pos)) {
			return true
		}
		if together {
			all = C.Or(all, bad)
			return false
		}
		v := sys.reach("", bad)
		if !v.Known || v.Holds {
			return false
		}
		f := Finding[S]{Kind: k, Step: r.step, Pos: sys.pos(pos), Began: sys.pos(r.began), Trace: v.Trace, Replayed: sys.replay(v.Trace)}
		if cell >= 0 {
			f.Fact = sys.cells[cell].name
			if len(v.Trace) > 0 {
				f.Code, f.Want = sys.show(cell, code, v), sys.show(cell, want, v)
			}
		}
		f.Unseen, f.turns = sys.unseen(bad), sys.turnsOn(bad)
		out = append(out, f)
		return true
	}
	// First, that the code can end the step at all. If it cannot, every
	// other question about it is answered "no" for no reason.
	can := C.F
	var first token.Pos
	for _, e := range r.exits {
		if e.end {
			can = C.Or(can, e.cond)
			if first == token.NoPos {
				first = e.pos
			}
		}
	}
	if v := sys.reach("", C.And(can, st.up)); v.Known && v.Holds {
		return []Finding[S]{{Kind: Never, Step: r.step, Pos: sys.pos(r.began), Began: sys.pos(r.began)}}
	}
	each := func() {
		for _, e := range r.exits {
			if e.end {
				if add(GoesOn, e.pos, C.Ands(e.cond, st.en.Not(), sys.requires(r.step)), -1, nil, nil) {
					continue // what it leaves, where it should not be, says nothing more
				}
				for i := range sys.cells {
					if !sys.compared(i) {
						continue
					}
					eq, ok := sys.eq(e.facts[i], st.next[i])
					if !ok {
						continue
					}
					add(Leaves, e.pos, C.Ands(e.cond, st.en, eq.Not()), i, e.facts[i], st.next[i])
				}
				continue
			}
			touched := false
			for i := range sys.cells {
				if !sys.compared(i) {
					continue
				}
				if eq, ok := sys.eq(e.facts[i], sys.cur(i)); ok {
					touched = add(Touches, e.pos, C.And(e.cond, eq.Not()), i, e.facts[i], sys.cur(i)) || touched
				}
			}
			// Given up where it could be taken: only where nothing but the
			// facts decided it. Code may always decline for reasons of its own.
			if !touched && len(sys.unseen(e.cond)) == 0 {
				add(BacksOut, e.pos, C.And(e.cond, st.en), -1, nil, nil)
			}
		}
		add(Unended, r.began, r.open, -1, nil, nil)
	}
	if !sys.OneByOne {
		together = true
		each()
		together = false
		// The one question is a short cut, so it gets less time than a question that must
		// be answered: where it is not answered in that, each is asked alone.
		full := Budget
		if TogetherBudget < Budget {
			Budget = TogetherBudget
		}
		v := sys.reach("", all)
		Budget = full
		if v.Known && v.Holds {
			return nil
		}
	}
	each()
	return out
}

// unseen is the inputs a literal depends on: what the code consulted that
// is no fact.
func (sys *System[S]) unseen(m z.Lit) []token.Position {
	in := map[z.Var]token.Pos{}
	for _, i := range sys.Ev.Inputs {
		in[i.L.Var()] = i.Pos
	}
	seen := map[z.Var]bool{}
	var out []token.Position
	var walk func(m z.Lit)
	walk = func(m z.Lit) {
		v := m.Var()
		if seen[v] {
			return
		}
		seen[v] = true
		if p, ok := in[v]; ok {
			if p.IsValid() {
				out = append(out, sys.pos(p))
			}
			return
		}
		if sys.S.Type(m) != logic.SAnd { // a latch, an input, a constant
			return
		}
		a, b := sys.S.Ins(m)
		walk(a)
		walk(b)
	}
	walk(m)
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	uniq := out[:0]
	for i, p := range out {
		if i == 0 || p.Filename != out[i-1].Filename || p.Line != out[i-1].Line {
			uniq = append(uniq, p)
		}
	}
	return uniq
}

func (sys *System[S]) pos(p token.Pos) token.Position { return sys.Prog.Fset.Position(p) }

// show is a cell's value in the last state of a verdict's trace, where the
// value does not depend on anything but that state.
func (sys *System[S]) show(cell int, v sym.Value, vd Verdict[S]) string {
	if len(vd.Trace) == 0 {
		return "?"
	}
	last := vd.Trace[len(vd.Trace)-1].State
	vals := sys.valuation(last)
	switch x := v.(type) {
	case sym.Bool:
		if b, ok := sys.eval(x.L, vals); ok {
			return fmt.Sprint(b)
		}
	case sym.Int:
		known := true
		n := signed(x.Bits, func(l z.Lit) bool {
			b, ok := sys.eval(l, vals)
			known = known && ok
			return b
		})
		if lo, ok := sys.eval(x.Lo, vals); ok && lo {
			return "something below what its width says"
		}
		if hi, ok := sys.eval(x.Hi, vals); ok && hi {
			return "something above what its width says"
		}
		if known {
			return fmt.Sprint(n)
		}
	}
	return "something not followed"
}

// Explain is a finding as a developer reads it.
func (sys *System[S]) Explain(f Finding[S]) string {
	var b strings.Builder
	at := fmt.Sprintf("%s:%d", shortFile(f.Pos.Filename), f.Pos.Line)
	switch f.Kind {
	case GoesOn:
		fmt.Fprintf(&b, "%s, at %s: the code takes the step where the model's step cannot be taken\n", f.Step, at)
	case Leaves:
		fmt.Fprintf(&b, "%s, at %s: the code leaves %s = %s; the model's step leaves %s\n", f.Step, at, f.Fact, f.Code, f.Want)
	case BacksOut:
		fmt.Fprintf(&b, "%s, at %s: the code gives the step up where the model's step can be taken\n", f.Step, at)
	case Touches:
		fmt.Fprintf(&b, "%s, at %s: the code gives the step up having changed %s (to %s)\n", f.Step, at, f.Fact, f.Code)
	case Loose:
		fmt.Fprintf(&b, "%s is changed at %s, in no step\n", f.Fact, at)
	case Unended:
		fmt.Fprintf(&b, "%s, begun at %s: the code can return without ending it or giving it up\n", f.Step, at)
	case Never:
		fmt.Fprintf(&b, "%s, begun at %s: nothing the model does lets the code end this step: it is dead code, or it was misread\n", f.Step, at)
	case Broken:
		if len(f.Unseen) > 0 {
			fmt.Fprintf(&b, "the invariant at %s does not hold, whatever what it turns on that is not a fact may be\n", at)
		} else {
			fmt.Fprintf(&b, "the invariant at %s does not hold\n", at)
		}
	case Undecided:
		fmt.Fprintf(&b, "%s, at %s: not decided in the time given (%s)\n", f.Step, at, Budget)
		return b.String()
	case Between:
		if f.Fact == "" {
			fmt.Fprintf(&b, "%s, at %s: something can happen between the code's reading and its writing,\n  and then it takes the step where the model's step cannot be taken\n", f.Step, at)
		} else {
			fmt.Fprintf(&b, "%s, at %s: something can happen between the code's reading and its writing,\n  and then it leaves %s = %s where the model's step leaves %s\n", f.Step, at, f.Fact, f.Code, f.Want)
		}
	}
	if f.Kind == Unkept {
		fmt.Fprintf(&b, "the invariant at %s is not kept: something can happen between the reads that lead to it\n  and the invariant itself, and then it is false\n", at)
		fmt.Fprintf(&b, "  as here:\n%s", strings.Replace(sys.Story(f.Trace), "-- the code writes here --", "-- the code comes to the invariant here --", 1))
		fmt.Fprintf(&b, "  say why that cannot happen (a lock both hold), or it is not an invariant\n")
		return b.String()
	}
	if f.Kind == Between {
		fmt.Fprintf(&b, "  as here:\n%s", sys.Story(f.Trace))
		fmt.Fprintf(&b, "  say why that cannot happen (a lock both hold), or split the step\n")
		return b.String()
	}
	if len(f.Trace) > 0 {
		last := f.Trace[len(f.Trace)-1].State
		fmt.Fprintf(&b, "  when the model has come to %+v\n", last)
		if len(f.Trace) > 1 {
			fmt.Fprintf(&b, "  which it does by:\n%s", sys.Story(f.Trace))
		} else {
			fmt.Fprintf(&b, "  which is where it starts\n")
		}
	}
	for _, p := range f.Unseen {
		fmt.Fprintf(&b, "  it depends on something that is not a fact, at %s:%d\n", shortFile(p.Filename), p.Line)
	}
	return b.String()
}

func shortFile(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// setsIn reports whether the blocks, or anything they call that is read,
// set a fact (Fact.Set) or take a step.
func setsIn(blocks []*ssa.BasicBlock, seen map[*ssa.Function]bool) bool {
	for _, bl := range blocks {
		for _, in := range bl.Instrs {
			if mc, ok := in.(*ssa.MakeClosure); ok {
				if fn, ok := mc.Fn.(*ssa.Function); ok && !seen[fn] {
					seen[fn] = true
					if setsIn(fn.Blocks, seen) {
						return true
					}
				}
			}
			c, ok := in.(ssa.CallInstruction)
			if !ok {
				continue
			}
			if e, ok := pkglp.Callee(c.Common()); ok {
				switch e.Role {
				case pkglp.SetFact, pkglp.BeginStep, pkglp.EndSpan, pkglp.CancelSpan:
					return true
				}
				continue
			}
			if callee := c.Common().StaticCallee(); callee != nil && !pkglp.In(callee) && !seen[callee] {
				seen[callee] = true
				if setsIn(callee.Blocks, seen) {
					return true
				}
			}
		}
	}
	return false
}

// requires is what the caller of a step's code owes at entry (lp.Model's
// Requires), over the present state: true where the step has none.
func (sys *System[S]) requires(step string) z.Lit {
	st, ok := sys.Model.Requires[step]
	if !ok {
		return sys.S.T
	}
	if l, ok := sys.reqs[step]; ok {
		return l
	}
	l, err := sys.holds(st.Name)
	if err != nil {
		panic(fmt.Sprintf("prove: what %s requires: %v", step, err))
	}
	if sys.reqs == nil {
		sys.reqs = map[string]z.Lit{}
	}
	sys.reqs[step] = l
	return l
}

// noteEarly records, for a read marker, why it does not stand at the moment
// its value was read (earlyRead). The value is the marker's last argument.
func (sys *System[S]) noteEarly(at ssa.Instruction, call *ssa.CallCommon) {
	if len(call.Args) == 0 {
		return
	}
	if sys.early == nil {
		sys.early = map[token.Pos]string{}
	}
	if why := sys.earlyRead(at, call.Args[len(call.Args)-1]); why != "" {
		sys.early[at.Pos()] = why
	}
}
