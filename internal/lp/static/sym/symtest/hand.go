package symtest

// Functions written to try one thing each. Hand is those set beside their
// circuits like the generated ones; Says is what the evaluation is to say
// of what it did not follow in some of them.

type Color int

const (
	Red Color = iota
	Green
	Blue
)

type T struct {
	On    bool
	N     int
	C     Color
	Inner struct{ Deep bool }
}

func (t *T) Bump() bool {
	when := t.On && t.N < 3
	t.N++
	t.C = Green
	return when
}

func (t *T) ready() bool { return t.On && !t.Inner.Deep }

func (t T) Sum() int { return t.N + int(t.C) }

func implies(a, b bool) bool { return !a || b }

func H_bools(a, b bool, x, y int) (bool, int) {
	return implies(a, b) && implies(b, x == y) || (!a != b), 0
}

func H_compare(a, b bool, x, y int) (bool, int) { return x <= y && y >= 2 || x > 3, x + y - 1 + 2 }

func H_minmax(a, b bool, x, y int) (bool, int) { return min(x, y) < max(x, 3), min(x+1, 2) + max(y, x) }

// What used to be wrong: 0 - 1 is not 255.
func H_neg(a, b bool, x, y int) (bool, int) { return x-1 > 0, x - y }

func H_conv(a, b bool, x, y int) (bool, int) { return int8(x) < 0, int(uint8(y)) + int(int16(x)) }

func H_uwrap(a, b bool, x, y uint8) (bool, uint8) { return x-1 > 200, x + y }

func H_uint(a, b bool, x, y uint) (bool, uint) { return x-y > 5, x - y }

func H_struct(a, b bool, x, y int) (bool, int) {
	t := T{On: a, N: x}
	r := t.Bump()
	u := t
	u.Inner.Deep = b
	t.C = Blue
	return r && u.ready() && !t.Inner.Deep, t.Sum() + u.Sum()
}

func H_pointer(a, b bool, x, y int) (bool, int) {
	var t T
	p := &t
	p.On = a
	q := &p.Inner
	q.Deep = b
	if b {
		p.N = y
	} else {
		t.N = x
	}
	return t.ready(), p.N
}

// A deferred closure that changes what is returned.
func H_defer(a, b bool, x, y int) (rb bool, ri int) {
	defer func() {
		if a {
			ri = ri + 1
		}
		rb = !rb
	}()
	ri = x
	if b {
		return true, y
	}
	return false, ri
}

// Deferred on one way only, and two of them, last first.
func H_defers(a, b bool, x, y int) (rb bool, ri int) {
	ri = x
	if a {
		defer func() { ri = ri + y }()
	}
	defer func() { ri = ri - 1; rb = ri > y }()
	return b, ri
}

func H_closure(a, b bool, x, y int) (bool, int) {
	n := x
	add := func(v int) int { n++; return v + n }
	r := add(y)
	return n > x && a, r + add(1)
}

// Two addresses merged into one: a store through it is to either.
func H_alias(a, b bool, x, y int) (bool, int) {
	var s, t T
	p := &s
	if a {
		p = &t
	}
	p.N = x
	s.N += y
	return p.On, s.N + t.N
}

// Opaque is called through a variable: its body is not at hand.
var Opaque = func(t *T) { t.N = 41; t.On = true }

func H_escape(a, b bool, x, y int) (bool, int) {
	var t T
	t.N = x
	if a {
		Opaque(&t)
	}
	return t.On, t.N
}

// Before it escapes, an object is the evaluation's own.
func H_before(a, b bool, x, y int) (bool, int) {
	var t T
	t.N = x
	r := t.N + 1
	Opaque(&t)
	return a, r
}

// Kept is where an address is put that this does not see.
var Kept *T

func H_stored(a, b bool, x, y int) (bool, int) {
	var t T
	t.N = x
	Kept = &t
	Kept.N = y // through memory not followed
	return t.N == y, t.N
}

type summer interface{ Sum() int }

func H_iface(a, b bool, x, y int) (bool, int) {
	var s summer = T{N: x}
	return a, s.Sum()
}

func H_go(a, b bool, x, y int) (bool, int) {
	var t T
	done := make(chan bool)
	go func() { t.N = y; done <- true }()
	<-done
	return a, t.N
}

func H_loop(a, b bool, x, y int) (bool, int) {
	for i := 0; i < 3; i++ {
		x += y
	}
	return a, x
}

// What comes after a loop is come to however many turns it took.
func H_after(a, b bool, x, y int) (bool, int) {
	n := 0
	for n < 3 {
		n++
	}
	if n == 3 {
		return true, x
	}
	return false, y
}

func H_loopmem(a, b bool, x, y int) (bool, int) {
	var t T
	t.N = x
	for i := 0; i < 2; i++ {
		t.Bump()
	}
	return t.C == Green, t.N
}

