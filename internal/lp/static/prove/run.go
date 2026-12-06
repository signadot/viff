package prove

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// TB is the part of testing.TB this needs.
type TB interface {
	Helper()
	Logf(format string, args ...any)
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// Report is what Run found.
type Report struct {
	Statements, Held int // statements of the model, and how many hold
	Takings          int // takings of a step read from the code
	Findings         int
	Exclusions       []Exclusion
	Took             time.Duration
}

// Run shows what it can of a model and of the code marked against it, and
// fails the test for each thing that is not so:
//
//  1. every statement of the model holds in every state it can reach;
//  2. each stretch of code that takes a step does what the step says, as
//     far as the facts it reads and writes go;
//  3. nothing the model allows between that code's reading and its writing
//     changes that.
//
// dir is the module the code is in and patterns its packages, as go list
// takes them. The code is read with the proof build tag.
func Run[S comparable](t TB, m lp.Model[S], dir string, patterns ...string) Report {
	t.Helper()
	began := time.Now()
	var rep Report
	prog, err := load.Load(dir, "proof", patterns...)
	if err != nil {
		t.Fatalf("%v", err)
	}
	voc, breaches := vocab.Read(prog)
	for _, b := range breaches {
		t.Errorf("%s", b)
	}
	sys, err := Compile(prog, m)
	if err != nil {
		t.Fatalf("%s: %v", m.Name, err)
	}
	read := time.Since(began)
	compared, err := sys.Agrees(2000)
	if err != nil {
		t.Fatalf("%s: the model as read does not agree with the model as run: %v", m.Name, err)
	}

	vs, err := sys.Statements()
	if err != nil {
		t.Fatalf("%s: %v", m.Name, err)
	}
	clauses := 0
	for _, v := range vs {
		rep.Statements++
		switch {
		case !v.Known:
			t.Errorf("%s: not decided in %s", v.Claim, Budget)
		case v.Holds:
			rep.Held++
			clauses += v.Clauses
		case !v.Replayed:
			t.Errorf("%s: a way to break it was found that the model, run, does not follow: the reading of the model is too coarse\n%s", v.Claim, sys.Story(v.Trace))
		default:
			rep.Findings++
			t.Errorf("\n%s does not hold of the model:\n%s", v.Claim, sys.Story(v.Trace))
		}
	}

	fs, takings, err := sys.Code(voc)
	if err != nil {
		t.Fatalf("%v", err)
	}
	rep.Takings = takings
	for _, f := range fs {
		rep.Findings++
		t.Errorf("\n%s", sys.Explain(f))
	}
	if len(fs) == 0 && takings > 0 {
		bs, excl, err := sys.Between(voc)
		if err != nil {
			t.Fatalf("%v", err)
		}
		rep.Exclusions = excl
		for _, f := range bs {
			rep.Findings++
			t.Errorf("\n%s", sys.Explain(f))
		}
	}
	rep.Took = time.Since(began)

	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d of %d statements hold of the model", m.Name, rep.Held, rep.Statements)
	if rep.Takings > 0 {
		fmt.Fprintf(&b, "; %d takings of a step read from the code", rep.Takings)
	}
	fmt.Fprintf(&b, "; %d findings (%s, %s of it reading source)\n", rep.Findings, rep.Took.Round(time.Millisecond), read.Round(time.Millisecond))
	if rep.Findings == 0 {
		fmt.Fprintf(&b, "  shown:\n")
		fmt.Fprintf(&b, "    each statement, by an inductive invariant (%d clauses in all)\n", clauses)
		if rep.Takings > 0 {
			fmt.Fprintf(&b, "    each taking of a step: it goes on only where its step can be taken, leaves what its step leaves, and gives up having changed nothing\n")
			fmt.Fprintf(&b, "    and nothing the model allows between its reading and its writing changes that\n")
		}
		fmt.Fprintf(&b, "  resting on:\n")
		fmt.Fprintf(&b, "    checked: the model as read agrees with the model as run, on %d comparisons\n", compared)
		if len(rep.Exclusions) > 0 {
			by := map[string]int{}
			for _, x := range rep.Exclusions {
				by[strings.Join(x.By, ", ")]++
			}
			var names []string
			for n := range by {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				fmt.Fprintf(&b, "    inferred: %d pairs of steps cannot interleave: both hold %s (a mutex is taken to be the field it is)\n", by[n], n)
			}
		}
		if rep.Takings > 0 {
			proved, rests, wide := 0, 0, 0
			for _, iv := range sys.Invariants {
				switch iv.Standing {
				case Proved:
					proved++
				case NotShown:
					rests++
					if iv.Wide {
						wide++
					}
				}
			}
			if proved > 0 {
				fmt.Fprintf(&b, "    proved: %d of what the code says is so where it is (lp.Invariant)\n", proved)
			}
			if rests+sys.Reads > 0 {
				fmt.Fprintf(&b, "    said, and relied on: %d invariants that turn on what is not followed", rests+sys.Reads)
				if sys.Reads > 0 {
					fmt.Fprintf(&b, " (%d of them reads: Saw)", sys.Reads)
				}
				fmt.Fprintf(&b, "; a run with the proof tag checks those it can, where it comes to them")
				if wide > 0 {
					fmt.Fprintf(&b, " (%d turn on too much to have tried every value of)", wide)
				}
				fmt.Fprintf(&b, "\n")
			}
			calls, gos, width := 0, 0, 0
			for _, c := range sys.Ev.Calls {
				if c.Go {
					gos++
				} else {
					calls++
				}
			}
			for _, in := range sys.Ev.Inputs {
				if in.Width {
					width++
				}
			}
			fmt.Fprintf(&b, "    read as: integers of %d bits, a fact that leaves them being a statement that fails", sys.Ev.Width)
			if n := len(sys.Ev.LoopsAt); n > 0 {
				fmt.Fprintf(&b, "; %d loops, each as any number of turns", n)
			}
			if width > 0 {
				fmt.Fprintf(&b, "; %d values unknown for want of bits", width)
			}
			fmt.Fprintf(&b, "\n")
			fmt.Fprintf(&b, "    trusted: a marker is where the change is")
			if calls > 0 {
				fmt.Fprintf(&b, "; the %d calls not gone into change no fact", calls)
			}
			if gos > 0 {
				fmt.Fprintf(&b, "; the %d goroutines started are read where they are ways in", gos)
			}
			fmt.Fprintf(&b, "; no way through the code panics; where Go leaves the order of evaluation open, it is go/ssa's\n")
		}
	}
	t.Logf("%s", b.String())
	return rep
}
