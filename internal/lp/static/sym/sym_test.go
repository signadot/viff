package sym_test

import (
	"fmt"
	"go/types"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/go-air/gini"
	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/sym"
	"go.viff.dev/viff/internal/lp/static/sym/symtest"
)

// The test of the evaluator is Go: a function is evaluated into a circuit,
// and the circuit is set beside the function run, on every input of a
// small domain, at several widths of integer.
//
// What is checked, for each input and width:
//
//   - sound: the circuit admits what Go answers. Some values of the
//     circuit's inputs (what it could not see into) give exactly Go's
//     answer, as the width says it.
//   - exact: where the evaluation made no input, the circuit says Go's
//     answer and nothing else.
//   - refines: an answer the circuit pins down at one width, exactly and
//     not as a bucket, it pins down at every greater width.

var widths = []int{4, 8, 10, 16}

// domain is the integers a function of a kind is tried on: its edges, the
// edges of the widths tried, and a few between.
var domain = map[string][]int64{
	"int":   {-300, -129, -128, -9, -8, -1, 0, 1, 7, 8, 127, 128, 300},
	"int8":  {-128, -127, -9, -8, -1, 0, 1, 7, 8, 126, 127},
	"uint8": {0, 1, 2, 7, 8, 9, 127, 128, 254, 255},
	"uint":  {0, 1, 2, 7, 8, 9, 127, 128, 255, 300},
}

var prog *load.Program

func program(t testing.TB) *load.Program {
	if prog == nil {
		p, err := load.Load("..", "", "./sym/symtest/")
		if err != nil {
			t.Fatal(err)
		}
		prog = p
	}
	return prog
}

func findFunc(prog *load.Program, name string) *ssa.Function {
	for _, p := range prog.SSA.AllPackages() {
		if p.Pkg.Name() == "symtest" {
			return p.Func(name)
		}
	}
	return nil
}

// rawInt is an integer of w bits whose every bit and both buckets are
// circuit inputs, to be set to what a concrete integer is.
//
// exact is that every integer it will be set to is one w bits say: then
// the buckets are not inputs but false.
func rawInt(c *logic.C, w int, exact bool) sym.Int {
	v := sym.Int{Bits: make([]z.Lit, w), Lo: c.F, Hi: c.F}
	if !exact {
		v.Lo, v.Hi = c.Lit(), c.Lit()
	}
	for i := range v.Bits {
		v.Bits[i] = c.Lit()
	}
	return v
}

// abstract is n as w bits say it: its bits, and whether it is below or
// above them. over is that n stands for something past an int64.
func abstract(n int64, over bool, w int) (bits []bool, lo, hi bool) {
	min, max := -(int64(1) << uint(w-1)), int64(1)<<uint(w-1)-1
	bits = make([]bool, w)
	switch {
	case over || n > max:
		return bits, false, true
	case n < min:
		return bits, true, false
	}
	for i := range bits {
		bits[i] = uint64(n)>>uint(i)&1 == 1
	}
	return bits, false, false
}

type assume struct {
	l z.Lit
	v bool
}

func setInt(dst []assume, v sym.Int, n int64, over bool) []assume {
	bits, lo, hi := abstract(n, over, len(v.Bits))
	dst = append(dst, assume{v.Lo, lo}, assume{v.Hi, hi})
	if lo || hi {
		return dst
	}
	for i, b := range bits {
		dst = append(dst, assume{v.Bits[i], b})
	}
	return dst
}

// built is a function evaluated at one width, with what is needed to ask
// about it.
type built struct {
	c           *logic.C
	sat         *gini.Gini
	a, b        z.Lit
	x, y        sym.Int
	wantB       z.Lit   // what the bool answered is to be compared with
	wantI       sym.Int // and the integer
	same        z.Lit   // the answers are those
	inputs      int     // what the evaluation could not see into
	other       int     // of those, the ones not for want of width
	unfollowed  int
	ev          *sym.Eval
	firstInput  string
	firstUnfoll string
}

