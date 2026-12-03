// Package addr works out, for a write to the store, which fact it is a write
// of: by following the address written at back to the function that built
// it (lp.Bind).
//
// It starts where the store tells of a write (lp.Wrote) and finds which
// parameter of that function is the address. Then it carries that upward:
// a function that hands one of its own parameters down as the address is
// itself handed the address. With that known for every function, a call
// that hands an address down can be asked where its address was made.
//
// Following a value back is by rules of thumb, stated at Flow.trace, and is
// bounded (Options). Past a bound, or where no rule applies, the answer is
// "somewhere": the write is known, the fact is not.
package addr

import (
	"fmt"
	"go/token"

	"golang.org/x/tools/go/ssa"

	"go.viff.dev/viff/internal/lp/static/calls"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/pkglp"
	"go.viff.dev/viff/internal/lp/static/vocab"
)

// Options bounds how far a value is followed back.
type Options struct {
	MaxDepth  int // how many steps back along one line
	MaxFields int // how many fields deep into a value
	MaxValues int // how many values in all, for one question
}

// Default is bounds that are enough for the programs read so far. They are
// not derived from anything.
var Default = Options{MaxDepth: 40, MaxFields: 6, MaxValues: 5000}

// Origin is where an address was found to have been made.
type Origin struct {
	Facts   []*vocab.Fact // by the builders of these facts' addresses
	Unknown bool          // or somewhere that could not be followed

	handed []handed
}

// handed says a function is handed an address: in which parameter, and in
// which field of it, outermost first as followed.
type handed struct {
	fn    *ssa.Function
	param int
	stack []int
}

// Flow answers where addresses come from, for one program.
type Flow struct {
	g        calls.Graph
	builders map[*ssa.Function]*vocab.Fact
	opt      Options
	store    map[*ssa.Function]bool     // the functions that tell lp of a write
	carries  map[*ssa.Function][]handed // the functions handed a write's address
}

// New finds where the store tells of its writes, and every function that is
// handed the address of one.
func New(p *load.Program, g calls.Graph, v *vocab.Vocabulary, opt Options) *Flow {
	f := &Flow{g: g, builders: v.Builders, opt: opt, store: map[*ssa.Function]bool{}, carries: map[*ssa.Function][]handed{}}
	var work []*ssa.Function
	for _, fn := range p.Code {
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				ci, ok := in.(ssa.CallInstruction)
				if !ok {
					continue
				}
				if e, ok := pkglp.Callee(ci.Common()); !ok || e.Role != pkglp.Wrote {
					continue
				}
				f.store[fn] = true
				// The address is one field of what lp.Wrote is given.
				if f.add(fn, f.trace(ci.Common().Args[0], []int{pkglp.SegsField()}, false, nil).handed) {
					work = append(work, fn)
				}
			}
		}
	}
	for len(work) > 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		for _, c := range g.Callers(fn) {
			if _, isGo := c.Site.(*ssa.Go); isGo || pkglp.In(c.Caller()) {
				continue
			}
			for _, h := range f.carries[fn] {
				if a := argFor(c.Site, h.param); a != nil {
					if f.add(c.Caller(), f.trace(a, h.stack, false, nil).handed) {
						work = append(work, c.Caller())
					}
				}
			}
		}
	}
	return f
}

// IsStore reports whether a function is the store telling lp of a write.
// What is written there is said by the address, not by reading on into it.
func (f *Flow) IsStore(fn *ssa.Function) bool { return f.store[fn] }

// Handed is how many functions are handed the address of a write.
func (f *Flow) Handed() int { return len(f.carries) }

// Written says what a call writes to the store, where callee is a function
// handed the address of a write.
//
// accounted says the function the call is in was itself reached by a call
// that handed it an address already accounted for; a call that only passes
// that same address on writes nothing new, and passes is then true. path is
// the calls that led to this one, outermost first, where they are known.
func (f *Flow) Written(site ssa.CallInstruction, callee *ssa.Function, accounted bool, path []ssa.CallInstruction) (o Origin, writes, passes bool) {
	seen := map[*vocab.Fact]bool{}
	for _, h := range f.carries[callee] {
		a := argFor(site, h.param)
		if a == nil {
			continue
		}
		got := f.trace(a, h.stack, !accounted, path)
		if accounted && len(got.Facts) == 0 && !got.Unknown {
			passes = true
			continue
		}
		writes = true
		// An address followed all the way back to no builder is one no
		// declared fact is kept at.
		o.Unknown = o.Unknown || got.Unknown || len(got.Facts) == 0
		for _, fact := range got.Facts {
			if !seen[fact] {
				seen[fact] = true
				o.Facts = append(o.Facts, fact)
			}
		}
	}
	return o, writes, passes
}

func (f *Flow) add(fn *ssa.Function, hs []handed) bool {
	added := false
	for _, h := range hs {
		if h.fn != fn {
			continue
		}
		dup := false
		for _, have := range f.carries[fn] {
			dup = dup || (have.param == h.param && fmt.Sprint(have.stack) == fmt.Sprint(h.stack))
		}
		if !dup {
			f.carries[fn] = append(f.carries[fn], h)
			added = true
		}
	}
	return added
}

// argFor is what a call passes for a function's i'th parameter, its receiver first.
func argFor(site ssa.CallInstruction, i int) ssa.Value {
	c := site.Common()
	if c.IsInvoke() {
		if i == 0 {
			return c.Value
		}
		i--
	}
	if i < len(c.Args) {
		return c.Args[i]
	}
	return nil
}

