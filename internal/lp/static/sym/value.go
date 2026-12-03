package sym

import (
	"go/token"
	"go/types"

	"github.com/go-air/gini/z"
	"golang.org/x/tools/go/ssa"
)

// Value is what an expression came to.
type Value interface{}

type (
	// Bool is a truth value: a literal of the circuit.
	Bool struct{ L z.Lit }

	// Int is an integer, as far as its width says.
	//
	// Bits is a two's complement number, least significant bit first: with
	// n bits it says exactly any integer from -2^(n-1) to 2^(n-1)-1. Lo and
	// Hi are the two buckets outside that: the integer is below what Bits
	// can say, or above it. Where either holds, Bits say nothing. At most
	// one of them holds.
	//
	// Widening an Int (more bits) is a refinement: what was a bucket may
	// become exact, and nothing exact stops being so.
	Int struct {
		Bits   []z.Lit
		Lo, Hi z.Lit
	}

	// Ref is the address of a cell, or of a whole object (Cell < 0).
	Ref struct {
		O    *Obj
		Cell int
	}

	// Glob is a package-level variable, by what it is, or its address.
	Glob struct {
		G    *ssa.Global
		Addr bool
	}

	// Closure is a function value made with what it captured.
	Closure struct {
		Fn   *ssa.Function
		Free []Value
	}

	// Tuple is several values: what a call with several results answers.
	Tuple []Value

	// Unknown is a value nothing is known of and nothing has yet been
	// asked of. When something is asked of it (a branch on it, a sum), an
	// input is made there, and recorded with where.
	Unknown struct{}
)

// Obj is a struct, or one boxed variable, in memory. Its cells hold its
// fields in order; a field that is itself a struct is an Obj in Sub.
type Obj struct {
	Type  types.Type
	Init  []Value // each cell before anything is written to it
	Sub   []*Obj  // for a struct-typed field, the object it is
	names []string
	root  *Obj // the object this is part of; itself, where it is part of none
	cellT []types.Type
}

// Root is the object o is part of: itself, where it is part of none.
func (o *Obj) Root() *Obj { return o.root }

// Input is a value the evaluation could not see into.
type Input struct {
	L    z.Lit
	Pos  token.Pos
	What string
	// Width is that the input is there only because an integer was outside
	// what its width says: with more bits it would not be.
	Width bool
	// By is, for a load from memory other code can write, the call the
	// object was handed to and not followed into, where that is why.
	By token.Pos
}

// --- booleans

func (e *Eval) Const(b bool) Bool {
	if b {
		return Bool{e.C.T}
	}
	return Bool{e.C.F}
}

// --- integers

// kind is what Go says of an integer type: how many bits, and whether it
// has negatives.
type kind struct {
	bits   int
	signed bool
}

func kindOf(t types.Type) (kind, bool) {
	b, ok := t.Underlying().(*types.Basic)
	if !ok || b.Info()&types.IsInteger == 0 {
		return kind{}, false
	}
	switch b.Kind() {
	case types.Int8:
		return kind{8, true}, true
	case types.Int16:
		return kind{16, true}, true
	case types.Int32:
		return kind{32, true}, true
	case types.Int64, types.Int, types.UntypedInt, types.UntypedRune:
		return kind{64, true}, true
	case types.Uint8:
		return kind{8, false}, true
	case types.Uint16:
		return kind{16, false}, true
	case types.Uint32:
		return kind{32, false}, true
	case types.Uint64, types.Uint, types.Uintptr:
		return kind{64, false}, true
	}
	return kind{}, false
}

// wraps says whether, at width w, every value of the kind is said exactly
// by Bits. Arithmetic in such a kind is done as Go does it, wrapping; in
// any other kind a result that leaves what w bits can say goes to a bucket,
// and Go's own wrapping, far outside, cannot be reached from exact operands.
func (k kind) wraps(w int) bool {
	if k.signed {
		return k.bits <= w
	}
	return k.bits <= w-1
}

func (e *Eval) lit(b bool) z.Lit {
	if b {
		return e.C.T
	}
	return e.C.F
}

