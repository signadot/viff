package prove

// The rule of DESIGN option 2: a step decides only on what it reads fresh,
// or on what the model says cannot have changed by the time it ends.
//
// Every taking of a step is found, as reached from each function nothing
// in the package calls. Each read it ends on is fresh or stale. Fresh: a
// fact in memory, read under a mutex held from the read to the end, where
// every write of that fact anywhere is under the same mutex; or what an
// invariant says is so at its own moment (Now). Anything else is stale: a
// fact in the store, a value handed in, a read let go of before the end.
//
// A taking with nothing stale is atomic: nothing can come between what it
// decides on and its end, so every interleaving of the code is one the
// model has (reach checks those), and what is left is one activation alone.
//
// A taking that decides on something stale is judged on the model, with
// no code read beyond its own decision. From the code: for each value its
// reads could have, whether it can end the step. From the model, by
// explicit search: whether the stale reads can be made at earlier moments,
// any steps happen after, the fresh reads be made at the end, the code
// decide to end, and the model's step not be possible there.

import (
	"fmt"
	"go/token"
	"go/types"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/go-air/gini"
	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/sym"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// AtomicRead is one read a taking ends on.
type AtomicRead struct {
	Fact  string
	Pos   token.Position
	Fresh bool
	Why   string
}

// Taking is a taking of a step as reached from one function, judged by the
// rule.
type Taking struct {
	Step   string
	From   string
	Began  token.Position
	Reads  []AtomicRead // the reads whose value bears on whether it ends
	Atomic bool         // nothing it ends on is stale
	Broken bool         // the model shows the stale decision wrong
	Story  []string     // how, where Broken
	Note   string       // why it could not be judged, where it could not
}

// Guard is what every write of a fact in memory is made under.
type Guard struct {
	Fact      string
	Locks     []string
	Unguarded []token.Position // writes under none of them
}

// AtomicStat is what the check cost.
type AtomicStat struct {
	Roots, Takings, Atomic, Safe, Broken, Unjudged int
	// Unconditional: takings that decide on no fact they read.
	Unconditional int
	States        int
	Unread        []string
}

// Atomic judges every taking of a step in the package by the rule.
func (sys *System[S]) Atomic(voc *vocab.Vocabulary) ([]Taking, []Guard, AtomicStat, error) {
	var stat AtomicStat
	stepNamed := map[string]*stepC{}
	for _, st := range sys.steps {
		stepNamed[st.name] = st
	}
	// Where a goroutine's work starts: functions nothing here calls, that
	// come to a step.
	called := map[*ssa.Function]bool{}
	calls := map[*ssa.Function][]*ssa.Function{}
	for _, fn := range sys.Prog.Code {
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				c, ok := in.(ssa.CallInstruction)
				if !ok {
					continue
				}
				callee := c.Common().StaticCallee()
				if callee == nil {
					continue
				}
				calls[fn] = append(calls[fn], callee)
				// A goroutine started with lp.Go is read on from where it
				// is started: not a way in of its own. One started with a
				// plain `go` is a line of its own.
				if _, isGo := in.(*ssa.Go); !isGo {
					called[callee] = true
				}
				if AtomicLines && callee.Pkg != nil && callee.Pkg.Pkg.Path() == "go.viff.dev/viff/internal/lp" && callee.Name() == "Go" {
					for _, a := range c.Common().Args {
						var g *ssa.Function
						switch x := a.(type) {
						case *ssa.Function:
							g = x
						case *ssa.MakeClosure:
							g, _ = x.Fn.(*ssa.Function)
						}
						if g != nil {
							called[g] = true
							calls[fn] = append(calls[fn], g)
						}
					}
				}
			}
		}
	}
	reaches := map[*ssa.Function]bool{}
	for _, fn := range sys.Prog.Code {
		if begins(fn, voc, stepNamed) {
			reaches[fn] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for fn, cs := range calls {
			if reaches[fn] {
				continue
			}
			for _, c := range cs {
				if reaches[c] {
					reaches[fn], changed = true, true
					break
				}
			}
		}
	}
	var roots []*ssa.Function
	for _, fn := range sys.Prog.Code {
		if reaches[fn] && !called[fn] {
			roots = append(roots, fn)
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].Pos() < roots[j].Pos() })
	stat.Roots = len(roots)

	// Each read answers an input of its own, so that what the code does
	// can be asked of every value it could have read.
	C := sys.S
	type found struct {
		r    *region
		root *ssa.Function
		vals map[int]sym.Value
	}
	var all []found
	var loose []looseSet
	for _, root := range roots {
		vals := map[int]sym.Value{}
		sys.onSaw = func(k, c int) sym.Value {
			if v, ok := vals[k]; ok {
				return v
			}
			var v sym.Value
			if sys.cells[c].isInt {
				x := sym.Int{Bits: make([]z.Lit, len(sys.cells[c].lits)), Lo: C.F, Hi: C.F}
				for i := range x.Bits {
					x.Bits[i] = C.Lit()
				}
				v = x
			} else {
				v = sym.Bool{L: C.Lit()}
			}
			vals[k] = v
			return v
		}
		sys.inline = AtomicLines
		if os.Getenv("LP_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "reading %s\n", root.Name())
		}
		rs, ls, err := sys.tryRead(root, voc, stepNamed)
		sys.onSaw, sys.inline = nil, false
		if err != nil {
			stat.Unread = append(stat.Unread, fmt.Sprintf("%s: %v", root.Name(), err))
			continue
		}
		loose = append(loose, ls...)
		for _, r := range rs {
			if r.fn == root && stepNamed[r.step] != nil {
				all = append(all, found{r, root, vals})
			}
		}
	}

	// What each fact in memory is written under, everywhere.
	memory := func(c int) bool {
		f := sys.cells[c].fact
		if f == nil {
			return false
		}
		switch f.Kind() {
		case lp.KindRebuilt, lp.KindDisposable, lp.KindOwed, lp.KindAlive:
			return true
		}
		return false
	}
	guard := map[int]map[*types.Var]bool{}
	unguarded := map[int]map[token.Pos]bool{}
	write := func(c int, locks map[*types.Var]bool, pos token.Pos) {
		if c < 0 || !memory(c) {
			return
		}
		if g, ok := guard[c]; !ok {
			guard[c] = map[*types.Var]bool{}
			for m := range locks {
				guard[c][m] = true
			}
		} else {
			for m := range g {
				if !locks[m] {
					delete(g, m)
				}
			}
		}
		if len(locks) == 0 {
			if unguarded[c] == nil {
				unguarded[c] = map[token.Pos]bool{}
			}
			unguarded[c][pos] = true
		}
	}
	for _, f := range all {
		for _, s := range f.r.sites {
			if s.write {
				write(s.cell, s.locks, s.pos)
			}
		}
	}
	cellNamed := map[string]int{}
	for i, c := range sys.cells {
		cellNamed[c.name] = i
	}
	for _, l := range loose {
		write(cellNamed[l.fact], l.locks, l.pos)
	}
	// Where the code ends a step, the model's step writes what it writes:
	// that is a write too, under the mutexes held at the end.
	m := sys.Model
	res := lp.Explore(m)
	writtenBy := map[string][]int{}
	for f, bys := range res.Writes {
		c, ok := cellNamed[f]
		if !ok {
			continue
		}
		for _, b := range bys {
			step := b[strings.LastIndex(b, ": ")+2:]
			writtenBy[step] = append(writtenBy[step], c)
		}
	}
	for _, f := range all {
		for _, s := range f.r.sites {
			if s.read < 0 && !s.write && s.cell == -1 {
				for _, c := range writtenBy[f.r.step] {
					write(c, s.locks, s.pos)
				}
			}
		}
	}
	hasWrites := func(c int) bool { _, ok := guard[c]; return ok }
	var guards []Guard
	for c := range sys.cells {
		g, ok := guard[c]
		if !ok {
			continue
		}
		gd := Guard{Fact: sys.cells[c].name}
		for m := range g {
			gd.Locks = append(gd.Locks, m.Name())
		}
		sort.Strings(gd.Locks)
		for p := range unguarded[c] {
			gd.Unguarded = append(gd.Unguarded, sys.pos(p))
		}
		sort.Slice(gd.Unguarded, func(i, j int) bool { return gd.Unguarded[i].Line < gd.Unguarded[j].Line })
		guards = append(guards, gd)
	}

	// The model, explored once (above).
	reached := res.Reached()
	stat.States = len(reached)
	domain := map[int][]any{}
	for c, ci := range sys.cells {
		if ci.fact == nil {
			continue
		}
		seen := map[any]bool{}
		for _, s := range reached {
			s := s
			v := ci.fact.Value(&s)
			if !seen[v] {
				seen[v] = true
				domain[c] = append(domain[c], v)
			}
		}
		sort.Slice(domain[c], func(i, j int) bool { return fmt.Sprint(domain[c][i]) < fmt.Sprint(domain[c][j]) })
	}
	procOf := map[string]*lp.Process{}
	for _, st := range append(append([]*lp.Step[S]{}, m.Steps...), m.Assumes...) {
		procOf[st.Name] = st.Proc()
	}

	// Each taking: the reads its ending turns on, fresh or stale, and for
	// every value they could have, whether the code can end it.
	type info struct {
		tk      *Taking
		r       *region
		ends    z.Lit
		rds     []rdInfo
		canEnd  map[string]bool
		moments [][]int
		judged  bool
	}
	byRoot := map[*ssa.Function][]*info{}
	var rootOrder []*ssa.Function
	var tks []*Taking
	seenTaking := map[string]bool{}
	for _, f := range all {
		r := f.r
		key := fmt.Sprintf("%s|%s|%d", r.step, f.root.Name(), r.began)
		if seenTaking[key] {
			continue
		}
		seenTaking[key] = true
		tk := &Taking{Step: r.step, From: f.root.Name(), Began: sys.pos(r.began)}
		tks = append(tks, tk)
		stat.Takings++
		if byRoot[f.root] == nil {
			rootOrder = append(rootOrder, f.root)
		}
		in := &info{tk: tk, r: r}
		byRoot[f.root] = append(byRoot[f.root], in)
		ends := C.F
		for _, e := range r.exits {
			if e.end {
				ends = C.Or(ends, e.cond)
			}
		}
		in.ends = ends
		if ends == C.F || !sys.possible(ends) {
			tk.Note = "never ends the step"
			stat.Unjudged++
			continue
		}
		_, solver, to := sys.coneSolver(ends)
		for i, s := range r.sites {
			if s.read < 0 {
				continue
			}
			var lits []z.Lit
			switch x := f.vals[s.read].(type) {
			case sym.Bool:
				lits = []z.Lit{x.L}
			case sym.Int:
				lits = x.Bits
			default:
				continue
			}
			bearing, bits, own := false, make([]z.Lit, len(lits)), make([]z.Lit, len(lits))
			for b, l := range lits {
				if d, ok := to[l.Var()]; ok {
					own[b] = l
					if !l.IsPos() {
						d = d.Not()
					}
					bits[b], bearing = d, true
				}
			}
			if !bearing {
				continue
			}
			a := AtomicRead{Fact: sys.cells[s.cell].name, Pos: sys.pos(s.pos)}
			held := r.heldFrom(i)
			switch {
			case s.now:
				a.Fresh, a.Why = true, "said by an invariant at its own moment"
			case !memory(s.cell):
				a.Why = "not in memory: " + kindName(sys.cells[s.cell].fact)
			case sys.early[s.pos] != "":
				a.Why = sys.early[s.pos]
			default:
				var both []string
				for mu := range guard[s.cell] {
					if held[mu] {
						both = append(both, mu.Name())
					}
				}
				sort.Strings(both)
				switch {
				case len(both) > 0:
					a.Fresh, a.Why = true, "under "+strings.Join(both, ", ")+" to the end, as every write of it"
				case len(guard[s.cell]) == 0 && !hasWrites(s.cell):
					a.Why = "no write of it seen in this package"
				case len(guard[s.cell]) == 0:
					a.Why = "written somewhere under no one mutex"
				default:
					var g []string
					for mu := range guard[s.cell] {
						g = append(g, mu.Name())
					}
					sort.Strings(g)
					a.Why = "written under " + strings.Join(g, ", ") + ", not held from here to the end"
				}
			}
			tk.Reads = append(tk.Reads, a)
			in.rds = append(in.rds, rdInfo{site: i, cell: s.cell, fresh: a.Fresh, too: s.too, bits: bits, lits: own})
		}
		stale := 0
		for _, x := range in.rds {
			if !x.fresh {
				stale++
			}
		}
		tk.Atomic = stale == 0
		combos := 1
		for _, x := range in.rds {
			combos *= max(1, len(domain[x.cell]))
		}
		if combos > 1<<14 {
			tk.Note = fmt.Sprintf("%d combinations of what it read: too many to table", combos)
			stat.Unjudged++
			continue
		}
		in.canEnd = map[string]bool{}
		idx := make([]int, len(in.rds))
		for {
			var as []z.Lit
			var parts []string
			for i, x := range in.rds {
				v := domain[x.cell][idx[i]]
				parts = append(parts, fmt.Sprint(v))
				for b, l := range valueBits(v, len(sys.cells[x.cell].lits)) {
					if x.bits[b] == z.LitNull {
						continue
					}
					if l {
						as = append(as, x.bits[b])
					} else {
						as = append(as, x.bits[b].Not())
					}
				}
			}
			solver.Assume(as...)
			if solver.Solve() == 1 {
				in.canEnd[strings.Join(parts, ",")] = true
			}
			i := 0
			for ; i < len(idx); i++ {
				idx[i]++
				if idx[i] < len(domain[in.rds[i].cell]) {
					break
				}
				idx[i] = 0
			}
			if i == len(idx) {
				break
			}
		}
		for i, x := range in.rds {
			if x.fresh {
				continue
			}
			if x.too && len(in.moments) > 0 {
				in.moments[len(in.moments)-1] = append(in.moments[len(in.moments)-1], i)
				continue
			}
			in.moments = append(in.moments, []int{i})
		}
		if len(in.rds) == 0 && !AtomicLines {
			// It ends the step wherever the code comes to it: whether
			// that is allowed is how the code comes there, not what it
			// read. Nothing can come between what it did not read.
			tk.Note = "decides on no fact it reads: rests on how the code comes here"
			stat.Unconditional++
			continue
		}
		in.judged = true
		if tk.Atomic {
			stat.Atomic++
		}
	}

	// Facts in memory that no one mutex guards are owned: by the line of
	// takings that wrote them last, until it has passed the last of its
	// takings that writes them. While a line owns a fact, nobody else
	// takes a step that writes it.
	owned := map[int]bool{}
	for c := range sys.cells {
		if g, ok := guard[c]; ok && len(g) == 0 {
			owned[c] = true
		}
	}
	writes := map[string]map[int]bool{}
	for step, cs := range writtenBy {
		writes[step] = map[int]bool{}
		for _, c := range cs {
			writes[step][c] = true
		}
	}
	value := func(s S, c int) any {
		if sys.cells[c].fact == nil {
			return nil
		}
		return sys.cells[c].fact.Value(&s)
	}

	// Each line: its takings in the order the code comes to them, the
	// model moving by each the code ends. A taking may be passed by (a way
	// that does not come to it); one taken on every way another is, comes
	// before it.
	// Each taking alone is one question of reach (staleReach). The search
	// below, over the model's states one by one, is kept for a line of
	// takings read as one, and to set beside reach's answer.
	if !AtomicLines && !AtomicExplicit {
		for _, root := range rootOrder {
			for _, in := range byRoot[root] {
				if !in.judged {
					continue
				}
				procName := ""
				if p := procOf[in.r.step]; p != nil {
					procName = p.Name
				}
				v := sys.staleReach(stepNamed[in.r.step], in.ends, in.rds, in.moments, procName)
				switch {
				case !v.Known:
					in.tk.Note = fmt.Sprintf("not decided in %s", v.Took.Round(time.Millisecond))
					stat.Unjudged++
				case v.Holds:
					if !in.tk.Atomic {
						stat.Safe++
					}
				default:
					in.tk.Broken = true
					stat.Broken++
					for _, l := range strings.Split(sys.Story(v.Trace), "\n") {
						if l = strings.TrimSpace(l); l != "" {
							in.tk.Story = append(in.tk.Story, l)
						}
					}
					at := sys.pos(in.r.exitPos())
					in.tk.Story = append(in.tk.Story, fmt.Sprintf("-- the code ends %s at %s:%d: the model's %s cannot be taken here --", in.r.step, shortFile(at.Filename), at.Line, in.r.step))
				}
			}
		}
		var out []Taking
		for _, tk := range tks {
			out = append(out, *tk)
		}
		return out, guards, stat, nil
	}
	var lines [][]*info
	for _, root := range rootOrder {
		if AtomicLines {
			lines = append(lines, byRoot[root])
			continue
		}
		for _, in := range byRoot[root] {
			lines = append(lines, []*info{in})
		}
	}
	for _, line := range lines {
		n := len(line)
		if n > 62 {
			for _, in := range line {
				in.tk.Note = "a line of more than 62 takings"
			}
			continue
		}
		req := make([]uint64, n)
		for j := range line {
			if !line[j].judged {
				continue
			}
			for i := 0; i < j; i++ {
				if line[i].judged && !sys.possible(C.And(line[j].ends, line[i].ends.Not())) {
					req[j] |= 1 << uint(i)
				}
			}
		}
		lastWriter := map[int]int{}
		for i, in := range line {
			for c := range writes[in.r.step] {
				if owned[c] {
					lastWriter[c] = i
				}
			}
		}
		ownsNow := func(pos int, done uint64) map[int]bool {
			out := map[int]bool{}
			for i := 0; i < pos && i < n; i++ {
				if done&(1<<uint(i)) == 0 {
					continue
				}
				for c := range writes[line[i].r.step] {
					if owned[c] && pos <= lastWriter[c] {
						out[c] = true
					}
				}
			}
			return out
		}
		proc := (*lp.Process)(nil)
		for _, in := range line {
			if p := procOf[in.r.step]; p != nil {
				proc = p
				break
			}
		}
		dies := func(step string) bool {
			if !strings.HasPrefix(step, "Crash(") || proc == nil {
				return false
			}
			return within(m, proc.Name, strings.TrimSuffix(strings.TrimPrefix(step, "Crash("), ")"))
		}
		type node struct {
			s    S
			pos  int
			done uint64
			sub  int // -1: about to come to line[pos]; else the stale reads made of it
			vals string
		}
		type back struct {
			from node
			say  string
		}
		start := node{m.Init, 0, 0, -1, ""}
		parent := map[node]back{start: {}}
		queue := []node{start}
		found := map[int]node{}
		push := func(from, to node, say string) {
			if _, ok := parent[to]; ok {
				return
			}
			parent[to] = back{from, say}
			queue = append(queue, to)
		}
		for len(queue) > 0 && len(parent) < AtomicCap {
			nd := queue[0]
			queue = queue[1:]
			under := nd.done != 0 || nd.sub >= 0
			own := ownsNow(nd.pos, nd.done)
			moves := res.Moves(m, nd.s)
			for _, mv := range moves {
				if under && dies(mv.Step) {
					continue
				}
				barred := false
				for c := range writes[mv.Step] {
					if own[c] {
						barred = true
					}
				}
				if barred {
					continue
				}
				push(nd, node{mv.To, nd.pos, nd.done, nd.sub, nd.vals}, mv.Step+"  "+lp.Delta(m, nd.s, mv.To))
			}
			if nd.pos >= n {
				continue
			}
			in := line[nd.pos]
			if nd.sub < 0 {
				push(nd, node{nd.s, nd.pos + 1, nd.done, -1, ""}, "")
				if in.judged && req[nd.pos]&^nd.done == 0 {
					push(nd, node{nd.s, nd.pos, nd.done, 0, ""}, "")
				}
				continue
			}
			if nd.sub < len(in.moments) {
				nv := nd.vals
				var said []string
				for _, i := range in.moments[nd.sub] {
					v := value(nd.s, in.rds[i].cell)
					nv += "\x00" + fmt.Sprint(v)
					said = append(said, fmt.Sprintf("%s=%v", sys.cells[in.rds[i].cell].name, v))
				}
				at := sys.pos(in.r.sites[in.rds[in.moments[nd.sub][0]].site].pos)
				push(nd, node{nd.s, nd.pos, nd.done, nd.sub + 1, nv}, fmt.Sprintf("-- the code reads %s, at %s:%d --", strings.Join(said, ", "), shortFile(at.Filename), at.Line))
				continue
			}
			staleVals := strings.Split(nd.vals, "\x00")[1:]
			var parts, fresh []string
			si := 0
			for _, x := range in.rds {
				if x.fresh {
					v := value(nd.s, x.cell)
					parts = append(parts, fmt.Sprint(v))
					fresh = append(fresh, fmt.Sprintf("%s=%v", sys.cells[x.cell].name, v))
				} else {
					parts = append(parts, staleVals[si])
					si++
				}
			}
			if !in.canEnd[strings.Join(parts, ",")] {
				continue // with these, the code does not end it
			}
			var to *S
			for _, mv := range moves {
				if mv.Step == in.r.step {
					t := mv.To
					to = &t
				}
			}
			down := false
			if req, ok := m.Requires[in.r.step]; ok && !req.Holds(nd.s) {
				continue // not entered here: its caller owes otherwise
			}
			if to == nil {
				// A step that can be taken and changes nothing is no move.
				for _, st := range m.AllSteps() {
					if t := nd.s; st.Name == in.r.step && st.Do(&t) && t == nd.s {
						to = &t
					}
				}
			}
			if to == nil {
				// Code runs only while its process does: a step the model
				// would take but for that is not entered here.
				for _, st := range m.Steps {
					if t := nd.s; st.Name == in.r.step && st.Do(&t) && t != nd.s {
						down = true
					}
				}
			}
			if down {
				continue
			}
			at := sys.pos(in.r.exitPos())
			if to == nil {
				if _, ok := found[nd.pos]; !ok {
					found[nd.pos] = nd
					parent[node{nd.s, -1 - nd.pos, nd.done, 0, ""}] = back{nd, fmt.Sprintf("-- the code reads %s fresh, and ends %s at %s:%d: the model's %s cannot be taken here --", strings.Join(fresh, ", "), in.r.step, shortFile(at.Filename), at.Line, in.r.step)}
				}
				continue
			}
			push(nd, node{*to, nd.pos + 1, nd.done | 1<<uint(nd.pos), -1, ""}, fmt.Sprintf("-- the code ends %s at %s:%d --  %s", in.r.step, shortFile(at.Filename), at.Line, lp.Delta(m, nd.s, *to)))
		}
		if len(queue) > 0 {
			for _, in := range line {
				if in.tk.Note == "" {
					in.tk.Note = fmt.Sprintf("the search was cut off at %d places", AtomicCap)
				}
			}
		}
		for i, in := range line {
			if !in.judged {
				continue
			}
			bad, ok := found[i]
			if !ok {
				if !in.tk.Atomic {
					stat.Safe++
				}
				continue
			}
			in.tk.Broken = true
			stat.Broken++
			var story []string
			end := node{bad.s, -1 - i, bad.done, 0, ""}
			for x := end; x != start; x = parent[x].from {
				if say := parent[x].say; say != "" {
					story = append(story, say)
				}
			}
			for a, b := 0, len(story)-1; a < b; a, b = a+1, b-1 {
				story[a], story[b] = story[b], story[a]
			}
			in.tk.Story = story
		}
	}
	var out []Taking
	for _, tk := range tks {
		out = append(out, *tk)
	}
	return out, guards, stat, nil
}