// trace follows a value back to where it was made. stack is the fields being
// looked for inside it. With up, a value handed in as a parameter is
// followed to the caller: the one in ctx where there is one, every caller
// otherwise. Without up it is only noted as handed in.
//
// The rules, each a judgement and none proved:
//   - the result of a call to a builder is that builder's fact, and nothing
//     is looked for behind it;
//   - the result of any other method is about what the method was called on;
//   - the result of any other function is somewhere;
//   - a field read looks for that field where the value was put together;
//   - an element of a slice or array may be any element put there;
//   - what a function literal took from the function around it is what that
//     function had;
//   - a constant is no address at all.
func (f *Flow) trace(v ssa.Value, stack []int, up bool, ctx []ssa.CallInstruction) Origin {
	var o Origin
	facts := map[*vocab.Fact]bool{}
	seen := map[string]bool{}
	count := 0
	var walk func(v ssa.Value, stack []int, depth int)
	var kept func(p ssa.Value, stack []int, depth int)
	push := func(stack []int, field int) []int { return append(append([]int{}, stack...), field) }

	// kept follows what is kept at an address.
	kept = func(p ssa.Value, stack []int, depth int) {
		al, ok := p.(*ssa.Alloc)
		if !ok {
			walk(p, stack, depth)
			return
		}
		found := false
		stored := func(to ssa.Value, stack []int) {
			for _, r := range *to.Referrers() {
				if st, ok := r.(*ssa.Store); ok && st.Addr == to {
					found = true
					walk(st.Val, stack, depth)
				}
			}
		}
		stored(al, stack)
		for _, r := range *al.Referrers() {
			switch r := r.(type) {
			case *ssa.IndexAddr:
				if r.X == al {
					stored(r, stack)
				}
			case *ssa.FieldAddr:
				if n := len(stack); n > 0 && r.X == al && r.Field == stack[n-1] {
					stored(r, stack[:n-1])
				}
			}
		}
		if !found {
			o.Unknown = true
		}
	}
	walk = func(v ssa.Value, stack []int, depth int) {
		k := fmt.Sprintf("%p %v %d", v, stack, len(ctx))
		if seen[k] {
			return
		}
		seen[k] = true
		count++
		if depth > f.opt.MaxDepth || len(stack) > f.opt.MaxFields || count > f.opt.MaxValues {
			o.Unknown = true
			return
		}
		switch v := v.(type) {
		case *ssa.Call:
			c := v.Common()
			if callee := c.StaticCallee(); callee != nil {
				if fact, ok := f.builders[callee]; ok {
					facts[fact] = true
					return
				}
			}
			switch {
			case c.IsInvoke():
				walk(c.Value, nil, depth+1)
			case c.Signature().Recv() != nil && len(c.Args) > 0:
				walk(c.Args[0], nil, depth+1)
			default:
				o.Unknown = true
			}
		case *ssa.Parameter:
			fn := v.Parent()
			for i, p := range fn.Params {
				if p != v {
					continue
				}
				o.handed = append(o.handed, handed{fn, i, append([]int{}, stack...)})
				if !up {
					continue
				}
				if n := len(ctx); n > 0 {
					site := ctx[n-1]
					ctx = ctx[:n-1]
					if arg := argFor(site, i); arg != nil {
						walk(arg, stack, depth+1)
					} else {
						o.Unknown = true
					}
					ctx = append(ctx, site)
					continue
				}
				callers := 0
				for _, c := range f.g.Callers(fn) {
					if _, isGo := c.Site.(*ssa.Go); isGo || pkglp.In(c.Caller()) {
						continue
					}
					if arg := argFor(c.Site, i); arg != nil {
						callers++
						walk(arg, stack, depth+1)
					}
				}
				if callers == 0 {
					o.Unknown = true
				}
			}
		case *ssa.FreeVar:
			fn, bound := v.Parent(), false
			if outer := fn.Parent(); outer != nil {
				for _, b := range outer.Blocks {
					for _, in := range b.Instrs {
						mc, ok := in.(*ssa.MakeClosure)
						if !ok || mc.Fn != fn {
							continue
						}
						for i, fv := range fn.FreeVars {
							if fv == v && i < len(mc.Bindings) {
								bound = true
								saved := ctx
								ctx = nil // the calls that led here are not the outer function's callers
								kept(mc.Bindings[i], stack, depth+1)
								ctx = saved
							}
						}
					}
				}
			}
			if !bound {
				o.Unknown = true
			}
		case *ssa.Phi:
			for _, e := range v.Edges {
				walk(e, stack, depth+1)
			}
		case *ssa.Field:
			walk(v.X, push(stack, v.Field), depth+1)
		case *ssa.FieldAddr:
			kept(v.X, push(stack, v.Field), depth+1)
		case *ssa.UnOp:
			if v.Op != token.MUL {
				o.Unknown = true
				return
			}
			if fa, ok := v.X.(*ssa.FieldAddr); ok {
				kept(fa.X, push(stack, fa.Field), depth+1)
				return
			}
			kept(v.X, stack, depth+1)
		case *ssa.Alloc:
			kept(v, stack, depth+1)
		case *ssa.IndexAddr:
			kept(v.X, stack, depth+1)
		case *ssa.Slice:
			kept(v.X, stack, depth+1)
		case *ssa.Index:
			walk(v.X, stack, depth+1)
		case *ssa.MakeInterface:
			walk(v.X, stack, depth+1)
		case *ssa.ChangeType:
			walk(v.X, stack, depth+1)
		case *ssa.ChangeInterface:
			walk(v.X, stack, depth+1)
		case *ssa.Convert:
			walk(v.X, stack, depth+1)
		case *ssa.TypeAssert:
			walk(v.X, stack, depth+1)
		case *ssa.Extract:
			walk(v.Tuple, stack, depth+1)
		case *ssa.Const:
			// no address
		default:
			o.Unknown = true
		}
	}
	walk(v, stack, 0)
	for fact := range facts {
		o.Facts = append(o.Facts, fact)
	}
	return o
}
