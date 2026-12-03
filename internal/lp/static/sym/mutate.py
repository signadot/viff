#!/usr/bin/env python3
"""Mutation check of sym's tests: each change below breaks the evaluator in
one way. The tests must fail for every one of them.

    cd lp/static && python3 sym/mutate.py
"""
import subprocess, sys, os
M = [
 ("order of integers reversed", "value.go", "	lt := d[w]\n", "	lt := d[w].Not()\n"),
 ("integers wrap silently, as before", "value.go", "		out.Lo = e.C.And(neg, top.Not())\n		out.Hi = e.C.And(neg.Not(), top)\n", "		_ = neg\n		_ = top\n"),
 ("arithmetic from a bucket trusted", "value.go", "	lost := e.C.Or(e.bucket(a), e.bucket(b))\n	if lost == e.C.F {", "	lost := e.C.F\n	if lost == e.C.F {"),
 ("same bucket taken as equal", "value.go", "	same := C.Or(C.And(a.Lo, b.Lo), C.And(a.Hi, b.Hi))\n	if same == C.F {\n		return Bool{yes}\n	}\n	u := C.Lit()\n	e.Inputs = append(e.Inputs, Input{u, pos, \"whether", "	same := C.Or(C.And(a.Lo, b.Lo), C.And(a.Hi, b.Hi))\n	if true {\n		return Bool{C.Or(yes, same)}\n	}\n	u := C.Lit()\n	e.Inputs = append(e.Inputs, Input{u, pos, \"whether"),
 ("conversion is the identity", "eval.go", "				f.vals[in] = e.Convert(v, in.X.Type(), in.Type(), in.Pos())", "				f.vals[in] = v"),
 ("nothing escapes", "mem.go", "	work := refs(nil, v)\n	seen := map[*Obj]bool{}", "	work := refs(nil, nil)\n	seen := map[*Obj]bool{}"),
 ("merged addresses not let go", "value.go", "	e.dropped = refs(refs(e.dropped, t), f)\n", ""),
 ("a loop forgets nothing in memory", "eval.go", "			e.havoc(in, pos)\n", ""),
 ("a loop carries its entry values", "eval.go", "				f.vals[in] = e.Fresh(in.Type(), in.Pos(), \"a value a loop carries round\")", "				f.vals[in] = f.get(in.Edges[0])"),
 ("deferred calls not run", "eval.go", "	if _, err := f.invoke(sub, d.at, d.call, d.fn, d.args); err != nil {\n		return err\n	}", "	_ = sub"),
 ("deferred calls run on every way", "eval.go", "	sub.Cond = e.C.And(was, d.cond)\n", "	sub.Cond = was\n"),
 ("a store to a whole struct dropped", "eval.go", "		e.eachCell(r.O, func(p *Obj, i int) { st.Store(p, i, Unknown{}) })\n		return\n	}\n	f.copyInto(st, r.O, src)", "		return\n	}\n	_ = src"),
 ("a struct taken by value is not copied", "eval.go", "				return f.snapshot(st, r.O, in.Pos())", "				return r.O"),
 ("the else of a branch taken too", "eval.go", "t.Cond, el.Cond = e.C.And(st.Cond, c), e.C.And(st.Cond, c.Not())", "t.Cond, el.Cond = e.C.And(st.Cond, c), st.Cond"),
 ("subtraction is addition", "eval.go", "				return e.Arith(a, b, true, in.Type(), in.Pos())", "				return e.Arith(a, b, false, in.Type(), in.Pos())"),
 ("a goroutine's captures stay private", "eval.go", "			e.Escape(st, f.get(c.Value))\n			for _, a := range f.args(c) {", "			for _, a := range f.args(c) {"),
 ("a call not followed leaves its arguments private", "eval.go", "		e.Escape(st, fn)\n		for _, a := range args {\n			e.Escape(st, a)\n		}\n		e.Calls", "		e.Calls"),
 ("min is max", "eval.go", "			if bi.Name() == \"max\" {", "			if bi.Name() == \"min\" {"),
]
# Not in the list, because it changes nothing: in fit, for an unsigned kind,
# "out.Hi = top" for "out.Hi = Or(neg, top)". A negative result of exact
# operands is more than -2^(w-1), so its bit w-1 is set whenever it is
# negative. The Or is kept for being plainly right.
only = sys.argv[1] if len(sys.argv) > 1 else ""
M = [m for m in M if only in m[0]]
d = os.path.join(os.path.dirname(os.path.abspath(__file__)))
alive = 0
for name, fn, a, b in M:
    p = os.path.join(d, fn)
    src = open(p).read()
    if src.count(a) != 1:
        print("STALE    %s: the text to change is there %d times" % (name, src.count(a))); alive += 1; continue
    open(p, "w").write(src.replace(a, b))
    try:
        r = subprocess.run(["go", "test", "-count=1", "-run", "TestByHand|TestSays|TestGenerated", "./sym/"],
                           cwd=os.path.dirname(d), capture_output=True, text=True, env=dict(os.environ, SYM_ONLY=os.environ.get("SYM_ONLY", "_1")))
    finally:
        open(p, "w").write(src)
    out = r.stdout + r.stderr
    if r.returncode == 0:
        print("SURVIVED %s" % name); alive += 1
    elif "[build failed]" in out or "cannot" in out and "FAIL" not in out:
        print("BUILD    %s\n%s" % (name, out[:400])); alive += 1
    else:
        first = [l.strip() for l in out.splitlines() if "_test.go" in l][:1]
        print("killed   %-48s %s" % (name, (first[0][:110] if first else "")))
print("%d of %d not killed" % (alive, len(M)))
sys.exit(1 if alive else 0)
