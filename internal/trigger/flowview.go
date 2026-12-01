package trigger

import (
	"slices"

	"go.viff.dev/viff/internal/trigger/flowtree"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
)

// FlowTreesAcross is the flow trees over every engine a request may see (treesAcross).
func FlowTreesAcross(engines []*Engine, m match.Match, active *bool) []flowtree.Tree {
	views := make([]*flowtree.View, len(engines))
	for i, e := range engines {
		views[i] = e.tree
	}
	return flowtree.Across(views, m, active)
}

// FlowTrees renders the flow tree of every subject the address selects, as this engine alone
// sees it. FlowTreesAcross is the same over every engine a request may see.
func (e *Engine) FlowTrees(m match.Match) []flowtree.Tree {
	return flowtree.Across([]*flowtree.View{e.tree}, m, nil)
}

// Covering is the suspensions that would hold this engine's rules about a subject: for each
// installed rule whose subject could select it — by address, since a suspension covers by address
// and a payload predicate would only say whether the rule selects it now — what holds that rule's
// work about it, asked with authority as a firing asks. A subject with no work yet is held by
// these as much as one with work.
func (e *Engine) Covering(subj entity.Ref) []string {
	e.trigMu.Lock()
	trigs := slices.Clone(e.triggers)
	e.trigMu.Unlock()
	var out []string
	for _, t := range trigs {
		if t.Condition.Subject.IsEmpty() || !t.Condition.Subject.MatchRef(subj) {
			continue
		}
		for _, id := range e.holding(t.Name, subj) {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	slices.Sort(out)
	return out
}

// triggerNamed looks a trigger up by name — the root segment of a chain, which is what makes
// a chain a lookup key into the charter rather than an opaque label.
func (e *Engine) triggerNamed(name string) (rules.Trigger, bool) {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	for _, t := range e.triggers {
		if t.Name == name {
			return t, true
		}
	}
	return rules.Trigger{}, false
}
