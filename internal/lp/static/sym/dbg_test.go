package sym_test

import (
	"os"
	"testing"

	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/sym/symtest"
)

func TestDump(t *testing.T) {
	n := os.Getenv("SYM_DUMP")
	if n == "" {
		t.Skip()
	}
	fn := findFunc(program(t), n)
	fn.WriteTo(os.Stdout)
	_ = ssa.NaiveForm
}

// TestWhy lists, for each function by hand, what the evaluation could not
// see into at the greatest width.
func TestWhy(t *testing.T) {
	if os.Getenv("SYM_WHY") == "" {
		t.Skip()
	}
	for _, en := range symtest.Hand {
		bt, err := build(t, findFunc(program(t), en.Name), en.Kind, 16, nil)
		if err != nil {
			t.Errorf("%s: %v", en.Name, err)
			continue
		}
		seen := map[string]int{}
		for _, in := range bt.ev.Inputs {
			seen[in.What]++
		}
		if len(seen) > 0 {
			t.Logf("%-10s %v", en.Name, seen)
		}
	}
}
