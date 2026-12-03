#!/usr/bin/env python3
"""Shrinks a generated function on which sym's test fails, a line at a time.
From lp/static, with sym/symtest/gen.go holding the function:

    python3 sym/reduce.py G_int_19
"""
import subprocess, sys, re, os
name = sys.argv[1]
p = "sym/symtest/gen.go"
src = open(p).read()
m = re.search(r"^func %s\(.*?^}\n" % re.escape(name), src, re.S | re.M)
body = m.group(0).split("\n")
def fails(lines):
    open(p, "w").write(src[:m.start()] + "\n".join(lines) + src[m.end():])
    r = subprocess.run(["go", "test", "-count=1", "-run", "TestGenerated", "./sym/"], capture_output=True, text=True,
                       env=dict(os.environ, SYM_ONLY=name))
    out = r.stdout + r.stderr
    return "does not admit" in out or "admits another" in out or "pinned down at" in out, out
ok, out = fails(body)
if not ok:
    print("does not fail:\n" + out[-600:]); open(p, "w").write(src); sys.exit(1)
changed = True
while changed:
    changed = False
    i = 1
    while i < len(body) - 2:
        l = body[i].strip()
        # a single statement, or an if/for block from its line to its closing brace
        j = i
        if l.endswith("{"):
            depth = 0
            for k in range(i, len(body)):
                depth += body[k].count("{") - body[k].count("}")
                if depth == 0:
                    j = k; break
            if "else" in body[j]:
                i += 1; continue
        elif l.startswith("}") or l.startswith("return") and i == len(body) - 3:
            i += 1; continue
        trial = body[:i] + body[j+1:]
        f, _ = fails(trial)
        if f:
            body = trial; changed = True
        else:
            i += 1
ok, out = fails(body)
print("\n".join(body))
print([l.strip() for l in out.splitlines() if "_test.go" in l][0][:300])
open(p, "w").write(src)