func rec(n int) int {
	if n <= 0 {
		return 0
	}
	return 1 + rec(n-1)
}

func H_rec(a, b bool, x, y int) (bool, int) { return a, rec(x) }

func H_whole(a, b bool, x, y int) (bool, int) {
	var s, t T
	s.N, s.On = x, a
	s.Inner.Deep = b
	t = s
	s.N = y
	return t.On && t.Inner.Deep, t.N
}

// A struct taken by value is a copy: what is then written to the one it
// was taken from is not in it.
func H_value(a, b bool, x, y int) (bool, int) {
	var t T
	t.N, t.On = x, a
	u := t
	t.N = y
	t.On = b
	return u.On, u.N + u.Sum()
}

func valueThenWrite(v T, p *T, n int) int {
	p.N = n
	p.On = !p.On
	return v.N
}

// The same of a struct handed to a call by value, with its address too.
func H_byvalue(a, b bool, x, y int) (bool, int) {
	var t T
	t.N, t.On = x, a
	r := valueThenWrite(t, &t, y)
	return t.On, r + t.N
}

func passThenWrite(v T, p *T, n int) T {
	p.N = n
	p.On = !p.On
	return v
}

// And of one that only passes through the call, never put in a variable
// there.
func H_passed(a, b bool, x, y int) (bool, int) {
	var t T
	t.N, t.On = x, a
	u := passThenWrite(t, &t, y)
	return u.On, u.N + t.N
}

func H_switch(a, b bool, x, y int) (bool, int) {
	c := Red
	switch {
	case x < 0:
		c = Blue
	case x == y:
		c = Green
	}
	switch c {
	case Blue:
		return true, -x
	case Green:
		return a, y
	}
	return b, int(c)
}

var Hand = []Entry{
	{"H_bools", "int", false, wrap_int(H_bools)},
	{"H_compare", "int", false, wrap_int(H_compare)},
	{"H_minmax", "int", false, wrap_int(H_minmax)},
	{"H_neg", "int", false, wrap_int(H_neg)},
	{"H_conv", "int", false, wrap_int(H_conv)},
	{"H_uwrap", "uint8", false, wrap_uint8(H_uwrap)},
	{"H_uint", "uint", false, wrap_uint(H_uint)},
	{"H_struct", "int", false, wrap_int(H_struct)},
	{"H_pointer", "int", false, wrap_int(H_pointer)},
	{"H_defer", "int", false, wrap_int(H_defer)},
	{"H_defers", "int", false, wrap_int(H_defers)},
	{"H_closure", "int", false, wrap_int(H_closure)},
	{"H_alias", "int", false, wrap_int(H_alias)},
	{"H_escape", "int", false, wrap_int(H_escape)},
	{"H_before", "int", false, wrap_int(H_before)},
	{"H_stored", "int", false, wrap_int(H_stored)},
	{"H_iface", "int", false, wrap_int(H_iface)},
	{"H_go", "int", false, wrap_int(H_go)},
	{"H_loop", "int", true, wrap_int(H_loop)},
	{"H_after", "int", true, wrap_int(H_after)},
	{"H_loopmem", "int", true, wrap_int(H_loopmem)},
	{"H_rec", "int", false, wrap_int(H_rec)},
	{"H_whole", "int", false, wrap_int(H_whole)},
	{"H_switch", "int", false, wrap_int(H_switch)},
	{"H_value", "int", false, wrap_int(H_value)},
	{"H_byvalue", "int", false, wrap_int(H_byvalue)},
	{"H_passed", "int", false, wrap_int(H_passed)},
}

// Say is what the evaluation is to say of a function: whether it made any
// input of its own, how many calls it did not go into, how many loops it
// read as any number of turns.
type Say struct {
	Name       string
	Inputs     bool
	Unfollowed int
	Loops      int
}

var Says = []Say{
	{"H_bools", false, 0, 0},
	{"H_struct", false, 0, 0},
	{"H_pointer", false, 0, 0},
	{"H_defer", false, 0, 0},
	{"H_defers", false, 0, 0},
	{"H_closure", false, 0, 0},
	{"H_whole", false, 0, 0},
	{"H_switch", false, 0, 0},
	{"H_value", false, 0, 0},
	{"H_byvalue", false, 0, 0},
	{"H_passed", false, 0, 0},
	{"H_alias", true, 0, 0},
	{"H_escape", true, 1, 0},
	{"H_before", false, 1, 0},
	{"H_stored", true, 0, 0},
	{"H_iface", true, 1, 0},
	{"H_go", true, 1, 0},
	{"H_loop", true, 0, 1},
	{"H_after", true, 0, 1},
	{"H_loopmem", true, 0, 1},
}