// IntConst is n as an Int of w bits: exact where w bits can say it, and
// otherwise the bucket it falls in.
func (e *Eval) IntConst(n int64, w int) Int {
	v := Int{Bits: make([]z.Lit, w), Lo: e.C.F, Hi: e.C.F}
	min, max := -(int64(1) << uint(w-1)), int64(1)<<uint(w-1)-1
	if w >= 64 {
		min, max = -1<<63, 1<<63-1
	}
	switch {
	case n < min:
		v.Lo = e.C.T
		n = 0
	case n > max:
		v.Hi = e.C.T
		n = 0
	}
	for i := range v.Bits {
		v.Bits[i] = e.lit(uint64(n)>>uint(i)&1 == 1)
	}
	return v
}

// Abstract is the concrete integer n of type t, as an Int of w bits: what
// the evaluation takes n to be. (For checking the evaluation against Go.)
func (e *Eval) Abstract(n int64, t types.Type, w int) Int { return e.IntConst(n, w) }

// freshInt is an integer of type t nothing is known of, except that it is
// one of t's values.
func (e *Eval) freshInt(t types.Type, w int, pos token.Pos, what string) Int {
	k, _ := kindOf(t)
	v := Int{Bits: make([]z.Lit, w), Lo: e.C.F, Hi: e.C.F}
	first := z.LitNull
	lit := func() z.Lit {
		l := e.input()
		if first == z.LitNull {
			first = l
		}
		return l
	}
	switch {
	case k.wraps(w):
		for i := 0; i < k.bits && i < w; i++ {
			v.Bits[i] = lit()
		}
		top := e.C.F
		if k.signed {
			top = v.Bits[k.bits-1]
		}
		for i := k.bits; i < w; i++ {
			v.Bits[i] = top
		}
	case k.signed:
		for i := range v.Bits {
			v.Bits[i] = lit()
		}
		lo, hi := lit(), lit()
		v.Lo, v.Hi = lo, e.C.And(hi, lo.Not())
	default: // unsigned, and more than w-1 bits can say
		for i := 0; i < w-1; i++ {
			v.Bits[i] = lit()
		}
		v.Bits[w-1] = e.C.F
		v.Hi = lit()
	}
	e.Inputs = append(e.Inputs, Input{L: first, Pos: pos, What: what})
	return v
}

// ext is v's bits as a number of w bits, by its sign. Only for the bits:
// the buckets are the caller's.
func (e *Eval) ext(v Int, w int) []z.Lit {
	if len(v.Bits) >= w {
		return v.Bits[:w]
	}
	out := make([]z.Lit, w)
	copy(out, v.Bits)
	for i := len(v.Bits); i < w; i++ {
		out[i] = v.Bits[len(v.Bits)-1]
	}
	return out
}

func (e *Eval) bucket(v Int) z.Lit { return e.C.Or(v.Lo, v.Hi) }

// Resize is v as an Int of w bits. To more bits nothing changes but the
// room; to fewer, a value the fewer cannot say goes to its bucket.
func (e *Eval) Resize(v Int, w int) Int {
	n := len(v.Bits)
	if w >= n {
		return Int{Bits: e.ext(v, w), Lo: v.Lo, Hi: v.Hi}
	}
	// in range of w bits exactly when bits w-1 .. n-1 all agree
	sign := v.Bits[n-1]
	fits := e.C.T
	for i := w - 1; i < n-1; i++ {
		fits = e.C.And(fits, e.C.Xor(v.Bits[i], sign).Not())
	}
	exact := e.bucket(v).Not()
	out := Int{Bits: make([]z.Lit, w)}
	copy(out.Bits, v.Bits[:w])
	out.Lo = e.C.Or(v.Lo, e.C.Ands(exact, fits.Not(), sign))
	out.Hi = e.C.Or(v.Hi, e.C.Ands(exact, fits.Not(), sign.Not()))
	return out
}

// sum is a+b, or a-b, as the integers they are, in one bit more than the
// wider of them: which cannot overflow.
func (e *Eval) sum(a, b []z.Lit, sub bool) []z.Lit {
	w := len(a)
	out := make([]z.Lit, w)
	carry := e.lit(sub)
	for i := 0; i < w; i++ {
		bi := b[i]
		if sub {
			bi = bi.Not()
		}
		x := e.C.Xor(a[i], bi)
		out[i] = e.C.Xor(x, carry)
		carry = e.C.Or(e.C.And(a[i], bi), e.C.And(x, carry))
	}
	return out
}

