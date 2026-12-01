package systems

// The systems/verbs facts the docs tables and the viff.dev landing show are generated from the
// embedded documents in this package — the same ones viff serves at `mirror.systems.<name>` —
// so nothing is hand-typed or able to drift. `make generate` runs this; `make check-generate`
// fails if docs/_data/systems.json is stale (it is listed in GEN_FILES).
//
//go:generate go run go.viff.dev/viff/scripts/gensystems
