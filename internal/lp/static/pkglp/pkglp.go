// Package pkglp is the one place in the static reader that knows what
// internal/lp looks like: what its functions and methods are called, and
// what each is for. Every other package asks here, by go/types object, and gets a
// Role back; none of them holds a name of lp's.
//
// The names are in one table below. Go gives no way to refer to a generic
// function without instantiating it, so the table cannot be tied to lp by the
// compiler. It is tied at run time instead: Check is called with lp as the
// program under reading has it, and fails if a name in the table is not
// there. A rename in lp then stops the reader with a message, where a table
// of loose strings would have it quietly find nothing.
package pkglp

import (
	"fmt"
	"go/types"
	"reflect"
	"unsafe"

	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp"
)

// Path is lp's import path.
var Path = reflect.TypeOf(lp.Span{}).PkgPath()

// Role is what one of lp's functions or methods is for.
type Role int

const (
	None Role = iota

	// Declarations, in a model.
	FactDecl        // lp.Store and the rest: a fact
	StepDecl        // lp.NewStep: a step, and where it runs
	AssumedDecl     // lp.Assumed: a step that is another concern's
	AssumedEachDecl // lp.AssumedEach: one such step for each place

	// Markers, in the code.
	SetFact     // Fact.Set, Fact.SetAt: a fact changes
	SawFact     // Fact.Saw: a fact is read
	SawFactToo  // Fact.SawToo: a fact is read at the moment of the read before it
	SawFactAs   // lp.SawAs: a fact is read through a function of it
	NowFact     // Fact.Now: the fact as it stands, in an invariant
	InvariantOf // lp.Invariant: something the code relies on here
	BeginStep   // StepOf.Begin: a step is being taken
	EndSpan     // Span.End: it was taken
	CancelSpan  // Span.Cancel: it was not
	Todo        // Fact.TODO, StepOf.TODO: the model is known not to cover this
	ProcessNew  // ProcessOf.New
	ProcessGone // ProcessOf.Gone
	Under       // lp.Under
	Spawn       // lp.Go: a goroutine started, held as work in hand

	// The store.
	Bind  // lp.Bind: which function builds a fact's address
	Wrote // lp.Wrote: the store telling of a write
)

// Entry is one function or method of lp, and how to read a call to it.
type Entry struct {
	Role Role
	Recv string  // the receiver's type, for a method
	Name string  // the function's or method's name
	Kind lp.Kind // for a FactDecl: the kind of fact it declares

	// Where, among a declaration's arguments, to find things. -1 where the
	// declaration has no such argument.
	Proc   int // the process
	Get    int // a fact's accessor
	Method int // a step's method
}

func fn(role Role, name string) Entry {
	return Entry{Role: role, Name: name, Proc: -1, Get: -1, Method: -1}
}
func method(role Role, recv, name string) Entry {
	return Entry{Role: role, Recv: recv, Name: name, Proc: -1, Get: -1, Method: -1}
}
func fact(name string, kind lp.Kind, proc, get int) Entry {
	return Entry{Role: FactDecl, Name: name, Kind: kind, Proc: proc, Get: get, Method: -1}
}

