// Package flow is the live tasks of one engine and nothing about rules.
//
// TRACK: a task tracked here is live until its record reaches a terminal status; then it is
// retired by whoever sees that first, and Retire answers true to exactly one caller. That caller
// alone takes the task's end (Tracker.Pay). The package does not know what is owed on an end, or
// whether anything is: a task run by hand and a task a rule spawned are the same here, and the
// difference is entirely in what the payer finds at the task's chain (package hook).
//
// The registry also owns the engine's standing as far as work goes: closing, halted, the reason
// work was dropped, and the count of ends still being taken. Whether the engine is open yet is
// the root package's, which tells the tracker through IsOpen and AwaitOpen.
//
// It imports no package that knows a rule: the import test in the root package holds it to that.
package flow
