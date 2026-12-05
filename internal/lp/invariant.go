package lp

import (
	"fmt"
	"runtime"
)

// Expr is a predicate about the code and about the model, written where
// the code relies on it. It is a function so that it is run only where
// somebody asks: by a build with the proof tag, and never otherwise.
//
//	lp.Invariant(lp.Expr(func() bool { return held == joblp.Held.Now(key) }))
type Expr func() bool

// Invariant says the expression is true whenever the code comes here.
//
// Read as source, it is three things. It is to be shown: from every state
// the model reaches, on every way to this point. Shown, or resting only on
// something the reading cannot see into (a map, a call's answer), it is
// relied on from here on. And where it can be false with nothing unseen to
// blame, it is a finding, and nothing after it is shown.
//
// Run with the proof tag, it is checked, and a false one panics there.
// Without the tag it does nothing, and the expression is not run.
//
// An expression may ask what a fact is in the model (Fact.Now). A run has
// the model's state only where something follows it; where nothing does,
// such an invariant is not checked by the run, and is reported as skipped.
func Invariant(e Expr) {
	if !On {
		return
	}
	where := "?"
	if _, file, line, ok := runtime.Caller(1); ok {
		where = fmt.Sprintf("%s:%d", file, line)
	}
	held, skipped := check(e)
	switch {
	case skipped:
		emit(0, "invariant", where, "", "skipped")
	case held:
		emit(0, "invariant", where, "", "held")
	default:
		emit(0, "invariant", where, "", "failed")
		panic("lp: the invariant at " + where + " does not hold")
	}
}

// noModel is what Now panics with where no model is being followed.
type noModel struct{}

func check(e Expr) (held, skipped bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(noModel); !ok {
				panic(r)
			}
			skipped = true
		}
	}()
	return e(), false
}

// ModelNow, where set, answers what a fact of a thing is in the model as
// it stands, for whoever is following the run beside its model. It is what
// Fact.Now asks.
var ModelNow func(fact, key string) (v any, ok bool)

// Now is the fact's value in the model as it stands: for an Expr.
//
// Read as source, it is the fact at this moment, and a read of it like
// Saw. Run, it is what whoever follows the run holds for that key.
func (f *Fact[S, K, T]) Now(key K) T {
	if ModelNow != nil {
		if v, ok := ModelNow(f.name, fmt.Sprint(key)); ok {
			if t, ok := v.(T); ok {
				return t
			}
		}
	}
	panic(noModel{})
}
