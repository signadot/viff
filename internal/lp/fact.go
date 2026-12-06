package lp

import (
	"encoding/json"
	"fmt"
	"reflect"
	"unsafe"
)

// A Process is something that can die and start again, taking its memory with it.
type Process struct {
	Name string
	// In is the process this one runs inside, if it says: an engine in a
	// viffd. When that one goes, this one goes with it. When this one goes,
	// that one stays, with what it holds.
	In *Process
}

// World is where a step runs that is nobody's in this system: a task ending
// where it runs, a network parting.
var World = &Process{Name: "world"}

// AnyProcess is a process, with or without the type of what names one of it.
type AnyProcess interface{ process() *Process }

func (p *Process) process() *Process { return p }

// ProcessOf is a process of which there are several, each named by a K: the
// engine of each package.
type ProcessOf[K comparable] struct{ *Process }

// NewProcess declares a process of which there are several, each named by a
// K, and the process each runs inside, if any.
func NewProcess[K comparable](name string, in AnyProcess) ProcessOf[K] {
	p := &Process{Name: name}
	if in != nil {
		p.In = in.process()
	}
	return ProcessOf[K]{p}
}

// within reports whether p is q, or runs inside it.
func (p *Process) within(q *Process) bool { return p != nil && (p == q || p.In == q) }

// named reports whether p, or the process it runs inside, has this name.
func (p *Process) named(name string) bool {
	return p != nil && (p.Name == name || (p.In != nil && p.In.Name == name))
}

// Thing says what a model is about: its state is an S, and one of them is
// named by a K. Every fact and step of the model is declared of it, so that
// the code names the one it means by a K and by nothing else.
type Thing[S any, K comparable] struct{ What string }

// About declares what a model is about.
//
//	type Run string
//	var Runs = lp.About[Task, Run]("a run of a task")
func About[S any, K comparable](what string) Thing[S, K] { return Thing[S, K]{what} }

// Kind is where a fact lives and, for one in memory, what losing it means.
type Kind int

const (
	KindStore      Kind = iota // durable: survives every process
	KindRebuilt                // in memory; can be had again from the store
	KindDisposable             // in memory; losing it loses nothing anybody is owed
	KindOwed                   // in memory; losing it loses an obligation, carried by a fact in the store
	KindOutside                // another system's, or the world's: not this model's to keep
	KindGhost                  // not in the system: what a statement needs to remember
	KindAlive                  // a process is running: its memory is there to hold anything
)

// InMemory reports whether a fact of this kind is lost with its process.
func (k Kind) InMemory() bool {
	return k == KindRebuilt || k == KindDisposable || k == KindOwed || k == KindAlive
}

func (k Kind) String() string {
	return [...]string{"store", "rebuilt", "disposable", "owed", "outside", "ghost", "alive"}[k]
}

// Fact is one piece of state, of type T, in a model whose state is S.
type Fact[S any, K comparable, T comparable] struct {
	name    string
	get     func(*S) *T
	kind    Kind
	proc    *Process
	carrier AnyFact[S]
}

// AnyFact is a fact without its type: what the tools need of one.
type AnyFact[S any] interface {
	Name() string
	Kind() Kind
	Process() *Process       // whose memory, for a fact in memory
	Carrier() AnyFact[S]     // for an Owed fact, the fact in the store that carries the debt
	Value(s *S) any          // what it is in s
	Zero(s *S)               // lose it
	IsZero(s *S) bool        // it is lost, or was never set
	Same(a, b *S) bool       // it is the same in both
	Copy(from, to *S)        // make it in to what it is in from
	put(s *S, raw []byte)    // set it from a marker's value
	assign(s *S, v any) bool // set it to a value of its own type
}

func declare[S any, K comparable, T comparable](k Kind, p AnyProcess, get func(*S) *T, carrier AnyFact[S]) *Fact[S, K, T] {
	f := &Fact[S, K, T]{name: fieldName(get), get: get, kind: k, carrier: carrier}
	if p != nil {
		f.proc = p.process()
	}
	return f
}

