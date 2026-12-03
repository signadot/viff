// Package vocab reads what the models of a program declare: its facts and
// its steps, and which function of the code builds the address each fact of
// the store is kept at.
//
// A declaration is recognised by what it is, a package-level variable set by
// a call to one of lp's constructors, wherever it is written. Nothing here
// goes by a package's name or path.
package vocab

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/pkglp"
	"go.viff.dev/viff/internal/lp/static/rule"
)

// Fact is a declared fact.
type Fact struct {
	Var     *types.Var // the variable it is declared as
	Kind    lp.Kind
	Field   *types.Var // the field of the model's state it is
	Process string     // the process whose memory it is in, as written; "" for none
}

// Name is the fact's name: the name of its field.
func (f *Fact) Name() string {
	if f.Field != nil {
		return f.Field.Name()
	}
	return f.Var.Name()
}

// Step is a declared step.
type Step struct {
	Var     *types.Var
	Method  *types.Func // the model's method: its guard and its effect
	Process string      // where it runs, as written; "" for an assumed step
	Assumed bool        // another concern's: no code of this program takes it
}

// Name is the step's name: the name of its method.
func (s *Step) Name() string {
	if s.Method != nil {
		return s.Method.Name()
	}
	return s.Var.Name()
}

// Vocabulary is everything declared.
type Vocabulary struct {
	Facts []*Fact
	Steps []*Step
	// Builders is, for a function of the code, the fact of the store whose
	// address it builds (lp.Bind).
	Builders map[*ssa.Function]*Fact

	fact map[*types.Var]*Fact
	step map[*types.Var]*Step
}

// FactOf is the fact a package-level variable declares, or nil.
func (v *Vocabulary) FactOf(g *ssa.Global) *Fact {
	obj, _ := g.Object().(*types.Var)
	return v.fact[obj]
}

// StepOf is the step a package-level variable declares, or nil.
func (v *Vocabulary) StepOf(g *ssa.Global) *Step {
	obj, _ := g.Object().(*types.Var)
	return v.step[obj]
}

// Read finds every declaration in the program.
func Read(p *load.Program) (*Vocabulary, []rule.Breach) {
	v := &Vocabulary{Builders: map[*ssa.Function]*Fact{}, fact: map[*types.Var]*Fact{}, step: map[*types.Var]*Step{}}
	var breaches []rule.Breach
	for _, pkg := range p.Packages {
		if pkg.PkgPath == pkglp.Path {
			continue
		}
		for _, file := range pkg.Syntax {
			for _, d := range file.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, sp := range gd.Specs {
					vs := sp.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							breaches = append(breaches, v.declare(p, pkg, name, vs.Values[i])...)
						}
					}
				}
			}
		}
	}
	breaches = append(breaches, v.binds(p)...)
	return v, breaches
}

// declare reads one variable's initial value, where it is a call to one of
// lp's constructors.
func (v *Vocabulary) declare(p *load.Program, pkg *packages.Package, name *ast.Ident, value ast.Expr) []rule.Breach {
	call, ok := value.(*ast.CallExpr)
	if !ok {
		return nil
	}
	e, ok := pkglp.Of(callee(pkg.TypesInfo, call.Fun))
	if !ok {
		return nil
	}
	obj, _ := pkg.TypesInfo.Defs[name].(*types.Var)
	arg := func(i int) ast.Expr {
		if i < 0 || i >= len(call.Args) {
			return nil
		}
		return call.Args[i]
	}
	switch e.Role {
	case pkglp.FactDecl:
		f := &Fact{Var: obj, Kind: e.Kind, Process: text(arg(e.Proc))}
		if f.Field = field(pkg.TypesInfo, arg(e.Get)); f.Field == nil {
			return []rule.Breach{{Rule: rule.OneField, Pos: p.Fset.Position(name.Pos()), What: "the accessor of " + name.Name + " is not the address of one field"}}
		}
		v.Facts, v.fact[obj] = append(v.Facts, f), f
	case pkglp.StepDecl, pkglp.AssumedDecl, pkglp.AssumedEachDecl:
		s := &Step{Var: obj, Assumed: e.Role != pkglp.StepDecl, Process: text(arg(e.Proc))}
		if sel, ok := arg(e.Method).(*ast.SelectorExpr); ok {
			if selection := pkg.TypesInfo.Selections[sel]; selection != nil {
				s.Method, _ = selection.Obj().(*types.Func)
			}
		}
		v.Steps, v.step[obj] = append(v.Steps, s), s
	}
	return nil
}

// binds reads the calls to lp.Bind, wherever in the code they are.
func (v *Vocabulary) binds(p *load.Program) []rule.Breach {
	var breaches []rule.Breach
	for _, f := range p.Code {
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				ci, ok := in.(ssa.CallInstruction)
				if !ok {
					continue
				}
				if e, ok := pkglp.Callee(ci.Common()); !ok || e.Role != pkglp.Bind {
					continue
				}
				args := ci.Common().Args
				builder := args[1]
				if mi, ok := builder.(*ssa.MakeInterface); ok {
					builder = mi.X
				}
				fn, named := builder.(*ssa.Function)
				fact := v.FactOf(Global(args[0]))
				if !named || fact == nil {
					breaches = append(breaches, rule.Breach{Rule: rule.BindNamed, Pos: p.Pos(ci), What: "lp.Bind of something else"})
					continue
				}
				v.Builders[fn] = fact
			}
		}
	}
	return breaches
}

// Global is the package-level variable a value is a plain read of, or nil.
// A marker called on anything else cannot be tied to a declaration.
func Global(val ssa.Value) *ssa.Global {
	if u, ok := val.(*ssa.UnOp); ok && u.Op == token.MUL {
		if g, ok := u.X.(*ssa.Global); ok {
			return g
		}
	}
	if g, ok := val.(*ssa.Global); ok {
		return g
	}
	return nil
}

// callee is the function an expression calls, through any type arguments.
func callee(info *types.Info, fun ast.Expr) *types.Func {
	for {
		switch x := fun.(type) {
		case *ast.ParenExpr:
			fun = x.X
		case *ast.IndexExpr:
			fun = x.X
		case *ast.IndexListExpr:
			fun = x.X
		case *ast.SelectorExpr:
			f, _ := info.Uses[x.Sel].(*types.Func)
			return f
		case *ast.Ident:
			f, _ := info.Uses[x].(*types.Func)
			return f
		default:
			return nil
		}
	}
}

// field is the field an accessor returns the address of: the X in
// func(s *S) *T { return &s.X }.
func field(info *types.Info, get ast.Expr) *types.Var {
	lit, ok := get.(*ast.FuncLit)
	if !ok || len(lit.Body.List) != 1 {
		return nil
	}
	ret, ok := lit.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	addr, ok := ret.Results[0].(*ast.UnaryExpr)
	if !ok || addr.Op != token.AND {
		return nil
	}
	sel, ok := addr.X.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	if s := info.Selections[sel]; s != nil {
		f, _ := s.Obj().(*types.Var)
		return f
	}
	return nil
}

func text(e ast.Expr) string {
	if e == nil {
		return ""
	}
	return types.ExprString(e)
}
