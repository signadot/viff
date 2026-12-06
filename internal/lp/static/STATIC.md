# Reading the code: `lp/static`

> Brought into viff from proofex (branch `work/history`, its working tree as
> of 2026-12-04). Paths such as `demo/`, `viff/*.txt`, `GOALS.md`,
> `JOURNAL.md` and `SHOWCASE.md` are in that repository, not here. In viff,
> `lp` is `internal/lp` and this module is `internal/lp/static`.

The part of proofex that checks a package against its model without running
it. `DESIGN.md` has the whole shape: three links from statements down to
the code. This file is the detail of what reads code, as built.

Sections 1 to 7 are the first reader: which facts each step's code may
change, with the store's writes followed to their addresses. It reads no
conditions. Sections 8 to 13 are the prover (`lp/static/prove`,
`lp/static/sym`), which reads conditions and is what `go test` runs.
Sections 14 and 15 are what is not built and what is open. The two readers
share loading and the vocabulary and little else; the first has not been
folded into the second.

## 1. What is being related

Three accounts of the same package, over one vocabulary of facts and steps:

| account | where it comes from | what it is |
|---|---|---|
| the model | `P/libproof`, written by a person | what is meant to happen |
| the run | recording or driving, with markers on | what did happen, in the runs there were |
| the reading | P's source, read by this tool | what may happen |

For any quantity (the facts a step writes, the states it is taken in) the
run is a floor and the reading is a ceiling. The model is right where it
lies between them:

    run  ⊆  model  ⊆  reading

A model below the floor is wrong about the code. A model the ceiling does
not contain says the code may do what the model forbids: a bug, or a ceiling
to be lowered by reading more closely. A run above the ceiling means the
reading is wrong, and is reported as that.

**What it is for.** If every step the code can take is a step of the model,
over the facts both speak of, then every statement shown of the model holds
of the code. The model is small enough to check exhaustively and the code is
not. Running the code samples it; this is the piece that covers every path.

**Where it is.** The first reader (sections 2 to 7) reads which facts each
step's code may change: no conditions, no values beyond constants, no
order. Of eight bugs seeded in viff its output changed for one. The prover
(sections 8 on) reads conditions, and is what gives a verdict.

## 2. What it reads

Everything it recognises is a call into `lp` on a value declared in a
`libproof` package. No comments, no strings, no naming conventions.

| in the source | what is taken from it |
|---|---|
| `lp.About[S, K](...)` | what a model is about: its state type and key type |
| `lp.NewProcess[K](name, in)` | a process, and the one it runs inside |
| `lp.Store`, `Rebuilt`, `Disposable`, `Owed`, `Alive`, `OutsideFact`, `GhostFact` | a fact: the variable, its field, type, place, kind, process, carrier |
| `lp.NewStep(of, p, (*S).X)` | a step, its process, and its method |
| `lp.Assumed`, `lp.AssumedOf`, `lp.AssumedEach` | a step no code of this package takes |
| `X.Begin(key)`, `sp.End()`, `sp.Cancel()` | the code starts step X; took it; did not |
| `F.Set(key, v)` | a write of fact F, to the constant `v` or to some value |
| `F.TODO(key, why)`, `X.TODO(key, why)` | the model is known not to cover this |
| `P.New(k)`, `P.Gone(k)`, `lp.Under`, `lp.Gone` | a process comes, goes; a thing is held by one |
| `lp.Bind(F, builder, reader)` | `builder` makes the address of fact F in the store |
| `lp.Wrote(w)` | where the store tells of a write |

`pkglp` is the one package that knows these names: a table of lp's functions
and what each is for, checked against lp itself when a program is loaded. A
rename in lp stops the reader with a message.

It does not read test files, so it reads no entries (`lp.Enter`, `lp.Cause`),
no `lp.Must` and no test-side declarations.

## 3. Rules the code keeps

