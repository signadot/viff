# Handoff: the step proofs, on `lp-premises`

State of this worktree on 2026-12-06. Branch `lp-premises`, rebased that day on `main`
(`7729b50a`, the merge of `lp`): the static prover, the `lp-markers` work carried over, and what
was added since, 33 commits and this note. Everything is local commits; nothing is pushed, and
`origin/lp-premises` is the four prover commits from before the first rebase, so a push is a
force push. The tip before this rebase is tagged `lp-premises-pre-rebase-3`. `lp` was rewritten
before it was merged, so the rebase was from the old `lp` (`9ea194b1`) onto `main`; between the
two, `main` differs in the store (a removal of what does not stand writes nothing), `bind`,
docs and the site, and not in the engine.

## `lp` is its own repository

Since 2026-12-07 `lp` and the prover are `github.com/go-air/lp` (one module: `lp` and
`lp/static`), with the history of viff's `internal/lp`; a clone is at
`~/Dev/github.com/go-air/lp`. viff requires it by a pseudo-version, no tag yet. viff's own
proofs stay here, in `internal/trigger/viffproof`, part of viff's module, so `go test ./...`
runs them (about two to four minutes). A change to `lp` or the prover is a commit there and a
`go get github.com/go-air/lp@<commit>` here. `make check-layers` passes.

## What this branch is for

Making the engine's steps provable from source against a model, with `lp` markers, so that the
slow replay tests can be cut. Per-step symbolic proofs, not state walks.

## Where it stands

Twelve engine functions are proved to be steps of the model `internal/trigger/design/kind`:

| Engine function (`obligation/engine.go`) | Model steps | Time |
|---|---|---|
| `Place` | `Place`, `PlaceRefused` | 3s |
| `Create` | `Create`, `CreateRefused`, `CreateRest`, `CreateRestLast` | 8s |
| `leave` (`Step` at an action) | `Step` | 20s |
| `gate` (`Step` at the gate) | `Step` | 11s |
| `Start` | `Start`, `StartRefused` | 18s |
| `Write` | `Write`, `Skip` | 2.5s |
| `Derive` | `Derive` | 2s |
| `Ask` | `Ask`, `AskRest` | 9s |
| `Hold` | `Hold`, `HoldRest`, `HoldRestLast` | 8s |
| `Repose` | `Repose`, `ReposeRest`, `ReposeRestLast` | 9s |
| `FinishCancel` | `FinishCancel` | 26s |
| `endCancelled` (each pass of `EndCancelled`) | `EndCancelled`, `EndCancelledRest`, `EndCancelledRestLast`, `EndCancelledRestHeld`, `EndCancelledRestHeldLast` | 18s |

The first seven together: 59s on reach v0.1.6. Each was checked against broken versions.

All twelve together, after the rebase: 133s (load about 5). The times in the table are from
separate runs before the rebase, but for `endCancelled`.

Not marked: `TakeOwed` (as a step), and the queue.

The engine's nineteen scenarios, 27 runs, are followed beside the model to the end, and the
test fails where one is not. The replay is cut from 154 runs to 16 (15s to 3s).

## How to run

```sh
# the proofs (-count=1 because the engine's source is read at run time)
go test ./internal/trigger/viffproof/ -count=1 -timeout 900s -v

# one proof, with per-question times and circuit hashes
LP_STEPS=gate LP_TIMES=1 go test ./internal/trigger/viffproof/ -count=1 -timeout 600s -v

# the model, and that each wrong design breaks what it should (130s)
go test ./internal/trigger/design/kind/ -count=1 -timeout 900s

# reads against commit conditions, and real runs followed beside the model
go test -tags proof ./internal/trigger/obligation/ \
  -run 'TestWhatAStepReads|TestTheScenariosAreWalksOfTheModel' -count=1 -timeout 300s -v

# the engine's own tests (58s)
go test ./internal/trigger/obligation/ -count=1 -timeout 500s
```

Proof-test switches: `LP_STEPS` (functions to prove), `LP_WIDTH` (bits, default 4), `LP_SEED`
(default 1), `LP_MARKED` (facts compared), `LP_ONEBYONE`, `LP_COARSE`, `LP_SHALLOW`, `LP_TIMES`.

