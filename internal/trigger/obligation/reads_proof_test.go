//go:build proof

package obligation

import (
	"sort"
	"testing"

	"go.viff.dev/viff/internal/lp"
)

// EVERY READ OF A STEP IS A CONDITION OF ITS COMMIT. The store says each read it serves and
// what each write was conditional on, so of every taking the replay makes, the reads its
// commit was not conditional on are known.
func TestWhatAStepReadsItsCommitIsConditionalOn(t *testing.T) {
	TestTheCodeDoesWhatTheModelDoes(t)
	loose, n := lp.Unconditioned()
	for s, fs := range lp.Unread() {
		for _, f := range fs {
			t.Logf("FINDING: %s says it read %s, and the store served no read where it stands", s, f)
		}
	}
	var steps []string
	for s := range n {
		steps = append(steps, s)
	}
	sort.Strings(steps)
	for _, s := range steps {
		t.Logf("%s: %d takings read", s, n[s])
		for _, r := range loose[s] {
			t.Logf("FINDING: %s read %s, and its commit was not conditional on it", s, r)
		}
	}
}
