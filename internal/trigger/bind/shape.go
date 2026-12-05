// Package bind is what the reconciler (internal/trigger/obligation) is given at the switch:
// a real rule, the runners and the asks, behind the interfaces it asks through. So far it is
// the first of them only: a rule's shape.
package bind

import (
	"fmt"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/rules"
)

// ShapeOf is the shape of a rule as the walk reads it: its gates by name, and for each action
// whether it writes, whether it spawns, its sequence and its hooks. A rule the walk has no row
// for is refused, with the reason: that is a rule the queue's check rejects.
//
// A position writes where it patches its subject or derives: the derives are carried by the
// mark of the position's write.
func ShapeOf(t rules.Trigger) (*obligation.Shape, error) {
	s := &obligation.Shape{Action: actionOf(&t.Action), OnDenied: actionOf(t.OnDenied)}
	seen := map[string]bool{}
	for _, g := range t.AllGates() {
		name := g.NameIn(t.Name)
		if seen[name] {
			return nil, fmt.Errorf("rule %s: two gates are named %q, and an ask is named by its gate", t.Name, name)
		}
		seen[name] = true
		// A gate that does not block asks nobody: it passes without an ask, as today.
		if m, err := g.ModeOf(); err == nil && !m.Blocks() {
			continue
		}
		s.Gates = append(s.Gates, name)
	}
	if err := s.Check(); err != nil {
		return nil, fmt.Errorf("rule %s: %w", t.Name, err)
	}
	return s, nil
}

func actionOf(a *action.Action) *obligation.Action {
	if a == nil {
		return nil
	}
	out := &obligation.Action{
		Writes: a.Patch != nil || a.Derive != nil, Spawns: a.Spawn != nil,
		OnDone: actionOf(a.OnDone), OnFailed: actionOf(a.OnFailed), OnCancelled: actionOf(a.OnCancelled),
	}
	for i := range a.Seq {
		out.Seq = append(out.Seq, actionOf(&a.Seq[i]))
	}
	return out
}
