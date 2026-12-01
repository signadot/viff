package trigger

import (
	"go.viff.dev/viff/internal/trigger/advise"
	"go.viff.dev/viff/internal/trigger/rules"
)

// adviseDeriveClobber names the field one rule DERIVES and another rule PATCHES at the same
// address — the shape that quietly resets a flow every time the charter is installed.
//
// AN INSTALL IS A RE-FIRE. Installing a charter evaluates its rules against what is already
// there, which is what makes an install act on the world rather than only on what happens next,
// and is correct. A derive is a tony patch merged at depth, so it overwrites exactly the fields
// it names and leaves the rest — which means a derive naming a field ANOTHER rule owns rewrites
// that field on every install, over whatever the flow had reached:
//
//	after installing the record rule and landing 131      131 records, reviewed: pending
//	after setting every record to reviewed: baseline      131 baseline
//	after installing the FULL charter (rule 1 unchanged)  1 baseline, 85 pending, 46 gathered
//
// Nothing failed there; the derive simply wrote `reviewed: pending` over `reviewed: baseline` at
// every address, and `reviewed` was the flow's latch (git-issue 2c6z0ahwh12kraxbgnn0). Any
// charter edit — adding a rule, fixing a prompt — goes through the same path.
//
// IT IS A STATIC QUESTION, which is that issue's own conclusion: the derive's address and the
// other rule's subject are both known at install, and so are the field names on each side. What
// it cannot know is which of the two the author meant, so it is a note.
//
// THE REMEDY THE NOTE POINTS AT is not "stop deriving": it is for the derive to state only the
// facts it owns and for the flow to start on an ABSENCE — `!not.has-path reviewed` rather than a
// written `pending`. An absence is nobody's to overwrite, and it survives a restart where
// `!not {x: null}` would not.
func (e *Engine) adviseDeriveClobber(t rules.Trigger) []string {
	var out []string
	installed := e.Triggers()
	// Both directions, because either rule may be the one arriving: this rule's derive over an
	// installed rule's patch, and an installed rule's derive over this one's patch.
	out = append(out, advise.Clobber(t, installed)...)
	for _, other := range installed {
		if other.Name == t.Name {
			continue
		}
		out = append(out, advise.Clobber(other, []rules.Trigger{t})...)
	}
	return out
}
