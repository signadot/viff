// Package site finds every call into lp in a program's code and says what
// each is: which fact is set and to what, which step is begun, which span is
// ended.
package site

import (
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/pkglp"
	"go.viff.dev/viff/internal/lp/static/rule"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// Kind is what a call into lp does.
type Kind int

const (
	Set    Kind = iota + 1 // a fact changes
	Begin                  // a step is being taken
	End                    // it was taken
	Cancel                 // it was not
	Todo                   // the model is known not to cover this
	New                    // a process comes to be
	Gone                   // a process goes
	Under                  // something is now held by a process
)

func (k Kind) String() string {
	return [...]string{"", "set", "begin", "end", "cancel", "todo", "new", "gone", "under"}[k]
}

var kinds = map[pkglp.Role]Kind{
	pkglp.SetFact: Set, pkglp.BeginStep: Begin, pkglp.EndSpan: End, pkglp.CancelSpan: Cancel,
	pkglp.Todo: Todo, pkglp.ProcessNew: New, pkglp.ProcessGone: Gone, pkglp.Under: Under,
}

// Value is what a fact is set to, where the code says so with a constant.
type Value struct {
	Known bool
	Name  string // the constant's name, or its value where it has none
}

func (v Value) String() string {
	if !v.Known {
		return "?"
	}
	return v.Name
}

// Site is one call into lp.
type Site struct {
	Instr ssa.CallInstruction
	Kind  Kind
	Fact  *vocab.Fact // for a Set or a Todo of a fact
	Step  *vocab.Step // for a Begin or a Todo of a step; nil for a Begin that broke rule 2
	Value Value       // for a Set
}

// Func is the function the call is in.
func (s *Site) Func() *ssa.Function { return s.Instr.Parent() }

// Sites is every call into lp.
type Sites struct {
	All []*Site
	at  map[ssa.Instruction]*Site
}

// At is the site an instruction is, or nil.
func (s *Sites) At(in ssa.Instruction) *Site { return s.at[in] }

// Find reads every call into lp in the program's code.
func Find(p *load.Program, v *vocab.Vocabulary) (*Sites, []rule.Breach) {
	out := &Sites{at: map[ssa.Instruction]*Site{}}
	var breaches []rule.Breach
	for _, f := range p.Code {
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				ci, ok := in.(ssa.CallInstruction)
				if !ok {
					continue
				}
				e, ok := pkglp.Callee(ci.Common())
				kind, isMarker := kinds[e.Role]
				if !ok || !isMarker {
					continue
				}
				s := &Site{Instr: ci, Kind: kind}
				args := ci.Common().Args
				switch kind {
				case Set, Begin, Todo:
					// The marker's receiver must be a declared variable.
					g := vocab.Global(args[0])
					if g != nil {
						s.Fact, s.Step = v.FactOf(g), v.StepOf(g)
					}
					if s.Fact == nil && s.Step == nil {
						breaches = append(breaches, rule.Breach{Rule: rule.CalledDirectly, Pos: p.Pos(ci),
							What: e.Name + " on something that is not a declared fact or step, in " + load.Name(f)})
						if kind != Begin {
							continue
						}
						// A Begin of a step that cannot be read still begins
						// a step: what is inside it is that step's, whichever
						// it is, and not the caller's.
					}
					if kind == Set {
						s.Value = value(args[len(args)-1])
					}
				}
				out.All = append(out.All, s)
				out.at[in] = s
			}
		}
	}
	return out, breaches
}

// value is what a Set's last argument is, where it is a constant.
func value(v ssa.Value) Value {
	k, ok := v.(*ssa.Const)
	if !ok || k.Value == nil {
		return Value{}
	}
	if n, ok := k.Type().(*types.Named); ok && n.Obj().Pkg() != nil {
		scope := n.Obj().Pkg().Scope()
		for _, name := range scope.Names() {
			c, ok := scope.Lookup(name).(*types.Const)
			if ok && types.Identical(c.Type(), k.Type()) && constant.Compare(c.Val(), token.EQL, k.Value) {
				return Value{true, name}
			}
		}
	}
	return Value{true, k.Value.ExactString()}
}
