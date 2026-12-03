package prove

// The spike of DESIGN-NEXT.md, section 3.4: one goroutine at a time, with
// the model running beside it standing in for the rest of the program.
//
// The code of one way in is read once, as now, into a circuit. What is new
// is how that circuit is set beside the model's. Every place the code meets
// the model or a mutex (a read of a fact, a fact set, a step ended or given
// up, an invariant, a lock taken or let go) is a moment of its own, in the
// order the code comes to them. Between any two moments any step of the
// model may be taken, unless a mutex the code holds bars it. Where the code
// ends a step, the model's state moves by that step, so what the code reads
// after sees what the code did: the facts move with the code. A goroutine
// the code starts can be read on from where it is started (Way.Spawn): it
// begins from what held there, and everything else that happens meanwhile
// is the model's steps, which every other goroutine is held to.

import (
	"fmt"
	"go/token"
	"go/types"
	"sort"
	"strings"
	"time"

	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/pkglp"
	"go.viff.dev/viff/internal/lp/static/sym"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// Way is one way a goroutine starts: a function of the program read from
// its entry, and, where Spawn is not -1, the Spawn-th goroutine it starts
// (lp.Go or go, in the order the reading comes to them), read on from
// there in place of the rest of the function.
type Way struct {
	Fn    string
	Spawn int
}

func (w Way) String() string {
	if w.Spawn < 0 {
		return w.Fn
	}
	return fmt.Sprintf("%s, goroutine %d", w.Fn, w.Spawn)
}

// ThreadFreeze keeps each value the code could not see into as it was from
// one moment to the next (a latch). Off, such a value is an input, free at
// every moment: more can happen, so what is proved stays proved, and a
// finding may rest on the code's own value changing under it.
var ThreadFreeze = true

// ThreadSplitUndecided splits a question reach could not decide in time,
// to find which of its things are hard. Off, the whole group is reported
// undecided at once.
var ThreadSplitUndecided = true

// ThreadReadOnly reads and builds, and asks nothing: for seeing what a way
// costs before asking.
var ThreadReadOnly = false

// ThreadStat is what reading and checking one way cost.
type ThreadStat struct {
	Way       Way
	Events    int // moments: places the code meets the model or a mutex
	Spawns    int // goroutines the way starts, each a way of its own
	Latches   int // of the circuit asked, before its cone is taken
	Questions int // put to reach
	Said      int // invariants that could be false only by what is unseen: relied on
	Inputs    int // bits the second reading could not see into, each kept as a latch
	// Why is the commonest reasons for those bits, with how many each.
	Why    string
	Took   time.Duration
	Unread string
}

type evKind int

const (
	evRead evKind = iota
	evSet
	evEnd
	evCancel
	evInv
	evLock
)

type event struct {
	kind   evKind
	pos    token.Pos
	cell   int
	too    []int // evRead: cells read at the same moment (SawToo)
	cond   z.Lit
	path   z.Lit   // the branch the moment is on: the code comes to it only where this holds
	r      *region // evEnd, evCancel
	facts  []sym.Value
	wrote  []z.Lit
	p      z.Lit      // evInv: what the invariant comes to
	inStep bool       // evSet: inside a taking
	mutex  *types.Var // evLock
	lock   bool
}

// moments is how the second reading of a way is told where it is: each
// moment as it comes to it, and what a read saw.
type moments struct {
	at   func(j int, path z.Lit)
	seen func(j, c int) sym.Value
}

// Others is the takings of each step in the program, read once: from them
// a step is known to write only under a mutex.
type Others map[string][]*region

// ReadOthers reads every function of the program that takes a step.
func ReadOthers[S comparable](prog *load.Program, m lp.Model[S], voc *vocab.Vocabulary, set func(*System[S])) (Others, error) {
	sys, err := Compile(prog, m)
	if err != nil {
		return nil, err
	}
	if set != nil {
		set(sys)
	}
	stepNamed := map[string]*stepC{}
	for _, st := range sys.steps {
		stepNamed[st.name] = st
	}
	// A function that begins a step handed in is read from its callers,
	// which name the step.
	handsIn := map[*ssa.Function]bool{}
	for _, fn := range sys.Prog.Code {
		if fn.Parent() == nil && beginsHandedIn(fn) {
			handsIn[fn] = true
		}
	}
	of := Others{}
	for _, fn := range sys.Prog.Code {
		if fn.Parent() != nil || !(begins(fn, voc, stepNamed) && !handsIn[fn] || callsInto(fn, handsIn)) {
			continue
		}
		rs, _, err := sys.tryRead(fn, voc, stepNamed)
		if err != nil {
			continue
		}
		for _, r := range rs {
			if r.fn == fn {
				of[r.step] = append(of[r.step], r)
			}
		}
	}
	return of, nil
}

// Thread reads one way in as a goroutine beside the model, and asks reach
// whether the code can, at any of its moments, do what the model does not.
func Thread[S comparable](prog *load.Program, m lp.Model[S], voc *vocab.Vocabulary, w Way, others Others, set func(*System[S])) ([]Finding[S], ThreadStat, error) {
	began := time.Now()
	stat := ThreadStat{Way: w}
	sys, err := compileBare(prog, m)
	if err != nil {
		return nil, stat, err
	}
	if set != nil {
		set(sys)
	}
	var fn *ssa.Function
	for _, f := range sys.Prog.Code {
		if f.Name() == w.Fn && f.Parent() == nil {
			fn = f
		}
	}
	if fn == nil {
		return nil, stat, fmt.Errorf("%s: no such function", w.Fn)
	}
	stepNamed := map[string]*stepC{}
	for _, st := range sys.steps {
		stepNamed[st.name] = st
	}
	C := sys.S
	// An input keeps its value from one moment to the next.
	sys.Ev.NewInput = func() z.Lit {
		if !ThreadFreeze {
			return sys.S.Lit()
		}
		l := sys.S.Latch(z.LitNull)
		sys.S.SetNext(l, l)
		return l
	}
	defer func() { sys.Ev.NewInput = nil }()

	// The first reading: where the moments are.
	evs, spawns, err := sys.threadRead(fn, voc, stepNamed, w.Spawn, nil)
	if err != nil {
		stat.Unread = err.Error()
		return nil, stat, nil
	}
	stat.Events, stat.Spawns = len(evs), spawns
	if len(evs) == 0 {
		stat.Took = time.Since(began)
		return nil, stat, nil
	}
	// A latch for each moment: the code has come past it. And for each
	// read, what it saw.
	code := len(sys.steps) // the input that says the code moves
	n := 1
	for 1<<n < code+1 {
		n++
	}
	for i := 0; i < n; i++ {
		sys.sel = append(sys.sel, C.Lit())
	}
	// The process the code runs in: that of the steps it takes.
	up, procName := C.T, ""
	for _, e := range evs {
		if e.r != nil && stepNamed[e.r.step] != nil {
			up = stepNamed[e.r.step].up
			for _, st := range append(append([]*lp.Step[S]{}, sys.Model.Steps...), sys.Model.Assumes...) {
				if st.Name == e.r.step && st.Proc() != nil {
					procName = st.Proc().Name
				}
			}
			break
		}
	}
	dead := sys.latch(false)
	moves := C.Ands(sys.chosen(code), up, dead.Not())
	// The moments, in the order the reading comes to them, the arms of a
	// branch one after the other. done[j]: the code has come past moment j.
	// One move of the code passes every moment on an arm it is not taking,
	// and then the first it comes to on one it is: a path to a moment is as
	// long as the moments the code really comes to on the way, and not as
	// all the moments read before it. move[j] is made as the second reading
	// comes to moment j, when what decides its arm is known.
	done := make([]z.Lit, len(evs))
	move := make([]z.Lit, len(evs))
	path := make([]z.Lit, len(evs))
	for j := range evs {
		done[j] = sys.latch(false)
	}
	// What a read saw: as things stand, at the move that passes it, and
	// kept from then on.
	kept := map[[2]int]sym.Value{}
	for j, e := range evs {
		if e.kind != evRead {
			continue
		}
		for _, c := range append([]int{e.cell}, e.too...) {
			switch cur := sys.cur(c).(type) {
			case sym.Bool:
				kept[[2]int{j, c}] = sym.Bool{L: sys.latch(false)}
			case sym.Int:
				v := sym.Int{Bits: make([]z.Lit, len(cur.Bits)), Lo: C.F, Hi: C.F}
				for k := range v.Bits {
					v.Bits[k] = sys.latch(false)
				}
				kept[[2]int{j, c}] = v
			}
		}
	}
	at := &moments{
		at: func(j int, p z.Lit) {
			prev := C.T
			if j > 0 {
				prev = C.Or(done[j-1], C.And(move[j-1], path[j-1].Not()))
			}
			move[j], path[j] = C.Ands(moves, done[j].Not(), prev), p
		},
		seen: func(j, c int) sym.Value {
			k, ok := kept[[2]int{j, c}]
			if !ok {
				return sys.cur(c) // a moment the first reading did not have
			}
			return sys.Ev.Mux(move[j], sys.cur(c), k)
		},
	}
	// The second reading: each read answers what it saw at its moment.
	bits, in0 := 0, len(sys.Ev.Inputs)
	sys.Ev.NewInput = func() z.Lit {
		bits++
		if !ThreadFreeze {
			return sys.S.Lit()
		}
		l := sys.S.Latch(z.LitNull)
		sys.S.SetNext(l, l)
		return l
	}
	evs2, _, err := sys.threadRead(fn, voc, stepNamed, w.Spawn, at)
	for j := range evs {
		if move[j] == z.LitNull {
			move[j] = C.F // not come to in the second reading
		}
		sys.setNext(done[j], C.Or(done[j], move[j]))
	}
	for jc, k := range kept {
		cur := sys.cur(jc[1])
		switch k := k.(type) {
		case sym.Bool:
			sys.setNext(k.L, C.Choice(move[jc[0]], cur.(sym.Bool).L, k.L))
		case sym.Int:
			bits := cur.(sym.Int).Bits
			for i, l := range k.Bits {
				sys.setNext(l, C.Choice(move[jc[0]], bits[i], l))
			}
		}
	}
	stat.Inputs = bits
	{
		by := map[string]int{}
		for _, in := range sys.Ev.Inputs[in0:] {
			by[fmt.Sprintf("%s (%s)", in.What, shortPos(sys.pos(in.Pos)))]++
		}
		type kv struct {
			k string
			n int
		}
		var all []kv
		for k, n := range by {
			all = append(all, kv{k, n})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].n > all[j].n || all[i].n == all[j].n && all[i].k < all[j].k })
		var b strings.Builder
		for i, x := range all {
			if i == 12 {
				break
			}
			fmt.Fprintf(&b, "\n    %5d %s", x.n, x.k)
		}
		fmt.Fprintf(&b, "\n    (%d inputs in all, %d places)", len(sys.Ev.Inputs)-in0, len(all))
		stat.Why = b.String()
	}
	if err != nil {
		stat.Unread = err.Error()
		return nil, stat, nil
	}
	if len(evs2) != len(evs) {
		return nil, stat, fmt.Errorf("%s: the two readings came to %d and %d moments", w, len(evs), len(evs2))
	}
	evs = evs2

	// Which mutexes the code holds: set and cleared at its moments.
	holds := map[*types.Var]z.Lit{}
	for _, e := range evs {
		if e.kind == evLock && holds[e.mutex] == z.LitNull {
			holds[e.mutex] = sys.latch(false)
		}
	}
	for mu, l := range holds {
		next := l
		for j, e := range evs {
			if e.kind == evLock && e.mutex == mu {
				next = C.Choice(C.And(move[j], e.cond), sys.lit(e.lock), next)
			}
		}
		sys.setNext(l, next)
	}
	// A step of the model is barred while the code holds a mutex every
	// taking of that step writes under.
	barred := make([]z.Lit, len(sys.steps))
	for si, st := range sys.steps {
		barred[si] = C.F
		rs := others[st.name]
		if len(rs) == 0 {
			continue
		}
		for mu, l := range holds {
			every := true
			for _, o := range rs {
				every = every && o.writeLocks()[mu]
			}
			if every {
				barred[si] = C.Or(barred[si], l)
			}
		}
	}
	// The code's own process dying ends it.
	died := C.F
	if procName != "" {
		for si, st := range sys.steps {
			if strings.HasPrefix(st.name, "Crash(") {
				for _, p := range sys.Model.Processes() {
					if "Crash("+p.Name+")" == st.name && within(sys.Model, procName, p.Name) {
						died = C.Or(died, C.And(sys.chosen(si), st.en))
					}
				}
			}
		}
	}
	sys.setNext(dead, C.Or(dead, died))

	// What each latch of the model holds next: what the step chosen leaves,
	// or, where the code ends a step, what the model's step leaves.
	sys.outOf = make([]z.Lit, len(sys.cells))
	for ci := range sys.cells {
		sys.outOf[ci] = C.F
		v := sys.cur(ci)
		for si, st := range sys.steps {
			v = sys.Ev.Mux(C.Ands(sys.chosen(si), st.en, barred[si].Not()), st.next[ci], v)
		}
		for j, e := range evs {
			if e.kind == evEnd {
				if st := stepNamed[e.r.step]; st != nil {
					v = sys.Ev.Mux(C.And(move[j], e.cond), st.next[ci], v)
				}
			}
		}
		switch x := v.(type) {
		case sym.Bool:
			sys.setNext(sys.cells[ci].lits[0], x.L)
		case sym.Int:
			x = sys.Ev.Resize(x, len(sys.cells[ci].lits))
			for k, l := range sys.cells[ci].lits {
				sys.setNext(l, x.Bits[k])
			}
		}
	}
	stat.Latches = len(sys.S.Latches)

	// What would be wrong, each at its moment.
	type bad struct {
		f   Finding[S]
		lit z.Lit
		inv bool
	}
	var bads []bad
	for j, e := range evs {
		at := sys.pos(e.pos)
		switch e.kind {
		case evEnd:
			st := stepNamed[e.r.step]
			if st == nil {
				continue
			}
			when := C.And(move[j], e.cond)
			bads = append(bads, bad{f: Finding[S]{Kind: GoesOn, Step: e.r.step, Pos: at, Began: sys.pos(e.r.began)}, lit: C.And(when, st.en.Not())})
			for i := range sys.cells {
				if !sys.compared(i) {
					continue
				}
				left := sys.Ev.Mux(e.wrote[i], e.facts[i], sys.cur(i))
				if eq, ok := sys.eq(left, st.next[i]); ok {
					bads = append(bads, bad{f: Finding[S]{Kind: Leaves, Step: e.r.step, Fact: sys.cells[i].name, Pos: at, Began: sys.pos(e.r.began)}, lit: C.Ands(when, st.en, eq.Not())})
				}
			}
		case evCancel:
			when := C.And(move[j], e.cond)
			for i := range sys.cells {
				if !sys.compared(i) {
					continue
				}
				left := sys.Ev.Mux(e.wrote[i], e.facts[i], sys.cur(i))
				if eq, ok := sys.eq(left, sys.cur(i)); ok {
					bads = append(bads, bad{f: Finding[S]{Kind: Touches, Step: e.r.step, Fact: sys.cells[i].name, Pos: at, Began: sys.pos(e.r.began)}, lit: C.And(when, eq.Not())})
				}
			}
		case evInv:
			bads = append(bads, bad{f: Finding[S]{Kind: Broken, Pos: at}, lit: C.Ands(move[j], e.cond, e.p.Not()), inv: true})
		case evSet:
			if !e.inStep {
				bads = append(bads, bad{f: Finding[S]{Kind: Loose, Fact: sys.cells[e.cell].name, Pos: at}, lit: C.And(move[j], e.cond)})
			}
		}
	}
	// One question for all of them; split only where it fails.
	sys.code = func(before, after func(z.Lit) bool) string {
		last := -1
		for j := range evs {
			if !before(done[j]) && after(done[j]) {
				last = j // the moment on an arm taken: the last passed
			}
		}
		if last >= 0 {
			return evs[last].String(sys)
		}
		return "the code moves on"
	}
	var out []Finding[S]
	var ask func(bs []bad)
	ask = func(bs []bad) {
		if len(bs) == 0 {
			return
		}
		lits := make([]z.Lit, len(bs))
		for i, b := range bs {
			lits[i] = b.lit
		}
		stat.Questions++
		v := sys.reach(fmt.Sprintf("%s: %d things", w, len(bs)), C.Ors(lits...))
		if !v.Known {
			if len(bs) > 1 && ThreadSplitUndecided {
				h := len(bs) / 2
				ask(bs[:h])
				ask(bs[h:])
				return
			}
			for _, b := range bs {
				f := b.f
				f.Kind = Undecided
				out = append(out, f)
			}
			return
		}
		if v.Holds {
			return
		}
		if len(bs) > 1 {
			h := len(bs) / 2
			ask(bs[:h])
			ask(bs[h:])
			return
		}
		f := bs[0].f
		f.Trace, f.Unseen = v.Trace, sys.unseen(bs[0].lit)
		if bs[0].inv && len(f.Unseen) > 0 {
			stat.Said++ // false only by what is not followed: relied on, as before
			return
		}
		out = append(out, f)
	}
	if !ThreadReadOnly {
		ask(bads)
	}
	for i := range out {
		out[i].Text = sys.Explain(out[i])
	}
	sys.code = nil
	stat.Took = time.Since(began)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Pos.Line < out[j].Pos.Line })
	return out, stat, nil
}