// fit is the integer the w+1 bits of s say, as a value of kind k at width
// w: wrapped as Go wraps it where k is said exactly, and otherwise exact or
// in its bucket.
func (e *Eval) fit(s []z.Lit, k kind, w int) Int {
	out := Int{Bits: make([]z.Lit, w), Lo: e.C.F, Hi: e.C.F}
	if k.wraps(w) {
		top := e.C.F
		if k.signed {
			top = s[k.bits-1]
		}
		for i := 0; i < w; i++ {
			if i < k.bits {
				out.Bits[i] = s[i]
			} else {
				out.Bits[i] = top
			}
		}
		return out
	}
	copy(out.Bits, s[:w])
	neg, top := s[w], s[w-1]
	if k.signed {
		out.Lo = e.C.And(neg, top.Not())
		out.Hi = e.C.And(neg.Not(), top)
		return out
	}
	// Unsigned, with values past what w bits say. A negative result has
	// wrapped to the top of the type: above. So has one past the range.
	out.Hi = e.C.Or(neg, top)
	return out
}

// Arith is a+b or a-b in type t.
func (e *Eval) Arith(a, b Int, sub bool, t types.Type, pos token.Pos) Value {
	k, ok := kindOf(t)
	if !ok {
		return Unknown{}
	}
	w := len(a.Bits)
	if len(b.Bits) > w {
		w = len(b.Bits)
	}
	exact := e.fit(e.sum(e.ext(a, w+1), e.ext(b, w+1), sub), k, w)
	// From a bucket nothing follows: not even another bucket, since Go may
	// have wrapped.
	lost := e.C.Or(e.bucket(a), e.bucket(b))
	if lost == e.C.F {
		return exact
	}
	return e.muxInt(lost, e.widthInput(e.freshInt(t, w, pos, "arithmetic on an integer outside its width")), exact)
}

// Less is a < b, where it can be said: not of two integers in the same
// bucket.
func (e *Eval) Less(a, b Int, pos token.Pos) Bool {
	w := len(a.Bits)
	if len(b.Bits) > w {
		w = len(b.Bits)
	}
	x, y := e.ext(a, w), e.ext(b, w)
	// signed compare of the bits: a-b is negative, in one bit more
	d := e.sum(e.ext(Int{Bits: x}, w+1), e.ext(Int{Bits: y}, w+1), true)
	lt := d[w]
	ea, eb := e.bucket(a).Not(), e.bucket(b).Not()
	C := e.C
	// definite cases
	yes := C.Ors(
		C.Ands(ea, eb, lt),
		C.And(a.Lo, b.Lo.Not()), // below against anything not below
		C.And(b.Hi, a.Hi.Not()), // anything not above against above
	)
	same := C.Or(C.And(a.Lo, b.Lo), C.And(a.Hi, b.Hi))
	if same == C.F {
		return Bool{yes}
	}
	u := e.input()
	e.Inputs = append(e.Inputs, Input{L: u, Pos: pos, What: "the order of two integers outside their width", Width: true})
	return Bool{C.Choice(same, u, yes)}
}

// EqInt is a == b, where it can be said.
func (e *Eval) EqInt(a, b Int, pos token.Pos) Bool {
	w := len(a.Bits)
	if len(b.Bits) > w {
		w = len(b.Bits)
	}
	x, y := e.ext(a, w), e.ext(b, w)
	C := e.C
	eq := C.T
	for i := 0; i < w; i++ {
		eq = C.And(eq, C.Xor(x[i], y[i]).Not())
	}
	ea, eb := e.bucket(a).Not(), e.bucket(b).Not()
	yes := C.Ands(ea, eb, eq)
	same := C.Or(C.And(a.Lo, b.Lo), C.And(a.Hi, b.Hi))
	if same == C.F {
		return Bool{yes}
	}
	u := e.input()
	e.Inputs = append(e.Inputs, Input{L: u, Pos: pos, What: "whether two integers outside their width are equal", Width: true})
	return Bool{C.Choice(same, u, yes)}
}

