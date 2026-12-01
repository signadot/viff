// Package claims is the durable half of what a firing owes.
//
// CLAIM: one claim per (chain, subject), taken atomically in the store at an address the engine's
// own ids name. Of two firings that race, exactly one takes it. It stands until released, across
// a restart: it is how the next viff knows an end was still owed (package hook).
package claims