func kindName[S any](f lp.AnyFact[S]) string {
	if f == nil {
		return "no fact"
	}
	switch f.Kind() {
	case lp.KindStore:
		return "in the store"
	case lp.KindOutside:
		return "another system's"
	case lp.KindGhost:
		return "not in the system"
	}
	return fmt.Sprint(f.Kind())
}

// AtomicExplicit judges a stale read by searching the model's states one
// by one, as before reach was asked: to compare the two.
var AtomicExplicit = os.Getenv("LP_EXPLICIT") != ""

// staleReach asks reach whether a taking can end its step where the model
// cannot take it. What the code read stale it read at an earlier moment,
// in the order it reads: each such read is kept in latches of its own,
// taken at a moment of reach's choosing and held from then. What it read
// fresh is the state at the end. Between a read and the end the model does
// anything it can, but for the death of the process the code runs in.
func (sys *System[S]) staleReach(st *stepC, ends z.Lit, rds []rdInfo, moments [][]int, proc string) Verdict[S] {
	C := sys.S
	eq := func(a, b z.Lit) z.Lit { return C.And(C.Implies(a, b), C.Implies(b, a)) }
	tie := C.T
	stale := map[int]bool{}
	reading := C.F // some stale read is made, by now or at this moment
	prev := C.T    // the stale reads before this one are made
	var gots []z.Lit
	for _, group := range moments {
		got := sys.latch(false)
		take := C.Ands(C.Lit(), got.Not(), prev)
		sys.setNext(got, C.Or(got, take))
		prev = C.Or(got, take)
		reading = C.Or(reading, prev)
		gots = append(gots, got)
		for _, i := range group {
			stale[i] = true
			x := rds[i]
			for b, cur := range sys.cells[x.cell].lits {
				kept := sys.latch(false)
				sys.setNext(kept, C.Choice(take, cur, kept))
				if b < len(x.lits) && x.lits[b] != z.LitNull {
					// Not made yet at the end: it is made then.
					tie = C.And(tie, eq(x.lits[b], C.Choice(got, kept, cur)))
				}
			}
		}
	}
	for i, x := range rds {
		if stale[i] {
			continue
		}
		for b, cur := range sys.cells[x.cell].lits {
			if b < len(x.lits) && x.lits[b] != z.LitNull {
				tie = C.And(tie, eq(x.lits[b], cur))
			}
		}
	}
	// The code's process dying after it has read ends the taking.
	died := sys.latch(false)
	dies := C.F
	for si, sc := range sys.steps {
		if proc != "" && strings.HasPrefix(sc.name, "Crash(") && within(sys.Model, proc, strings.TrimSuffix(strings.TrimPrefix(sc.name, "Crash("), ")")) {
			dies = C.Or(dies, C.And(sys.chosen(si), sc.en))
		}
	}
	sys.setNext(died, C.Or(died, C.And(reading, dies)))
	bad := C.Ands(ends, tie, sys.requires(st.name), st.up, st.en.Not(), died.Not())
	was := sys.watch
	sys.watch = C.F
	for _, g := range gots {
		sys.watch = C.Or(sys.watch, g)
	}
	if len(gots) == 0 {
		sys.watch = z.LitNull
	}
	defer func() { sys.watch = was }()
	return sys.reach("a taking of "+st.name, bad)
}