func shortPos(p token.Position) string {
	return fmt.Sprintf("%s:%d", shortFile(p.Filename), p.Line)
}

func within[S comparable](m lp.Model[S], inner, outer string) bool {
	for _, p := range m.Processes() {
		if p.Name == inner {
			for _, q := range m.Processes() {
				if q.Name == outer {
					return p.Within(q)
				}
			}
		}
	}
	return false
}

func (e event) String(sys interface {
	pos(token.Pos) token.Position
}) string {
	at := sys.pos(e.pos)
	where := fmt.Sprintf("%s:%d", shortFile(at.Filename), at.Line)
	switch e.kind {
	case evRead:
		return "the code reads, at " + where
	case evSet:
		return "the code sets a fact, at " + where
	case evEnd:
		return fmt.Sprintf("the code ends %s, at %s", e.r.step, where)
	case evCancel:
		return fmt.Sprintf("the code gives %s up, at %s", e.r.step, where)
	case evInv:
		return "the code comes to an invariant, at " + where
	case evLock:
		if e.lock {
			return fmt.Sprintf("the code locks %s, at %s", e.mutex.Name(), where)
		}
		return fmt.Sprintf("the code unlocks %s, at %s", e.mutex.Name(), where)
	}
	return where
}

// compileBare is Compile without the wiring: the caller sets what each latch
// holds next.
func compileBare[S comparable](prog *load.Program, m lp.Model[S]) (*System[S], error) {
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
	return sys, nil
}