## The pieces

- **`design/kind`**: the firing model with the rule's shape taken out. A record is at its gate
  or at an action. One ask of the gate stands for any ask; the others are six yes/no facts
  (`RNew`, `ROpen`, `RHeld`, `ROK`, `RBad`, `RCanc`). Supposed of the rule: `Asks`, `HasDenied`,
  `Next`, `HasCanc`, `Spawns`, `Bare`. 462,224 states, 6s. `Ask` and `AskRest` change no record;
  that a task or ask is in hand is supposed of the runner or the ask system (`Taken`). An
  onCancelled is a hook (`InHook`), as the store's position says. From `lp`'s changes to the
  engine: an ask a suspension withdrew is live, so a cancel ends it and `FinishCancel` waits
  for that; and a task that cannot be started, or that no runner will take, is ended failed by
  the engine (`CreateRefused`, `PlaceRefused`). `design/firing` (one rule, 12,496
  states) is still there, and the replay (`obligation/model_test.go`) still runs on it.
- **Markers in the engine**: reads are said once, as methods on `view` (`v.stands`, `v.pending`,
  `v.isCovered`, ...). Each model step has its own `Begin`/`End` path.
- **`lp` additions** (`readset_on.go` in `github.com/go-air/lp`): `Read`, `Written.When`, `At`, `StandsAt`,
  `Look`, `Judge`, `Unconditioned`, `Unread`. `pkg/entity/logdstore.go` reports store reads and
  what each write was conditional on.
- **Prover changes** (`lp/static/prove`): unsigned fields; everything asked of a taking
  is asked first as one question (`OneByOne` turns that off; `TogetherBudget` 10s); `LP_TIMES`
  prints a hash of each circuit.
- **`obligation/view_test.go`**: a proof takes each read the code marks (`Saw`) to be the
  model's fact, whatever expression is handed in. Here that is checked: every state of the
  model a view can tell apart (1872) is written to a store as records, read by the engine's
  own `view`, and each accessor must answer the model's fact; the same of the mark (18
  states: acknowledged, skipped, derives carried, derives made). `view.firing()` is the one
  place that says the store in the model's words. About 7s. Not checked this way, and still
  read inline in the steps: the rule's shape (`Asks`, `HasDenied`, `Next`, `HasCanc`,
  `Spawns`), `Matches` (the rules' own answer) and `Refused` (a commit's answer).
- **`viffd/flowsmodel_test.go`**: the flows listing asked at every model state it can tell
  apart, records written by hand, no engine, 1.3s.
- **`obligation/walks_proof_test.go`**: the engine's nineteen scenario tests followed beside
  the model, 27 runs, all followed; it fails on a finding. What the engine does not do (a task
  taken in hand, an end, a vote) it says as found at each read of a record (`view.found`,
  `Fact.Found`), with the record's own position and pending: a step that said it left what
  the store does not hold is found at the next read. `lp.Follow` explains a change between two
  reads by one step or by several of the steps the model supposes others take.

## Findings worth keeping