// Convert is v, a value of type from, as a value of type to.
func (e *Eval) Convert(v Int, from, to types.Type, pos token.Pos) Value {
	kf, ok1 := kindOf(from)
	kt, ok2 := kindOf(to)
	if !ok1 || !ok2 {
		return Unknown{}
	}
	w := len(v.Bits)
	exact := e.fit(e.ext(v, w+1), kt, w)
	// A value in a bucket stays in it where the new type has every value
	// of the old one. Otherwise Go wraps it somewhere not known.
	keeps := kt == kf || (kt.signed && (kt.bits > kf.bits || (kf.signed && kt.bits >= kf.bits)))
	lost := e.bucket(v)
	if lost == e.C.F {
		return exact
	}
	if keeps {
		exact.Lo, exact.Hi = e.C.Choice(lost, v.Lo, exact.Lo), e.C.Choice(lost, v.Hi, exact.Hi)
		return exact
	}
	return e.muxInt(lost, e.widthInput(e.freshInt(to, w, pos, "a conversion of an integer outside its width")), exact)
}

func (e *Eval) muxInt(c z.Lit, a, b Int) Int {
	w := len(a.Bits)
	if len(b.Bits) > w {
		w = len(b.Bits)
	}
	x, y := e.ext(a, w), e.ext(b, w)
	out := Int{Bits: make([]z.Lit, w)}
	for i := range out.Bits {
		out.Bits[i] = e.C.Choice(c, x[i], y[i])
	}
	out.Lo, out.Hi = e.C.Choice(c, a.Lo, b.Lo), e.C.Choice(c, a.Hi, b.Hi)
	return out
}

// --- any value

// Fresh is a value of type t that nothing is known of, recorded as an
// input with where it was needed and why.
func (e *Eval) Fresh(t types.Type, pos token.Pos, what string) Value {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsBoolean != 0:
			l := e.input()
			e.Inputs = append(e.Inputs, Input{L: l, Pos: pos, What: what})
			return Bool{l}
		case u.Info()&types.IsInteger != 0:
			return e.freshInt(t, e.Width, pos, what)
		}
	case *types.Tuple:
		out := make(Tuple, u.Len())
		for i := range out {
			out[i] = e.Fresh(u.At(i).Type(), pos, what)
		}
		return out
	}
	return Unknown{}
}

// Zero is the zero value of t, where it is one this follows.
func (e *Eval) Zero(t types.Type) Value {
	if b, ok := t.Underlying().(*types.Basic); ok {
		switch {
		case b.Info()&types.IsBoolean != 0:
			return e.Const(false)
		case b.Info()&types.IsInteger != 0:
			return e.IntConst(0, e.Width)
		}
	}
	if _, ok := t.Underlying().(*types.Struct); ok {
		return e.newObj(t, nil, nil) // a struct by value: every field zero
	}
	return Unknown{}
}

// Mux is t where c holds and f where it does not. Where the two are not
// of a kind it is Unknown.
func (e *Eval) Mux(c z.Lit, t, f Value) Value {
	if c == e.C.T {
		return t
	}
	if c == e.C.F {
		return f
	}
	switch a := t.(type) {
	case Bool:
		if b, ok := f.(Bool); ok {
			return Bool{e.C.Choice(c, a.L, b.L)}
		}
	case Int:
		if b, ok := f.(Int); ok {
			return e.muxInt(c, a, b)
		}
	case Ref:
		if b, ok := f.(Ref); ok && a == b {
			return a
		}
	case Glob:
		if b, ok := f.(Glob); ok && a == b {
			return a
		}
	case *Obj:
		if b, ok := f.(*Obj); ok && a == b {
			return a
		}
	case *ssa.Function:
		if b, ok := f.(*ssa.Function); ok && a == b {
			return a
		}
	case Tuple:
		if b, ok := f.(Tuple); ok && len(a) == len(b) {
			out := make(Tuple, len(a))
			for i := range a {
				out[i] = e.Mux(c, a[i], b[i])
			}
			return out
		}
	}
	// Not of a kind: neither. If either was an address, nothing now says
	// so, and the objects are let go of (Eval.absorb).
	e.dropped = refs(refs(e.dropped, t), f)
	return Unknown{}
}

// widthInput marks the input just made as one that is there for want of
// width.
func (e *Eval) widthInput(v Int) Int {
	e.Inputs[len(e.Inputs)-1].Width = true
	return v
}
