// Package calls says who may call whom. Later stages ask only the two
// questions below, so how the answer is worked out can change without them.
package calls

import (
	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/load"
)

// Call is one call: where it is made.
type Call struct {
	Site ssa.CallInstruction
}

// Caller is the function the call is made in.
func (c Call) Caller() *ssa.Function { return c.Site.Parent() }

// Graph is the calls a program may make.
type Graph interface {
	// Callees is the functions a call may reach.
	Callees(site ssa.CallInstruction) []*ssa.Function
	// Callers is the calls that may reach a function.
	Callers(f *ssa.Function) []Call
}

// Build works out the calls of a program: every function a call could reach
// by the types alone (class hierarchy analysis), narrowed by which types and
// functions can in fact arrive at each call (variable type analysis). It
// follows no reflection.
func Build(p *load.Program) Graph {
	cg := vta.CallGraph(p.All, cha.CallGraph(p.SSA))
	g := &graph{out: map[ssa.CallInstruction][]*ssa.Function{}, in: map[*ssa.Function][]Call{}}
	callgraph.GraphVisitEdges(cg, func(e *callgraph.Edge) error {
		if e.Site != nil {
			g.out[e.Site] = append(g.out[e.Site], e.Callee.Func)
			g.in[e.Callee.Func] = append(g.in[e.Callee.Func], Call{e.Site})
		}
		return nil
	})
	return g
}

type graph struct {
	out map[ssa.CallInstruction][]*ssa.Function
	in  map[*ssa.Function][]Call
}

func (g *graph) Callees(site ssa.CallInstruction) []*ssa.Function { return g.out[site] }
func (g *graph) Callers(f *ssa.Function) []Call                   { return g.in[f] }
