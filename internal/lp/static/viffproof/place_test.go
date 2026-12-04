// reach's search is random, from math/rand's global source. The lines below let that source be
// seeded, and each proof seeds it before it starts (proved): so a proof takes the same time and
// comes out the same from run to run, whichever proofs ran before it.
//
//go:debug randautoseed=0
//go:debug randseednop=0

// Package viffproof points the prover at viff's own marked code.
package viffproof

import (
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/prove"
	"go.viff.dev/viff/internal/lp/static/vocab"
	"go.viff.dev/viff/internal/trigger/design/kind"
)

// Each step of the engine marked so far, read from its source, is that step of the model.
func TestTheEnginesStepsAreTheModels(t *testing.T) {
	for _, fn := range strings.Fields(steps()) {
		t.Run(fn, func(t *testing.T) { proved(t, fn) })
	}
}

func steps() string {
	if s := os.Getenv("LP_STEPS"); s != "" {
		return s
	}
	return "Place Create leave gate Start Write Derive"
}

func proved(t *testing.T, fn string) {
	seed := int64(1)
	if v := os.Getenv("LP_SEED"); v != "" {
		seed, _ = strconv.ParseInt(v, 10, 64)
	}
	rand.Seed(seed) //nolint:staticcheck // the global source is the one reach draws on
	began := time.Now()
	prog, err := load.Load("../../../..", "proof", "./internal/trigger/design/kind/", "./internal/trigger/obligation/")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("loaded in %s", time.Since(began).Round(time.Millisecond))
	voc, breaches := vocab.Read(prog)
	for _, b := range breaches {
		t.Errorf("breach: %s", b)
	}
	// Four bits say every value the firing model has: a position is at most 3, an
	// outside record's state at most 7, and no counter passes 3.
	defer func(w int) { prove.Width = w }(prove.Width)
	prove.Width = 4
	if w := os.Getenv("LP_WIDTH"); w != "" {
		prove.Width, _ = strconv.Atoi(w)
	}
	t.Logf("%d bits", prove.Width)
	sys, err := prove.Compile(prog, kind.Model())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("compiled at %s", time.Since(began).Round(time.Millisecond))
	sys.From = []string{fn}
	prove.Budget = 60 * time.Second // for a question that must be answered
	sys.Coarse = os.Getenv("LP_COARSE") != ""
	sys.OneByOne = os.Getenv("LP_ONEBYONE") != ""
	sys.Shallow = os.Getenv("LP_SHALLOW") != ""
	sys.Marked = []string{"Rec", "At", "InHook", "Out", "RNew", "ROpen", "RHeld", "ROK", "RBad", "RCanc", "Matches", "Asks", "HasDenied", "Runner", "Holding", "Pending", "Acked", "Skipped", "DNow", "Spawns", "Bare", "Refused", "Canc", "Susp", "Cancelled", "Next", "HasCanc"}
	if m := os.Getenv("LP_MARKED"); m != "" {
		sys.Marked = strings.Fields(m)
	}
	fs, takings, err := sys.Code(voc)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d takings read, %d findings, %d reads marked, at %s", takings, len(fs), sys.Reads, time.Since(began).Round(time.Millisecond))
	// A source that does not build is read as no takings at all: that proves nothing.
	if takings == 0 {
		t.Errorf("no taking was read from %s: it does not build, or it marks no step", fn)
	}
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
