// Package trigger is the ECA core: it observes the entity-viff, matches triggers
// against each change, gates the ones that match, and fires their actions. This is
// the loop that makes SDLC flows *emergent* — no one authors the path; it falls
// out of triggers reacting to state that other actions write.
//
// Two grammars carry the whole model, and keeping them apart is the point:
//
//	Match   — POINT-IN-TIME: which entities satisfy this right now. The atom, and the
//	          leaf of every Formula. A Subject and a flow address are bare Matches.
//	Formula — a Match asked of the viff instance's evolution: at two revisions for a cause (`on`),
//	          at one for a condition (`when`). Nothing composes it over time.
//
// Name entities at an instant → a Match; ask one of the store as it moves → a Formula. See
// docs/trigger-model.md.
//
// WHERE THINGS ARE. What a rule is, and each thing the engine does with one, lives in a package below this one;
// each states the promise it keeps in its package comment. In the order a firing meets them:
//
//	rules, condition, gate, action, match, refs, ids, strata   the charter as data
//	edge      SELECT  the subjects a rule names at a commit, once per commit
//	asking    ASK     one verdict from a rule's gates
//	apply     APPLY   the action, its claim taken before anything is written
//	claims    CLAIM   one holder per (chain, subject), durable
//	flow      TRACK   live tasks; one caller takes each end
//	hook      PAY     what the rule owes on that end
//	parking, suspend  work held by a suspension
//	writes, causal, trouble, firing, send, advise, flowtree
//
// A TASK AND A TASK IN A RULE. flow knows tasks and nothing of rules: a task run by hand and one
// a rule spawned are tracked and retired alike. What makes a task part of a rule is its chain,
// the address of the action that spawned it, and only hook reads that, to find what is owed.
//
// This package is what joins them, and what is left when they are taken away:
//
// OPEN. An engine takes no task's end and arms no rule until it is open: its charter restored,
// the tasks the last viff left it handed over, its parked launches restored and its claims
// settled (open.go). Opening is this package's alone.
//
// The charter's life: installing and vetting rules and levels, following the charter in the
// store, the watches each rule reads through, and reconciling them (trigger_api.go, stratum.go,
// follow.go, watches.go, reconcile.go).
//
// And the firing itself, which is the sequence edge, asking, apply (fire.go), with the engine's
// side of a suspension (holds.go).
//
// The import test (layering_test.go) holds the packages to this shape.
package trigger
