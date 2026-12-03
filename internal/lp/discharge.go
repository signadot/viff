package lp

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
)

// A run of the code may leave the model for a reason that is known, and the
// code can say so. There are two things to say, and the difference is what
// is known:
//
//   - Discharge: it is right that the run leaves. A test put something else
//     in place of the code that takes the step, so what happened is no
//     evidence about that code. Only test code may say this.
//   - TODO: it is supposed to be right, and nobody has shown it, as with
//     context.TODO. The model lacks a step, or a marker is in the wrong
//     place, or the code is wrong. It is listed every time the comparison is
//     made, until it is looked into.
//
// Either names what leaves, a step or a fact, as the value libproof declares.
// Neither excuses a statement of the model that a run shows false.
//
// Either must be needed every time it is said, or it is stale, and stale
// fails: in a test, by some task of that test; in the code under test
// (Step.TODO, Fact.TODO), by the very task it is said about. So a leave that
// depends on timing cannot be said at all. Two steps that race are two steps
// the model has wrong, and the model is what changes.

// Marked is a step or a fact: what a discharge can name.
type Marked interface {
	markName() string
	markOf() string // the model's state type: two models may each have a Live
}

// Test is the *testing.T of the test a discharge is made in.
type Test interface{ Name() string }

// Discharge says that in this test, runs leave the model at what, and that
// this is right. The reason is for whoever reads the comparison.
func Discharge(t Test, what Marked, reason string) { discharge(t, "discharge", what, reason) }

// TODO says that in this test, runs leave the model at what, and that this is
// supposed right for now and is still to be looked into.
func TODO(t Test, what Marked, reason string) { discharge(t, "todo", what, reason) }

func discharge(t Test, kind string, what Marked, reason string) {
	if On {
		emitIn(what.markOf(), t.Name(), kind, what.markName(), reason)
	}
}

// Discharged is one thing said, in a test or by the code, with how often it
// was needed and how often it was said for nothing.
type Discharged struct {
	Test, What, Reason string // Test is empty where the code said it
	Todo               bool
	Used, Stale        int
	StaleIn            []string // tests where the code said it for nothing
}

// Comparison is the comparison of a whole trace with a model, with the
// discharges taken into account.
type Comparison struct {
	Runs, Followed, Arranged, Steps, Lost int
	Open                                  map[string][]string // findings nothing discharges, and the tests that show them
	Discharged                            []*Discharged
	Wrong                                 []string // discharges that may not be made as they were
	Unmarked                              map[string]int
	Windows                               map[string][]string
	Premises                              []string // what the model the runs were set beside rests on (Model.Premises)
}

// Stale is what was said and not needed.
func (v Comparison) Stale() []*Discharged {
	var out []*Discharged
	for _, d := range v.Discharged {
		if d.Stale > 0 || d.Used == 0 {
			out = append(out, d)
		}
	}
	return out
}

