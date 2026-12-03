// Package summary says, for each step, what the code that takes it may
// change: the facts set between its Begin and its End, there and in
// everything called from there.
package summary

import (
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/addr"
	"go.viff.dev/viff/internal/lp/static/calls"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/region"
	"go.viff.dev/viff/internal/lp/static/site"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// Change is one thing a step's code may do to a fact.
type Change struct {
	// Fact is the fact changed. It is nil for a write to the store whose
	// address could not be followed to a declared fact.
	Fact  *vocab.Fact
	Value site.Value
	// Path is one way from the step's Begin to the change: the functions
	// called, outermost first.
	Path []*ssa.Function
}

// Step is what the code of one step may do.
type Step struct {
	Step    *vocab.Step
	Regions []*region.Region // every place the code takes it
	Changes []Change
}

// Summary is what the code of every step may do.
type Summary struct {
	Steps []*Step // one for each declared step, in the order declared
	// Loose is the changes that are in no step's code and under none.
	Loose []*site.Site
}

// Of is the summary of one step.
func (s *Summary) Of(st *vocab.Step) *Step {
	for _, x := range s.Steps {
		if x.Step == st {
			return x
		}
	}
	return nil
}

// Build follows each step's code.
//
// From a region it follows every call but one that starts a goroutine,
// which is a new thread and not inside the caller's step. In a function
// reached it reads only what is outside any step begun there: such a step
// has an account of its own. A call that hands down the address of a write
// to the store is asked what it writes (addr), and the store itself is not
// read into.
func Build(p *load.Program, v *vocab.Vocabulary, sites *site.Sites, regions *region.Regions, g calls.Graph, flow *addr.Flow) *Summary {
	out := &Summary{}
	by := map[*vocab.Step]*Step{}
	for _, st := range v.Steps {
		s := &Step{Step: st}
		by[st] = s
		out.Steps = append(out.Steps, s)
	}
	covered := map[*site.Site]bool{}
	have := map[*Step]map[[2]any]bool{} // a change is noted once for a step, however many places take it

	for _, r := range regions.All {
		s := by[r.Begin.Step]
		if s == nil {
			continue
		}
		s.Regions = append(s.Regions, r)
		if have[s] == nil {
			have[s] = map[[2]any]bool{}
		}
		note := func(fact *vocab.Fact, val site.Value, path []*ssa.Function) {
			k := [2]any{fact, val}
			if !have[s][k] {
				have[s][k] = true
				s.Changes = append(s.Changes, Change{fact, val, path})
			}
		}
		type reached struct {
			fn        *ssa.Function
			path      []*ssa.Function
			accounted bool // handed an address its caller already answered for
			calls     []ssa.CallInstruction
		}
		var queue []reached
		seen := map[*ssa.Function]bool{}
		follow := func(in ssa.Instruction, from reached) {
			call, ok := in.(ssa.CallInstruction)
			if _, isGo := in.(*ssa.Go); !ok || isGo || sites.At(in) != nil {
				return
			}
			for _, callee := range g.Callees(call) {
				path := append(append([]*ssa.Function{}, from.path...), callee)
				o, writes, passes := flow.Written(call, callee, from.accounted, from.calls)
				for _, fact := range o.Facts {
					note(fact, site.Value{}, path)
				}
				if o.Unknown {
					note(nil, site.Value{}, path)
				}
				if flow.IsStore(callee) || seen[callee] {
					continue
				}
				seen[callee] = true
				queue = append(queue, reached{callee, path, writes || passes, append(append([]ssa.CallInstruction{}, from.calls...), call)})
			}
		}
		top := reached{fn: r.Begin.Func(), path: []*ssa.Function{r.Begin.Func()}}
		r.Each(func(in ssa.Instruction) {
			if st := sites.At(in); st != nil && st.Kind == site.Set && regions.Own(in, r) {
				covered[st] = true
				note(st.Fact, st.Value, top.path)
			}
			follow(in, top)
		})
		for len(queue) > 0 {
			at := queue[0]
			queue = queue[1:]
			for _, b := range at.fn.Blocks {
				for _, in := range b.Instrs {
					if regions.Innermost(in) != nil {
						continue // inside a step begun here: its own account
					}
					if st := sites.At(in); st != nil && st.Kind == site.Set {
						covered[st] = true
						note(st.Fact, st.Value, at.path)
					}
					follow(in, at)
				}
			}
		}
	}
	for _, st := range sites.All {
		if st.Kind == site.Set && !covered[st] {
			out.Loose = append(out.Loose, st)
		}
	}
	return out
}