They make every marker resolvable to a declared fact or step by looking at
the call alone, with no pointer analysis. Where one is broken the stage that
meets it reports a breach, and what could not be read is left out of what
follows.

| | Rule | Checked |
|---|---|---|
| 1 | A fact, step, process, thing or places is one package-level `var` in a `libproof`, set once by one `lp` constructor, and never copied into a variable, field, parameter or interface. | yes |
| 2 | A marker is called on that variable directly: `firinglp.Live.Set(...)`. | yes |
| 3 | A fact's accessor is the address of one field of the state struct. | yes |
| 4 | A span is a local. `End` and `Cancel` are called in the function that called `Begin`, directly or by `defer`. A span is not stored, returned or passed. | yes |
| 5 | Every path from a `Begin` reaches an `End` or `Cancel` of that span. | yes |
| 6 | Inside a span, a marker of the same model has the span's key. | no |
| 7 | `lp.Bind` names a declared fact and a named function. | yes |

Rule 4 is what makes "the code of a step" well defined: the instructions
between `Begin` and `End` in one function, and everything those call.

viff breaks one, once: `trackAs(fp, step)` begins a step it is handed (rule
2). The region still opens, and the changes in it are reported as in no
step's code, since which step it is cannot be read.

## 4. Stages

A line of packages. Each takes what the ones before made and makes one
value that can be printed; none reaches back.

| stage | makes |
|---|---|
| `load` | the program: type-checked packages and `go/ssa`. The module's own packages from source, dependencies from export data. |
| `vocab` | what the models declare: facts, steps, bindings |
| `site` | every call into `lp` in the code, as a fact or step of the vocabulary |
| `calls` | who may call whom: CHA, then VTA over it |
| `region` | the code of each step: from its `Begin` to its `End` or `Cancel`, and what that calls |
| `addr` | where the address of each write to the store was made |
| `summary` | for each step, at each `Begin`, what its code may change |
| `model` | for each step, the fields its method assigns |
| `finding` | where code, model and a recording disagree |
| `report` | all of it as text |

Beside the line: `pkglp` (section 2) and `rule` (section 3, as values).
`static.Read(Options)` runs the line and returns every stage's value.
`cmd/lpstatic` is options and nothing else:

    cd lp/static
    go run ./cmd/lpstatic -dir ../../../viff -trace ../../viff/trace-typed.jsonl ./...

`lp/static` is a module of its own. It depends on `golang.org/x/tools` and,
for the command, `github.com/scott-cotton/cli`; `lp`, which product code
imports, depends on nothing.

`testdata/lease` is a model and its code small enough that what should be
found is known beforehand; `static_test.go` reads it through every stage.

## 5. A step's code, and what it may change

**Region.** From a `Begin`, the instructions that may run before that span's
`End` or `Cancel`, and every function those may call. Where a function takes
one of two steps by a branch, each owns what follows on its side
(`region.Regions.Own`).

**Summary.** For step X as taken at one `Begin`:

- the facts with a `Set` in its region, each with its value where that is a
  constant;
- the facts in the store its region may write (section 6);
- one call path to each, as evidence.

And **loose**: every change of a fact that is in no step's region.

A step's summary is one set for the whole region. Two paths through it that
write different things are not told apart.

## 6. The store

A write to the store is marked once, at the store. Read as source, that says
only that any write may be any fact. `lp.Bind` names, for each fact, the
function that builds its address:

    lp.Bind(tasklp.Claim, ClaimRef, func(w lp.Written) (tasklp.RunKey, bool, bool) { ... })

A recording goes by the reader function; this tool goes by the builder.

`addr` follows the address of each write back from the store to where it was
made:

1. It starts where the store tells of a write (`lp.Wrote`) and finds which
   parameter of that function is the address.
2. It carries that up the call graph: every function that is handed the
   address of a write and passes it on.
