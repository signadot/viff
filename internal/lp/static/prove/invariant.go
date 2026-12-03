package prove

import (
	"go/token"

	"github.com/go-air/gini/logic"
	"github.com/go-air/gini/z"
)

// Standing is what was found of an invariant the code states.
type Standing int

const (
	// Proved: it cannot be false there.
	Proved Standing = iota + 1
	// NotShown: it can be false only by something the reading could not
	// see into taking some value, and for every state there is a value
	// under which it is true. It is relied on, and rests on a run's check
	// or on nothing.
	NotShown
	// Refuted: it can be false with nothing unseen to blame, or under
	// every value of what is unseen. A finding.
	Refuted
)

// Invariant is one lp.Invariant in the code, and what was found of it.
type Invariant struct {
	Pos      token.Position
	Standing Standing
	// Unseen is where what it turns on, that the reading could not see
	// into, is.
	Unseen []token.Position
	// Wide is that what it turns on is too much to try every value of:
	// that some value makes it true was not checked.
	Wide bool
}

// stated is an lp.Invariant as the reading came to it: the condition of
// the way there, and the predicate.
type stated struct {
	pos  token.Pos
	step string
	cond z.Lit
	p    z.Lit
	// began is where the step under way was begun, if one was; last is
	// the last read the code had made when it came to the invariant, the
	// invariant's own among them (-1: none).
	began token.Pos
	last  int
}

// widest is how many unseen bits an invariant may turn on for every value
// of them to be tried.
const widest = 8

// judge finds the standing of an invariant as stated.
func (sys *System[S]) judge(in stated) (Invariant, Verdict[S]) {
	C := sys.S
	out := Invariant{Pos: sys.pos(in.pos)}
	// Inside the taking of a step the code is running, so its process is.
	for _, st := range sys.steps {
		if st.name == in.step {
			in.cond = C.And(in.cond, st.up)
		}
	}
	v := sys.reach("", C.And(in.cond, in.p.Not()))
	if v.Known && v.Holds {
		out.Standing = Proved
		return out, v
	}
	bits := sys.unseenBits(in.p)
	if len(bits) == 0 {
		out.Standing = Refuted
		return out, v
	}
	out.Unseen = sys.unseen(in.p)
	if len(bits) > widest {
		out.Standing, out.Wide = NotShown, true
		return out, v
	}
	// False whatever the unseen is: no value of it both leads here and
	// makes the invariant true. Each value in turn. (What led here may
	// have said something of the unseen already: an earlier invariant,
	// a branch. So it is the way and the invariant together that are
	// tried, and not the invariant alone.)
	both := C.And(in.cond, in.p)
	never := C.T
	for a := 0; a < 1<<uint(len(bits)); a++ {
		fix := map[z.Var]bool{}
		for i, b := range bits {
			fix[b.Var()] = a>>uint(i)&1 == 1
		}
		never = C.And(never, sys.cofactor(both, fix).Not())
	}
	if w := sys.reach("", C.And(in.cond, never)); w.Known && !w.Holds {
		out.Standing = Refuted
		return out, w
	}
	out.Standing = NotShown
	return out, v
}

// unseenBits is the inputs m turns on that are neither the model's (which
// step is tried) nor a latch: what the reading made for want of seeing.
func (sys *System[S]) unseenBits(m z.Lit) []z.Lit {
	mine := map[z.Var]bool{}
	for _, l := range sys.sel {
		mine[l.Var()] = true
	}
	seen := map[z.Var]bool{}
	var out []z.Lit
	var walk func(m z.Lit)
	walk = func(m z.Lit) {
		v := m.Var()
		if seen[v] {
			return
		}
		seen[v] = true
		switch sys.S.Type(m) {
		case logic.SInput:
			if !mine[v] {
				out = append(out, v.Pos())
			}
		case logic.SAnd:
			a, b := sys.S.Ins(v.Pos())
			walk(a)
			walk(b)
		}
	}
	walk(m)
	return out
}

// cofactor is m with some inputs fixed.
func (sys *System[S]) cofactor(m z.Lit, fix map[z.Var]bool) z.Lit {
	memo := map[z.Var]z.Lit{}
	var at func(m z.Lit) z.Lit
	at = func(m z.Lit) z.Lit {
		v := m.Var()
		r, ok := memo[v]
		if !ok {
			r = v.Pos()
			if b, fixed := fix[v]; fixed {
				r = sys.S.F
				if b {
					r = sys.S.T
				}
			} else if sys.S.Type(m) == logic.SAnd {
				a, b := sys.S.Ins(v.Pos())
				r = sys.S.And(at(a), at(b))
			}
			memo[v] = r
		}
		if !m.IsPos() {
			return r.Not()
		}
		return r
	}
	return at(m)
}

// invariantAt is where in sys.Invariants the invariant at pos is.
func (sys *System[S]) invariantAt(pos token.Position) (int, bool) {
	for i, iv := range sys.Invariants {
		if iv.Pos == pos {
			return i, true
		}
	}
	return 0, false
}
