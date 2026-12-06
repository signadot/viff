package prove

import (
	"fmt"
	"hash/fnv"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/go-air/gini/z"
	"github.com/go-air/reach"
	"github.com/go-air/reach/bmc"
	"github.com/go-air/reach/iic"

	"go.viff.dev/viff/internal/lp"
)

// Verdict is what was found of one claim.
type Verdict[S comparable] struct {
	Claim string
	// Holds: no state the model can reach breaks it. Otherwise Trace is a
	// way to one that does, if Known.
	Holds bool
	Known bool // false: the engine gave up in the time it had
	Trace []Moment[S]
	// Clauses is the size of the inductive invariant that shows it.
	Clauses int
	Took    time.Duration
	// Replayed: the trace was run through the model's own steps in Go and
	// came to the same states.
	Replayed bool
}

// Moment is one step of a trace, and the state it leaves.
type Moment[S comparable] struct {
	Step  string // "" for the start
	State S
	// Mid: a taking of a step by the code is under way: it has read and
	// not yet written. Only in a trace of something happening between.
	Mid bool
	// Code, in a trace of one goroutine beside the model (Thread): what the
	// code did at this moment, where it was the code that moved.
	Code string
}

// Budget is how long the engine is given for one claim.
var Budget = 30 * time.Second

// TogetherBudget is how long the engine is given for everything asked of a
// taking as one question, before each is asked alone.
var TogetherBudget = 10 * time.Second

// Seed seeds the random choices of each search the engine makes (reach's
// iic.Options.Seed). Every question is searched from it afresh: how one is
// searched, and so how long it takes, depends on its circuit and the seed
// alone, not on what was asked before it.
var Seed = iic.DefaultSeed

// TraceBudget is how long the bounded checker has to find the way to what
// IIC has said can be reached: no longer a question of whether, only of how.
var TraceBudget = 5 * time.Minute

// Statements checks every statement of the model.
func (sys *System[S]) Statements() ([]Verdict[S], error) {
	var out []Verdict[S]
	for _, st := range sys.Model.AllStatements() {
		holds, err := sys.holds(st.Name)
		if err != nil {
			return nil, err
		}
		v := sys.reach(st.Name, holds.Not())
		if !v.Holds && v.Known {
			v.Replayed = sys.replay(v.Trace) && !st.Holds(v.Trace[len(v.Trace)-1].State)
		}
		out = append(out, v)
	}
	// One more for each integer fact: no step leaves it outside what its
	// latches say. Where that fails the model as read is not the model:
	// the fact needs more bits (Width), or the model lets it run away.
	for ci, c := range sys.cells {
		if !c.isInt || sys.outOf[ci] == sys.S.F {
			continue
		}
		v := sys.reach(fmt.Sprintf("%s stays within %d bits", c.name, len(c.lits)), sys.outOf[ci])
		if !v.Holds && v.Known {
			v.Replayed = sys.replay(v.Trace)
		}
		out = append(out, v)
	}
	return out, nil
}

// reach asks whether a state where bad holds can be reached.
func (sys *System[S]) reach(claim string, bad z.Lit) Verdict[S] {
	began := time.Now()
	if !sys.possible(bad) {
		// Not so in any state at all, reachable or not: nothing to search.
		return Verdict[S]{Claim: claim, Holds: true, Known: true, Took: time.Since(began)}
	}
	trans, tr := cone(sys.S, append([]z.Lit{bad, sys.watch}, sys.sel...)...)
	v := Verdict[S]{Claim: claim}
	out := &reach.Output{}
	// A way there, if there is a short one, is found by the bounded
	// checker at once, and it is the way that would be shown anyway. Only
	// where there is none within a few steps is the question IIC's: which
	// proves there is none at all, or says there is one further off.
	way := func(depth int, budget time.Duration) bool {
		b := bmc.New(trans.Copy(), tr(bad))
		b.SetMaxDepth(depth)
		if b.Try(budget) <= 0 {
			return false
		}
		bo := &reach.Output{}
		b.FillOutput(bo)
		for _, r := range bo.Results() {
			if r.IsReachable() && r.Trace != nil {
				v.Trace = sys.decode(r.Trace, tr)
			}
		}
		return true
	}
	if way(3, Budget) {
		v.Known = true
	} else {
		mc := iic.New(trans, tr(bad))
		mc.Options().Duration = Budget
		mc.Options().Seed = Seed
		switch mc.Try() {
		case -1:
			v.Holds, v.Known = true, true
			mc.FillOutput(out) // for the invariant
		case 1:
			v.Known = true
			way(256, TraceBudget)
		}
	}
	v.Took = time.Since(began)
	if os.Getenv("LP_TIMES") != "" {
		h := fnv.New64a()
		for i := 0; i < trans.Len(); i++ {
			m := trans.At(i)
			x, y := trans.Ins(m)
			fmt.Fprintf(h, "%d:%d:%d:%d;", m, trans.Type(m), x, y)
		}
		for _, l := range trans.Latches {
			fmt.Fprintf(h, "L%d:%d:%d;", l, trans.Init(l), trans.Next(l))
		}
		fmt.Fprintf(h, "B%d", tr(bad))
		fmt.Fprintf(os.Stderr, "circuit %x ", h.Sum64())
		fmt.Fprintf(os.Stderr, "%6.1fs reach %-40.40s latches %d nodes %d holds %v known %v %v\n", time.Since(t0).Seconds(), claim, len(trans.Latches), trans.Len(), v.Holds, v.Known, v.Took.Round(time.Millisecond))
	}
	if v.Known && !v.Holds && v.Trace == nil {
		// No way there was given: it is bad where it starts, or unknown.
		if val, known := sys.eval(bad, sys.valuation(sys.Model.Init)); val || !known {
			v.Trace = []Moment[S]{{State: sys.Model.Init}}
		}
	}
	for _, r := range out.Results() {
		for _, m := range r.Invariant {
			if m == z.LitNull {
				v.Clauses++
			}
		}
	}
	return v
}

