# Design

> Brought into viff from proofex (branch `work/history`, its working tree as
> of 2026-12-04). Paths such as `demo/`, `viff/*.txt`, `GOALS.md`,
> `JOURNAL.md` and `SHOWCASE.md` are in that repository, not here. In viff,
> `lp` is `internal/lp` and this module is `internal/lp/static`.

The shape of proofex. `GOALS.md` is what it answers to, `README.md` how to
use it, `STATIC.md` how the code is read, `SHOWCASE.md` what runs and with
what result.

Each part says whether it is **built** or **not built**. Not built means
designed and nothing more. All three links are built and run under
`go test` on two small packages (`demo/`); on viff, link 1 runs on the
firing model and links 2 and 3 on one step of it.

## The problem

A package grows by iteration: a design, a plan, tests, a fix, another design.
Each step looks sound, and the whole becomes more than a person or an agent
can hold. Nothing along the way measures what accumulates, and nothing says
in one place what the package is meant to do.

The aim is a small executable model in plain Go, kept beside the code, and a
proof under `go test` that the code is contained in it. A change is made to
the model first.

## The shape

Four things, and three links between them. A statement shown at the top
holds at the bottom if each link holds.

    statements        what must always be so, as a person would say it
        |  1
    the model         steps a person wrote, each one atomic
        |  2
    the fine model    the same, cut at every site of the code: generated
        |  3
    the code

| Link | Says | Shown by | State |
|---|---|---|---|
| 1 | every state the model can reach satisfies each statement | the model as a circuit, by go-air/reach | built (`prove.Statements`); explicit search (`lp.Explore`) stands beside it |
| 2 | the fine model does nothing the model does not: each taking's reads and writes, with other steps between them, amount to its one step | a query on the model for each taking, with exclusions inferred from mutexes | built (`prove.Between`); commutation and declared exclusions are not |
| 3 | the code does nothing the fine model does not: it takes a step only where the step can be taken, and leaves what the step leaves | reading each taking's code into a circuit, and a query on the model | built (`prove.Code`) |

Link 1 is about the model alone. Link 3 reads code and argues nothing about
interleaving: it takes the code's reads to be of one state. Link 2 removes
that: it needs from the code only where the reads and writes are, in what
order, and which mutexes are held at each.

**What is declared and not found.** Which code state is which model state,
and which stretch of code is which step, are said by markers. A containment
proof ordinarily has to find that mapping. Here it is given, so each link
is a local check and not a search.

**What the code says.** Two kinds of thing, at the places it does them:
what happens (a step is taken, a fact changes) and what is so (an
invariant: a predicate the code relies on there). Everything the proof
knows of the code beyond its own text comes in through those ("Markers").

