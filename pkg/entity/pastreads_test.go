package entity

import (
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"
)

// The answers kept of past reads are bounded by what they weigh, not only by how many: large
// answers push the oldest out, and the newest is kept whatever it weighs.
func TestPastReadsAreKeptByWeight(t *testing.T) {
	big := ir.FromString(strings.Repeat("x", pastReadsWeight/4))
	var p pastReads
	for i := range 10 {
		p.put(atCommit{path: "a", rev: int64(i)}, big)
	}
	if p.held > pastReadsWeight || len(p.keys) != 3 || len(p.at) != 3 || len(p.size) != 3 {
		t.Fatalf("after ten answers of a quarter of the weight each: %d kept, weighing %d of %d", len(p.keys), p.held, pastReadsWeight)
	}
	if _, ok := p.get(atCommit{path: "a", rev: 9}); !ok {
		t.Error("the newest is not kept")
	}
	if _, ok := p.get(atCommit{path: "a", rev: 0}); ok {
		t.Error("the oldest is still kept")
	}
	// One answer heavier than everything allowed is kept alone.
	p.put(atCommit{path: "b", rev: 1}, ir.FromString(strings.Repeat("y", 2*pastReadsWeight)))
	if len(p.keys) != 1 {
		t.Fatalf("%d kept beside one heavier than the bound", len(p.keys)-1)
	}
	// Small answers are still bounded by their number.
	var q pastReads
	for i := range pastReadsKept + 40 {
		q.put(atCommit{path: "c", rev: int64(i)}, ir.FromString("z"))
	}
	if len(q.keys) != pastReadsKept {
		t.Fatalf("%d small answers kept, want %d", len(q.keys), pastReadsKept)
	}
}
