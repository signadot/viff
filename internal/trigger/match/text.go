package match

import (
	"fmt"
	"strings"

	"go.viff.dev/viff/pkg/codec"
)

// subjectText / matchesText / strataText render for error messages only.
func SubjectText(m Match) string {
	if s, ok := m.Address(); ok {
		return s
	}
	// A PATH renders as the address it is, never as the Go map holding it.
	if segs := m.Segs(); len(segs) > 0 {
		out := strings.Join(segs, ".")
		if p := m.Predicate(); p != nil {
			out += " " + matchText(map[string]any{KeyValue: p})
		}
		return out
	}
	return matchText(map[string]any(m))
}

// matchText renders a match pattern the way the charter that declared it is written, so
// the operator can compare the message against their own file rather than translate Go's
// map formatting back into tony.
func matchText(m map[string]any) string {
	b, err := codec.Marshal(m, codec.Tony)
	if err != nil {
		return fmt.Sprintf("%v", m)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}
