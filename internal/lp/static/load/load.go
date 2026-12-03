// Package load reads a Go program into the form every later stage works on:
// its packages with their syntax and types, and go/ssa built over them.
package load

import (
	"fmt"
	"go/token"
	"os"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"go.viff.dev/viff/internal/lp/static/pkglp"
)

// Program is a loaded program.
type Program struct {
	Fset     *token.FileSet
	Packages []*packages.Package // those read from source, without errors
	SSA      *ssa.Program

	// All is every function of the program, as the call graph needs them.
	All map[*ssa.Function]bool
	// Code is the functions that are the program's own source: not lp's,
	// and not the wrappers the compiler makes.
	Code []*ssa.Function
}

// Load reads the packages matching patterns in the module at dir, built with
// tags, and lp with them. The packages named are read from source; what they
// import is read from export data, and has no function bodies.
func Load(dir, tags string, patterns ...string) (*Program, error) {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%s is not a directory: it should be the module to read, with its markers in", dir)
	}
	cfg := &packages.Config{Dir: dir, BuildFlags: []string{"-tags=" + tags},
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo}
	pkgs, err := packages.Load(cfg, append(patterns, pkglp.Path)...)
	if err != nil {
		return nil, err
	}
	p := &Program{}
	checked := false
	for _, pkg := range pkgs {
		if len(pkg.Errors) > 0 || pkg.Types == nil {
			continue
		}
		p.Packages = append(p.Packages, pkg)
		if pkg.PkgPath == pkglp.Path {
			if err := pkglp.Check(pkg.Types); err != nil {
				return nil, err
			}
			checked = true
		}
	}
	if !checked {
		return nil, fmt.Errorf("the module at %s does not have %s: nothing in it is instrumented", dir, pkglp.Path)
	}
	p.Fset = p.Packages[0].Fset
	p.SSA, _ = ssautil.Packages(p.Packages, ssa.InstantiateGenerics)
	p.SSA.Build()
	p.All = ssautil.AllFunctions(p.SSA)
	for f := range p.All {
		if f.Synthetic == "" && !pkglp.In(f) && len(f.Blocks) > 0 {
			p.Code = append(p.Code, f)
		}
	}
	// In one order every time: All is a map, and what is read first has
	// been seen to change what is found.
	sort.Slice(p.Code, func(i, j int) bool {
		if a, b := p.Code[i].Pos(), p.Code[j].Pos(); a != b {
			return a < b
		}
		return p.Code[i].String() < p.Code[j].String()
	})
	return p, nil
}

// Pos is where an instruction is, as file and line.
func (p *Program) Pos(i ssa.Instruction) token.Position { return p.Fset.Position(i.Pos()) }

// Name is a function's name with its package's name and not its whole
// import path: viffd.(*Server).cancelWork.
func Name(f *ssa.Function) string {
	g := f
	for g.Parent() != nil {
		g = g.Parent()
	}
	if g.Pkg == nil {
		return f.String()
	}
	return g.Pkg.Pkg.Name() + "." + strings.TrimPrefix(f.RelString(g.Pkg.Pkg), ".")
}
