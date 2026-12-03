package trigger

import (
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/internal/trigger/vet"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/runner"
)

// Check answers whether one package's levels and rules would install, without installing them.
//
// It is the charter check's half that needs no engine (internal/viffd/chartercheck.go): the
// checks an install makes of a stratum and of a rule (package vet), against the package's
// address and what it declares it reads. The rules face the file's levels and not whatever
// stood; each rule is vetted as an install vets it, reading the store as the installer.
//
// It answers the first refusal, as an install does, and the rules that would be HELD: installed
// but waiting for a stratum the file does not declare, which an install admits and says.
//
// offer is what the install checks a spawn against (Engine.SetOfferCheck), nil for none, so a
// spawn no runner takes is refused here as the install refuses it. runners is what the vet makes
// of a spawn no runner offers at all: RunnersChecked refuses it, as an install does;
// RunnersToCome holds it, as a restore places a rule before the runners are known, for a check
// against a viff instance whose runners are not up yet.
func Check(store entity.Store, confine match.Subtree, reads []match.Subtree, as string, strata []strata.Stratum, rules []rules.Trigger,
	offer func(runner.Launch) error, runners Runners) (held []string, err error) {
	why, err := CheckHeld(store, confine, reads, as, strata, rules, offer, runners)
	if err != nil {
		return nil, err
	}
	for _, t := range rules {
		if _, ok := why[t.Name]; ok {
			held = append(held, t.Name)
		}
	}
	return held, nil
}

// CheckHeld is Check that also says, for each rule that would be held, what it waits for
// (vet.Held).
func CheckHeld(store entity.Store, confine match.Subtree, reads []match.Subtree, as string, strata []strata.Stratum, rules []rules.Trigger,
	offer func(runner.Launch) error, runners Runners) (held map[string]string, err error) {
	return vet.Held(store, confine, reads, as, strata, rules, offer, runners)
}
