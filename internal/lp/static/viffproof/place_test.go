// Package viffproof points the prover at viff's own marked code.
package viffproof

import (
	"testing"
	"time"

	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/prove"
	"go.viff.dev/viff/internal/lp/static/vocab"
	"go.viff.dev/viff/internal/trigger/design/firing"
)

// The engine's Place, read from its source, is the model's Place.
func TestPlaceIsTheModelsPlace(t *testing.T) {
	began := time.Now()
	prog, err := load.Load("../../../..", "proof", "./internal/trigger/design/firing/", "./internal/trigger/obligation/")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("loaded in %s", time.Since(began).Round(time.Millisecond))
	voc, breaches := vocab.Read(prog)
	for _, b := range breaches {
		t.Errorf("breach: %s", b)
	}
	sys, err := prove.Compile(prog, firing.Model())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compiled at %s", time.Since(began).Round(time.Millisecond))
	sys.From = []string{"Place"}
	sys.Marked = []string{"Rec", "At", "Out", "Runner", "Susp", "Cancelled"}
	fs, takings, err := sys.Code(voc)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d takings read, %d findings, %d reads marked, at %s", takings, len(fs), sys.Reads, time.Since(began).Round(time.Millisecond))
	for _, u := range sys.Unread {
		t.Logf("unread: %s", u)
	}
	for _, iv := range sys.Invariants {
		t.Logf("invariant: %+v", iv)
	}
	for _, f := range fs {
		t.Errorf("\n%s", sys.Explain(f))
	}
}
