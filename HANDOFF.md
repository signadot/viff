# Handoff: the step proofs, on `lp-premises`

State of this worktree on 2026-12-05. Branch `lp-premises`: `lp` (`b1c6f8ed`), the static prover
(four commits), the `lp-markers` work carried over (18 commits), and what was added since.
Everything is local commits; nothing is pushed, and `origin/lp-premises` is the four prover
commits before the rebase.

## What this branch is for

Making the engine's steps provable from source against a model, with `lp` markers, so that the
slow replay tests can be cut. Per-step symbolic proofs, not state walks.

## Where it stands

Eleven engine functions are proved to be steps of the model `internal/trigger/design/kind`:

| Engine function (`obligation/engine.go`) | Model steps | Time |
|---|---|---|
| `Place` | `Place` | 3s |
| `Create` | `Create` | 2s |
| `leave` (`Step` at an action) | `Step` | 20s |
| `gate` (`Step` at the gate) | `Step` | 11s |
| `Start` | `Start`, `StartRefused` | 18s |
| `Write` | `Write`, `Skip` | 2.5s |
| `Derive` | `Derive` | 2s |
| `Hold` | `Hold`, `HoldRest`, `HoldRestLast` | 8s |
| `Repose` | `Repose`, `ReposeRest`, `ReposeRestLast` | 9s |
| `FinishCancel` | `FinishCancel` | 26s |
| `endCancelled` (each pass of `EndCancelled`) | `EndCancelled`, `EndCancelledRest`, `EndCancelledRestLast` | 7s |

The first seven together: 59s on reach v0.1.6. Each was checked against broken versions.

Not marked: `Ask`, `TakeOwed` (as a step), and the queue. No existing test has been removed or
shortened.

## How to run

```sh
# the proofs (own module; -count=1 because the engine's source is read at run time)
cd internal/lp/static && go test ./viffproof/ -count=1 -timeout 900s -v

# one proof, with per-question times and circuit hashes
LP_STEPS=gate LP_TIMES=1 go test ./viffproof/ -count=1 -timeout 600s -v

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
  `Next`, `HasCanc`, `Spawns`, `Bare`. 441,968 states, 5s. `design/firing` (one rule, 12,496
  states) is still there, and the replay (`obligation/model_test.go`) still runs on it.
- **Markers in the engine**: reads are said once, as methods on `view` (`v.stands`, `v.pending`,
  `v.isCovered`, ...). Each model step has its own `Begin`/`End` path.
- **`lp` additions** (`internal/lp/readset_on.go`): `Read`, `Written.When`, `At`, `StandsAt`,
  `Look`, `Judge`, `Unconditioned`, `Unread`. `pkg/entity/logdstore.go` reports store reads and
  what each write was conditional on.
- **Prover changes** (`internal/lp/static/prove`): unsigned fields; everything asked of a taking
  is asked first as one question (`OneByOne` turns that off; `TogetherBudget` 10s); `LP_TIMES`
  prints a hash of each circuit.
- **`viffd/flowsmodel_test.go`**: the flows listing asked at every model state it can tell
  apart, records written by hand, no engine, 1.3s.
- **`obligation/walks_proof_test.go`**: the engine's nineteen scenario tests followed beside
  the model. Logs findings, does not fail. 1 of 27 runs is followed to the end.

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
- `site/` is in viff's `.gitignore`; `internal/lp/static/site` was force-added.

## Open decision

Whose step is "in hand"? The model's `Ask` moves a task or ask from created to in hand. The
engine's `Ask` changes no record and is repeatable; the store's "in hand" is written later by
the runner or the ask system. Recommended: the model follows the store (`Ask` repeatable, "in
hand" supposed of the world), which touches the "never stuck" and "one runner" statements.
Nothing is started. Marking `Ask`, and so the run-time walk check, waits on this.

## Next, in order

1. Settle `Ask` and mark it. (`Hold`, `Repose`, `EndCancelled`, `FinishCancel` are done.)
2. `Create` of a second ask said as the model's `CreateRest`/`CreateRestLast`, so runs follow.
3. Make the walk check pass and fail on findings; then cut the replay to a few runs and retire
   `design/firing`.
4. `viffd`: shorten the two 20s polls and the three serial pace tests (about 40 to 50s of 189s
   wall); merge the filter and schema families; move rule-installing view tests to model-state
   tests; add a few instance journeys (`test/smoke.sh` is the only one today).
5. The queue: its replay is 101s and nothing here touches it.

## Loose ends

- The prover's own test suite has not been run against the batching change.
- `make check-layers` has not been run (`pkg/entity` now imports `internal/lp`).
- The model's wrong-design check takes 130s.
- The prover's encoding alternates between two near-identical circuits for some questions.
- The earlier `PLAN.md` is in the session scratchpad, which a reboot can clear:
  `/private/tmp/claude-501/-Users-scott-Dev-scratch-proofex/73019f49-341d-40da-a552-b9effca1d8c0/scratchpad/`
