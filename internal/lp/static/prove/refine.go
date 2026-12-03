package prove

import (
	"go/token"
	"time"

	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/pkglp"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// follow is Eval.Follow for a coarse reading: into what can come to a
// marker, and into what a question has turned on.
func (sys *System[S]) follow(at ssa.Instruction, callee *ssa.Function) bool {
	if sys.Followed[sys.pos(at.Pos())] {
		return true
	}
	if sys.own != nil && !sys.own.follows(callee) {
		return false
	}
	return sys.canMark(callee) || sys.touch[callee]
}

// canMark reports whether fn, or anything it calls or makes that is at
// hand, calls one of lp's markers.
//
// It is worked out once, for every function, to a fixed point. (It was
// asked function by function and kept as it went, a function being looked
// into counting as "no" for whatever asked about it meanwhile: where two
// functions call each other, which of them was kept as "no" turned on
// which was asked first.)
func (sys *System[S]) canMark(fn *ssa.Function) bool {
	if sys.reaches == nil {
		sys.reaches = map[*ssa.Function]bool{}
		uses := map[*ssa.Function][]*ssa.Function{} // by a function: those that call or make it
		var work []*ssa.Function
		seen := map[*ssa.Function]bool{}
		var visit func(f *ssa.Function)
		visit = func(f *ssa.Function) {
			if f == nil || seen[f] {
				return
			}
			seen[f] = true
			for _, bl := range f.Blocks {
				for _, in := range bl.Instrs {
					if mc, ok := in.(*ssa.MakeClosure); ok {
						if g, ok := mc.Fn.(*ssa.Function); ok {
							uses[g] = append(uses[g], f)
							visit(g)
						}
					}
					c, ok := in.(ssa.CallInstruction)
					if !ok {
						continue
					}
					if _, ok := pkglp.Callee(c.Common()); ok {
						if !sys.reaches[f] {
							sys.reaches[f] = true
							work = append(work, f)
						}
						continue
					}
					if callee := c.Common().StaticCallee(); callee != nil && len(callee.Blocks) > 0 && !pkglp.In(callee) {
						uses[callee] = append(uses[callee], f)
						visit(callee)
					}
				}
			}
		}
		for f := range sys.Prog.All {
			visit(f)
		}
		for len(work) > 0 {
			f := work[len(work)-1]
			work = work[:len(work)-1]
			for _, u := range uses[f] {
				if !sys.reaches[u] {
					sys.reaches[u] = true
					work = append(work, u)
				}
			}
		}
	}
	return sys.reaches[fn]
}

// turnsOn is the evaluation's inputs m depends on, by their place in
// Eval.Inputs.
func (sys *System[S]) turnsOn(m z.Lit) []int {
	at := map[z.Var]int{}
	for i, in := range sys.Ev.Inputs {
		at[in.L.Var()] = i
	}
	seen := map[z.Var]bool{}
	var out []int
	var walk func(m z.Lit)
	walk = func(m z.Lit) {
		v := m.Var()
		if seen[v] {
			return
		}
		seen[v] = true
		if i, ok := at[v]; ok {
			out = append(out, i)
			return
		}
		if sys.S.Type(m) == logic.SAnd {
			a, b := sys.S.Ins(v.Pos())
			walk(a)
			walk(b)
		}
	}
	walk(m)
	return out
}

// wants is the calls not yet gone into that the findings turned on: by
// what such a call answered, or by a load from something it was handed.
func (sys *System[S]) wants(fs []Finding[S]) []token.Position {
	seen := map[token.Position]bool{}
	var out []token.Position
	for _, f := range fs {
		for _, p := range f.asks {
			if !seen[p] && !sys.Followed[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// Round is one reading in a refinement: how many calls were gone into
// beyond those that lead to markers, and what came of it.
type Round struct {
	Followed int
	Takings  int
	Findings int
	Wanted   int // calls the findings turned on, gone into in the next round
	Out      int // functions findings were made in alone, read from their callers in the next
	Back     int // functions put back as ways in: read from their callers, a taking was no longer come to
	Took     time.Duration
	// Between is the findings of the check with other steps between a
	// taking's reads and its writes, made once, on the last round's reading;
	// BetweenTook what it took.
	Between     int
	BetweenTook time.Duration
}

// Refine reads the code coarsely and asks; then goes into the calls the
// findings turned on, and reads again; until no finding turns on a call
// not gone into and none was made in a function read apart from what calls
// it, or max rounds. What is left is findings that are so with
// everything they turn on followed, or that turn on what cannot be: a map,
// an interface, a call with no body. Those are for an invariant.
//
// The last round's reading is then checked with other steps between each
// taking's reads and its writes (Between), from the same ways in, and what
// that finds is added to the findings. Between's findings do not steer the
// refinement.
//
// set is applied to each System before it is read: From, Marked and such.
func Refine[S comparable](prog *load.Program, m lp.Model[S], voc *vocab.Vocabulary, set func(*System[S]), max int) (*System[S], []Finding[S], []Round, error) {
	sys, fs, rounds, err := refine(prog, m, voc, set, max)
	if err != nil || len(rounds) == 0 {
		return sys, fs, rounds, err
	}
	began := time.Now()
	bs, _, err := sys.Between(voc)
	if err != nil {
		return sys, fs, rounds, err
	}
	last := &rounds[len(rounds)-1]
	last.Between, last.BetweenTook = len(bs), time.Since(began)
	return sys, append(fs, bs...), rounds, nil
}

func refine[S comparable](prog *load.Program, m lp.Model[S], voc *vocab.Vocabulary, set func(*System[S]), max int) (*System[S], []Finding[S], []Round, error) {
	followed := map[token.Position]bool{}
	outward := map[*ssa.Function]bool{}
	pinned := map[*ssa.Function]bool{} // read alone, whatever is found there
	var last []*ssa.Function           // made outward for this round
	takings := map[token.Pos]bool{}
	var rounds []Round
	for {
		began := time.Now()
		sys, err := Compile(prog, m)
		if err != nil {
			return nil, nil, rounds, err
		}
		if set != nil {
			set(sys)
		}
		sys.Coarse, sys.Followed, sys.Outward = true, followed, outward
		fs, n, err := sys.Code(voc)
		if err != nil {
			return sys, nil, rounds, err
		}
		// Reading a function from its callers must not lose what was read
		// of it alone: a caller may not come to it (it is started with go,
		// or handed on as a value, or the caller could not be read). Where
		// a taking is no longer come to, the functions just read outward
		// are ways in again, for good, and the round is read again.
		lost := false
		for p := range takings {
			if !sys.Takings[p] {
				lost = true
			}
		}
		if lost {
			for _, fn := range last {
				delete(outward, fn)
				pinned[fn] = true
			}
			rounds = append(rounds, Round{Followed: len(followed), Takings: n, Findings: len(fs), Back: len(last), Took: time.Since(began)})
			last = nil
			if len(rounds) >= max {
				return sys, fs, rounds, nil
			}
			continue
		}
		for p := range sys.Takings {
			takings[p] = true
		}
		want := sys.wants(fs)
		var out []*ssa.Function
		for _, f := range fs {
			if f.root != nil && len(sys.callers[f.root]) > 0 && !outward[f.root] && !pinned[f.root] {
				outward[f.root] = true
				out = append(out, f.root)
			}
		}
		rounds = append(rounds, Round{Followed: len(followed), Takings: n, Findings: len(fs), Wanted: len(want), Out: len(out), Took: time.Since(began)})
		if (len(want) == 0 && len(out) == 0) || len(rounds) >= max {
			return sys, fs, rounds, nil
		}
		last = out
		for _, p := range want {
			followed[p] = true
		}
	}
}
