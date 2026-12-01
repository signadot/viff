package rules

import "go.viff.dev/viff/internal/trigger/match"

// Detached is the rule with every document it holds copied: its patches, its predicates, what
// its spawns carry. Nothing reachable from the copy is reachable from the rule.
//
// The engine's rules are read by many firings at once and are never written. Encoding one
// writes to it (match.Detached says how), so whoever needs a rule as a document takes a detached
// copy and encodes that, and every rule the engine hands out is one.
func (t Trigger) Detached() Trigger { return match.Detached(t) }