3. Where a step's region calls one of those, the argument is followed back
   through fields, variadic arguments, function literals and callers to an
   `lp.Bind` builder: the write is of that fact.
4. Where it cannot be followed, the step is said to write "the store,
   somewhere".

Bounds, so it ends: 40 steps back along one line, 6 fields deep, 5,000
values for one question; past that is "somewhere". A method's result is
taken to be about what it was called on. Neither is justified beyond working
on viff.

## 7. Findings

For each step, three accounts side by side:

    go.viff.dev/viff/pkg/task/libproof.Resume   runs in Viffd
        begun at:        mirror.go:273 in mirror.Reflect
        model changes:   Handed Mirror
        code may change: (the store, somewhere) Mirror(true) Record(?) RunRec(?)
        recorded:        Mirror Record RunRec
        ! the code may change RunRec, which the model's step does not
            by mirror.Reflect → mirror.writeRun → mirror.write

| finding | means |
|---|---|
| the code may change F, which the model's step does not | the model is too narrow, or the reading too wide |
| the model's step changes F, which no path of the code does | the model is wrong, or F is unmarked |
| the code writes the store at an address not followed to a declared fact | a write outside the model, or the reading lost the address |
| a recording saw the step change F, which the reading says it cannot | the reading is wrong |
| a change in no step's code | a missing step, or a standing TODO |
| a step not taken anywhere in the code read | the world's, another concern's, or not instrumented |

**On viff:** 65 packages, 6,268 functions of its own, 52 facts and 75 steps
declared, 69 calls into `lp`, 77 functions handed the address of a write.
About ten seconds. Output in `viff/static.txt`.

- **17 findings, 11 of them "somewhere".** Most of the 11 are one thing: the
  attributed store rebuilds a write that carries grants; the reader cannot
  see that the write in hand carries none, so cannot tell which path was
  taken.
- **The other six**, none looked into further:

| step | finding | why |
|---|---|---|
| `Fire` | may change `Record` | too wide: `Begin` and `End` are each under the same condition, and the reader follows the path where the step never ends |
| `MirrorWritesRun` | may change `Record` | too wide: a function uses one address unless handed another, and the reader takes both |
| `RunHook` | may change `Claim` | true of the address: a hook that starts a sequence claims its run at the same kind of address. Not the fact the model means |
| `Settle` | may change `Record` | the code writes the task's `Record`; the firing model's `Settle` changes the firing's own `Record`, which is the same fact shared, and the reader does not know shares |
| `Resume` | may change `Record`, `RunRec` | the recording saw both too. The span is wider than the model's step: the mirror's first writes fall inside it, and the model has them as other steps |

- **Facts in memory read exactly**: what the code may change is what was
  recorded, with the constant.
- **Nothing recorded is outside the reading**, for any step.
- **Two changes in no step**: one from the rule 2 breach, one a standing
  TODO.

## 8. The prover, in one call

    func TestProof(t *testing.T) {
        prove.Run(t, joblp.Model(), "../..", "./job/...")
    }

`Run` loads the packages with their SSA, compiles the model to a circuit,
and does three things in order, each a set of queries to go-air/reach:

| | Function | Asks |
|---|---|---|
| link 1 | `Statements` | does each statement hold of every state the model reaches |
| link 3 | `Code` | does each taking of a step do what the step says, where the model can be |
| link 2 | `Between` | and still, with other steps between its reads and its writes |

Before them, `Agrees` checks the circuit of each model step against the
step run in Go. After them it prints the verdict and what it rests on, and
fails the test on any finding.

## 9. From SSA to a circuit: `sym`

One evaluator, for the model's steps and for product code. Its contract is
its package documentation (`sym/doc.go`): of one activation run alone to
its return, the circuit admits whatever Go does, and with no inputs of its
own says only what Go does. Every construct is read exactly, or becomes an
input recorded with where and why, or is refused.