// decode reads a trace of the circuit as steps of the model.
func (sys *System[S]) decode(t *reach.Trace, tr func(z.Lit) z.Lit) []Moment[S] {
	at := func(lits []z.Lit, m z.Lit) int {
		for i, l := range lits {
			if l.Var() == m.Var() {
				return i
			}
		}
		return -1
	}
	val := func(m z.Lit, depth int) bool {
		if m = tr(m); m == z.LitNull {
			return false
		}
		if i := at(t.Latches, m); i >= 0 {
			return t.LatchVal(i, depth) == m.IsPos()
		}
		if i := at(t.Inputs, m); i >= 0 {
			return t.InputVal(i, depth) == m.IsPos()
		}
		return false
	}
	var out []Moment[S]
	for d := 0; d < t.Len(); d++ {
		var s S
		rv := reflect.ValueOf(&s).Elem()
		for i, c := range sys.cells {
			if c.isInt {
				setInt(rv.Field(i), signed(c.lits, func(l z.Lit) bool { return val(l, d) }))
			} else {
				rv.Field(i).SetBool(val(c.lits[0], d))
			}
		}
		m := Moment[S]{State: s}
		if sys.watch != z.LitNull {
			m.Mid = val(sys.watch, d)
		}
		if d > 0 { // the step chosen at the moment before
			k := 0
			for b, l := range sys.sel {
				if val(l, d-1) {
					k |= 1 << uint(b)
				}
			}
			if k < len(sys.steps) {
				m.Step = sys.steps[k].name
			} else if k == len(sys.steps) && sys.code != nil {
				m.Code = sys.code(func(l z.Lit) bool { return val(l, d-1) }, func(l z.Lit) bool { return val(l, d) })
			} else {
				m.Step = "(nothing)"
			}
		}
		out = append(out, m)
	}
	// Moments at which nothing changed say nothing.
	kept := out[:0]
	for i, m := range out {
		if i == 0 || m.State != out[i-1].State || m.Mid != out[i-1].Mid || m.Code != "" {
			kept = append(kept, m)
		}
	}
	return kept
}

// replay runs a trace through the model's own steps, in Go, and reports
// whether each step can be taken where the trace takes it and leaves the
// state the trace says.
func (sys *System[S]) replay(tr []Moment[S]) bool {
	if len(tr) == 0 || tr[0].State != sys.Model.Init {
		return false
	}
	steps := map[string]*lp.Step[S]{}
	for _, st := range sys.Model.AllSteps() {
		steps[st.Name] = st
	}
	s := sys.Model.Init
	for i, m := range tr[1:] {
		if m.State == tr[i].State {
			continue // the code read, and nothing else happened
		}
		st := steps[m.Step]
		if st == nil || !st.Do(&s) || s != m.State {
			return false
		}
	}
	return true
}

// Diverge says where a trace parts from the model run in Go: for finding a
// mistake in the translation.
func (sys *System[S]) Diverge(tr []Moment[S]) string {
	if len(tr) == 0 {
		return "no trace"
	}
	if tr[0].State != sys.Model.Init {
		return fmt.Sprintf("starts at %+v, not at %+v", tr[0].State, sys.Model.Init)
	}
	steps := map[string]*lp.Step[S]{}
	for _, st := range sys.Model.AllSteps() {
		steps[st.Name] = st
	}
	s := sys.Model.Init
	for i, m := range tr[1:] {
		st := steps[m.Step]
		if st == nil {
			return fmt.Sprintf("%d: no step %q", i+1, m.Step)
		}
		before := s
		if !st.Do(&s) {
			return fmt.Sprintf("%d: %s cannot be taken in %+v", i+1, m.Step, before)
		}
		if s != m.State {
			return fmt.Sprintf("%d: %s from %+v: Go gives %+v, the circuit %+v", i+1, m.Step, before, s, m.State)
		}
	}
	return ""
}

// Story is a trace as a person reads it: each step, and what it changed.
func (sys *System[S]) Story(tr []Moment[S]) string {
	var b strings.Builder
	n := 0
	for i, m := range tr {
		if i == 0 {
			continue
		}
		if m.Mid && !tr[i-1].Mid {
			fmt.Fprintf(&b, "       -- the code reads here --\n")
		}
		if m.Code != "" {
			fmt.Fprintf(&b, "       -- %s --\n", m.Code)
			if m.State != tr[i-1].State {
				fmt.Fprintf(&b, "          %s\n", lp.Delta(sys.Model, tr[i-1].State, m.State))
			}
			continue
		}
		if m.State == tr[i-1].State {
			continue
		}
		n++
		fmt.Fprintf(&b, "    %d. %-18s %s\n", n, m.Step, lp.Delta(sys.Model, tr[i-1].State, m.State))
	}
	if len(tr) > 0 && tr[len(tr)-1].Mid {
		fmt.Fprintf(&b, "       -- the code writes here --\n")
	}
	return b.String()
}

var t0 = time.Now()
