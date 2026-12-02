# Task records: final ends, a record before the launch, and attach

Status: steps 1 to 3 built and tested, 2026-12-03 ("As built", at the end). Step 4 is built
with the reconciler. Written 2026-12-02.

## Why

The firing obligation design (`OBLIGATION-RECORD.md`) waits on a task's record and acts on
how the task ended. It assumes three things about that record, and none of them is so today:

1. **An end, once written, is not replaced.** Today a later write can replace it.
2. **The record stands before a runner is asked.** Today the record is written after the
   launch, by the thing that follows the task.
3. **Asking a runner about a task that is already being worked attaches to it.** Today it
   starts a second follower, which replaces the record.

Each is also wrong today, whatever is built on top: an end the engine acted on can be
replaced by another, a crash between launching and recording leaves a task running that no
record names, and one task can be followed twice.

This is a plan of its own because it can be built and tested alone, against the code as it
is, and so comes first. It is not released alone: it deploys with the firing obligation and
rule revision designs, all at once. So it is written for how things are after that deploy,
with no behaviour that exists only in between. It changes no rule, no charter and no task
id.

## Terms

A task's **record** is the entity at its id (`mirror.Ref`). A **run** is one working of that
id; a record says which run it is of by `started` and `occurrence`. The id can be run again
after it has ended, and the new run's record replaces the old one.

A record is **live** while its status is `running` or `paused`, and after this plan
`created`; it has an **end** when its status is anything else: done, failed (which includes
orphaned) or cancelled.

The **mirror** is what follows one run and writes what it reports onto the record
(`mirror.Reflect`). To **attach** is to follow a run that a runner already has, without
launching anything.

## What the code does today

Read in the `lp` worktree.

| Write | Where | Condition today |
|---|---|---|
| the record's first write, when a run is launched | `mirror.Reflect`, `pkg/mirror/mirror.go:265` | none: it replaces whatever stands, a live record included |
| every update while the run is live | `project` and `write`, `mirror.go:1055` | none, and each replaces the whole record |
| the run's end, first attempt | `landEnd`, `mirror.go:1133` | none |
| the run's end, later attempts | `landEnd` | conditional on what it read: nothing, this run's record, or an older run's |
| orphaned at restart: the task ran in the viff that stopped | `internal/viffd/server.go:1125` | none; guarded by a read of the status earlier in the loop |
| orphaned when a claim finds no live task | `internal/trigger/hook/payer.go:303` | none; guarded by a read just before |
| orphaned when a question got no answer | `mirror.go:820` | part of the mirror's own writes |

So an end can be replaced in three ways: by a mirror still following the run, whose next
update replaces the whole record; by a second end written on an earlier read; and by a new
launch of the same id.

The launch (`internal/viffd/server.go:700`) asks the runner first and reflects second. A
crash between the two leaves a run with no record.

"Is this id already being worked" is answered from the engine's memory
(`internal/trigger/fire.go:222`), and so is lost in a restart. A runner asked to launch an id
it is working answers with the task it has, but viffd then reflects it again: a second mirror
for one run.

### Asks

Read from `docs/asking.md`, `docs/reference/gates.md` and the code they describe.

An ask is one record, whoever raised it: a person, a rule's gate, or a task. It is `pending`
until it settles.

- **It settles once, on the first answer that settles it.** An answer is a ballot on the
  record; the record keeps the tally, and the write of the ballot that reaches a threshold
  is the write that settles. The settling answer is written as `followed` before anything
  acts on it, conditional on none standing (`consequence`, `internal/viffd/consequence.go:48`).
  A later answer is refused, and told whose stands. A deadline settles the same way.
- **`status: answered` is written afterwards**, with no condition, as the account of it
  (`AnswerQuestion`, `pkg/mirror/question.go:1000`).
- **A delivery that fails leaves `followed` standing**, marked undelivered, and it is
  delivered when the ask is next put.