- **Reads a commit does not pin** (`reads_proof_test.go`, over the replay's takings):
  `Place`/`Create`: `Rec`, `Susp`, `Cancelled`; `Create` also the other asks; `Write`: `Susp`,
  `Cancelled`; `Derive`: `Susp`, `Cancelled`, `Acked`. `Write`/`Derive` are probably the
  `onCancelled` case, not confirmed. For `Place`, weakening the model's guard kept every
  statement.
- **Unmodelled**: the chain bound's refusal at the gate (that removal is unmarked).
- **Trusted**: the decoding in `view()`, the store, `Shape.Next`. A mark with no derives is
  read as "derives nothing" (`Bare`).
- **Timing**: reach's `iic` drew on the global `math/rand`, so a question's search depended on
  every question asked before it: an edit to the engine could turn a 3s question into one that
  ran out 60s. Fixed in reach v0.1.6 (go-air/reach#7): each checker has its own source, seeded
  from `prove.Seed`. `LP_SEED` sets it.

## Things that bite

- **The prover does not read bit operations or `%` in a model.** It treats them as unknown and
  reports impossible traces. Use plain fields and `switch`.
- **A model's package variable is unknown to the prover.** `kind` reads its "wrong design"
  through `wrongs()`, which is the zero value under the `proof` tag.
- **One `lp.Span` variable set in two branches** gives a false finding. Give each model step its
  own path.
- **A `Saw` inside a helper that returns a struct is lost.** Mark in the step or in a small
  accessor method.
- **The shape calls are opaque to the prover.** Where the code relies on the walk (a gate
  allowed always has an action), say so in code.
- **A source that does not build is read as no takings.** The proof test fails on zero takings.
- **A width too small is silent garbage.** Four bits holds every value the model has now.

## Decided

"In hand" is the store's: the model's `Ask` changes no record and is repeatable, and `Taken` is
supposed of the runner or the ask system. The search does not count a step that changes nothing
as taken, so the design's test asks `Ask` and `AskRest` themselves whether they can be.

## Next, in order

1. Done: `Ask` marked; a second ask's `Create`; the walk check passes and fails on findings; the
   replay cut to 16 runs.
2. The other two slow engine tests, about 20s each: `TestEachConditionOfEachCommit` and
   `TestACrashAnywhereEndsWhereAnUninterruptedRunEnds`. Neither is touched.
3. Retire `design/firing`: the replay, and the `take`/`read` helpers three test files use, are
   written against it, and `design/kind` takes its `Key` from it.
4. `viffd`: shorten the two 20s polls and the three serial pace tests (about 40 to 50s of 189s
   wall); merge the filter and schema families; move rule-installing view tests to model-state
   tests; add a few instance journeys (`test/smoke.sh` is the only one today).
5. The queue: its replay is 101s and nothing here touches it.

## Idea, not started: a covered package as a summary for its consumers

Raised 2026-12-05. If a model covers every exported symbol of a package, a consumer could be
executed symbolically with each call into the package replaced by the model steps that function
can take, or nothing. The step proofs show the direction this needs (what the code does, the
model's step does), so a safety property of consumer-plus-model would hold of
consumer-plus-package. Progress would not carry over: nothing shows a function takes a step
wherever the model allows one.

In pieces already: the abstraction is scattered over the `Saw` expressions, `view.found()` (the
store's value of thirteen facts) and the replay's `read()` (all of the older model's);
`viffd/flowsmodel_test.go` is the concretisation by hand, for one consumer; the prover already
compiles each model step to a circuit. `lp`'s join of models may be the model-level version
(`join.go`, not read closely).

Missing, in the order to do them:

1. The abstraction as one stated function from store contents to model state. Begun:
   `view.firing()` says fifteen facts, `found()` is said from it, and `view_test.go` checks
   every accessor against it at every model state. Left: the mark's facts and the rule's shape
   in it, the replay using it, and a run-time check of every `Saw` (which records that a fact
   was read and not its value). Lifted to sets of states it
   and its inverse image are the Galois connection. Ghost facts depend on history, so for them
   it is a relation.
2. Every exported path marked: `Take`, `TakeOwed`, the queue, the chain bound's refusal.
3. What a function returns tied to the step taken: a consumer branches on `(bool, error)`.
4. The consumer's own callbacks (`Engine.Tasks`, `Engine.Asks`) as steps supposed of it.
5. The source reader substituting a step's circuit at a call site. It reads guard-and-effect
   code only, so the consumers in reach are small ones: the reconciler's dispatch, a listing's
   predicates.

## Loose ends

- Only the tip is verified. From `design/kind`'s first commit to "a held ask is live, as on
  lp", history has the engine as `main` has it and the model as it was before: the proofs of
  `FinishCancel` and `endCancelled` are not expected to pass at those commits. Folding the
  model's change back would rewrite about twenty commits, ten of which change the model.
- The prover's own test suite has not been run against the batching change.
- The model's wrong-design check takes 150s, 190s on a busy machine.
- The scenarios take no path with a third ask, a `Create` under a suspension, or a second
  `Derive`: broken versions of those are caught by the proofs and not by the walk check.
- The prover's encoding alternates between two near-identical circuits for some questions.
- The earlier `PLAN.md` is in the session scratchpad, which a reboot can clear:
  `/private/tmp/claude-501/-Users-scott-Dev-scratch-proofex/73019f49-341d-40da-a552-b9effca1d8c0/scratchpad/`
