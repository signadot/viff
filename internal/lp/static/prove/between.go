package prove

import (
	"fmt"
	"go/types"
	"os"
	"sort"
	"strings"

	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/sym"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// Exclusion is a step that cannot be taken while another is between its
// reading and its writing, and why: the mutexes both hold throughout.
type Exclusion struct {
	While, Not string
	By         []string
	// From is the fact from whose reading on it is so; "" for the whole of
	// the taking.
	From string
}

// Between checks each taking of a step for what the model allows between
// the code's reading of the facts and its writing of them.
//
// A model's step is one thing. The code of one reads, and later writes,
// and other code runs in between. Here each read the code makes has a
// moment of its own, in the order the code comes to them, and the writing
// a later one; between any two, any step of the model may be taken, as
// often as it can be, except one whose code writes under a mutex this code
// holds from that read to its end. If the code can then take the step
// where the model's cannot be taken, or leave a fact other than as the
// model's step does, that is found, with the steps that came between. If
// not, the code's step is as good as one thing.
func (sys *System[S]) Between(voc *vocab.Vocabulary) ([]Finding[S], []Exclusion, error) {
	stepNamed := map[string]*stepC{}
	for _, st := range sys.steps {
		stepNamed[st.name] = st
	}
	var fns []*ssa.Function
	for _, fn := range sys.Prog.Code {
		if sys.From == nil && sys.ways != nil {
			break // read from where Code read from (Refine)
		}
		if sys.From != nil {
			for _, n := range sys.From {
				if fn.Name() == n && fn.Parent() == nil {
					fns = append(fns, fn)
				}
			}
			continue
		}
		if fn.Parent() == nil && begins(fn, voc, stepNamed) {
			fns = append(fns, fn)
		}
	}
	if sys.From == nil && sys.ways != nil {
		fns = append(fns, sys.ways...)
	}
	sort.Slice(fns, func(i, j int) bool { return fns[i].Pos() < fns[j].Pos() })
	of := map[string][]*region{}
	var all []*region
	for _, fn := range fns {
		rs, _, err := sys.read(fn, voc, stepNamed)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rs {
			if r.fn == fn {
				of[r.step] = append(of[r.step], r)
				all = append(all, r)
			}
		}
	}
	if os.Getenv("LP_DEBUG") != "" {
		for _, r := range all {
			fmt.Printf("%s:", r.step)
			for _, st := range r.sites {
				fmt.Printf(" [read=%d write=%v cell=%d locks=%d]", st.read, st.write, st.cell, len(st.locks))
			}
			fmt.Println()
		}
	}
	procOf := map[string]*lp.Process{}
	for _, st := range append(append([]*lp.Step[S]{}, sys.Model.Steps...), sys.Model.Assumes...) {
		procOf[st.Name] = st.Proc()
	}
	var out []Finding[S]
	var excl []Exclusion
	C := sys.S
	for _, r := range all {
		x := stepNamed[r.step]
		// Its reads, in the order the code comes to them.
		var reads []int // positions in r.sites
		for i, st := range r.sites {
			if st.read >= 0 {
				reads = append(reads, i)
			}
		}
		// Its own process dying ends it: there is no writing after that.
		dies := C.F
		for _, p := range sys.Model.Processes() {
			if procOf[r.step] != nil && procOf[r.step].Within(p) {
				if i := sys.index("Crash(" + p.Name + ")"); i >= 0 {
					dies = C.Or(dies, C.And(sys.chosen(i), sys.steps[i].en))
				}
			}
		}
		// Each read has a moment of its own, in order: done[j] says read j
		// has been made, and at[j] holds what it saw. With no read at all,
		// one moment stands for the code's having started.
		n := len(reads)
		if n == 0 {
			n = 1
		}
		done, take, at := make([]z.Lit, n), make([]z.Lit, n), make([]sym.Value, n)
		for j := 0; j < n; j++ {
			done[j] = sys.latch(false)
			may := x.up
			if j > 0 {
				may = done[j-1]
			}
			take[j] = C.Ands(C.Lit(), done[j].Not(), may)
			sys.setNext(done[j], C.And(C.Or(done[j], take[j]), dies.Not()))
			if j >= len(reads) {
				continue
			}
			keep := func(cur z.Lit) z.Lit {
				l := sys.latch(false)
				sys.setNext(l, C.Choice(take[j], cur, l))
				return l
			}
			switch cur := sys.cur(r.sites[reads[j]].cell).(type) {
			case sym.Bool:
				at[j] = sym.Bool{L: keep(cur.L)}
			case sym.Int:
				v := sym.Int{Bits: make([]z.Lit, len(cur.Bits)), Lo: C.F, Hi: C.F}
				for k := range v.Bits {
					v.Bits[k] = keep(cur.Bits[k])
				}
				at[j] = v
			}
		}
		// What cannot come in, and from which read on: a step every taking
		// of which writes under a mutex this one holds from that read to its
		// end.
		ok := sys.latch(true)
		barred := C.F
		for _, e := range sys.steps {
			rs := of[e.name]
			if len(rs) == 0 {
				continue // nobody's code here: the world's, or another's
			}
			from, by := -1, []string(nil)
			for j := 0; j < n && from < 0; j++ {
				pos := 0
				if j < len(reads) {
					pos = reads[j]
				}
				mine := r.heldFrom(pos)
				every, names := true, []string(nil)
				for _, o := range rs {
					shared := false
					for m := range o.writeLocks() {
						if mine[m] {
							shared = true
							names = append(names, m.Name())
						}
					}
					every = every && shared
				}
				if every {
					from, by = j, uniq(names)
				}
			}
			if from < 0 {
				continue
			}
			barred = C.Or(barred, C.Ands(sys.chosen(sys.index(e.name)), e.en, C.Or(done[from], take[from])))
			x := Exclusion{While: r.step, Not: e.name, By: by}
			if from > 0 && from < len(reads) {
				x.From = sys.cells[r.sites[reads[from]].cell].name
			}
			excl = append(excl, x)
		}
		sys.setNext(ok, C.And(ok, barred.Not()))

		// The code again, each read answering what it saw at its moment.
		byRead := map[int]int{}
		for j, pos := range reads {
			byRead[r.sites[pos].read] = j
		}
		sys.onSaw = func(k, cell int) sym.Value {
			if j, ok := byRead[k]; ok && at[j] != nil {
				return at[j]
			}
			return sys.cur(cell) // a read of some other taking: as things stand
		}
		scratch := sys.Ev.NewObj(sys.named, func(o *sym.Obj, i int, f *types.Var) sym.Value { return sys.cur(i) })
		sys.stated, sys.collect = nil, true
		rs, _, err := sys.readAs(r.fn, voc, stepNamed, scratch)
		said := sys.stated
		sys.onSaw, sys.collect, sys.stated = nil, false, nil
		if err != nil {
			return nil, nil, err
		}
		var again *region
		for _, o := range rs {
			if o.began == r.began {
				again = o
			}
		}
		if again == nil {
			continue
		}
		// What the code says is so, inside this taking: it is to be so with
		// each read at its own moment, and whatever is not barred happening
		// between them. Once the last read it rests on is made, what it
		// saw stands, so that is the moment it is judged at.
		for _, in := range said {
			if in.began != r.began {
				continue
			}
			j, has := byRead[in.last]
			if !has {
				continue // it rests on no read of this taking
			}
			at, known := sys.invariantAt(sys.pos(in.pos))
			if known && sys.Invariants[at].Standing == Refuted {
				continue // already a finding, with nothing between
			}
			in.step, in.cond = "", C.Ands(done[j], ok, x.up, in.cond)
			sys.watch = done[0]
			iv, v := sys.judge(in)
			sys.watch = z.LitNull
			if iv.Standing != Refuted {
				continue
			}
			if known {
				sys.Invariants[at].Standing = Refuted
			}
			out = append(out, Finding[S]{Kind: Unkept, Step: r.step, Pos: iv.Pos, Began: sys.pos(r.began), Trace: v.Trace, Replayed: sys.replay(v.Trace)})
		}
		when := C.Ands(done[n-1], ok, x.up)
		ask := func(bad z.Lit, cell int, code, want sym.Value, e exit) bool {
			sys.watch = done[0]
			v := sys.reach("", bad)
			sys.watch = z.LitNull
			if !v.Known || v.Holds {
				return false
			}
			f := Finding[S]{Kind: Between, Step: r.step, Pos: sys.pos(e.pos), Began: sys.pos(r.began), Trace: v.Trace, Replayed: sys.replay(v.Trace)}
			if cell >= 0 {
				f.Fact = sys.cells[cell].name
				f.Code, f.Want = sys.show(cell, code, v), sys.show(cell, want, v)
			}
			out = append(out, f)
			return true
		}
		for _, e := range again.exits {
			if !e.end {
				continue
			}
			if ask(C.Ands(when, e.cond, x.en.Not()), -1, nil, nil, e) {
				continue
			}
			for i := range sys.cells {
				if !sys.compared(i) {
					continue
				}
				// What the code leaves: what it wrote, and otherwise
				// whatever is there by the time it writes.
				left := sys.Ev.Mux(e.wrote[i], e.facts[i], sys.cur(i))
				if eq, isEq := sys.eq(left, x.next[i]); isEq {
					if ask(C.Ands(when, e.cond, x.en, eq.Not()), i, left, x.next[i], e) {
						break
					}
				}
			}
		}
	}
	return out, excl, nil
}

func (sys *System[S]) index(step string) int {
	for i, st := range sys.steps {
		if st.name == step {
			return i
		}
	}
	return -1
}

func uniq(ss []string) []string {
	sort.Strings(ss)
	out := ss[:0]
	for i, s := range ss {
		if i == 0 || s != ss[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// String is an exclusion as a line of a verdict.
func (x Exclusion) String() string {
	if x.From != "" {
		return fmt.Sprintf("%s cannot come between %s's reading of %s and its writing: both hold %s", x.Not, x.While, x.From, strings.Join(x.By, ", "))
	}
	return fmt.Sprintf("%s cannot come between %s's reading and writing: both hold %s", x.Not, x.While, strings.Join(x.By, ", "))
}