- **Withdrawn is `status: orphaned`, with a why.** It is not a verdict. It is written
  conditional on the ask not being answered or orphaned (`settlePending`, `question.go:1187`).
  A withdrawn ask that is put again is the same record: a suspension withdraws a gate's ask
  and stops its clock, and the lift puts it again with what was left (`ResumeDeadline`).
- **A gate's ask has an id made from the rule, the gate and the subject.** A firing that
  finds it open joins it. A firing after it has settled asks a new one, `<id>-2`.
- **Only a person's ask carries an `on`**: rows that answer another ask, raise one, or
  spawn, run as the asker, each once by a mark written before it acts. A rule's ask has
  none, and neither has a task's own question.
- **After a restart** every rule is evaluated again and poses again, joining what stands.
  The reference says of this: if viff stops between settling a question and starting the
  work, the spawn is lost.

What I have not established: whether `followed` can be written on an ask already withdrawn,
and what is meant to happen if it is. The claim's condition is "present, and no claim"; it
does not mention the status. The reference says an answer to a withdrawn question "decides
nothing", and also that an answer nothing is left to hear "stands" and is delivered when the
ask is next put. I do not know whether those are one case or two, so this plan changes
neither write.

## The plan

Three steps for tasks, in this order, then asks. Each step is built and tested by itself;
they deploy together.

### Step 1. An end is final

**Rule: a record of a run that has an end is never written again, by anybody.**

- **One function writes an end**, in one conditional write: the record is this run's, and
  its status is none of the ends. The store already has the pattern for "is not", which the
  withdrawal of a question uses. If the write does not land, the function reads the record
  and answers with the end that stands, or with "a later run".
- **Every writer of an end uses it**: the mirror, the two orphan writes, the ask-timeout
  orphan.
- **The mirror's updates of a live record carry the same condition**: the record is this
  run's and is live. A mirror whose update is refused because an end stands stops following.
- **The loser learns the end that stands**, and acts on that one. The claim that orphaned a
  task and the mirror that saw it finish cannot both be believed.

Tests, each with the answer known beforehand:

| Case | Expected |
|---|---|
| two ends written at once for one run | exactly one stands; the other writer is answered with it |
| the system ends a task orphaned; the runner then reports it done | the record says orphaned; the mirror stops |
| the system ends a task orphaned; the mirror then sends an update | the record is unchanged |
| an older run's end arrives after a new run has started | the new run's record is unchanged |
| the store refuses the end for a while | it lands once, later; nothing else is written meanwhile |

### Step 2. The record before the launch

- **The launch is split in two**: write the record, then ask the runner.
- **The record's first write is conditional**: nothing stands at the id, or what stands has
  an end. It never replaces a live record.
- **A launch that fails after the record is written** ends the record failed, through step
  1's function, with the reason. This replaces today's separate path for a launch that could
  not be made.
- **A new status, `created`.** The record is created with it, naming no runner. The runner
  is written on it, in a write of its own conditional on there being none, before that
  runner is asked. The mirror's first update makes it `running`. So `running` means a runner
  has it, and a rule that matches on `running` does not see a task before then.
- **One method says whether a status is live**, `IsLive`: `created`, `running`, `paused`.
  About a dozen places test for running or paused today, the restart loop among them
  (`internal/viffd/server.go:1044`), which would take a `created` record for one that is
  over. Each is changed to ask `IsLive`, or to say why it means `running` alone.
- **At restart, for each live record**, by who is owed it:

| The record | A firing obligation record waits on it | Nobody does: a person started it |
|---|---|---|
| `created`, names no runner | the engine places it and asks | ended orphaned |
| `created`, names a runner | the engine asks that runner | ended orphaned |
| `running`, and the runner has it | attach | attach |
| `running`, and the runner does not have it | ended orphaned | ended orphaned |

Tests:

