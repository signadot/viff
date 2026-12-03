// Command gen writes Go functions for sym's tests: random ones, in what
// sym reads, over four kinds of integer. Each is evaluated into a circuit
// and the circuit compared with the function run.
//
//	go run ./sym/symtest/gen -seed 1 -n 40 > sym/symtest/gen.go
package main

import (
	"flag"
	"fmt"
	"math/rand"
	"os"
	"strings"
)

type kind struct {
	name   string // the Go type
	consts []string
	signed bool
}

var kinds = []kind{
	{"int", []string{"0", "1", "2", "3", "5", "7", "8", "100", "127", "128", "200", "-1", "-2", "-8", "-128", "-129"}, true},
	{"int8", []string{"0", "1", "2", "3", "5", "7", "100", "127", "-1", "-2", "-8", "-128"}, true},
	{"uint8", []string{"0", "1", "2", "3", "5", "7", "8", "100", "127", "128", "200", "255"}, false},
	{"uint", []string{"0", "1", "2", "3", "5", "7", "8", "100", "127", "128", "200", "300"}, false},
}

type gen struct {
	r     *rand.Rand
	k     kind
	b     strings.Builder
	bools []string
	ints  []string
	loops bool
	depth int
	n     int
}

func (g *gen) pick(ss []string) string { return ss[g.r.Intn(len(ss))] }

// intExpr answers an expression of the kind's type, and whether it is a
// constant (two constants are never combined: Go would fold them, and
// refuse one that overflows).
func (g *gen) intExpr(d int) (string, bool) {
	if d <= 0 {
		switch g.r.Intn(6) {
		case 0:
			return g.k.name + "(" + g.pick(g.k.consts) + ")", true
		case 1:
			return "s.N", false
		case 2:
			return "ps.In.M", false
		default:
			return g.pick(g.ints), false
		}
	}
	switch g.r.Intn(12) {
	case 0, 1, 2:
		x, cx := g.intExpr(d - 1)
		y, cy := g.intExpr(d - 1)
		if cx && cy {
			y = g.pick(g.ints)
		}
		return "(" + x + " + " + y + ")", false
	case 3, 4:
		x, cx := g.intExpr(d - 1)
		y, cy := g.intExpr(d - 1)
		if cx && cy {
			x = g.pick(g.ints)
		}
		return "(" + x + " - " + y + ")", false
	case 5:
		x, c := g.intExpr(d - 1)
		if c {
			x = g.pick(g.ints)
		}
		return "(-" + x + ")", false
	case 6:
		x, cx := g.intExpr(d - 1)
		y, cy := g.intExpr(d - 1)
		if cx && cy { // Go folds the least of two constants too
			y = g.pick(g.ints)
		}
		return g.pick([]string{"min", "max"}) + "(" + x + ", " + y + ")", false
	case 7:
		x, c := g.intExpr(d - 1)
		if c {
			x = g.pick(g.ints)
		}
		return g.k.name + "(" + g.pick([]string{"int8", "uint8", "int", "uint", "int16", "uint16"}) + "(" + x + "))", false
	case 8:
		x, _ := g.intExpr(d - 1)
		return "clamp_" + g.k.name + "(" + x + ")", false
	case 9:
		x, _ := g.intExpr(d - 1)
		y, _ := g.intExpr(d - 1)
		return "pick_" + g.k.name + "(" + g.boolExpr(d-1) + ", " + x + ", " + y + ")", false
	case 10:
		return "s.sum()", false
	}
	return g.intExpr(0)
}

func (g *gen) boolExpr(d int) string {
	if d <= 0 {
		switch g.r.Intn(5) {
		case 0:
			return "s.B"
		case 1:
			return "ps.In.D"
		default:
			return g.pick(g.bools)
		}
	}
	switch g.r.Intn(10) {
	case 0:
		return "!" + g.boolExpr(d-1)
	case 1:
		return g.two(d, "&&")
	case 2:
		return g.two(d, "||")
	case 3:
		return g.two(d, "==")
	case 4, 5, 6, 7:
		x, cx := g.intExpr(d - 1)
		y, cy := g.intExpr(d - 1)
		if cx && cy {
			x = g.pick(g.ints)
		}
		return "(" + x + " " + g.pick([]string{"<", "<=", "==", "!=", ">", ">="}) + " " + y + ")"
	}
	return g.boolExpr(0)
}

// two is two bools joined by op. go vet, which go test runs, takes "p && p"
// for a mistake wherever it is in a chain, so the second goes through id.
func (g *gen) two(d int, op string) string {
	x, y := g.boolExpr(d-1), g.boolExpr(d-1)
	if op != "==" {
		// through a call, which vet does not look into; the evaluator does
		y = "id(" + y + ")"
	}
	return "(" + x + " " + op + " " + y + ")"
}

func (g *gen) line(ind int, f string, a ...interface{}) {
	g.b.WriteString(strings.Repeat("\t", ind))
	fmt.Fprintf(&g.b, f, a...)
	g.b.WriteString("\n")
}

func (g *gen) stmts(ind, n int) {
	for i := 0; i < n; i++ {
		g.stmt(ind)
	}
}

