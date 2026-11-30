package rules

import (
	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/pkg/launch"
)

// asSubject says whether an action, or anything it runs after, spawns `as: subject`.
func asSubject(a *action.Action) bool {
	if a == nil {
		return false
	}
	if a.Spawn != nil && a.Spawn.As == launch.AsSubject {
		return true
	}
	for i := range a.Seq {
		if asSubject(&a.Seq[i]) {
			return true
		}
	}
	for _, h := range []*action.Action{a.OnDone, a.OnFailed, a.OnCancelled} {
		if asSubject(h) {
			return true
		}
	}
	return false
}