// AtomicCap bounds the places one line's search keeps.
var AtomicCap = 200_000

// AtomicLines judges a goroutine's takings in sequence, reading on
// through lp.Go. Off: each taking is judged alone, from every state the
// model reaches. On, the hook path of viff is read as one, past 4GB.
var AtomicLines = false

type rdInfo struct {
	site  int
	cell  int
	fresh bool
	too   bool
	bits  []z.Lit // in the solver; LitNull where not in the cone
	lits  []z.Lit // the same in the system's own circuit, for reach
}

// exitPos is where a taking ends, on the first way it does.
func (r *region) exitPos() token.Pos {
	for _, e := range r.exits {
		if e.end {
			return e.pos
		}
	}
	return r.began
}

// valueBits is v as width bits, low first: a bool as one.
func valueBits(v any, width int) []bool {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Bool {
		return []bool{rv.Bool()}
	}
	var n uint64
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n = uint64(intOf(rv))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n = rv.Uint()
	}
	out := make([]bool, width)
	for i := range out {
		out[i] = n>>uint(i)&1 == 1
	}
	return out
}

// coneSolver is a solver holding what m is made of, with m asserted, and
// the solver's literal for each variable of sys.S in it.
func (sys *System[S]) coneSolver(m z.Lit) (z.Lit, *gini.Gini, map[z.Var]z.Lit) {
	s := sys.S
	d := logic.NewC()
	to := map[z.Var]z.Lit{s.T.Var(): d.T}
	if !s.T.IsPos() {
		to[s.T.Var()] = d.F
	}
	var build func(m z.Lit) z.Lit
	build = func(m z.Lit) z.Lit {
		v := m.Var()
		r, ok := to[v]
		if !ok {
			if s.Type(m) == logic.SAnd {
				a, b := s.Ins(v.Pos())
				r = d.And(build(a), build(b))
			} else {
				r = d.Lit()
			}
			to[v] = r
		}
		if !m.IsPos() {
			return r.Not()
		}
		return r
	}
	g := build(m)
	sat := gini.New()
	d.ToCnfFrom(sat, g)
	sat.Add(g)
	sat.Add(0)
	return g, sat, to
}