// Compare follows every run in the trace that about says the model is about.
func (r Result[S]) Compare(m Model[S], marked []AnyFact[S], tr Trace, about func(Run) bool) Comparison {
	v := Comparison{Open: map[string][]string{}, Unmarked: map[string]int{}, Windows: map[string][]string{}, Premises: r.Premises}
	reason := func(e Event) string {
		var s string
		json.Unmarshal(e.Value, &s)
		return s
	}
	inTest := map[[4]string]*Discharged{} // kind, what, test, reason
	byCode := map[[2]string]*Discharged{} // what, reason
	said := map[[2]string][]*Discharged{} // test, key: what the code said of this run
	of := reflect.TypeFor[S]().String()
	for _, e := range tr.Said {
		if e.Of != of {
			continue // said of another model's step or fact
		}
		why := reason(e)
		switch {
		case e.Key != "": // the code, of one thing
			k := [2]string{e.Name, why}
			d := byCode[k]
			if d == nil {
				d = &Discharged{What: e.Name, Reason: why, Todo: true}
				byCode[k] = d
				v.Discharged = append(v.Discharged, d)
			}
			rk := [2]string{e.Test, e.Key}
			if !slices.Contains(said[rk], d) {
				said[rk] = append(said[rk], d)
			}
		case !ByTest(e.By):
			v.Wrong = append(v.Wrong, fmt.Sprintf("%s of %s by %s: only a test may say it of a whole test; the code says Step.TODO or Fact.TODO of one thing", e.Kind, e.Name, e.By))
		default:
			k := [4]string{e.Kind, e.Name, e.Test, why}
			if inTest[k] == nil {
				inTest[k] = &Discharged{Test: e.Test, What: e.Name, Reason: why, Todo: e.Kind == "todo"}
				v.Discharged = append(v.Discharged, inTest[k])
			}
		}
	}
	covers := func(d *Discharged, test string, about []string) bool {
		return (test == d.Test || strings.HasPrefix(test, d.Test+"/")) && slices.Contains(about, d.What)
	}
	windows := map[string]map[string]bool{}
	for _, run := range tr.Runs {
		if !about(run) {
			continue
		}
		v.Runs++
		o := r.Follow(m, marked, run.Events, ByTest)
		v.Steps += o.Steps
		v.Lost += o.Lost
		for k, n := range o.Unmarked {
			v.Unmarked[k] += n
		}
		for step, facts := range o.Windows {
			if windows[step] == nil {
				windows[step] = map[string]bool{}
			}
			for _, f := range facts {
				windows[step][f] = true
			}
		}
		here := said[[2]string{run.Test, run.Key}]
		needed := map[*Discharged]bool{}
		for _, f := range o.Findings {
			took := false
			for _, d := range here {
				if slices.Contains(f.About, d.What) {
					d.Used++
					needed[d], took = true, true
					break
				}
			}
			for _, d := range inTest {
				if !took && covers(d, run.Test, f.About) {
					d.Used++
					took = true
				}
			}
			if !took && !o.Arranged {
				v.Open[f.Text] = append(v.Open[f.Text], run.Test)
			}
		}
		for _, d := range here {
			if !needed[d] && !o.Arranged {
				d.Stale++
				d.StaleIn = append(d.StaleIn, run.Test)
			}
		}
		switch {
		case o.Arranged:
			v.Arranged++
		case len(o.Findings) == 0:
			v.Followed++
		}
	}
	for step, fs := range windows {
		for f := range fs {
			v.Windows[step] = append(v.Windows[step], f)
		}
		sort.Strings(v.Windows[step])
	}
	sort.SliceStable(v.Discharged, func(i, j int) bool { return v.Discharged[i].Test < v.Discharged[j].Test })
	return v
}

// Report says what a comparison found, of things called by that name
// ("tasks"), to log, and to fail what must fail a test: something that left
// the model and that nothing discharges, a discharge nothing needed, and,
// where strict, a TODO.
func (c Comparison) Report(things string, strict bool, log, fail func(format string, args ...any)) {
	log("%d %s; %d steps the code marked, %d more not compared after one had left", c.Runs, things, c.Steps, c.Lost)
	log("%d follow the model; %d start from a state a test arranged that the model cannot reach; %d leave it",
		c.Followed, c.Arranged, c.Runs-c.Followed-c.Arranged)
	log("resting on, and not shown here:")
	for _, p := range c.Premises {
		log("  %s", p)
	}
	log("steps of the model the code takes without marking them:")
	for _, k := range slices.Sorted(maps.Keys(c.Unmarked)) {
		log("  %4d  %s", c.Unmarked[k], k)
	}
	log("steps that write the store more than once, so a crash can fall inside them:")
	for _, k := range slices.Sorted(maps.Keys(c.Windows)) {
		log("  %s: %v", k, c.Windows[k])
	}
	for _, todo := range []bool{false, true} {
		log(map[bool]string{false: "discharged: leaving is right", true: "TODO: supposed right, to be looked into"}[todo])
		for _, d := range c.Discharged {
			if d.Todo != todo {
				continue
			}
			where := d.Test
			if where == "" {
				where = "(the code)"
			}
			if d.Used > 0 {
				log("  %3d  %-8s %s\n          %s", d.Used, d.What, d.Reason, where)
			}
			if todo && d.Used > 0 && strict {
				fail("TODO at %s: %s", d.What, d.Reason)
			}
		}
	}
	for _, w := range c.Wrong {
		fail("%s", w)
	}
	for _, d := range c.Stale() {
		if d.Test != "" {
			fail("stale: %s is said to leave in %s, and none of the %s there did (%s)", d.What, d.Test, things, d.Reason)
		} else {
			fail("stale: the code said %s leaves %d times when it did not (%s)\n          %s", d.What, d.Stale, d.Reason, strings.Join(slices.Compact(d.StaleIn), "\n          "))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(c.Open)) {
		fail("left the model, undischarged, in %d %s: %s\n          %s", len(c.Open[k]), things, k, strings.Join(slices.Compact(c.Open[k]), "\n          "))
	}
}