func build(t testing.TB, fn *ssa.Function, kind string, w int, tune func(*sym.Eval)) (*built, error) {
	exact := true
	for _, n := range domain[kind] {
		if _, lo, hi := abstract(n, false, w); lo || hi {
			exact = false
		}
	}
	c := logic.NewC()
	ev := sym.New(c)
	ev.Width = w
	if tune != nil {
		tune(ev)
	}
	bt := &built{c: c, ev: ev, a: c.Lit(), b: c.Lit(), x: rawInt(c, w, exact), y: rawInt(c, w, exact)}
	_, ret, err := ev.Run(fn, []sym.Value{sym.Bool{L: bt.a}, sym.Bool{L: bt.b}, bt.x, bt.y}, ev.Start())
	if err != nil {
		return nil, err
	}
	bt.inputs, bt.unfollowed = len(ev.Inputs), len(ev.Calls)
	for _, in := range ev.Inputs {
		if !in.Width {
			if bt.other == 0 {
				bt.firstInput = in.What
			}
			bt.other++
		}
	}
	if bt.unfollowed > 0 {
		bt.firstUnfoll = ev.Calls[0].Why
	}
	tup, ok := ret.(sym.Tuple)
	if !ok || len(tup) != 2 {
		return nil, fmt.Errorf("answers %T, not a pair", ret)
	}
	// An answer nothing is known of is any answer.
	res := fn.Signature.Results()
	for i := range tup {
		if _, ok := tup[i].(sym.Unknown); ok {
			tup[i] = ev.Fresh(res.At(i).Type(), fn.Pos(), "an answer not followed")
			bt.inputs++
			bt.other++
		}
	}
	rb, ok1 := tup[0].(sym.Bool)
	ri, ok2 := tup[1].(sym.Int)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("answers (%T, %T), not a bool and an integer", tup[0], tup[1])
	}
	ri = ev.Resize(ri, w)
	bt.wantB, bt.wantI = c.Lit(), rawInt(c, w, false)
	eqBits := c.T
	for i := 0; i < w; i++ {
		eqBits = c.And(eqBits, c.Xor(ri.Bits[i], bt.wantI.Bits[i]).Not())
	}
	eqLo, eqHi := c.Xor(ri.Lo, bt.wantI.Lo).Not(), c.Xor(ri.Hi, bt.wantI.Hi).Not()
	bucket := c.Or(bt.wantI.Lo, bt.wantI.Hi)
	bt.same = c.Ands(c.Xor(rb.L, bt.wantB).Not(), eqLo, eqHi, c.Or(bucket, eqBits))
	bt.sat = gini.New()
	c.ToCnf(bt.sat)
	return bt, nil
}

// ask is whether, with the inputs as given and the answer to compare with
// as given, the circuit's answer can be (same) or can fail to be (!same)
// that one.
func (bt *built) ask(a, b bool, x, y int64, rb bool, ri int64, over, same bool) bool {
	as := []assume{{bt.a, a}, {bt.b, b}, {bt.wantB, rb}}
	as = setInt(as, bt.x, x, false)
	as = setInt(as, bt.y, y, false)
	as = setInt(as, bt.wantI, ri, over)
	as = append(as, assume{bt.same, same})
	for _, s := range as {
		l := s.l
		if !s.v {
			l = l.Not()
		}
		bt.sat.Assume(l)
	}
	return bt.sat.Solve() == 1
}

type tally struct {
	fns, det, inputs, pinned int
}

// check sets one function beside its circuit at every width, and answers a
// description of the first thing wrong.
func check(t testing.TB, en symtest.Entry, tune func(*sym.Eval), tallies map[int]*tally) string {
	fn := findFunc(program(t), en.Name)
	if fn == nil {
		return "not found"
	}
	dom := domain[en.Kind]
	pinnedAt := map[[4]int64]int{} // the least width at which an input's answer was pinned down exactly
	for _, w := range widths {
		bt, err := build(t, fn, en.Kind, w, tune)
		if err != nil {
			return fmt.Sprintf("width %d: %v", w, err)
		}
		ty := tallies[w]
		ty.fns++
		if bt.inputs == 0 {
			ty.det++
		}
		for _, a := range []bool{false, true} {
			for _, b := range []bool{false, true} {
				for _, x := range dom {
					for _, y := range dom {
						rb, ri, over := en.Call(a, b, x, y)
						at := fmt.Sprintf("width %d: %s(%v, %v, %d, %d) is (%v, %d) in Go", w, en.Name, a, b, x, y, rb, ri)
						ty.inputs++
						if !bt.ask(a, b, x, y, rb, ri, over, true) {
							return at + ": the circuit does not admit it"
						}
						pinned := !bt.ask(a, b, x, y, rb, ri, over, false)
						if bt.inputs == 0 && !pinned {
							return at + ": the circuit, which has no inputs of its own, admits another answer too"
						}
						_, lo, hi := abstract(ri, over, w)
						key := [4]int64{bi(a), bi(b), x, y}
						if pinned {
							ty.pinned++
							if !lo && !hi {
								if _, ok := pinnedAt[key]; !ok {
									pinnedAt[key] = w
								}
							}
						} else if was, ok := pinnedAt[key]; ok {
							return fmt.Sprintf("%s: pinned down at width %d and not at this one", at, was)
						}
					}
				}
			}
		}
	}
	return ""
}

