// Package symtest is functions for sym's tests: each is evaluated into a
// circuit, and the circuit is compared with the function, run, on every
// input of a small domain.
package symtest

import "math"

// Entry is one function: two bools and two integers of its kind in, a bool
// and an integer of its kind out.
type Entry struct {
	Name  string
	Kind  string // the integer type
	Loops bool
	// Call runs it. The integers go in and come out as int64; over is that
	// what came out is more than an int64 says.
	Call func(a, b bool, x, y int64) (rb bool, ri int64, over bool)
}

func wrap_int(f func(a, b bool, x, y int) (bool, int)) func(a, b bool, x, y int64) (bool, int64, bool) {
	return func(a, b bool, x, y int64) (bool, int64, bool) {
		rb, ri := f(a, b, int(x), int(y))
		return rb, int64(ri), false
	}
}

func wrap_int8(f func(a, b bool, x, y int8) (bool, int8)) func(a, b bool, x, y int64) (bool, int64, bool) {
	return func(a, b bool, x, y int64) (bool, int64, bool) {
		rb, ri := f(a, b, int8(x), int8(y))
		return rb, int64(ri), false
	}
}

func wrap_uint8(f func(a, b bool, x, y uint8) (bool, uint8)) func(a, b bool, x, y int64) (bool, int64, bool) {
	return func(a, b bool, x, y int64) (bool, int64, bool) {
		rb, ri := f(a, b, uint8(x), uint8(y))
		return rb, int64(ri), false
	}
}

func wrap_uint(f func(a, b bool, x, y uint) (bool, uint)) func(a, b bool, x, y int64) (bool, int64, bool) {
	return func(a, b bool, x, y int64) (bool, int64, bool) {
		rb, ri := f(a, b, uint(x), uint(y))
		return rb, int64(ri), uint64(ri) > math.MaxInt64
	}
}

// id is b: see gen's two.
func id(b bool) bool { return b }