| Case | Expected |
|---|---|
| crash after the record, before a runner is named; a firing waits on it | the engine places it and asks; one run |
| crash after the runner is named, before it is asked; a firing waits on it | that runner is asked; one run |
| the same two, for a task a person started | the record ends orphaned |
| the runner took it, and has lost it | the record ends orphaned; nothing is started |
| a launch of an id whose record is live | no write; step 3 decides what happens |
| a launch of an id whose record has an end | a new run's record replaces it |
| the runner refuses the launch | the record ends failed, with the refusal |

To check while building: what a runner answers when asked to attach to an id it does not
have. The restart path depends on telling that apart from a runner that cannot be reached.

A limit: if the runner takes a run, viff crashes before the mirror records that, and the
runner then loses the run, the engine asks again and the task is started a second time. It
takes two failures at once.

### Step 3. A launch that joins is an attach

- **"Is it being worked" is read from the record**, not from the engine's memory: a live
  record is a run in progress.
- **A launch of an id whose record is live attaches.** No record is written. If this process
  already follows that run, nothing is started; if it does not, one mirror is started and it
  writes only under step 1's condition.
- **One mirror per run in a process.** viffd already keeps what it hosts by id; the second
  reflect of one run is refused there.
- The engine's check in memory stays as a short cut. It decides nothing any more.

Tests:

| Case | Expected |
|---|---|
| the same launch sent twice | one run, one mirror, one record, written once |
| restart while a run is live, then the same launch | attach; the record is not replaced; `started` is unchanged |
| a launch after the run has ended | a new run (step 2) |

### Step 4. Asks

Nothing in how an ask settles, is withdrawn or is put again needs to change for the firing
obligation design. That design reads an ask as today's firing does:

- **settled** is `followed` standing, and the verdict is what it says;
- **withdrawn** is `status: orphaned` with no `followed`. One marked `suspended` is put again
  at the lift; any other is over;
- **the subject is looked at again** before the action runs, so an answer that lands on an
  ask whose subject has left decides nothing, whichever write came first.

What changes is who waits. The awaiter in memory, and evaluating every rule again at a start
to get it back, are replaced by the firing obligation record, which names the ask. That
closes the gap the reference describes.

One thing to build: the commit that leaves the gate withdraws the asks still open
(`OBLIGATION-RECORD.md`, section 7), so the withdrawal must be a write that can be part of a
system commit with a condition on the ask as read. `settlePending` is already that write.

To read before building: the question above about an answer on a withdrawn ask, and ballots.

## What this gives the firing obligation design

| It assumes | Given by |
|---|---|
| a task's end is final | step 1 |
| an ask settles once, on an answer written first | so today |
| create, then ask a runner, as two steps | step 2 |
| asking a runner is repeatable | step 3 |
| a runner lost for good ends the task failed, and a late report does not undo it | step 1 |

## Decided, and to confirm

Decided, with Scott:

- A new status, `created`, for a task no runner has taken, and one `IsLive` method.
- This deploys with the rest, all at once.

To confirm:

1. **The first end wins**, including the system's orphaning against a runner that later
   reports the task done. The work may have been done; the record says it was not. The other
   choice, letting a real end replace an orphaning, is what makes an end not final.
2. **A task a person started, found at restart with no runner having it, is ended
   orphaned.** Nothing but the engine's records says what to launch.

## As built

Steps 1 to 3, in `pkg/task`, `pkg/mirror` and `internal/viffd`.

**The writes of a record are four functions, one commit each** (`pkg/mirror/record.go`):

| Function | Writes | Lands only if |
|---|---|---|
| `Open` | a new run's record, `created`, naming no runner | nothing stands at the id, or what stands has an end |
| `Place` | the runner about to be asked | the record is this run's, `created`, and names no runner |
| `update` | the run as it now stands | the record is this run's and has no end |
| `WriteEnd` | the run's end | the record is this run's and has no end |

**A run is named by its record's `startedAt`.** It is written once, carried by a re-attach,
and to the nanosecond, so two runs of one id do not share it. `started` is to the second and
could not tell two runs apart; `occurrence` is the firing's commit, which two runs of one
firing share.