func (g *gen) stmt(ind int) {
	e := func() string { x, _ := g.intExpr(2); return x }
	c := 9
	if g.loops {
		c = 12
	}
	if g.depth >= 3 {
		c = 5
	}
	switch g.r.Intn(c) {
	case 0:
		g.line(ind, "%s = %s", g.pick(g.ints), e())
	case 1:
		g.line(ind, "%s = %s", g.pick(g.bools), g.boolExpr(2))
	case 2:
		g.line(ind, "%s = %s", g.pick([]string{"s.N", "ps.In.M", "ps.N"}), e())
	case 3:
		g.line(ind, "%s = %s", g.pick([]string{"s.B", "ps.In.D"}), g.boolExpr(2))
	case 4:
		g.line(ind, "t = s")
		g.line(ind, "%s = t.N", g.pick(g.ints))
	case 5, 6:
		g.depth++
		g.line(ind, "if %s {", g.boolExpr(2))
		g.stmts(ind+1, 1+g.r.Intn(3))
		if g.r.Intn(2) == 0 {
			g.line(ind, "} else {")
			g.stmts(ind+1, 1+g.r.Intn(3))
		}
		g.line(ind, "}")
		g.depth--
	case 7:
		g.depth++
		g.line(ind, "if %s {", g.boolExpr(2))
		g.stmts(ind+1, g.r.Intn(2))
		g.line(ind+1, "return %s, %s", g.boolExpr(1), e())
		g.line(ind, "}")
		g.depth--
	case 8:
		if g.r.Intn(2) == 0 {
			g.line(ind, "s = t")
			break
		}
		// A call that writes what it is called on is a statement of its
		// own. Go does not say in what order "s.B == ps.bump(c)" reads
		// s.B and makes the call: the compiler calls first and go/ssa, which
		// sym reads, loads first. Both are Go.
		g.line(ind, "%s = ps.bump(%s)", g.pick(g.bools), g.boolExpr(2))
	case 9, 10:
		g.depth++
		g.n++
		k := fmt.Sprintf("k%d", g.n)
		g.line(ind, "for %s := 0; %s < %d; %s++ {", k, k, 1+g.r.Intn(3), k)
		g.stmts(ind+1, 1+g.r.Intn(2))
		g.line(ind, "}")
		g.depth--
	case 11:
		v := g.pick(g.ints)
		g.line(ind, "for %s < %s(4) {", v, g.k.name)
		g.line(ind+1, "%s++", v)
		if g.r.Intn(2) == 0 {
			g.line(ind+1, "%s = !%s", g.pick(g.bools), g.pick(g.bools))
		}
		g.line(ind, "}")
	}
}

func (g *gen) fn(name string) {
	T := g.k.name
	g.line(0, "func %s(a, b bool, x, y %s) (bool, %s) {", name, T, T)
	g.line(1, "var s, t S_%s", T)
	g.line(1, "ps := &s")
	g.line(1, "p0, p1, i0, i1 := a, b, x, y")
	g.bools, g.ints = []string{"p0", "p1", "a", "b"}, []string{"i0", "i1", "x", "y"}
	g.stmts(1, 3+g.r.Intn(5))
	re, _ := g.intExpr(2)
	g.line(1, "_, _, _, _, _, _ = p0, p1, i0, i1, t, ps")
	g.line(1, "return %s, %s", g.boolExpr(2), re)
	g.line(0, "}")
	g.line(0, "")
}

func main() {
	seed := flag.Int64("seed", 1, "seed")
	n := flag.Int("n", 30, "functions of each kind, and as many again with loops")
	flag.Parse()
	g := &gen{r: rand.New(rand.NewSource(*seed))}
	g.line(0, "// Code generated by gen -seed %d -n %d. DO NOT EDIT.", *seed, *n)
	g.line(0, "")
	g.line(0, "package symtest")
	g.line(0, "")
	var table []string
	for _, k := range kinds {
		g.k = k
		T := k.name
		g.line(0, "type S_%s struct {", T)
		g.line(1, "B  bool")
		g.line(1, "N  %s", T)
		g.line(1, "In struct {")
		g.line(2, "D bool")
		g.line(2, "M %s", T)
		g.line(1, "}")
		g.line(0, "}")
		g.line(0, "")
		g.line(0, "func (s *S_%s) bump(c bool) bool {", T)
		g.line(1, "w := s.B || c")
		g.line(1, "s.N++")
		g.line(1, "s.In.D = !s.In.D")
		g.line(1, "return w")
		g.line(0, "}")
		g.line(0, "")
		g.line(0, "func (s S_%s) sum() %s { return s.N + s.In.M }", T, T)
		g.line(0, "")
		g.line(0, "func clamp_%s(v %s) %s {", T, T, T)
		g.line(1, "if v > 5 {")
		g.line(2, "return 5")
		g.line(1, "}")
		g.line(1, "if v < 1 {")
		g.line(2, "return 1")
		g.line(1, "}")
		g.line(1, "return v")
		g.line(0, "}")
		g.line(0, "")
		g.line(0, "func pick_%s(c bool, u, v %s) %s {", T, T, T)
		g.line(1, "if c {")
		g.line(2, "return u")
		g.line(1, "}")
		g.line(1, "return v")
		g.line(0, "}")
		g.line(0, "")
		for _, loops := range []bool{false, true} {
			g.loops = loops
			for i := 0; i < *n; i++ {
				name := fmt.Sprintf("G_%s_%d", T, i)
				if loops {
					name = fmt.Sprintf("L_%s_%d", T, i)
				}
				g.fn(name)
				table = append(table, fmt.Sprintf("\t{%q, %q, %t, wrap_%s(%s)},", name, T, loops, T, name))
			}
		}
	}
	g.line(0, "// Gen is every generated function.")
	g.line(0, "var Gen = []Entry{")
	for _, l := range table {
		g.line(0, "%s", l)
	}
	g.line(0, "}")
	os.Stdout.WriteString(g.b.String())
}
