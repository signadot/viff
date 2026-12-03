// Package onehot is a spike: the same small program, with the model's
// steps beside it, put to reach's IIC with its position in the code held
// three ways (binary, one-hot, one-hot with exactly-one folded into the
// question), and its enumerated fact two ways. It asks whether a state is
// reached, where it is not (a proof) and where it is (a bug put in).
package onehot

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
	"github.com/go-air/reach"
	"github.com/go-air/reach/iic"
)

const (
	stages = 8 // values of the fact Stage
	envs   = 4 // facts the environment flips as it likes
)

type enc struct {
	pc    string // "bin", "hot", "fold"
	stage string // "bin", "hot"
}

// The program: n segments in a loop. Segment i is
//
//	h_i:  branch (free) to a_i or b_i
//	a_i:  wait for E[i%envs], then j_i
//	b_i:  j_i
//	j_i:  h_{i+1}, setting Stage to the next segment's phase where it differs
//
// phase(i) = i*stages/n. The claim: at the check point (a j in the middle),
// Stage is its segment's phase. With bug, the b of the segment before the
// check point's phase begins goes straight to the next h, without setting
// Stage: the claim then fails, a few segments on.
type edge struct {
	from, to int
	cond     z.Lit // beside the code's moving
	set      int   // Stage := set, or -1
}

func build(n int, e enc, bug bool) (*logic.S, z.Lit, int) {
	s := logic.NewS()
	lit := func(b bool) z.Lit {
		if b {
			return s.T
		}
		return s.F
	}
	phase := func(i int) int { return (i % n) * stages / n }
	h := func(i int) int { return 4 * (i % n) }
	a := func(i int) int { return 4*(i%n) + 1 }
	b := func(i int) int { return 4*(i%n) + 2 }
	j := func(i int) int { return 4*(i%n) + 3 }
	nodes := 4 * n

	// Inputs of a turn.
	mv, br := s.Lit(), s.Lit()
	var esel []z.Lit
	for 1<<len(esel) < envs {
		esel = append(esel, s.Lit())
	}
	// The environment's facts.
	E := make([]z.Lit, envs)
	for k := range E {
		E[k] = s.Latch(s.F)
		pick := mv.Not()
		for bit, l := range esel {
			if k>>bit&1 == 0 {
				l = l.Not()
			}
			pick = s.And(pick, l)
		}
		s.SetNext(E[k], s.Choice(pick, E[k].Not(), E[k]))
	}

	// Where the check is, and where the bug: the check in the middle of a
	// phase, the bug at the segment before that phase begins.
	check := n/2 + n/(2*stages)
	first := check
	for first > 0 && phase(first-1) == phase(check) {
		first--
	}
	bugAt := first - 1

	var edges []edge
	for i := 0; i < n; i++ {
		edges = append(edges, edge{h(i), a(i), br, -1}, edge{h(i), b(i), br.Not(), -1})
		edges = append(edges, edge{a(i), j(i), E[i%envs], -1})
		adv := -1
		if phase(i+1) != phase(i) {
			adv = phase(i + 1)
		}
		if bug && i == bugAt {
			edges = append(edges, edge{b(i), h(i + 1), s.T, -1})
		} else {
			edges = append(edges, edge{b(i), j(i), s.T, -1})
		}
		edges = append(edges, edge{j(i), h(i + 1), s.T, adv})
	}

	// Next values are set at the end, so that they can be gated.
	type nx struct{ l, to z.Lit }
	var nexts []nx
	setNext := func(l, to z.Lit) { nexts = append(nexts, nx{l, to}) }

	// The position.
	at := make([]z.Lit, nodes)
	var pcBits []z.Lit
	if e.pc == "bin" {
		for 1<<len(pcBits) < nodes {
			pcBits = append(pcBits, s.Latch(s.F)) // node 0 is h_0
		}
		for v := range at {
			c := s.T
			for bit, l := range pcBits {
				if v>>bit&1 == 0 {
					l = l.Not()
				}
				c = s.And(c, l)
			}
			at[v] = c
		}
	} else {
		for v := range at {
			at[v] = s.Latch(lit(v == 0))
		}
	}
	fire := make([]z.Lit, len(edges))
	leave := make([]z.Lit, nodes)
	into := make([]z.Lit, nodes)
	for v := range leave {
		leave[v], into[v] = s.F, s.F
	}
	any := s.F
	setTo := make([]z.Lit, stages)
	for v := range setTo {
		setTo[v] = s.F
	}
	anySet := s.F
	for k, ed := range edges {
		fire[k] = s.Ands(mv, at[ed.from], ed.cond)
		leave[ed.from] = s.Or(leave[ed.from], fire[k])
		into[ed.to] = s.Or(into[ed.to], fire[k])
		any = s.Or(any, fire[k])
		if ed.set >= 0 {
			setTo[ed.set] = s.Or(setTo[ed.set], fire[k])
			anySet = s.Or(anySet, fire[k])
		}
	}
	if e.pc == "bin" {
		for bit, l := range pcBits {
			to := s.F
			for k, ed := range edges {
				if ed.to>>bit&1 == 1 {
					to = s.Or(to, fire[k])
				}
			}
			setNext(l, s.Choice(any, to, l))
		}
	} else {
		for v := range at {
			setNext(at[v], s.Or(s.And(at[v], leave[v].Not()), into[v]))
		}
	}

	// Stage.
	is := make([]z.Lit, stages)
	if e.stage == "bin" {
		var bits []z.Lit
		for 1<<len(bits) < stages {
			bits = append(bits, s.Latch(s.F))
		}
		for v := range is {
			c := s.T
			for bit, l := range bits {
				if v>>bit&1 == 0 {
					l = l.Not()
				}
				c = s.And(c, l)
			}
			is[v] = c
		}
		for bit, l := range bits {
			to := s.F
			for v := range setTo {
				if v>>bit&1 == 1 {
					to = s.Or(to, setTo[v])
				}
			}
			setNext(l, s.Choice(anySet, to, l))
		}
	} else {
		for v := range is {
			is[v] = s.Latch(lit(v == 0))
			setNext(is[v], s.Choice(anySet, setTo[v], is[v]))
		}
	}

	bad := s.And(at[j(check)], is[phase(check)].Not())

	// gate: a state that is not one-hot goes nowhere, and is not bad. Then
	// every state from which bad is reached is one-hot, and a clause need
	// say nothing of the others to be inductive.
	gate := s.T
	if e.pc == "gate" {
		gate = exactlyOne(s, at)
		if e.stage == "hot" {
			gate = s.And(gate, exactlyOne(s, is))
		}
		bad = s.And(bad, gate)
	}
	for _, x := range nexts {
		s.SetNext(x.l, s.Choice(gate, x.to, x.l))
	}
	if e.pc == "fold" {
		valid := exactlyOne(s, at)
		if e.stage == "hot" {
			valid = s.And(valid, exactlyOne(s, is))
		}
		ok := s.Latch(s.T)
		s.SetNext(ok, s.And(ok, valid))
		bad = s.Ands(bad, ok, valid)
	}
	return s, bad, nodes
}

