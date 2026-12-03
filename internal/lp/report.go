package lp

import (
	"fmt"
	"io"
	"strings"
)

// Print writes a model as it is meant to be read: its facts and where they
// live, who writes each (derived), what may happen, and what is always true
// (checked), with a shortest trace for whatever is not.
func Print[S comparable](w io.Writer, m Model[S], r Result[S]) {
	fmt.Fprintf(w, "%s    (%d states)\n\nFacts\n", m.Name, r.States)
	for _, f := range m.Facts {
		where := f.Kind().String()
		if p := f.Process(); p != nil {
			where += " in " + p.Name
		}
		if c := f.Carrier(); c != nil {
			where += ", carried by " + c.Name()
		}
		fmt.Fprintf(w, "  %-9s %s\n", f.Name(), where)
	}
	fmt.Fprintln(w, "\nWho writes what (derived from the steps)")
	for _, f := range m.Facts {
		if k := f.Kind(); k == KindGhost || k == KindOutside {
			continue
		}
		fmt.Fprintf(w, "  %-9s %s\n", f.Name(), strings.Join(r.Writes[f.Name()], "; "))
	}
	fmt.Fprintln(w, "\nWhat may happen")
	for _, s := range m.AllSteps() {
		fmt.Fprintf(w, "  %-16s %s\n", s.Name, s.By)
	}
	if len(r.Dead) > 0 {
		fmt.Fprintf(w, "\nNever possible: %s\n", strings.Join(r.Dead, ", "))
	}
	fmt.Fprintln(w, "\nAlways")
	for _, v := range r.Verdicts {
		mark := "holds"
		if !v.Holds {
			mark = "FAILS"
		}
		fmt.Fprintf(w, "  %-16s %s\n", v.Name, mark)
	}
	if len(r.Premises) > 0 {
		fmt.Fprintln(w, "\nResting on, and not shown here")
		for _, p := range r.Premises {
			fmt.Fprintf(w, "  %s\n", p)
		}
	}
	for _, v := range r.Verdicts {
		if v.Holds {
			continue
		}
		fmt.Fprintf(w, "\n%s fails:\n", v.Name)
		prev := m.Init
		for i, h := range v.Trace {
			fmt.Fprintf(w, "  %d %-7s %-16s %s\n", i+1, h.By, h.Step, Delta(m, prev, h.To))
			prev = h.To
		}
	}
}

// Delta is the facts that differ between two states, as "Fact: old -> new".
func Delta[S comparable](m Model[S], a, b S) string {
	var out []string
	for _, f := range m.Facts {
		if !f.Same(&a, &b) {
			out = append(out, fmt.Sprintf("%s: %v -> %v", f.Name(), f.Value(&a), f.Value(&b)))
		}
	}
	return strings.Join(out, ", ")
}