**What a proof rests on.** Every link may use what it does not itself
show. Each such thing has a standing, and a verdict names them ("What a
result rests on"). The end result is a proof under stated assumptions,
some proved, some checked by a run, some trusted.

**Running the code proves nothing.** A recording of the package's tests and
a simulation along the model's paths are both built. They refute, cheaply:
a reading, an assumption, a model. And they replay a counterexample.

## The objects

**Thing.** What a model is about: a run of a task, a firing of a rule, a
charter package. It has a state type and a type that names one of them (its
key).

**Fact.** One piece of a thing's state. It has a type, finitely many values,
and a place: the store, the memory of a named process, outside the system,
or nowhere. A **ghost** is a fact in no place: the model keeps it so that a
statement can be said (how many times a hook has run), and nothing in the
code is it.

**Process.** Something that can die and start again, losing its memory. A
process may run inside another, and dies when it does.

**Step.** One thing that may happen: a method on the state that says whether
it can, and changes a copy. A step runs in a process, or is the world's.

**Statement.** A predicate on states. It holds of a model when every state
the model can reach satisfies it. There is no other kind of property.

**Model.** Things' facts, steps, statements and a starting state, for one
concern.

**Concern.** What one model is about. Concerns meet at facts they share.

**Party.** Somebody a concern supposes things of: its task, its charter.

**Marker.** A call in the code that says what happens there: a step is
taken, a fact changes.

**Invariant.** A predicate in the code, at a point, that the code relies on
there. It may speak of the code's own values and of the model's facts.

**View.** A function from what the code holds to what a fact is: how
something the model cannot hold (a record, a map, a status string) is
said in the model's terms.

**Site.** One operation in the code that the model can see: a read of a
fact, a write of one, the taking or releasing of a lock.

**Taking** (also: region). The code of one taking of a step: a `Begin`,
what runs before the span's `End` or `Cancel`, what that calls, and the
reads made on the way to the `Begin` from the function the code is read
from. A `go` inside it starts code that is not in it.

**Fine model.** The model with each taking's reads and writes at moments of
their own, and other steps between. Generated from the code, not written.

**Exclusion.** Step `E` cannot be taken while step `X` is between two of
its sites, for a stated reason: a lock both hold, a goroutine both run on.

**Commutation.** Two steps, taken in either order from any state where both
can be, end in the same state over the facts that matter.

**Assumption.** Anything a proof uses and does not itself show. It has a
standing.

**Entry.** A place the world comes into the code: a step of the model that
is not the code's own, and the function that brings it about.

**Declaration.** A statement in a test, or in the code, that a run leaves
the model at a named step or fact for a known reason.

## Layout

One library, `lp`, with no dependencies; the reader and prover in
`lp/static` (its own module: x/tools, go-air/reach, go-air/gini); and for a
package `P`:

    P/libproof/              P's things, facts, values, steps, statements, model.
                             Imports lp and other libproofs. Nothing of P.
    P/*_proof.go             in package P, proof tag: binds P's store writes to facts.
    P/*.go                   markers, in the product code.
    P/proof/                 the proof: `prove.Run(t, model, dir, patterns...)`; follows recordings.
    P/drive_proof_test.go    in package P: a world, the entries, the driven test.

- `P` imports `P/libproof` to mark its code. The `libproof` packages follow
  the import graph.
- A fact is declared by the package that owns it. A fact in the store is
  owned by the package that defines its address.

Everything is a Go value declared once, and referred to by that value:

    var Firings = lp.About[Firing, FiringKey]("a firing of a rule about one address")
    var Engine  = lp.NewProcess[EngineKey]("engine", tasklp.Viffd)
    var Charter = lp.NewParty("the charter a rule is of")

    var Claim = lp.Store(Firings, func(s *Firing) *bool { return &s.Claim })
    var Rules = lp.Rebuilt(Firings, Engine, func(s *Firing) *bool { return &s.Rules })
    var Open  = lp.Disposable(Firings, Engine, func(s *Firing) *bool { return &s.Open })
    var Live  = lp.Owed(Firings, Engine, func(s *Firing) *Liveness { return &s.Live }, Claim)

    var Fire       = lp.NewStep(Firings, Engine, (*Firing).Fire)
    var StartRules = lp.AssumedOf(Firings, Charter, (*Firing).StartRules)

Nothing is matched by name except a fact to its struct field, which is read
off the accessor.

## Memory and the store

Most hard problems in this kind of code have one shape: something was true
in a process's memory, the process died, and what came back did not agree
with what was written down. So it is built in, not left to each model.

**What a model declares.** Each fact's place, and for a fact in memory which
of these it is:

| Kind | Meaning | Also declared |
|---|---|---|
| Rebuilt | it can be had again from the store | |
| Disposable | losing it loses nothing anybody is owed | |
| Owed | losing it loses an obligation | the fact in the store that carries it |
| Alive | the process is up | |

**What `lp` does with that.**

| | State |
|---|---|
| Generates `Crash(p)` for each process: it may happen in any state, and clears exactly the memory of `p` and of every process inside it. Nobody writes a crash step, so nobody forgets a field in one. | built |
| Generates `New(p)`: the process comes up again. | built |
| Adds "its process is alive" to the guard of every step that runs in one. | built |
| Generates `Carried(F)` for each owed fact: while the obligation stands, its carrier in the store says so. | built |
| Says so where a recorded step made two writes to the store: under a crash that is two steps. | built |
| Checks a rebuilt fact is what its sources say once the start has finished, and is not read before. | not built |
| Checks every statement still holds with a disposable fact lost at any point. | by the crash only |
| Durability weaker than "at once"; one artifact in the store allowed to run ahead of another. | not built |

## Markers

The code says two kinds of thing.

**What happens.**

    sp := firinglp.Settle.Begin(key)      a step is being taken, about key
    sp.End()                              it was
    sp.Cancel()                           it could not be
    firinglp.Live.Set(key, firinglp.IsLive)     a fact in memory changes
    lp.Bind(fact, builder, reader)        which store writes are this fact
    firinglp.Engine.New(k), .Gone(k)      a process comes up, goes
    lp.Under(thing, key, process, pk)     the thing named key is held by process pk

- A step is marked like a mutex or a span: `defer X.Begin(key).End()`.
  Every change of a fact between the two, by that goroutine, belongs to
  the step. `Cancel` is there because code often begins a step and finds
  it cannot be taken: the claim is held, the store refuses.
- A fact in memory is marked where it is assigned. A fact in the store is
  marked once, where the store commits, through `lp.Bind`.

**What is so.**

    lp.Invariant(lp.Expr(func() bool { return ok == (firinglp.Live.Now(key) != firinglp.NotLive) }))

An invariant is a predicate at a point, which the code relies on there.
`lp.Expr` makes it a function, so that without the `proof` tag it is never
run. `F.Now(key)` is the fact as the model has it at that moment.

It is the one form for everything the code knows that the proof cannot
see for itself:

| What the code knows | As an invariant |
|---|---|
| a value it holds is a fact | `v == F.Now(key)` |
| something it holds says something of a fact (a view) | `task.TerminalStatus(status) == Record.Now(key).Terminal()` |
| two things are the same thing | `fp.occurrence == occurrence` |
| what a write to the store answered | `won == !Claim.Now(key)`, said before the write |
| what a call answered about a value | `never == Dead.Now(key)` |
| something the design guarantees here | `Claim.Now(key)`, where a job held is being released |

The first two have short forms, which read better in a condition:

    if !firinglp.Open.Saw(key, e.isOpen()) { return }
    if lp.SawAs(firinglp.Live, key, firinglp.Liveness.Is, ok) { ... }

`Saw` answers its argument, so the code's own expression still decides.

Keys are typed, so a run and an engine cannot be confused. Run with the
`proof` tag, the markers report to the file named by `LP_OUT`, and an
invariant is checked where the run comes to it.

## Link 1: the model keeps its statements (built)

Two ways, side by side.

**`lp.Explore`** visits every state a model can reach, as Go structs. It is
exact and immediate up to tens of thousands of states. On a model with a
fault that lets a counter run it does not end.

**`prove.Statements`** makes the model a circuit and gives it to
go-air/reach. Latches are the facts; inputs choose a step; a crash is a
step; a statement is a bad-state output. The steps are not translated by
hand: each step's Go method is read from its SSA into the circuit by the
same evaluator that reads product code (`lp/static/sym`). A step it cannot
read is refused, with the line.

- `prove.Agrees` sets each step's circuit beside the step run in Go, on the
  initial state and on random states, and fails on any difference.
- IIC ends in an inductive invariant or says the bad state is reachable. A
  trace is then found by reach's bmc, decoded to steps, and replayed
  through the Go steps. A trace that does not replay is reported as such.
- `prove.Many` checks a model's statements of n things at once, sharing
  what the model says they share.

What a person sees of a failed statement is a numbered story of steps with
each fact that changed. What is kept of one that holds is the invariant.

**Not built:** a join of concerns as a conjunction over shared latches; the
invariant's clauses kept and rechecked when the code changes; an argument
from n things to every n.

## Link 2: a taking is one step (built in part)

The model's step is atomic. The code of one reads, and later writes, and
other code runs between. Whether that matters is not assumed either way.

**Start with nothing atomic.** Each read a taking makes has its own moment,
in the order the code comes to them, and the writes have one more. Between
any two, any step of the model may be taken, unless something excludes it.

**Ask whether that lets the code do what the model cannot.** `prove.Between`
puts it to reach, for each taking: is there a reachable state, and steps
between the moments, such that the code goes on with what it read and the
model's step cannot be taken at the write, or leaves something else. A
finding is the path, with the place the code reads and the place it writes
marked in it.

**Exclusions, inferred.** A step is barred from the moment after which this
code holds a mutex that every taking of that step writes under, until the
end. The mutexes are the struct fields they are; where they are held is
read from the code. The exclusions used are counted in the verdict as
inferred.

Three ways out of a finding:

1. **The other step cannot happen there**: an exclusion. Inferred where a
   mutex says so. Not built: one declared (`lp.Excludes(Settle, TakeEnd)`),
   with a standing.
2. **It makes no difference**: the two commute, or the write checks at
   commit what was read. Not built. A commutation is a query on the model:
   from every reachable state where both can be taken, both orders end the
   same, over the facts the statement in hand reads.
3. **It is real.** The code has a race, or the model's step is too coarse
   and is split.

**What this frees.** A taking is defined by how the code is laid out. A
step that waits, or commits twice, is not ruled out by that; it fails here
with a named interfering step, and the answer says whether to split it.

**Invariants are judged here too.** An invariant inside a taking rests on
reads, each with its moment. Once the last of them is made, what they saw
stands, and the invariant is asked of that: with anything not barred
having happened between. One that holds at a single moment and not so is
a finding (`Unkept`), with the step that broke it in the path: it was not
an invariant, or something has to exclude that step.

**Limits.** The writes of a taking are one moment. Only mutexes exclude:
not a goroutine run to its end, not a channel, not the store's conditional
write. On a large model the query is costly; on viff it is made of one
taking at a time.

## Link 3: the code does what its step says (built)

Per taking, by reading its code (`prove.Code`; STATIC.md). No interleaving
is argued here.

- **The reading.** The function is evaluated forward from its SSA into a
  circuit (`lp/static/sym`), to a contract: one activation, run alone to
  its return; the circuit admits whatever Go does; what is not followed is
  an input, recorded with where and why. A marker is a hook: `Set` gives a
  fact's next value, `Begin`, `End` and `Cancel` the taking, `Now` and
  `Saw` the fact's latches.
- **The questions**, each one to reach, of the states the model reaches:

  | Finding | The code... |
  |---|---|
  | goes on | takes the step where the model's step cannot be taken |
  | leaves | ends the step with a fact other than as the step leaves it |
  | backs out | gives the step up where it can be taken, for no reason but the facts it read |
  | touches | gives the step up having changed a fact |
  | loose | changes a fact while taking no step |
  | unended | begins a step and returns without ending it |
  | never | cannot end the step in any state the model reaches: nothing said of it means anything |
  | broken | says something is so (an invariant) that is not |

- **An invariant** is asked of reach like the rest, and has one of three
  standings:

  | Standing | When | Then |
  |---|---|---|
  | proved | it cannot be false there | relied on |
  | said, and relied on | it can be false only by something not followed taking some value, and for every state some value makes it true | relied on; a run with the `proof` tag checks it |
  | refuted | it can be false with nothing unseen to blame, or under every value of what is unseen | a finding; nothing after it is shown |

  Here it is judged at one moment, as everything in this link is. Link 2
  judges it again with other steps between.

  Relying on it is adding it to the condition of the way onward. The
  second standing is what lets "this value is that fact" be an invariant:
  the value is a load the reading cannot follow, and the invariant ties it
  to the fact. The third is judged on the way there and the invariant
  together, since an earlier invariant may already have tied the unseen
  down.
- **From where.** The code is read from the ways into it, not from the
  `Begin`. A condition a caller makes before calling is on the path to the
  `Begin` and is counted. On a small package every function is a way in;
  on viff the function is named.
- **Integers have a width.** A fact that a step takes outside its bits is
  a statement that fails, with the path; it is not wrapped round. More
  bits is the refinement (`prove.Width`).
- **A loop** is read as any number of turns: what a turn could change is
  unknown where the loop begins. A step is taken to begin and end within a
  turn.
- **A fact in the store** is known to the reading only through an
  invariant. Reading the store itself is not built.

## What is required, as well as allowed

Containment says the code does nothing the model forbids. That it does what
it should is said on an entry: `lp.Must(steps...)`. Once the entry's work
is at rest, none of those steps may be possible and untaken.

It comes apart into three, with different standings:

| Part | Standing | State |
|---|---|---|
| Once begun, a step is not wrongly abandoned: the code reaches `Cancel` only where the step cannot be taken | proved, per taking: link 3's "backs out" | built |
| The step's `Begin` can be reached from the entry's root at all | inferred, from the call graph | not built |
| The entry does lead to the `Begin` | tested, by running the driver | built |

The third is left to tests on purpose. It is about channels, goroutines and
callbacks outside every region, which is the structure the model stands in
for everywhere else. And where conditions are read inside spans, what is
left outside is wiring that works or visibly does not.

- It needs one run for each entry and required step where the model says
  the step is possible: tens of paths, not every order of entries.
- It shows the wiring delivers in the interleavings that ran, not always. A
  wake-up lost under one race would pass.

## Drivers: declared once, read and run

A package declares where the world comes into its code:

    lp.Enter(firinglp.SubjectMatches, matches, lp.Must(firinglp.Fire))
    lp.Cause(firinglp.TaskLaunched, launches, lp.Must(firinglp.Track))
    lp.EnterAs("Crash(viffd)", kill)

with a world for them to act on: a store, a runner that does as it is told,
how an engine is started and killed.

| Declared | Read as (not built: today the reader takes every function, or a named one, as a way in) | Run as (built) |
|---|---|---|
| an entry's function | a root: the code that entry can reach | called |
| the world | the environment that closes the system | built for each path |
| `lp.Must` | in part: see "What is required" | checked when the code is at rest |
| holds, lines, signals | what "at rest" is, and what is in flight | counted |

Only what comes from outside is brought about. The code takes its own
steps through its own dispatch.

## What a result rests on

Anything a link uses and does not show. Each has a standing, and the
verdict lists them by it.

| Standing | Means | Today |
|---|---|---|
| checked | compared, on a sample | the model as a circuit against the model run in Go |
| inferred | read from the code | which steps cannot interleave, from the mutexes held |
| proved | shown on the model | an invariant that cannot be false |
| said, and relied on | an invariant that turns on what is not followed | a run with the `proof` tag checks it where it comes to it; no run, and it is trusted |
| read as | how the code was abstracted | the width of integers; loops as any number of turns; what was unknown for want of bits |
| trusted | said, and nothing more | a marker's place; calls not gone into; no panic; go/ssa's order of evaluation |

A count by standing is the guard against parking everything hard as
"said". A refuted invariant is never relied on: it is a finding.

**Tests as evidence.** A supposition that something works, or never
happens, is often already in a test. With the `proof` tag a run checks
every invariant it comes to, and fails there. That is the form the idea
takes: an invariant the prover cannot show is held by the tests that reach
it, and the verdict says so.

- Built: the check in a tagged run, for invariants over the code's own
  values. One that asks the model (`Now`) is checked only where something
  follows the model beside the run, and is otherwise reported skipped.
- Not built: saying, from a recording, which invariants a suite reached,
  so that "relied on" can be split into tested and trusted in the verdict.

**What it does to a suite.** It is partitioned: tests some proof rests on,
which stay, and tests whose content is now proved, which are candidates to
delete. That, and not "replace the tests", is the form the original aim
takes.

## Running the code (built)

Testing and simulation. Their uses are the ones under "The shape".

### Following a run

A run is the events about one thing, in order. Following it keeps the set of
states the model may be in and moves it a step at a time. **Built**
(`lp/follow.go`).

- At a step's end, what the facts were at its beginning must satisfy the
  step, and what changed must be what the step changes.
- **Where a step stands.** A watcher of the store acts on a write before the
  writer returns from it, so stretches of code overlap. A step stands, among
  the others, where it made its last change; one that changes nothing marked
  stands at its end. This is a convention and can be wrong: the honest check
  is that some placing inside the stretch works.
- **Unmarked steps.** A step the code does not mark may be supposed to have
  happened wherever the model allows it. A step named in `Model.Said`
  happens only where it is marked or brought about.
- **Unmarked facts.** A fact nobody marks is constrained only by the steps.
- A change in no step, a step the model cannot take there, and a change the
  step does not make, each **leave the model**, and are reported with the
  step, the fact, and both values.

**Declarations.** A leave has four possible causes: a marker, the model, the
code, or a test that does not run the code.

- `lp.Discharge(t, what, why)`: it is right to leave here, because this test
  replaced what takes the step. Only test code may say it.
- `lp.TODO(t, what, why)`, or `Fact.TODO(key, why)` in the code: supposed
  right, not shown. Reported every time.
- Both name a step or fact by its declared value.
- An undeclared leave fails. A declaration nothing needed is stale, and
  stale fails.
- There is no "may or may not happen" form: it could never go stale. A leave
  that depends on timing cannot be declared, and means the model has the
  steps wrong.

### Recording

The package's own tests run with the markers on. Each thing's run is then
followed in its model. `lp.BeginTest` and `lp.EndTest` bound a test's
world. It costs nothing to write, finds things the tests do not assert,
and sees only what they exercise.

### Simulation (`lp/drive.go`)

`Driver.Run` explores the model, and for each path of entries builds the
world, delivers each entry, waits for the code to be at rest, and follows
what the markers said.

- A crash is an entry like another, and falls wherever the entries leave
  the code holding still.
- The model is cut to what the world can do (`Model.Only`), and what is
  delivered or marked happens when it is said to (`Model.Said`).
- `Paths(depth)` is one shortest way to each place the model can be brought
  to; `Orders(depth)` is every order of entries. The code is seen in one
  interleaving for each.
- Known artefacts: a world step that would change nothing is "cannot" in a
  model, so a repeated entry can read as forbidden; an entry delivered
  where nothing is listening is waited for in vain.

### At rest (`lp/hold_on.go`)

Whether code has done all it will cannot be told from outside by how long
it has said nothing. The code says where it takes work up and puts it down,
and it is at rest when nothing is in hand and nothing is on its way.

    h := lp.Hold(); defer h.Done()       work in hand
    lp.Go(func() { ... })                a goroutine, in hand from the `go` until it returns
    t := line.Put() ... t.Done()         one thing sent on a line, and handled
    back := lp.Outside(); ...; back()    in hand, but waiting on the world
    sig.Fire() / sig.Await() / sig.Listen()   a wake-up, with no gap

- **A ticket travels with what was sent.** The store puts one on every
  commit it sends a watcher, and the watcher says `c.Handled()`. A queue
  does the same for its items. So work sitting in a channel counts, and so
  does work between being received and being started.
- **Whoever wakes takes the hold.** Where code waits on something that is
  not its own to do (a runner taking a launch, an engine being told its
  tasks are in, a host going away), the one who says it takes up the
  waiter's work in the same breath (`lp.Signal`, or a ticket through the
  channel). Otherwise there is a moment after the wake-up when nothing is
  held.
- **What starts by itself is in hand until it is done**: an engine's restore
  of its charter, from start until it is in.
- **A new test's world starts clean.** What the last one's code still holds
  is forgotten (`lp.BeginTest`).
- **The world's own part.** A store over a socket is not the code's.
  `LogdStore.Through` says every watch has taken in every commit this store
  wrote, asking a prefix watch for its progress where it has to.

A release that is missed shows at once: the path does not come to rest, and
the report names the place. A hold that is missed does not show: the code
looks at rest early, and a step that was coming reads as one that was not
taken.

## Concerns

A model is written alone, for one concern, and says what it supposes of the
others. **Built** (`lp/join.go`, `lp/carry.go`, `lp/places.go`).

- **Supposed steps.** `lp.Assumed`, or `lp.AssumedOf(thing, party, method)`
  where a concern supposes things of more than one party. They are steps not
  its own to take, one for each change it can see the other make.
- **Shared facts.** `lp.Share(a, b)`: the same fact in both. `lp.View(a, b,
  see)`: one side sees part of a fact the other keeps.
- **Joining.** `lp.Join(ma, mb, shared)` runs two models together and checks
  each does to the shared facts only what the other supposes. A supposition
  of the party joined (`Model.As`) is replaced by the real steps; one of
  another party stays.
- **Supposed statements.** `Model.Given`: assumed alone, checked joined.
  `lp.Carry(from, statement, shared)` works out what another model's
  statement comes to in the facts this one can see, and refuses one that
  does not hold where it is shown.
- **One and many.** `lp.Places`, `lp.AssumedEach`, `lp.JoinEach`: a holder
  has a fixed number of places for members. Joined, one member is real and
  the rest are what the holder supposes.

Concerns are joined in pairs, each resting on what the other showed. Three
at once is not explored.

Which concerns there are is the largest decision in a model, and nothing in
the tool suggests it. viff has tasks, which stand alone; firings of rules
(a condition, a gate, an action, hooks); and charter packages. A firing and
its task meet at five facts.

## Levels (not built)

| Level | Says | Changes when |
|---|---|---|
| What a person sees | a rule fires, its task ends, the hook runs, the subject is free | the product changes |
| What the system does | records, claims, registries, processes, crashes | the design changes |
| The code | functions, goroutines, writes | all the time |

The models are of the middle level. A model of what a person sees has no
process, store or crash in it, and a function from the system's states to
its states would show each design against it: everything the system does is
a step a person can see, or nothing they can. "A crash is something a person
cannot see" would then be one statement. Statements would be written and
findings reported at that level, with the system trace beneath.

## Check, refine, ask

**`prove.Run(t, model, dir, patterns...)`** is the one entry, from a test.
It does the three links and prints the verdict (README, "What you get"). A
finding is a kind, a line, the facts, and a path of the model's steps to a
state where it happens.

What is meant to happen when a proof does not go through, in order:

1. **The tool infers what it can.** Which steps exclude each other, from
   mutexes. (Not built: what a loop keeps, by handing it to reach.)
2. **The tool refines what it can name.** A result that turns on a value
   "unknown for want of bits" is cured by more bits; one that turns on an
   object let go of, by following the call it went to. The evaluator
   records why each unknown is there, which is what makes this possible.
   (Not built: the loop that does it. The width is set by hand.)
3. **The tool asks.** In Go: declare a fact, split a step, or say what is
   so here. `lp.Invariant` is the form of the answer.

A user writes Go and reads Go throughout.

## What nothing checks

Printed in every verdict as trusted:

- **A marker is where the change is.**
- **A mutex is the struct field it is.**
- **A call not gone into changes no fact.** They are counted.
- **No way through the code panics.** A panic inside a step runs the
  deferred `End`; it is read as the step not being taken.
- **Where Go leaves the order of evaluation open, it is go/ssa's.** The
  compiler may choose another.

And beside those:

- **That `lp.Bind`'s builder and reader agree** on which writes are a fact.
- **That a fact in memory is assigned only at its marker.** `loose` finds
  a `Set` outside a step, not an assignment with no `Set`.
- **An invariant that turns on what is not followed**, where no run with
  the `proof` tag comes to it. `Saw` is one. The verdict counts them.
- **Keys.** A taking is read as about one thing.
- **Bounds**: inlining is 12 deep. Integers have a width (8 bits unless
  said), and a fact that leaves it is found, not wrapped.
- **`lp` itself** has one test, of invariants. The evaluator is tested
  against Go on generated functions at several widths, with its tests
  checked by mutation; the prover by thirteen seeded faults.
- **In simulation**: more than one interleaving for each path, and that
  every place work is taken up holds.

## Open

- **Whether link 2 scales.** On the demo it is immediate. On viff's firing
  model one taking is seconds and all of them at once ran out of memory.
- **A delivery is not `Now`.** Code that acts on a commit it was handed
  holds what was true then. It wants something like `F.Was(key)`. The
  prover has the means (a read with a moment of its own); the form does
  not.
- **Before and after.** `won == !Claim.Now(key)` is about the moment
  before the write. Said before the call it is about what the call will
  answer, which is awkward.
- **An invariant outside a taking, and at a loop.** An invariant says the
  thing is so whenever the code is there, whatever else has run. Inside
  the taking of a step that is judged (link 2). Outside any taking it is
  judged at one moment only. And at a loop it is not yet what the loop
  keeps: for that it has to be true on coming to the loop, kept by a
  turn, and kept by every step that can run between turns. Not built.
- **What rests on order.** Most of the guards in viff's firing model are
  about how far a goroutine has got (`Stage`, `Paying`, `Asked`), which
  the code never reads: they hold because of what it did before. Written
  as an invariant, such a thing is refuted, rightly: the code is read
  from every state the model reaches, and nothing ties "the code is here"
  to those facts. Two things are needed. Within one activation, the facts
  have to move with the code: after a taking ends, what follows sees the
  model as that step left it. Across goroutines, something like a
  precondition: said where a function starts, owed where it is started.
  Neither is built. (Tried on `Release`: `viff/takings.txt`.)
- **Writes to the store, where the code makes them.** They are marked
  where the store commits, which the prover does not follow, so a step
  that deletes a claim is read as leaving it.
- **A span through a variable.** `var sp lp.Span; if c { sp = X.Begin(k) }`
  loses which span it is where the ways join, and the taking is read as
  one that cannot end.
- **How deep to read.** On viff, following calls twelve deep from a large
  function ran out of memory; four deep reads in seconds. Set by hand.
- **Keys.** Every invariant takes "this key" as given. Whether two keys
  name the same thing, and what a read of another thing's fact is, is not
  designed. The first real bug found turned on it.
- **How much of viff reads.** One step of seven in the trigger package has
  its reads marked. What the seven rest on: four on the store (a
  conditional write's answer, a read, a delivery), the rest on memory
  under a mutex, a key equality, a call's answer, and call order. None on
  a loop or on arithmetic. Each is an invariant to write.
- **Whether the simulation machinery stays in `lp`.** The proof stands
  without it; `lp.Must`'s third part is what still uses it.
- **Reasons that are not facts.** An exclusion by timing, or "this never
  happens", stays an assumption. Those are the ones that bite.
- **Laundering.** Anything hard can be parked as "said, and relied on". The
  count by standing is the only guard.
- **Control over the model cuts both ways.** A model bent far enough toward
  the code is contained easily and says little. The guard is the level
  above ("Levels"), which is not built.
- **Order of work.** SHOWCASE.md has a proposal, not agreed.
- **Values.** The models are about order. Some of what tests check is which
  value is read or written.
- **Time.** In simulation it is real where the code reads the clock.
  Statically it is not modelled.
- **A kill.** In one process a crash is a cancelled context. What the dead
  instance's goroutines still do is not what a crash leaves.
- **Steps or statements.** Containment holds the code to the model's steps.
  Holding it only to the statements would be a weaker contract and a model
  that no longer explains the code.
- **A step whose write does not land.** `End` says the step was taken. The
  code often cannot tell.
- **Keys across concerns.** Recordings of two concerns are joined by a
  relation between keys that the proof test supplies. A run is keyed by its
  id, without its occurrence, and the first finding on real code turns on
  that.
- **Who owns a shared fact** is said only in a comment.
- **The accessor closure** on every fact declaration is noise.
- **Sizes with a budget, and ordered unbounded identifiers,** which
  tony-format's storage would need.
- **Statements over many rules, subjects or tasks.** `prove.Many` checks n
  at once. From n to every n: where things are alike and a step touches a
  bounded number of them, an invariant found at small n, read as "for every
  k things", needs checking for inductiveness at one bounded size only.
  Not tried. The soundness of `lp`'s own rules is where a prover such as
  Lean would come in.
- **Words.** `libproof` and `proof` name the directories; "facts, steps,
  statements, check" are the words for people wary of the first two.
