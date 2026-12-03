// Package model reads the model's side of a step: what the step's method
// does to the model's state. It reads the method as code, as the rest of the
// reader reads the program; it does not run it.
package model

import (
	"go/types"

	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// Changes is the fields of the model's state that a step's method assigns,
// itself or through the functions of its own package that it calls.
// A field assigned the value it already had is still a field assigned.
func Changes(p *load.Program, st *vocab.Step) map[*types.Var]bool {
	out := map[*types.Var]bool{}
	if st.Method == nil {
		return out
	}
	seen := map[*ssa.Function]bool{}
	var walk func(fn *ssa.Function)
	walk = func(fn *ssa.Function) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				switch in := in.(type) {
				case *ssa.Store:
					if fa, ok := in.Addr.(*ssa.FieldAddr); ok {
						if ptr, ok := fa.X.Type().Underlying().(*types.Pointer); ok {
							if s, ok := ptr.Elem().Underlying().(*types.Struct); ok {
								out[s.Field(fa.Field)] = true
							}
						}
					}
				case ssa.CallInstruction:
					if c := in.Common().StaticCallee(); c != nil && c.Pkg != nil && c.Pkg.Pkg == st.Method.Pkg() {
						walk(c)
					}
				}
			}
		}
	}
	walk(p.SSA.FuncValue(st.Method))
	return out
}
