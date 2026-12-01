// Package trigger is the ECA core: it observes the entity-viff, matches triggers
// against each change, gates the ones that match, and fires their actions. This is
// the loop that makes SDLC flows *emergent* — no one authors the path; it falls
// out of triggers reacting to state that other actions write.
//
// Two grammars carry the whole model, and keeping them apart is the point:
//
//	Match   — POINT-IN-TIME: which entities satisfy this right now. The atom, and the
//	          leaf of every Formula. A Subject and a flow address are bare Matches.
//	Formula — a Match asked of the viff instance's evolution: at two revisions for a cause (`on`),
//	          at one for a condition (`when`). Nothing composes it over time.
//
// Name entities at an instant → a Match; ask one of the store as it moves → a Formula. See
// docs/trigger-model.md.
package trigger

import (
	"strings"

	"go.viff.dev/viff/pkg/entity"
)

// readField is the value at a dotted field path in v, nil where anything along it is missing.
func readField(v entity.Payload, path string) entity.Payload {
	for _, seg := range strings.Split(path, ".") {
		v = entity.Get(v, seg)
	}
	return v
}

// Action is what a trigger does when it fires