func bi(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func report(t *testing.T, what string, tallies map[int]*tally) {
	for _, w := range widths {
		ty := tallies[w]
		if ty.fns == 0 {
			continue
		}
		t.Logf("%-14s width %2d: %3d functions, %3d with no inputs of their own; %6d runs, all admitted, %5.1f%% pinned down",
			what, w, ty.fns, ty.det, ty.inputs, 100*float64(ty.pinned)/float64(ty.inputs))
	}
}

func newTallies() map[int]*tally {
	m := map[int]*tally{}
	for _, w := range widths {
		m[w] = &tally{}
	}
	return m
}

// TestGenerated is the generated functions: by kind of integer, and apart
// for those with loops.
func TestGenerated(t *testing.T) {
	only := os.Getenv("SYM_ONLY")
	groups := map[string]map[int]*tally{}
	var names []string
	bad := 0
	for i, en := range symtest.Gen {
		if only != "" && !strings.Contains(en.Name, only) {
			continue
		}
		if testing.Short() && i%6 != 0 {
			continue
		}
		g := en.Kind
		if en.Loops {
			g += ", loops"
		}
		if groups[g] == nil {
			groups[g] = newTallies()
			names = append(names, g)
		}
		if msg := check(t, en, nil, groups[g]); msg != "" {
			t.Errorf("%s: %s", en.Name, msg)
			if bad++; bad > 12 {
				t.Fatal("and more")
			}
		}
	}
	sort.Strings(names)
	for _, g := range names {
		report(t, g, groups[g])
	}
}

// --- by hand

// TestByHand is the functions written to try one thing each.
func TestByHand(t *testing.T) {
	tallies := newTallies()
	for _, en := range symtest.Hand {
		if msg := check(t, en, nil, tallies); msg != "" {
			t.Errorf("%s: %s", en.Name, msg)
		}
	}
	report(t, "by hand", tallies)
}

// TestSays is what the evaluation says of what it did not follow: for each
// function here, how many inputs it made and how many calls it did not go
// into, as expected.
func TestSays(t *testing.T) {
	for _, s := range symtest.Says {
		fn := findFunc(program(t), s.Name)
		if fn == nil {
			t.Errorf("%s: not found", s.Name)
			continue
		}
		bt, err := build(t, fn, "int", 8, nil)
		if err != nil {
			t.Errorf("%s: %v", s.Name, err)
			continue
		}
		if (bt.other > 0) != s.Inputs || bt.unfollowed != s.Unfollowed || len(bt.ev.LoopsAt) != s.Loops {
			t.Errorf("%s: %d inputs not for want of width (first: %q), %d calls not followed (first: %q), %d loops; expected inputs: %t, calls: %d, loops: %d",
				s.Name, bt.other, bt.firstInput, bt.unfollowed, bt.firstUnfoll, len(bt.ev.LoopsAt), s.Inputs, s.Unfollowed, s.Loops)
		}
	}
}

// TestRefuses is that a loop is refused where loops are to be.
func TestRefuses(t *testing.T) {
	fn := findFunc(program(t), "H_loop")
	_, err := build(t, fn, "int", 8, func(e *sym.Eval) { e.Loops = sym.LoopRefuse })
	if _, ok := err.(sym.ErrLoop); !ok {
		t.Errorf("a loop, with loops refused: %v", err)
	}
}

var _ = types.Typ
