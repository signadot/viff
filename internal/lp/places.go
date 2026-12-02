package lp

import (
	"fmt"
	"reflect"
	"unsafe"
)

// PlacesOf is the places a holder has for what it holds: a package's, for
// what it sees of each run of a task. B is the holder's state and M what one
// place holds.
type PlacesOf[B, M any] struct {
	get  func(*B) []M
	name string
	n    int
}

// Places declares that a holder has places, each holding an M. A fact of an M
// is declared once, of the M; here it is said where the Ms are.
//
//	type Package struct { ...; Tasks [2]Seen }
//
//	var Tasks = lp.Places(Packages, Seens, func(s *Package) []Seen { return s.Tasks[:] })
func Places[B any, KB comparable, M any, KM comparable](of Thing[B, KB], member Thing[M, KM], get func(*B) []M) PlacesOf[B, M] {
	var b B
	ms := get(&b)
	if len(ms) == 0 {
		panic(fmt.Sprintf("lp.Places: %T has no places", b))
	}
	off := uintptr(unsafe.Pointer(&ms[0])) - uintptr(unsafe.Pointer(&b))
	t, name := reflect.TypeOf(b), ""
	for i := 0; i < t.NumField(); i++ {
		if f := t.Field(i); f.Offset == off && f.Type.Kind() == reflect.Array {
			name = f.Name
		}
	}
	if name == "" {
		panic(fmt.Sprintf("lp.Places: the places of %T must be an array field of it", b))
	}
	return PlacesOf[B, M]{get: get, name: name, n: len(ms)}
}

// Len is how many places there are.
func (p PlacesOf[B, M]) Len() int { return p.n }

// At is a fact of an M, as a fact of the holder: of what is in place i.
func (p PlacesOf[B, M]) At(i int, f AnyFact[M]) AnyFact[B] {
	if f == nil {
		return nil
	}
	return placed[B, M]{p, i, f}
}

// All is the facts of an M as facts of the holder, for every place.
func (p PlacesOf[B, M]) All(fs ...AnyFact[M]) []AnyFact[B] {
	var out []AnyFact[B]
	for i := 0; i < p.n; i++ {
		for _, f := range fs {
			out = append(out, p.At(i, f))
		}
	}
	return out
}

// SharedAt is what a member shares with what its holder has in place i, said
// once of an M and here put in its place.
func SharedAt[A, B, M any](p PlacesOf[B, M], i int, shares ...Shared[A, M]) []Shared[A, B] {
	out := make([]Shared[A, B], len(shares))
	for k, sh := range shares {
		out[k] = Shared[A, B]{A: sh.A, B: p.At(i, sh.B), view: sh.view}
	}
	return out
}

// AssumedEach makes, for every place, a step the holder assumes another
// takes about what is in it. The method is given the place, not its number.
//
//	func (s *Package) RuleFires(t *Seen) bool { ... }
//
//	var RuleFires = lp.AssumedEach(Packages, Tasks, (*Package).RuleFires)
func AssumedEach[B any, KB comparable, M any](of Thing[B, KB], p PlacesOf[B, M], method func(*B, *M) bool) []StepOf[B, KB] {
	name := methodName(method)
	out := make([]StepOf[B, KB], p.n)
	for i := range out {
		out[i] = StepOf[B, KB]{&Step[B]{Name: fmt.Sprintf("%s[%d]", name, i), By: "assumed",
			Do: func(s *B) bool { return method(s, &p.get(s)[i]) }}}
	}
	return out
}

// placed is a fact of an M, seen as a fact of the holder.
type placed[B, M any] struct {
	p PlacesOf[B, M]
	i int
	f AnyFact[M]
}

func (x placed[B, M]) m(s *B) *M               { return &x.p.get(s)[x.i] }
func (x placed[B, M]) Name() string            { return fmt.Sprintf("%s[%d].%s", x.p.name, x.i, x.f.Name()) }
func (x placed[B, M]) Kind() Kind              { return x.f.Kind() }
func (x placed[B, M]) Process() *Process       { return x.f.Process() }
func (x placed[B, M]) Carrier() AnyFact[B]     { return x.p.At(x.i, x.f.Carrier()) }
func (x placed[B, M]) Value(s *B) any          { return x.f.Value(x.m(s)) }
func (x placed[B, M]) Zero(s *B)               { x.f.Zero(x.m(s)) }
func (x placed[B, M]) IsZero(s *B) bool        { return x.f.IsZero(x.m(s)) }
func (x placed[B, M]) Same(a, b *B) bool       { return x.f.Same(x.m(a), x.m(b)) }
func (x placed[B, M]) Copy(from, to *B)        { x.f.Copy(x.m(from), x.m(to)) }
func (x placed[B, M]) put(s *B, raw []byte)    { x.f.put(x.m(s), raw) }
func (x placed[B, M]) assign(s *B, v any) bool { return x.f.assign(x.m(s), v) }
