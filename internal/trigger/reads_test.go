package trigger

import (
	"testing"

	"go.viff.dev/viff/internal/trigger/match"
)

// A READ MAY NAME VIFF'S OWN HALF, where a charter may not be installed: a read writes nothing.
// An empty address is still refused, since it reads the whole viff.
func TestAReadMayNameViffsOwnHalf(t *testing.T) {
	if _, err := match.ParseReads([]string{"mirror.gate.question"}); err != nil {
		t.Errorf("a read of viff's half was refused: %v", err)
	}
	if _, err := match.ParseAt("mirror.gate.question"); err == nil {
		t.Error("a charter could be installed in viff's half")
	}
	if _, err := match.ParseReads([]string{""}); err == nil {
		t.Error("an empty read was accepted")
	}
}
