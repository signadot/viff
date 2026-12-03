// Package region works out the code of each step: the instructions between a
// Begin and the End or Cancel of the span it returned, in the function that
// began it. What those instructions call is the summary's to follow.
package region

import (
	"go/token"

	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/pkglp"
	"go.viff.dev/viff/internal/lp/static/rule"
	"go.viff.dev/viff/internal/lp/static/site"
)

// Region is the code of one taking of a step.
type Region struct {
	Begin *site.Site
	// Ends says which of End and Cancel the region can reach.
	Ends map[site.Kind]bool

	inside map[ssa.Instruction]bool
}

// Has reports whether an instruction is in the region.
func (r *Region) Has(in ssa.Instruction) bool { return r.inside[in] }

// Each calls f for every instruction in the region.
func (r *Region) Each(f func(ssa.Instruction)) {
	for in := range r.inside {
		f(in)
	}
}

// Regions is the code of every step taken anywhere.
type Regions struct {
	All []*Region
	of  map[ssa.Instruction][]*Region
}

// Innermost is the region an instruction is in, the smallest where it is in
// several, or nil where it is in none.
func (rs *Regions) Innermost(in ssa.Instruction) *Region {
	var best *Region
	for _, r := range rs.of[in] {
		if best == nil || len(r.inside) < len(best.inside) {
			best = r
		}
	}
	return best
}

// Own reports whether an instruction is r's own: in r, and in no step begun
// inside r. Two steps begun on different branches of one function, of which
// the code takes one, each own what follows where the branches join.
func (rs *Regions) Own(in ssa.Instruction, r *Region) bool {
	if !r.Has(in) {
		return false
	}
	for _, other := range rs.of[in] {
		if other != r && r.Has(other.Begin.Instr.(ssa.Instruction)) {
			return false
		}
	}
	return true
}

// Find works out the region of every Begin.
//
// A region runs from its Begin along every path of the function until an End
// or a Cancel of the same span. One that is deferred does not stop it: the
// span is then open until the function returns.
func Find(p *load.Program, sites *site.Sites) (*Regions, []rule.Breach) {
	out := &Regions{of: map[ssa.Instruction][]*Region{}}
	var breaches []rule.Breach

	// Which Begins each End or Cancel may be the end of.
	begins := map[*site.Site][]ssa.Instruction{}
	for _, s := range sites.All {
		if s.Kind != site.End && s.Kind != site.Cancel {
			continue
		}
		begins[s] = spanBegins(s.Instr.Common().Args[0], map[ssa.Value]bool{})
		if len(begins[s]) == 0 {
			breaches = append(breaches, rule.Breach{Rule: rule.SpanLocal, Pos: p.Pos(s.Instr),
				What: s.Kind.String() + " of a span that cannot be traced to its Begin, in " + load.Name(s.Func())})
		}
	}
	ends := func(s *site.Site, begin *site.Site) bool {
		for _, b := range begins[s] {
			if b == begin.Instr.(ssa.Instruction) {
				return true
			}
		}
		return false
	}

	for _, b := range sites.All {
		if b.Kind != site.Begin {
			continue
		}
		r := &Region{Begin: b, Ends: map[site.Kind]bool{}, inside: map[ssa.Instruction]bool{}}
		type point struct {
			blk *ssa.BasicBlock
			i   int
		}
		seen := map[point]bool{}
		var work []point
		blk := b.Instr.Block()
		for i, in := range blk.Instrs {
			if in == b.Instr.(ssa.Instruction) {
				work = append(work, point{blk, i + 1})
			}
		}
		for len(work) > 0 {
			pt := work[len(work)-1]
			work = work[:len(work)-1]
			if seen[pt] {
				continue
			}
			seen[pt] = true
			if pt.i >= len(pt.blk.Instrs) {
				for _, next := range pt.blk.Succs {
					work = append(work, point{next, 0})
				}
				continue
			}
			in := pt.blk.Instrs[pt.i]
			if s := sites.At(in); s != nil && (s.Kind == site.End || s.Kind == site.Cancel) && ends(s, b) {
				r.Ends[s.Kind] = true
				if _, deferred := in.(*ssa.Defer); !deferred {
					continue // the span is over on this path
				}
			}
			r.inside[in] = true
			out.of[in] = append(out.of[in], r)
			work = append(work, point{pt.blk, pt.i + 1})
		}
		if len(r.Ends) == 0 {
			breaches = append(breaches, rule.Breach{Rule: rule.SpanEnds, Pos: p.Pos(b.Instr),
				What: "a Begin with no End or Cancel found for it, in " + load.Name(b.Func())})
		}
		out.All = append(out.All, r)
	}
	return out, breaches
}

// spanBegins is the Begin calls a span value may have come from: directly,
// through a join of paths, or through a local variable.
func spanBegins(v ssa.Value, seen map[ssa.Value]bool) []ssa.Instruction {
	if seen[v] {
		return nil
	}
	seen[v] = true
	switch v := v.(type) {
	case *ssa.Call:
		if e, ok := pkglp.Callee(v.Common()); ok && e.Role == pkglp.BeginStep {
			return []ssa.Instruction{v}
		}
	case *ssa.Phi:
		var out []ssa.Instruction
		for _, e := range v.Edges {
			out = append(out, spanBegins(e, seen)...)
		}
		return out
	case *ssa.UnOp:
		if a, ok := v.X.(*ssa.Alloc); ok && v.Op == token.MUL {
			var out []ssa.Instruction
			for _, r := range *a.Referrers() {
				if st, ok := r.(*ssa.Store); ok && st.Addr == a {
					out = append(out, spanBegins(st.Val, seen)...)
				}
			}
			return out
		}
	}
	return nil
}
