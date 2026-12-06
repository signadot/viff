package prove

import (
	"fmt"
	"go/token"

	"golang.org/x/tools/go/ssa"
)

// A read marker says a value the code holds is a fact (Saw, SawAs). The
// moment that matters is not where the marker stands: it is where the
// value was read from memory. earlyRead finds those places in the function
// the marker is in, and answers why the marker cannot stand for them, or ""
// where it can: every one of them is in this function, and no mutex is
// taken or let go of between it and the marker, so that whatever is held
// at the marker was held at the read.
//
// A value no read in this function gave, one handed in or answered by a
// call, was read at a moment this function does not see.
func (sys *System[S]) earlyRead(at ssa.Instruction, v ssa.Value) string {
	var loads []ssa.Instruction
	handed := ""
	seen := map[ssa.Value]bool{}
	var walk func(v ssa.Value)
	walk = func(v ssa.Value) {
		if v == nil || seen[v] {
			return
		}
		seen[v] = true
		switch x := v.(type) {
		case *ssa.Const, *ssa.Function, *ssa.Builtin, *ssa.Global, *ssa.Alloc, *ssa.MakeClosure:
			return
		case *ssa.Parameter:
			if handed == "" {
				handed = "handed in as " + x.Name()
			}
			return
		case *ssa.FreeVar:
			if handed == "" {
				handed = "captured as " + x.Name()
			}
			return
		case *ssa.Call:
			if _, builtin := x.Call.Value.(*ssa.Builtin); !builtin {
				handed = fmt.Sprintf("answered by a call at %s", sys.short(x.Pos()))
				return
			}
		case *ssa.UnOp:
			if x.Op == token.MUL {
				loads = append(loads, x)
				return // where the pointer came from is not when it was read
			}
			if x.Op == token.ARROW {
				handed = fmt.Sprintf("received at %s", sys.short(x.Pos()))
				return
			}
		case *ssa.Lookup:
			loads = append(loads, x)
			walk(x.X)
			return // the key says which, not when
		case *ssa.Index:
			loads = append(loads, x)
			walk(x.X)
			return
		}
		in, ok := v.(ssa.Instruction)
		if !ok {
			return
		}
		for _, op := range in.Operands(nil) {
			if op != nil {
				walk(*op)
			}
		}
	}
	walk(v)
	if len(loads) == 0 {
		return handed // "" for a constant: nothing was read
	}
	if c, ok := v.(*ssa.Call); ok && handed != "" && seen[c] {
		return handed
	}
	// The mutex operations of the function, and whether one lies between a
	// load and the marker.
	var ops []ssa.Instruction
	for _, b := range at.Parent().Blocks {
		for _, in := range b.Instrs {
			if c, ok := in.(ssa.CallInstruction); ok {
				if _, isDefer := in.(*ssa.Defer); isDefer {
					continue
				}
				if _, _, is := mutexOp(c.Common()); is {
					ops = append(ops, in)
				}
			}
		}
	}
	for _, l := range loads {
		for _, op := range ops {
			if reaches(l, op) && reaches(op, at) {
				return fmt.Sprintf("its value was read at %s, and a mutex is taken or let go of at %s before it is said to be the fact", sys.short(l.Pos()), sys.short(op.Pos()))
			}
		}
	}
	return ""
}

func (sys *System[S]) short(p token.Pos) string {
	at := sys.pos(p)
	return fmt.Sprintf("%s:%d", shortFile(at.Filename), at.Line)
}

// reaches reports whether b can run after a, in the function both are in.
func reaches(a, b ssa.Instruction) bool {
	idx := func(in ssa.Instruction) int {
		for i, x := range in.Block().Instrs {
			if x == in {
				return i
			}
		}
		return -1
	}
	if a.Block() == b.Block() && idx(a) < idx(b) {
		return true
	}
	seen := map[*ssa.BasicBlock]bool{}
	queue := append([]*ssa.BasicBlock{}, a.Block().Succs...)
	for len(queue) > 0 {
		blk := queue[0]
		queue = queue[1:]
		if seen[blk] {
			continue
		}
		seen[blk] = true
		if blk == b.Block() {
			return true
		}
		queue = append(queue, blk.Succs...)
	}
	return false
}
