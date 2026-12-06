// Package lease is the code the model in lease/libproof is of, instrumented
// with lp. It is written to be read by the static reader's test, and has in
// it, on purpose, one of each thing the reader should report:
//
//   - Take is as the model says;
//   - Drop does not say it has let go in memory, and writes the store a
//     second time at an address that is no declared fact's;
//   - Again takes one of two steps, by a branch, and what follows the branch
//     is the code of whichever it took: so Renew is found to say it holds the
//     lease, which the model's Renew does not, and not to write the store,
//     which the model's does;
//   - Forget changes a fact in no step;
//   - by takes a step it is handed, which cannot be read.
package lease

import (
	"go.viff.dev/viff/internal/lp"

	lplease "go.viff.dev/viff/internal/lp/static/testdata/lease/libproof"
)

// Store is a store of a kind: it tells lp of each write, once, here.
type Store struct{ kept map[string]bool }

// Write is one write to the store.
type Write struct {
	At    []string
	Value bool
}

// Write writes, and tells lp.
func (st *Store) Write(w Write) {
	at := lp.Place()
	st.kept[w.At[len(w.At)-1]] = w.Value
	lp.Wrote(lp.Written{Place: at, Segs: w.At})
}

// Ref is the address a lease is kept at.
func Ref(id string) []string { return []string{"lease", id} }

func init() {
	lp.Bind(lplease.Held, Ref, func(w lp.Written) (lplease.Key, bool, bool) {
		if len(w.Segs) != 2 || w.Segs[0] != "lease" {
			return "", false, false
		}
		return lplease.Key(w.Segs[1]), w.Field("") == "true", true
	})
}

// Keeper holds leases.
type Keeper struct {
	st      *Store
	holding map[string]bool
}

// Take takes a lease. The address is built here and written two calls down.
func (k *Keeper) Take(id string) {
	defer lplease.Take.Begin(lplease.Key(id)).End()
	k.put(Ref(id), true)
	k.holding[id] = true
	lplease.Holder.Set(lplease.Key(id), true)
}

// Drop lets a lease go.
func (k *Keeper) Drop(id string) {
	sp := lplease.Drop.Begin(lplease.Key(id))
	k.put(Ref(id), false)
	k.st.Write(Write{At: []string{"audit", id}, Value: true})
	delete(k.holding, id)
	sp.End()
}

// Again takes a lease, or renews one it holds.
func (k *Keeper) Again(id string, renew bool) {
	var sp lp.Span
	if renew {
		sp = lplease.Renew.Begin(lplease.Key(id))
	} else {
		sp = lplease.Take.Begin(lplease.Key(id))
	}
	defer sp.End()
	k.holding[id] = true
	lplease.Holder.Set(lplease.Key(id), k.holding[id])
}

// Forget says the keeper holds nothing, in no step.
func (k *Keeper) Forget(id string) {
	lplease.Holder.Set(lplease.Key(id), false)
}

// by takes whichever step it is handed.
func (k *Keeper) by(step lp.StepOf[lplease.Lease, lplease.Key], id string) {
	step.Begin(lplease.Key(id)).End()
}

func (k *Keeper) put(at []string, v bool) { k.st.Write(Write{At: at, Value: v}) }