// surface is lp, as the reader needs it.
var surface = []Entry{
	fn(SawFactAs, "SawAs"),
	fn(InvariantOf, "Invariant"),
	fact("Store", lp.KindStore, -1, 1),
	fact("Rebuilt", lp.KindRebuilt, 1, 2),
	fact("Disposable", lp.KindDisposable, 1, 2),
	fact("Owed", lp.KindOwed, 1, 2),
	fact("Alive", lp.KindAlive, 1, 2),
	fact("OutsideFact", lp.KindOutside, -1, 1),
	fact("GhostFact", lp.KindGhost, -1, 1),
	{Role: StepDecl, Name: "NewStep", Proc: 1, Get: -1, Method: 2},
	{Role: AssumedDecl, Name: "Assumed", Proc: -1, Get: -1, Method: 1},
	{Role: AssumedDecl, Name: "AssumedOf", Proc: -1, Get: -1, Method: 2},
	{Role: AssumedEachDecl, Name: "AssumedEach", Proc: -1, Get: -1, Method: 2},

	method(SetFact, "Fact", "Set"),
	method(SetFact, "Fact", "SetAt"),
	method(SawFact, "Fact", "Saw"),
	method(SawFactToo, "Fact", "SawToo"),
	method(NowFact, "Fact", "Now"),
	method(Todo, "Fact", "TODO"),
	method(BeginStep, "StepOf", "Begin"),
	method(Todo, "StepOf", "TODO"),
	method(EndSpan, "Span", "End"),
	method(CancelSpan, "Span", "Cancel"),
	method(ProcessNew, "ProcessOf", "New"),
	method(ProcessGone, "ProcessOf", "Gone"),
	fn(ProcessGone, "Gone"),
	fn(Under, "Under"),
	fn(Spawn, "Go"),

	fn(Bind, "Bind"),
	fn(Wrote, "Wrote"),
}

var byName = func() map[[2]string]Entry {
	m := map[[2]string]Entry{}
	for _, e := range surface {
		m[[2]string{e.Recv, e.Name}] = e
	}
	return m
}()

// Check reports an error if pkg, which must be lp as the program under
// reading has it, lacks anything the table names.
func Check(pkg *types.Package) error {
	if pkg.Path() != Path {
		return fmt.Errorf("pkglp.Check: given %s, not %s", pkg.Path(), Path)
	}
	for _, e := range surface {
		if e.Recv == "" {
			if _, ok := pkg.Scope().Lookup(e.Name).(*types.Func); !ok {
				return fmt.Errorf("%s has no function %s: pkglp's table is out of date", Path, e.Name)
			}
			continue
		}
		tn, ok := pkg.Scope().Lookup(e.Recv).(*types.TypeName)
		if !ok {
			return fmt.Errorf("%s has no type %s: pkglp's table is out of date", Path, e.Recv)
		}
		if obj, _, _ := types.LookupFieldOrMethod(types.NewPointer(tn.Type()), true, pkg, e.Name); obj == nil {
			return fmt.Errorf("%s.%s has no method %s: pkglp's table is out of date", Path, e.Recv, e.Name)
		}
	}
	return nil
}

// Of is what a function or method is for, if it is lp's and the reader has a
// use for it.
func Of(f *types.Func) (Entry, bool) {
	if f == nil || f.Pkg() == nil || f.Pkg().Path() != Path {
		return Entry{}, false
	}
	recv := ""
	if sig, ok := f.Type().(*types.Signature); ok && sig.Recv() != nil {
		t := sig.Recv().Type()
		if p, isPtr := t.(*types.Pointer); isPtr {
			t = p.Elem()
		}
		if n, isNamed := t.(*types.Named); isNamed {
			recv = n.Obj().Name()
		}
	}
	e, ok := byName[[2]string{recv, f.Name()}]
	return e, ok
}

// Callee is what a call is for, if it is a call of one of lp's.
func Callee(c *ssa.CallCommon) (Entry, bool) {
	callee := c.StaticCallee()
	if callee == nil {
		return Entry{}, false
	}
	if o := callee.Origin(); o != nil { // an instance of a generic function
		callee = o
	}
	f, _ := callee.Object().(*types.Func)
	return Of(f)
}

// In reports whether a function is lp's own, or is written inside one.
func In(f *ssa.Function) bool {
	for ; f != nil; f = f.Parent() {
		g := f
		if o := g.Origin(); o != nil {
			g = o
		}
		if g.Pkg != nil && g.Pkg.Pkg.Path() == Path {
			return true
		}
	}
	return false
}

// SegsField is which field of lp.Written holds the address written at.
func SegsField() int {
	t := reflect.TypeOf(lp.Written{})
	off := unsafe.Offsetof(lp.Written{}.Segs)
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).Offset == off {
			return i
		}
	}
	panic("pkglp: lp.Written has no field at the offset of Segs")
}
