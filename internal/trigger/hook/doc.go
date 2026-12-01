// Package hook pays what a rule's firing owes on a task's end.
//
// PAY: within one process, exactly once per end; across a restart, at least once, and exactly
// once except where the viff went down between a hook's writes and the release of its claim.
// The full statement, and why, is on Payer.
package hook
