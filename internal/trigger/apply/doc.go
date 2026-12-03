// Package apply runs an action about a subject.
//
// APPLY: an action that spawns a task whose end something is owed on (a hook, a sequence) takes
// the claim on (chain, subject) BEFORE it writes anything. A firing that loses the claim writes
// nothing and starts nothing. So whatever a firing wrote, the claim for its end is already in
// the store, and package hook can find it after a restart. A launch a suspension holds is
// handed to Park with its claim still taken.
package apply