// exactlyOne: pairwise where that is small, a chain otherwise; the
// conjunction a balanced tree, so that it is not thousands of gates deep.
func exactlyOne(s *logic.S, xs []z.Lit) z.Lit {
	var parts []z.Lit
	some := s.F
	if len(xs) <= 512 {
		for i, x := range xs {
			for _, y := range xs[:i] {
				parts = append(parts, s.And(x, y).Not())
			}
		}
		parts = append(parts, tree(s, xs, s.Or))
		return tree(s, parts, s.And)
	}
	for _, x := range xs {
		parts = append(parts, s.And(some, x).Not())
		some = s.Or(some, x)
	}
	parts = append(parts, some)
	return tree(s, parts, s.And)
}

func tree(s *logic.S, xs []z.Lit, op func(a, b z.Lit) z.Lit) z.Lit {
	if len(xs) == 1 {
		return xs[0]
	}
	return op(tree(s, xs[:len(xs)/2], op), tree(s, xs[len(xs)/2:], op))
}

func TestOneHot(t *testing.T) {
	if testing.Short() && os.Getenv("SIZES") == "" {
		t.Skip("a measurement, not a check: minutes at the default sizes; set SIZES to run it short")
	}
	sizes := []int{25, 100, 400}
	if v := os.Getenv("SIZES"); v != "" {
		sizes = nil
		for _, f := range strings.Split(v, ",") {
			n, _ := strconv.Atoi(f)
			sizes = append(sizes, n)
		}
	}
	budget := 60 * time.Second
	if v := os.Getenv("BUDGET"); v != "" {
		budget, _ = time.ParseDuration(v)
	}
	encs := []enc{{"bin", "bin"}, {"hot", "bin"}, {"gate", "bin"}, {"bin", "hot"}, {"hot", "hot"}, {"gate", "hot"}}
	if os.Getenv("ONLY") != "" {
		encs = []enc{{"bin", "bin"}, {"bin", "hot"}}
	}
	if os.Getenv("FOLD") != "" || os.Getenv("ONLY") != "" {
		encs = append(encs, enc{"gate", "bin"}, enc{"gate", "hot"})
	}
	if os.Getenv("FOLD") != "" {
		encs = append(encs, enc{"fold", "bin"}, enc{"fold", "hot"})
	}
	fmt.Printf("%-6s %-5s %-5s %-5s %7s %7s  %-10s %9s %8s\n", "nodes", "claim", "pc", "stage", "latches", "gates", "answer", "took", "clauses")
	for _, n := range sizes {
		for _, bug := range []bool{false, true} {
			for _, e := range encs {
				s, bad, nodes := build(n, e, bug)
				mc := iic.New(s, bad)
				mc.Options().Duration = budget
				began := time.Now()
				got := mc.Try()
				took := time.Since(began)
				answer, clauses := "undecided", 0
				switch got {
				case -1:
					answer = "proved"
					out := &reach.Output{}
					mc.FillOutput(out)
					for _, r := range out.Results() {
						for _, m := range r.Invariant {
							if m == z.LitNull {
								clauses++
							}
						}
					}
				case 1:
					answer = "reached"
				}
				claim := "safe"
				if bug {
					claim = "bug"
				}
				fmt.Printf("%-6d %-5s %-5s %-5s %7d %7d  %-10s %9s %8d\n", nodes, claim, e.pc, e.stage, len(s.Latches), s.Len(), answer, took.Round(time.Millisecond), clauses)
			}
		}
	}
}
