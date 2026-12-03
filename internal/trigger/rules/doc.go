// Package rules is the rule itself: a condition, gates, and an action, with what is done when a gate
// refuses (onDenied) beside the action. It holds the static analysis of one rule and nothing that
// runs: it imports no package that holds runtime state.
package rules
