package trigger

import (
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/internal/trigger/vet"
	"go.viff.dev/viff/pkg/task"
)

// The checks an install makes of a rule are package vet's, asked here of what this engine
// holds: its store, its address, what it declares it reads, its levels, and its offer check.

// vet is every check an install makes of a rule, and changes nothing (vet.Charter.Rule). A
// rule that fails one is REFUSED, with the error; one that passes them all is admitted, with
// no hold; and one whose checks cannot all be made yet is HELD, with the cause that can clear
// (reconcile.go).
func (e *Engine) vet(t rules.Trigger, as string, runners Runners) (*cause, error) {
	hold, err := vet.Charter{Store: e.store, Confine: e.confine, Reads: e.Reads(), Strata: e.Strata(),
		Offer: e.offerCheck}.Rule(t, as, runners)
	if err != nil || hold == nil {
		return nil, err
	}
	kind := map[vet.Kind]causeKind{vet.Stratum: causeStratum, vet.Runner: causeRunner, vet.Read: causeRead}[hold.Kind]
	return &cause{kind, hold.Why}, nil
}

// checkLevels is the level discipline, asked of this engine's levels (vet.Charter.Levels).
func (e *Engine) checkLevels(t rules.Trigger) (bool, error) {
	return vet.Charter{Strata: e.Strata()}.Levels(t)
}

// checkReads refuses a rule that reads outside what this engine's package declares
// (vet.Charter.ReadsDeclared).
func (e *Engine) checkReads(t rules.Trigger) error {
	return vet.Charter{Confine: e.confine, Reads: e.Reads()}.ReadsDeclared(t)
}

// CheckAutonomyAnswerers checks each ask row's answerers as a gate's are checked
// (vet.AutonomyAnswerers).
func (e *Engine) CheckAutonomyAnswerers(p task.Autonomy) error {
	return vet.AutonomyAnswerers(e.store, p)
}

// checkStrataSetLocked asks what is about the ordering s is joining (vet.Joins). Called with
// trigMu HELD, so the check and the append or swap that follows it are one step.
func (e *Engine) checkStrataSetLocked(s strata.Stratum, replacing string) error {
	return vet.Joins(e.strata, s, replacing)
}