| In the code | In the circuit |
|---|---|
| a bool | a literal |
| an integer, an enum | `Width` bits, exact in their signed range; outside it one of two buckets, below and above. Never wrapped, unless Go wraps there, and then as Go does |
| a pointer, a struct | followed field by field; an allocation is an object, the function's own until its address goes where this does not follow |
| a load from an object no longer its own, a string, a map, a channel, a slice | an input, with its position |
| a branch | both sides evaluated, merged where they join by a mux on the condition |
| a call it has the body of, a closure, a deferred call | gone into, 12 deep |
| any other call | listed; its result an input, what it was handed let go; what else it does is the prover's to say (it trusts: nothing to a fact) |
| a loop | its body once, from a state in which what a turn could change is unknown: any number of turns |
| `go`, a send, a map update | what is handed over is let go |
| a call the caller names | a hook: this is how markers are seen |

**Width is the refinement.** More bits never loses an exact answer. In the
prover every integer fact has `prove.Width` bits, and "no step leaves the
fact outside them" is a statement generated for each, checked like any
other: too few bits is a finding with a path, and the cure is more.

**Outside the contract:** other goroutines; a way that panics (taken not
to return, its deferred calls not run); and the order of evaluation where
Go leaves it open, where this reads go/ssa's and the compiler may choose
another.

It is tested against Go: 240 functions generated at random over four
kinds of integer, half with loops, and 27 by hand, on every input of a
small domain at four widths. The tests are checked by mutation
(`sym/mutate.py`).

A model step is a method on the state: its receiver's fields are the
latches, its result the guard, the fields at return the next state. A step
the evaluator cannot read is an error with the line, not an approximation.

## 10. The model as a circuit: `System`

- A latch for each bit of each fact, and one for each process being up,
  starting as the model's first state says.
- An input chooses a step. A step is taken when chosen, its guard holds and
  its process is up. A crash of a process is a step that clears the facts
  in that process's memory.
- A statement is a bad-state output: reachable means it fails.
- `reach` answers with IIC. Where the bad state is reachable, bmc finds a
  trace, which is decoded to steps and states and replayed through the Go
  steps (`Diverge` says where a replay departs).
- `Many` builds n copies sharing what the model shares, for statements of
  every one of n things.

## 11. Link 3: `Code`

**Finding the takings.** Functions are evaluated from their entry with the
markers hooked. `Begin` opens a taking; `End` and `Cancel` are its exits,
each with the condition of the path that reaches it; `Set` gives a fact's
next value on that path; `Now` is a fact's latches at that moment; and an
`lp.Invariant` is its expression evaluated there (the closure is read like
any other code), noted, and added to the condition of the way onward.
`Saw` and `SawAs` are the short forms of the commonest invariant: they tie
an expression in the code to a fact's latch, or to a function of it.
Functions that take steps are read first, then every other function, so a
`Set` in no step is found. `System.From` names the functions to read from
where reading all of them is too much; `System.Marked` names the facts the
code is taken to read only through markers.

**The path to the `Begin` counts.** A taking is read from the function the
evaluation started in. A condition made by a caller is part of the
condition under which `End` is reached.

**The questions.** Each is one output on the model's circuit with the
taking's conditions over the same latches, so "where the model can be" is
reach's to decide:

| Kind | Bad state |
|---|---|
| `GoesOn` | the code reaches `End` and the step's guard does not hold |
| `Leaves` | the code reaches `End` and a fact's next value differs from the step's |
| `BacksOut` | the code reaches `Cancel`, the guard holds, and no unknown input was involved |
| `Touches` | the code reaches `Cancel` having set a fact |
| `Loose` | a fact is set outside every taking |
| `Unended` | a return is reached with the taking neither ended nor cancelled |
| `Never` | (the other way) no reachable state lets the code reach `End` |
| `Broken` | an invariant is false there, with nothing unseen to blame, or under every value of what is unseen |

