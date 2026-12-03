// Package report writes what the reader found, for a person.
package report

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/finding"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/rule"
	"go.viff.dev/viff/internal/lp/static/summary"
)

// Write writes one entry for each step, then the changes under no step, the
// rules not kept, and a count.
func Write(w io.Writer, p *load.Program, accounts []finding.Account, findings []finding.Finding, sum *summary.Summary, breaches []rule.Breach) {
	by := map[string][]finding.Finding{}
	for _, f := range findings {
		by[f.Step.Var.Id()] = append(by[f.Step.Var.Id()], f)
	}
	sort.Slice(accounts, func(i, j int) bool { return name(accounts[i]) < name(accounts[j]) })
	for _, a := range accounts {
		if a.Step.Assumed {
			continue
		}
		fmt.Fprintf(w, "%s   runs in %s\n", name(a), a.Step.Process)
		if len(a.Code.Regions) == 0 {
			fmt.Fprintf(w, "    not taken anywhere in the code read\n\n")
			continue
		}
		var at []string
		for _, r := range a.Code.Regions {
			pos := p.Pos(r.Begin.Instr)
			at = append(at, fmt.Sprintf("%s:%d in %s", base(pos.Filename), pos.Line, load.Name(r.Begin.Func())))
		}
		sort.Strings(at)
		fmt.Fprintf(w, "    begun at:        %s\n", strings.Join(at, "; "))
		var model []string
		for f := range a.Model {
			model = append(model, f.Name())
		}
		sort.Strings(model)
		fmt.Fprintf(w, "    model changes:   %s\n", strings.Join(model, " "))
		values := map[string][]string{}
		for _, c := range a.Code.Changes {
			n := "(the store, somewhere)"
			if c.Fact != nil {
				n = c.Fact.Name()
			}
			values[n] = append(values[n], c.Value.String())
		}
		var code []string
		for n, vs := range values {
			sort.Strings(vs)
			if strings.HasPrefix(n, "(") {
				code = append(code, n)
			} else {
				code = append(code, fmt.Sprintf("%s(%s)", n, strings.Join(vs, "|")))
			}
		}
		sort.Strings(code)
		fmt.Fprintf(w, "    code may change: %s\n", strings.Join(code, " "))
		if a.Recorded != nil {
			var rec []string
			for n := range a.Recorded {
				rec = append(rec, n)
			}
			sort.Strings(rec)
			fmt.Fprintf(w, "    recorded:        %s\n", strings.Join(rec, " "))
		}
		for _, f := range by[a.Step.Var.Id()] {
			fmt.Fprintf(w, "    ! %s\n", text(f))
			if len(f.Path) > 0 {
				fmt.Fprintf(w, "        by %s\n", path(f.Path))
			}
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "changes in no step's code, and under none:")
	var loose []string
	for _, s := range sum.Loose {
		pos := p.Pos(s.Instr)
		loose = append(loose, fmt.Sprintf("  %s=%s at %s:%d in %s", s.Fact.Name(), s.Value, base(pos.Filename), pos.Line, load.Name(s.Func())))
	}
	sort.Strings(loose)
	for _, l := range loose {
		fmt.Fprintln(w, l)
	}
	fmt.Fprintf(w, "\nrules not kept (%d):\n", len(breaches))
	for _, b := range breaches {
		b.Pos.Filename = base(b.Pos.Filename)
		fmt.Fprintf(w, "  %s\n", b)
	}
	somewhere := 0
	for _, f := range findings {
		if f.Kind == finding.WritesSomewhere {
			somewhere++
		}
	}
	fmt.Fprintf(w, "\n%d findings, %d of them a write to the store at an address that was not followed to a declared fact\n", len(findings), somewhere)
}

func text(f finding.Finding) string {
	switch f.Kind {
	case finding.CodeChangesMore:
		return "the code may change " + f.Fact + ", which the model's step does not"
	case finding.ModelChangesMore:
		return "the model's step changes " + f.Fact + ", which no path of the code read does"
	case finding.WritesSomewhere:
		return "the code writes the store at an address that was not followed to a declared fact"
	case finding.RecordedOutside:
		return "recorded changing " + f.Fact + ", which the code as read cannot: the reading is wrong"
	}
	return "?"
}

func name(a finding.Account) string {
	return a.Step.Var.Pkg().Path() + "." + a.Step.Name()
}

func path(fns []*ssa.Function) string {
	var out []string
	for _, f := range fns {
		out = append(out, load.Name(f))
	}
	return strings.Join(out, " → ")
}

func base(file string) string { return file[strings.LastIndex(file, "/")+1:] }