// threadRead reads fn as one goroutine, noting each moment. With at nil
// it is the first reading: a read answers the fact as it stands, and only
// where the moments are matters. With at, each read answers what it saw
// at its moment. spawn, if not -1, is the goroutine fn starts that is read
// on from where it is started; the rest of fn is then not read.
func (sys *System[S]) threadRead(fn *ssa.Function, voc *vocab.Vocabulary, steps map[string]*stepC, spawn int, at *moments) (evs []event, spawns int, err error) {
	defer func() {
		if r := recover(); r != nil {
			sys.Ev.Hook, sys.Ev.OnLoop, sys.Ev.Follow, sys.Ev.OnGo = nil, nil, nil, nil
			err = fmt.Errorf("could not be read: %v", r)
		}
	}()
	ev := sys.Ev
	facts := ev.NewObj(sys.named, func(o *sym.Obj, i int, f *types.Var) sym.Value { return sys.cur(i) })
	wrote := make([]*sym.Obj, len(sys.cells))
	for i := range wrote {
		wrote[i] = ev.NewObj(types.Typ[types.Bool], nil)
	}
	in := ev.NewObj(types.Typ[types.Bool], nil)
	ev.Keep = map[*sym.Obj]bool{facts: true, in: true}
	for _, o := range wrote {
		ev.Keep[o] = true
	}
	ev.LazyHavoc = true
	defer func() { ev.Keep, ev.LazyHavoc = nil, false }()
	var cur *region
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
	add := func(e event) int {
		if e.path == z.LitNull {
			e.path = e.cond
		}
		evs = append(evs, e)
		if at != nil {
			at.at(len(evs)-1, e.path)
		}
		return len(evs) - 1
	}
	lastRead := -1
	read := func(st *sym.State, c int, pos token.Pos, too bool) sym.Value {
		j := lastRead
		if too && j >= 0 && evs[j].cell != c {
			evs[j].too = append(evs[j].too, c)
		} else {
			j = add(event{kind: evRead, pos: pos, cell: c, cond: st.Cond})
			lastRead = j
		}
		w := st.Load(wrote[c], 0).(sym.Bool).L
		var seen sym.Value = sys.cur(c)
		if at != nil {
			seen = at.seen(j, c)
		}
		return ev.Mux(w, st.Load(facts, c), seen)
	}
	exit := func(st *sym.State, kind evKind, r *region, pos token.Pos) {
		e := event{kind: kind, pos: pos, cond: st.Cond, r: r, facts: make([]sym.Value, len(sys.cells)), wrote: make([]z.Lit, len(sys.cells))}
		for i := range sys.cells {
			e.facts[i] = st.Load(facts, i)
			e.wrote[i] = st.Load(wrote[i], 0).(sym.Bool).L
		}
		add(e)
		// The step is taken, or not: from here the code reads the model as
		// it stands, which has moved by the step if it was ended.
		for i := range sys.cells {
			st.Store(wrote[i], 0, ev.Const(false))
			st.Store(facts, i, sys.cur(i))
		}
		st.Store(in, 0, ev.Const(false))
	}
	start := func(st *sym.State, fnv sym.Value, args []sym.Value) {
		k := spawns
		spawns++
		if k != spawn {
			return
		}
		// Read on into the goroutine from here, and no further in fn.
		if _, _, err := ev.Continue(st, fnv, args); err != nil {
			sys.Unread = append(sys.Unread, fmt.Sprintf("goroutine %d: %v", k, err))
		}
		st.Cond = ev.C.F
	}
	ev.OnGo = func(st *sym.State, at *ssa.Go, fnv sym.Value, args []sym.Value) { start(st, fnv, args) }
	ev.Hook = func(e *sym.Eval, st *sym.State, at ssa.Instruction, call *ssa.CallCommon, args []sym.Value) (sym.Value, bool) {
		if mu, lock, ok := mutexOp(call); ok {
			add(event{kind: evLock, pos: at.Pos(), cond: st.Cond, mutex: mu, lock: lock})
			return sym.Unknown{}, true
		}
		ent, ok := pkglp.Callee(call)
		if !ok {
			return nil, false
		}
		switch ent.Role {
		case pkglp.Spawn:
			if len(args) > 0 {
				start(st, args[0], nil)
			}
			return sym.Unknown{}, true
		case pkglp.BeginStep:
			g := vocab.Global(call.Args[0])
			if gv, ok := args[0].(sym.Glob); ok && g == nil {
				g = gv.G // a step handed in, as the caller named it
			}
			if g == nil {
				sys.Unread = append(sys.Unread, fmt.Sprintf("%s: a step is begun that is handed in, not named (rule 2)", sys.pos(at.Pos())))
				return sym.Unknown{}, true
			}
			s := voc.StepOf(g)
			if s == nil || steps[s.Name()] == nil {
				return sym.Unknown{}, true
			}
			cur = &region{step: s.Name(), began: at.Pos(), open: e.C.F, fn: fn}
			st.Store(in, 0, e.Const(true))
			return span{cur}, true
		case pkglp.EndSpan, pkglp.CancelSpan:
			sp, ok := args[0].(span)
			if !ok {
				return sym.Unknown{}, true
			}
			k := evEnd
			if ent.Role == pkglp.CancelSpan {
				k = evCancel
			}
			exit(st, k, sp.r, at.Pos())
			return sym.Unknown{}, true
		case pkglp.SawFact, pkglp.SawFactToo:
			c := cellFor(vocab.Global(call.Args[0]))
			if c < 0 {
				return nil, false
			}
			return read(st, c, at.Pos(), ent.Role == pkglp.SawFactToo), true
		case pkglp.NowFact:
			// Only in an invariant: the fact as it stands at the
			// invariant's own moment.
			c := cellFor(vocab.Global(call.Args[0]))
			if c < 0 {
				return nil, false
			}
			return st.Load(facts, c), true
		case pkglp.SawFactAs:
			c := cellFor(vocab.Global(call.Args[0]))
			view, _ := args[2].(*ssa.Function)
			if c < 0 || view == nil {
				return nil, false
			}
			follow := e.Follow
			e.Follow = nil
			_, v, err := e.Run(view, []sym.Value{read(st, c, at.Pos(), false)}, st)
			e.Follow = follow
			if err != nil {
				return nil, false
			}
			return v, true
		case pkglp.InvariantOf:
			v, err := e.Peek(st, args[0], nil)
			p, isBool := v.(sym.Bool)
			if err != nil || !isBool {
				p = e.Fresh(types.Typ[types.Bool], at.Pos(), "what an invariant comes to").(sym.Bool)
			}
			add(event{kind: evInv, pos: at.Pos(), cond: st.Cond, p: p.L})
			st.Cond = e.C.And(st.Cond, p.L)
			return sym.Unknown{}, true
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
			under, _ := st.Load(in, 0).(sym.Bool)
			add(event{kind: evSet, pos: at.Pos(), cell: c, cond: e.C.And(st.Cond, under.L.Not()), path: st.Cond, inStep: under.L == e.C.T})
			st.Store(facts, c, v)
			st.Store(wrote[c], 0, e.Const(true))
			return sym.Unknown{}, true
		}
		return sym.Unknown{}, true
	}
	ev.OnLoop = func(st *sym.State, pos token.Pos, blocks []*ssa.BasicBlock) {
		under, _ := st.Load(in, 0).(sym.Bool)
		if !setsIn(blocks, map[*ssa.Function]bool{}) {
			return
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
	if _, _, err := ev.Run(fn, args, ev.Start()); err != nil {
		return nil, 0, err
	}
	return evs, spawns, nil
}

func beginsHandedIn(fn *ssa.Function) bool {
	for _, b := range fn.Blocks {
		for _, in := range b.Instrs {
			if c, ok := in.(ssa.CallInstruction); ok {
				if e, ok := pkglp.Callee(c.Common()); ok && e.Role == pkglp.BeginStep && len(c.Common().Args) > 0 && vocab.Global(c.Common().Args[0]) == nil {
					return true
				}
			}
		}
	}
	return false
}

func callsInto(fn *ssa.Function, to map[*ssa.Function]bool) bool {
	for _, b := range fn.Blocks {
		for _, in := range b.Instrs {
			if c, ok := in.(ssa.CallInstruction); ok && to[c.Common().StaticCallee()] {
				return true
			}
		}
	}
	return false
}

// LocksOf names, for each taking, the mutexes it writes under.
func LocksOf(rs []*region) []string {
	var out []string
	for _, r := range rs {
		var ms []string
		for m := range r.writeLocks() {
			ms = append(ms, m.Name())
		}
		sort.Strings(ms)
		out = append(out, fmt.Sprintf("%s:%s", shortPos(token.Position{}), strings.Join(ms, "+")))
	}
	return out
}