**An invariant's standing** (`prove/invariant.go`). Is "the way here, and
the invariant false" reachable? If not, it is proved. If so, and the
invariant turns on no input the reading made, it is refuted. If it does
turn on some, each value of them is tried (up to 8 bits of them): where
some state has no value under which the way and the invariant both hold,
it is refuted; otherwise it is said, and relied on. A refuted invariant
has cut the way it is on, which the `Never` check then also reports.

A taking is checked only where its process is up. A finding carries the
line, the line the step was begun at, the fact and both values, the path of
model steps to a state where it happens, and the positions of unknown
inputs it depended on. `Unread` lists what could not be read and why.

## 12. Link 2: `Between`

For each taking, with its sites in the order the code comes to them, each
with the mutexes held there:

- every read gets a moment of its own: a snapshot of the latches it reads,
  taken when an input says so, in order;
- between moments any step may be taken, except a step barred from that
  moment on;
- step `E` is barred from the first read after which this code holds,
  until its end, a mutex that every write site of `E`'s takings is under;
- a crash of the taking's own process ends the taking;
- the bad state: the code goes on with what its snapshots say, and at the
  write the step's guard does not hold or a fact is left otherwise.

An invariant inside the taking is asked the same way: at the moment its
last read is made, with what each read saw, is "the way here, and the
invariant false" reachable? If it is, and it was not at a single moment,
the finding is `Unkept`.

A mutex is identified by the struct field it is. `Lock`, `Unlock`, and
`defer Unlock` are seen by the evaluator's hook. The result is findings of
kind `Between`, each a path with "the code reads here" and "the code writes
here" marked, and the exclusions used.

## 13. What it has been run on

| | Model | Code | Result |
|---|---|---|---|
| `demo/job` | 5 facts, 4 steps, 2 statements | 144 lines, 2 invariants | all three links, a quarter to half a second; thirteen seeded faults found |
| `demo/count` | one number | none | a tally to 150 refused at 4 and 8 bits, proved at 9 and more |
| viff, firing of a rule | 17 statements | none | link 1 agrees with explicit search on every statement |
| viff, `internal/trigger` | the same | 7 takings, no reads marked | read in 1 min 47 s; every guard unknown, each with its lines |
| viff, `TakeEnd` from `reap` | the same | 3 reads marked | link 3 holds; link 2 gives one finding (`viff/takeend.txt`), a bug since fixed upstream; 6.5 s in all |

## 14. Not built

- **Reads of the store.** A fact at a bound address is read through calls
  that are not followed, so the prover knows it only through an invariant
  somebody wrote. Sections 5 and 6 follow writes to addresses; that is not
  connected to the prover.
- **An invariant outside a taking, or at a loop**, with other steps
  between. Inside a taking it is judged so (section 12).
- **Refinement as a loop**: track a read, resolve an address, split by
  path, inline further, take an assumption, each offered from a finding.
- **`lp.Must`**: that an entry leads to a `Begin`.

## 15. Open

- **Cost on a real package.** Reading from every function of a package of
  40,000 lines is not affordable as built; one named function is seconds.
  `Between` over all takings of the firing model ran out of memory.
- **Bounds.** Inlining depth. (Integers that outgrow their bits are found;
  loops are read as any number of turns.)
- **What an invariant costs to write.** A closure at every decision is
  more than `Saw`. A run with the `proof` tag checks one that is over the
  code's own values; one that asks the model is checked only where
  something follows the model beside the run.
- **Shared facts.** Which fact of one model is which of another is said in
  a test file (`lp.Share`), which the prover does not load.
- **Which process code runs in.** Code reached from steps of two processes,
  and what a crash of each can interrupt.
- **The reader function of `lp.Bind`** is not derived from the builder, so
  the two can disagree.
- **Generics and reflection**: not seen to matter on viff, not checked.
- **Two readers.** The first (sections 1 to 7) and the prover overlap in
  purpose. What of the first survives is its following of store addresses.