// Alive declares the fact that p is running. Nobody writes the steps that
// change it: a crash of p loses it with the rest of p's memory, and a new p
// comes to be with it true and nothing else (Model.AllSteps). What a new p
// then does to have its memory again is the model's to say.
func Alive[S any, K comparable](of Thing[S, K], p AnyProcess, get func(*S) *bool) *Fact[S, K, bool] {
	return declare[S, K, bool](KindAlive, p, get, nil)
}

// Store declares a fact in the store.
func Store[S any, K comparable, T comparable](of Thing[S, K], get func(*S) *T) *Fact[S, K, T] {
	return declare[S, K, T](KindStore, AnyProcess(nil), get, nil)
}

// Rebuilt declares a fact in p's memory that can be had again from the store.
func Rebuilt[S any, K comparable, T comparable](of Thing[S, K], p AnyProcess, get func(*S) *T) *Fact[S, K, T] {
	return declare[S, K, T](KindRebuilt, p, get, nil)
}

// Disposable declares a fact in p's memory whose loss loses nothing anybody is owed.
func Disposable[S any, K comparable, T comparable](of Thing[S, K], p AnyProcess, get func(*S) *T) *Fact[S, K, T] {
	return declare[S, K, T](KindDisposable, p, get, nil)
}

// Owed declares a fact in p's memory whose loss would lose an obligation, and
// the fact in the store that carries it. Wherever the fact is set, the carrier is.
func Owed[S any, K comparable, T comparable](of Thing[S, K], p AnyProcess, get func(*S) *T, carrier AnyFact[S]) *Fact[S, K, T] {
	return declare[S, K, T](KindOwed, p, get, carrier)
}

// OutsideFact declares a fact that is another system's or the world's.
func OutsideFact[S any, K comparable, T comparable](of Thing[S, K], get func(*S) *T) *Fact[S, K, T] {
	return declare[S, K, T](KindOutside, AnyProcess(nil), get, nil)
}

// GhostFact declares a fact that is not in the system at all.
func GhostFact[S any, K comparable, T comparable](of Thing[S, K], get func(*S) *T) *Fact[S, K, T] {
	return declare[S, K, T](KindGhost, AnyProcess(nil), get, nil)
}

func (f *Fact[S, K, T]) Name() string        { return f.name }
func (f *Fact[S, K, T]) Kind() Kind          { return f.kind }
func (f *Fact[S, K, T]) Process() *Process   { return f.proc }
func (f *Fact[S, K, T]) Carrier() AnyFact[S] { return f.carrier }
func (f *Fact[S, K, T]) Value(s *S) any      { return *f.get(s) }
func (f *Fact[S, K, T]) Zero(s *S)           { var z T; *f.get(s) = z }
func (f *Fact[S, K, T]) IsZero(s *S) bool    { var z T; return *f.get(s) == z }
func (f *Fact[S, K, T]) Same(a, b *S) bool   { return *f.get(a) == *f.get(b) }
func (f *Fact[S, K, T]) Copy(from, to *S)    { *f.get(to) = *f.get(from) }
func (f *Fact[S, K, T]) put(s *S, raw []byte) {
	var v T
	if json.Unmarshal(raw, &v) == nil {
		*f.get(s) = v
	}
}

// Set says the fact, for the one named by key, is now v. It is the marker: the
// code calls it where the fact changes.
func (f *Fact[S, K, T]) assign(s *S, v any) bool {
	t, ok := v.(T)
	if ok {
		*f.get(s) = t
	}
	return ok
}

func (f *Fact[S, K, T]) markName() string { return f.name }
func (f *Fact[S, K, T]) markOf() string   { return reflect.TypeFor[S]().String() }

