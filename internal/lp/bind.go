package lp

// Bind says which writes to the store are a fact: the function that builds
// the fact's address, and how a write is read as the fact.
//
//	lp.Bind(tasklp.Claim, mirror.ClaimRef, func(w lp.Written) (tasklp.RunKey, bool, bool) { ... })
//
// builder is the function of the code that makes the address a fact of this
// kind is kept at, from what names it. It is not called here. It is what a
// reader of the source goes by: a step whose code builds an address with it
// is a step that may write the fact. read is what a recording goes by: given
// a write the store has committed, whether it is this fact, about which one,
// and to what value.
//
// The two are said side by side and nothing yet checks that they agree: that
// every write read as the fact was at an address the builder built.
func Bind[S any, K, T comparable](f *Fact[S, K, T], builder any, read func(w Written) (key K, v T, is bool)) {
	OnWrite(func(w Written) {
		if key, v, is := read(w); is {
			f.SetAt(w.Place, key, v)
		}
	})
}
