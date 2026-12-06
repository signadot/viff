// Package sym turns a Go function, in go/ssa form, into a circuit: what it
// answers and what it leaves in memory, as functions of what it was given,
// of what it found in memory, and of whatever it could not see into.
//
// It is used on two kinds of function. A model's step is a method on the
// model's state: the fields are the facts, a load is a read and a store a
// write. A stretch of product code reads and writes facts through lp's
// markers, which whoever calls Run handles (Hook). Both come out in the
// same form, which is what lets the one be checked against the other.
//
// # What it claims
//
// Of one activation of the function, run alone to its return: for every
// way Go can run it, there are values of the circuit's Inputs under which
// the circuit says what Go does. Where the evaluation made no input, the
// circuit says exactly what Go does, and nothing else.
//
// Every construct is treated in one of three ways, and never a fourth:
//
//   - exactly: bools; integers within their width (below); structs and
//     pointers to them; branches; calls it has the body of, closures and
//     deferred calls among them; min and max;
//   - as an Input, recorded with where and why (Eval.Inputs): anything
//     else that yields a value, and any load from memory that other code
//     may have written;
//   - refused, with the position (ErrInstr, ErrLoop): an instruction it
//     has no reading of at all.
//
// A call it does not go into is recorded (Eval.Calls). What it answers is
// an Input and what it was handed has escaped; what else it does is for
// whoever uses the evaluation to decide.
//
// # Integers, and refinement
//
// An integer has a width, n bits (Eval.Width, or the length of the Bits it
// was given). It is exact from -2^(n-1) to 2^(n-1)-1, and outside that it
// is one of two buckets: below, or above. A sum that leaves the width goes
// to a bucket; it is never wrapped round, unless Go itself wraps there (an
// int8 at 8 bits or more, a uint8 at 9 or more), and then exactly as Go
// does. Of two integers in the same bucket nothing is known: not their
// order, not whether they are equal. Arithmetic on a bucket gives an Input,
// since Go may have wrapped. Such Inputs are marked (Input.Width): they
// are there for want of bits.
//
// Width is the abstraction's parameter, and widening is a refinement:
// every value exact at n bits is exact at more, and an answer the circuit
// pins down at n, not as a bucket, it pins down at every greater width.
// Resize moves a value from one width to another, so values of different
// widths can meet in one evaluation: a fact may be given few bits where a
// few values matter and more where it counts.
//
// # Memory
//
// An object the function allocates is its own until its address goes
// somewhere the evaluation does not follow: to a call it does not go into,
// into memory it cannot see, into a goroutine, a channel, a map, a slice,
// or into one value with a different address (two pointers merged where
// ways join). From there on, on those ways, a load from it is an Input.
// Memory the function was not given as an object is never its own.
//
// # Loops
//
// A loop's body is read once, from a state in which what a turn could have
// changed is unknown: the values the loop carries round are Inputs, and so
// is every cell of every object the function has the address of. What
// comes out covers every turn and any number of turns. It says nothing of
// whether the loop ends. (Eval.Loops: or a loop is refused.)
//
// # What is outside the claim
//
//   - Other goroutines. The evaluation is of one activation alone. What a
//     goroutine it starts does is no part of it; what the function shares
//     with one has escaped.
//   - A way that panics. It is taken not to return, and deferred calls are
//     not run on it. Go runs them.
//   - The order of evaluation where Go does not fix it. In "s.B ==
//     p.bump()", with bump writing s.B, the compiler makes the call first
//     and go/ssa, which is what is read here, loads s.B first. The circuit
//     says what go/ssa says.
//   - unsafe, reflection, cgo, and assembly: calls not gone into.
//   - Floats, strings, slices, maps, channels: Inputs, and so sound, and
//     nothing is proved through them.
//
// # How it is tested
//
// Against Go (sym_test.go): functions generated at random in what is read
// exactly, over four kinds of integer, half of them with loops, and
// functions written to try one thing each. Each is evaluated at several
// widths and set beside the function run, on every input of a small
// domain: the circuit admits Go's answer; with no Inputs it gives only
// Go's answer; and an answer pinned down at one width stays so at a wider
// one. The tests are themselves checked by breaking the evaluator in each
// of a list of ways and requiring a failure (mutate.py).
package sym
