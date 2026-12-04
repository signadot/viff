package lp

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
)

// Step is one thing that may happen. Do changes the state as the step would,
// and answers whether the step can happen; it is always given a copy.
type Step[S any] struct {
	Name string
	By   string // where it runs: a process's name, or "assumed"
	Do   func(*S) bool
	proc *Process
	from *Party // for an assumed step: whose it is supposed to be, or nil for whoever the concern is joined with
}

// StepOf is a step of a model about things named by a K: what the code calls
// to say it is taking the step about one of them.
type StepOf[S any, K comparable] struct{ *Step[S] }

func methodName(method any) string {
	name := runtime.FuncForPC(reflect.ValueOf(method).Pointer()).Name()
	return strings.TrimSuffix(name[strings.LastIndex(name, ".")+1:], "-fm")
}

// NewStep makes a step of a method, named for the method, and says where it
// runs. A step runs only while its process is alive, and the one that is in;
// nobody writes that into the method.
//
//	// TakeEnd: the record is terminal and the task is live. Remove it from Live.
//	func (s *Task) TakeEnd() bool {
//		when := s.Record.Terminal() && s.Live != NotLive
//		s.Live = NotLive
//		return when
//	}
//
//	var TakeEnd = lp.NewStep(Runs, Engine, (*Task).TakeEnd)
func NewStep[S any, K comparable](of Thing[S, K], p AnyProcess, method func(*S) bool) StepOf[S, K] {
	return StepOf[S, K]{&Step[S]{Name: methodName(method), By: p.process().Name, Do: method, proc: p.process()}}
}

// Assumed makes a step that is not this concern's to take: what it supposes
// another does (Model.Assumes). It runs nowhere in this concern's code.
func Assumed[S any, K comparable](of Thing[S, K], method func(*S) bool) StepOf[S, K] {
	return StepOf[S, K]{&Step[S]{Name: methodName(method), By: "assumed", Do: method}}
}

// Party is somebody a concern supposes things of: its task, its charter. The
// concern that supposes declares it, and the model that is that somebody
// says so (Model.As).
type Party struct{ What string }

// NewParty declares one.
func NewParty(what string) *Party { return &Party{what} }

// AssumedOf makes a step that is not this concern's to take and says whose it
// is. Joined with a model that stands as that party, it is what this concern
// supposes of it, and is checked against what that model does. Joined with
// any other, it is still only supposed, and is taken as it is when this
// concern is explored alone: a firing joined with its task goes on supposing
// what it supposes of its charter.
func AssumedOf[S any, K comparable](of Thing[S, K], from *Party, method func(*S) bool) StepOf[S, K] {
	return StepOf[S, K]{&Step[S]{Name: methodName(method), By: "assumed", Do: method, from: from}}
}

// Steps is steps as a model lists them.
func Steps[S any, K comparable](steps ...StepOf[S, K]) []*Step[S] {
	out := make([]*Step[S], len(steps))
	for i, st := range steps {
		out[i] = st.Step
	}
	return out
}

func (st *Step[S]) markName() string { return st.Name }
func (st *Step[S]) markOf() string   { return reflect.TypeFor[S]().String() }

// TODO is lp.TODO said by the code under test, of the one thing named by key:
// here this step leaves the model, which is supposed right for now.
func (st StepOf[S, K]) TODO(key K, reason string) {
	if On {
		emitOf(st.markOf(), "todo", st.Name, fmt.Sprint(key), reason)
	}
}

// A Span is one taking of a step by the code, from Begin to End.
type Span struct {
	step, key, of string
}

// Begin says the code is taking this step, about the one named by key. Every
// change of a fact made by this goroutine until End belongs to the step.
//
//	defer tasklp.TakeEnd.Begin(run).End()
func (st StepOf[S, K]) Begin(key K) Span {
	k := fmt.Sprint(key)
	if On {
		emitOf(st.markOf(), "begin", st.Name, k, nil)
		beginReads(st.Name, any(key))
	}
	return Span{st.Name, k, st.markOf()}
}

// Cancel says the step was not taken after all: the code found, having begun,
// that it could not be. A claim somebody else already holds, say.
func (sp Span) Cancel() {
	if On {
		emitOf(sp.of, "cancel", sp.step, sp.key, nil)
		endReads(false)
	}
}

// End says the step is taken.
func (sp Span) End() {
	if On {
		emitOf(sp.of, "end", sp.step, sp.key, nil)
		endReads(true)
	}
}

// Statement is something true of every state the steps can reach.
type Statement[S any] struct {
	Name  string
	Holds func(S) bool
}

// Always makes a statement of a method that answers whether it holds.
func Always[S any](holds func(S) bool) Statement[S] {
	name := runtime.FuncForPC(reflect.ValueOf(holds).Pointer()).Name()
	name = strings.TrimSuffix(name[strings.LastIndex(name, ".")+1:], "-fm")
	return Statement[S]{Name: name, Holds: holds}
}

// Implies is "when a, then b": how most statements read.
func Implies(a, b bool) bool { return !a || b }

// New says one of these processes has come to be, named by key: an engine is
// made. What an earlier one of that name held in memory is gone.
func (p ProcessOf[K]) New(key K) {
	if On {
		emit(0, "new", p.Name, fmt.Sprint(key), nil)
	}
}

// Gone says the one named by key is no more, and its memory with it.
func (p ProcessOf[K]) Gone(key K) {
	if On {
		emit(0, "gone", p.Name, fmt.Sprint(key), nil)
	}
}

// Gone says the process p that the thing named by key was in is no more, as
// far as that thing goes: the daemon that was following a task, say, where
// there is one daemon and so nothing to name it by. What p held of the thing
// in memory is lost.
func Gone[S any, K comparable](of Thing[S, K], key K, p AnyProcess) {
	if On {
		emit(0, "gone", p.process().Name, fmt.Sprint(key), nil)
	}
}

// Under says the thing named by key is now held by the process named by
// holder: a run of a task by the engine that fired it, or that attached it
// after a restart. What becomes of the holder then happens to it too.
func Under[S any, K, PK comparable](of Thing[S, K], key K, p ProcessOf[PK], holder PK) {
	if On {
		emit(0, "under", "", fmt.Sprint(key), fmt.Sprint(holder))
	}
}

// Proc is the process the step's code runs in; nil for the world's and for
// another concern's.
func (st *Step[S]) Proc() *Process { return st.proc }