**`created` becomes `running`** when the runner accepts a subscribe to the task or says
anything of it other than its end, and that write is made at once, so a task a runner took is
seen `running` however soon it ends. A task that failed before any runner took it goes from
`created` to its end.

**`mirror.Reflect` opens or attaches.** Told which run it follows (`Meta.Run`), it writes no
record of its own and follows nothing if that run is over. Told nothing, it opens a new run,
or attaches to the live one standing. A mirror whose update is refused stops following.

**A launch is one function in viffd** (`internal/viffd/launch.go`), for a rule's spawn, a
person's task and an ask's `then`: open, place, ask the runner, follow. Launches of one id
are taken one at a time in a process, and a run is followed once in a process. A launch that
finds a live record carries on from what the record says: placed if it names no runner, the
named runner asked if no runner has taken it, attached to if one has.

**Every row of the three tables is a test** (`pkg/mirror/record_test.go`,
`internal/viffd/launch_test.go`):

| Row | Test |
|---|---|
| 1.1 two ends at once | `TestOfTwoEndsAtOnceOneStands` |
| 1.2 orphaned, then the runner reports done | `TestAnEndTheSystemWroteIsNotReplacedByTheRunners` |
| 1.3 orphaned, then an update | `TestAnUpdateDoesNotLandOnARecordThatHasAnEnd` |
| 1.4 an older run's end after a new run | `TestAnOlderRunsEndDoesNotLandOnANewRun` |
| 1.5 the store refuses the end for a while | `TestAnEndTheStoreRefusesLandsOnceLater` |
| 2.1 crash before a runner is named | `TestALaunchStoppedBeforePlacingCarriesOn` |
| 2.2 crash after the runner is named | `TestALaunchStoppedBeforeAskingAsksTheRunnerNamed` |
| 2.3 the same two, nothing waiting on the task | `TestARecordNoRunnerTookEndsOrphanedAtRestart` |
| 2.4 the runner took it and has lost it | `TestARunItsRunnerHasLostEndsOrphaned` |
| 2.5 a launch of a live id | `TestOpenLeavesALiveRecordAsItIs` |
| 2.6 a launch of an id that has an end | `TestOpenReplacesARecordThatHasAnEnd` |
| 2.7 the runner refuses the launch | `TestALaunchTheRunnerRefusesEndsFailed` |
| 3.1 the same launch twice | `TestTheSameLaunchTwiceIsOneRun` |
| 3.2 restart while live, then the same launch | `TestALaunchOfARunARunnerHasAttaches` |
| 3.3 a launch after the end | `TestTheSameLaunchTwiceIsOneRun` (its last part) |

With either half of the condition on an end taken out, the record is this run's or it has no
end, rows 1.1 to 1.4 fail.

**Not as the plan said:**

- Rows 2.1 and 2.2 are tested as a launch made again, which is what the reconciler will do.
  At a restart with the engine as it is today, a `created` record is ended orphaned whoever
  started it (row 2.3): nothing yet says a firing waits on it.
- A runner that does not have a task it is asked to attach to is found by the mirror's wait
  running out, as before (row 2.4). The runner's 404 would say so sooner; it is not read.
- A record removed while its run is live is written again, by an update or by the end. The
  plan did not say; this is what happened before.
- The engine as it is today still writes on a task's record after its end, to say its hook
  ran. That is a field beside the end and replaces nothing; it goes with that engine.

- A live record that says no `startedAt` is of the run named by nothing. No record the
  mirror opens is one; tests and older stores have them. It can be ended once, and a mirror
  that attaches to it names its run first, in one conditional write.
- A run opened with no occurrence said is about the commit its record was opened at. That is
  known only after the opening write, so it is a second write, conditional on the run.

**Existing tests that changed:** two calls of `record` in `pkg/mirror/follow_test.go`, for
its new arguments (the run, and a function that stops the follow). No test's assertion
changed. The whole suite passes (`go test ./pkg/... ./internal/... ./cmd/... -short`,
49 packages).
