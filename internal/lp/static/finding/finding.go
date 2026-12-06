// Package finding sets three accounts of each step side by side and says
// where they disagree: what the model's method changes, what the code may
// change, and what a recording of the code saw change.
//
// A recording is a floor and the reading a ceiling: the model is right where
// it lies between them. A recording outside the reading means the reading is
// wrong, and is reported as that.
package finding

import (
	"go/types"

	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/model"
	"go.viff.dev/viff/internal/lp/static/site"
	"go.viff.dev/viff/internal/lp/static/summary"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// Kind is a way the accounts disagree.
type Kind int

const (
	// CodeChangesMore: the code may change a fact the model's step does not.
	CodeChangesMore Kind = iota + 1
	// ModelChangesMore: the model's step changes a fact the code is
	// instrumented for, and no path of the step's code changes it.
	ModelChangesMore
	// WritesSomewhere: the code writes the store at an address that could
	// not be followed to a declared fact.
	WritesSomewhere
	// RecordedOutside: a recording saw the step change a fact the reading
	// says it cannot. The reading is wrong.
	RecordedOutside
)

// Finding is one disagreement.
type Finding struct {
	Kind Kind
	Step *vocab.Step
	Fact string          // the fact's name; "" for WritesSomewhere
	Path []*ssa.Function // for what the code may do: one way there
}

// Recorded is what a recording saw: for a step, by name, the names of the
// facts that changed while the code was taking it. A recording knows facts
// and steps by name, which is why this does.
type Recorded map[string]map[string]bool

// ReadRecording reads a recording made by instrumented code (LP_OUT).
func ReadRecording(path string) (Recorded, error) {
	tr, err := lp.ReadTrace(path)
	if err != nil {
		return nil, err
	}
	out := Recorded{}
	for _, run := range tr.Runs {
		open := map[int64][]string{} // the steps each goroutine is taking
		for _, e := range run.Events {
			switch e.Kind {
			case "begin":
				open[e.G] = append(open[e.G], e.Name)
				if out[e.Name] == nil {
					out[e.Name] = map[string]bool{}
				}
			case "end", "cancel":
				if n := len(open[e.G]); n > 0 {
					open[e.G] = open[e.G][:n-1]
				}
			case "set":
				if n := len(open[e.G]); n > 0 {
					out[open[e.G][n-1]][e.Name] = true
				}
			}
		}
	}
	return out, nil
}

// Account is the three accounts of one step, as Compare read them.
type Account struct {
	Step     *vocab.Step
	Model    map[*types.Var]bool // the fields the model's method assigns
	Code     *summary.Step
	Recorded map[string]bool // nil where there is no recording, or none of this step
}

// Compare sets the accounts side by side. rec may be nil.
func Compare(p *load.Program, v *vocab.Vocabulary, sites *site.Sites, sum *summary.Summary, rec Recorded) ([]Account, []Finding) {
	// A fact is instrumented where the code says anything of it at all: a
	// model's change to a fact nobody instruments is not a disagreement.
	instrumented := map[*vocab.Fact]bool{}
	for _, s := range sites.All {
		if s.Kind == site.Set {
			instrumented[s.Fact] = true
		}
	}
	for _, f := range v.Builders {
		instrumented[f] = true
	}
	var accounts []Account
	var out []Finding
	for _, code := range sum.Steps {
		st := code.Step
		a := Account{Step: st, Model: model.Changes(p, st), Code: code}
		if rec != nil {
			a.Recorded = rec[st.Name()]
		}
		accounts = append(accounts, a)
		if st.Assumed || len(code.Regions) == 0 {
			continue
		}
		changed := map[*vocab.Fact]bool{}
		for _, c := range code.Changes {
			switch {
			case c.Fact == nil:
				out = append(out, Finding{WritesSomewhere, st, "", c.Path})
			case !changed[c.Fact]:
				changed[c.Fact] = true
				if !a.Model[c.Fact.Field] {
					out = append(out, Finding{CodeChangesMore, st, c.Fact.Name(), c.Path})
				}
			}
		}
		for _, f := range v.Facts {
			if a.Model[f.Field] && instrumented[f] && !changed[f] {
				out = append(out, Finding{ModelChangesMore, st, f.Name(), nil})
			}
		}
		for name := range a.Recorded {
			seen := false
			for f := range changed {
				seen = seen || f.Name() == name
			}
			if !seen {
				out = append(out, Finding{RecordedOutside, st, name, nil})
			}
		}
	}
	return accounts, out
}