// TODO is lp.TODO said by the code under test, of the one thing named by key:
// here this fact changes as the model does not allow, which is supposed right
// for now.
func (f *Fact[S, K, T]) TODO(key K, reason string) {
	if On {
		emitOf(f.markOf(), "todo", f.name, fmt.Sprint(key), reason)
	}
}

// Saw says the code is reading the fact, about the thing named by key, and
// that v is what it read. It answers v, so that it is written where the
// read is:
//
//	if joblp.Claim.Saw(key, st.claimed[id]) { ... }
//
// Read as source, the result is the fact's value at that moment, whatever
// the expression handed in; run, it is that expression's value.
func (f *Fact[S, K, T]) Saw(key K, v T) T {
	if On {
		sawFact(f.name)
	}
	return v
}

// SawToo is Saw, of a fact seen together with the one read just before it:
// two things one delivery carried, such as the status of a record and the
// run it is of, read off one event. Read as source, both are the facts'
// values at that read's moment, and nothing happens between them.
func (f *Fact[S, K, T]) SawToo(key K, v T) T {
	if On {
		sawFact(f.name)
	}
	return v
}

func (f *Fact[S, K, T]) Set(key K, v T) {
	if On {
		emit(0, "set", f.name, fmt.Sprint(key), v)
	}
}

// Found says the code read the fact, for the one named by key, and found it
// v: what it is now, whoever made it so. Where that is not what the run last
// said of it, somebody else changed it between two looks of the code, and a
// run set beside a model has a change outside any step to explain: by what
// the model supposes others do (Follow).
func (f *Fact[S, K, T]) Found(key K, v T) {
	if On {
		emit(0, "set", f.name, fmt.Sprint(key), v)
	}
}

// SetAt is Set for a write to the store, at the place taken before the write
// was made (Place).
func (f *Fact[S, K, T]) SetAt(place int, key K, v T) {
	if On {
		emit(place, "set", f.name, fmt.Sprint(key), v)
	}
}

// fieldName is the name of the field of S that get reaches: a fact is named
// for where it is kept, so that nothing is named twice.
func fieldName[S any, T any](get func(*S) *T) string {
	var s S
	off := uintptr(unsafe.Pointer(get(&s))) - uintptr(unsafe.Pointer(&s))
	if name, ok := fieldAt(reflect.TypeOf(s), off, reflect.TypeFor[T]()); ok {
		return name
	}
	panic(fmt.Sprintf("lp: a fact of %T must be a field of it", s))
}

func fieldAt(t reflect.Type, off uintptr, want reflect.Type) (string, bool) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Offset == off && f.Type == want {
			return f.Name, true
		}
		if off < f.Offset || off >= f.Offset+f.Type.Size() {
			continue
		}
		in, at, name := f.Type, off-f.Offset, f.Name
		if in.Kind() == reflect.Array { // one of several: Tasks[1].Live
			i := at / in.Elem().Size()
			in, at, name = in.Elem(), at-i*in.Elem().Size(), fmt.Sprintf("%s[%d]", name, i)
			if at == 0 && in == want {
				return name, true
			}
		}
		if in.Kind() == reflect.Struct {
			if sub, ok := fieldAt(in, at, want); ok {
				if in != f.Type {
					return name + "." + sub, true
				}
				return sub, true
			}
		}
	}
	return "", false
}

// Within reports whether p is q, or runs inside it.
func (p *Process) Within(q *Process) bool { return p.within(q) }

// SawAs says the code is reading the fact through a function of it, and
// that got is what it read: where the code does not hold the fact's value
// itself, but something that depends on it.
//
//	if !lp.SawAs(firinglp.Record, key, tasklp.Rec.Terminal, task.TerminalStatus(status)) { return }
//
// Read as source, the result is view applied to the fact at that moment,
// whatever expression is handed in as got; run, it is got.
func SawAs[S any, K comparable, T, U comparable](f *Fact[S, K, T], key K, view func(T) U, got U) U {
	if On {
		sawFact(f.name)
	}
	return got
}
