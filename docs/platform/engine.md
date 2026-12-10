# How rules run

This page is for somebody who changes viff. It says how a charter change is taken, how a rule
fires, and how a task's record is written, as built. What a charter author sees of it is in
[the charter](../reference/charter.md), [the action](../reference/action.md) and
[tasks](../reference/tasks.md).

Three parts do the work, and each keeps what it knows in the store:

| Part | Package | Keeps |
|---|---|---|
| the queue | `internal/trigger/queue` | every request to change a charter, and each charter's head |
| the reconciler | `internal/trigger/obligation` | one record per firing, the holds, and a cursor |
| the task records | `pkg/mirror` | one record per task, and one per run |

One rule decides what is kept in the store. **If forgetting it in a crash would change an
outcome, it is a record or a mark in the store.** Anything else is worked out again and may
be lost: pacing, throttles and diagnostics. So a crash changes nothing, and a restart has no
path of its own. The engine reads the records and goes on.

## Terms

- A **charter** is the rules and levels installed at one address.
- A **request** is one thing somebody asks of the charters: apply these files here, remove
  this rule, uninstall this address.
- A request's place in the queue is its **revision**: a number that goes up by one per
  request and is never used twice.
- A **rule revision**, written `review@12`, is the content request 12 carried for the rule
  `review`. Its content and its owner never change.
- A charter's **head** is one record at its address: for each rule name the revision that
  stands, and the levels. A rule revision is **standing** while a head names it and it is not
  cancelled. Otherwise it is **retired**, for ever.
- A **firing** is one occasion on which a rule matched a subject. Its **firing obligation**
  is what it owes: to carry the rule through its gate and its action to the end of its last
  hook.
- A **chain** is the address of one action in a rule's tree: `review`, `review.onDone`,
  `review.seq[2]`.
- An **outside record** is the record of something a firing starts and waits for: a task or
  an ask.
- A **hold** keeps a rule from firing about a subject while an earlier firing about it is at
  its gate or at work on the rule's own action.
- The **cursor** is the commit up to which the reconciler has looked for matches.

## The queue

**A request is recorded before it is judged.** A charter command, `viff c -a` for one, adds a
request and gets back its revision. One processor then takes the requests in order. It checks
each against the charters as the requests before it left them, and applies it or rejects it
in one commit.

| Function | The commit | Lands only if |
|---|---|---|
| `queue.Add` | request `n`'s record, sealed for whoever asked | `n-1` stands and `n` does not |
| `Queue.Step` | every head the request changes, the request's answer, `processed` = `n` | `processed` is `n-1`, and every cancel mark read is as read |
| `queue.Cancel` | a rule revision's cancel mark | no mark stands, and the request's answer says applied |

The records are under `mirror.trigger`:

| Place | Holds |
|---|---|
| `queue` | `processed`: how far the processor has got |
| `request.<n>` | what was asked, sealed; then `answer`, written by the processor |
| `head.<address>` | `rules` (name to revision), `levels`, `declare`, `revision`, `lastError`, `lastErrorRevision` |
| `cancel.<n>.<address>.<rule>` | a rule revision's cancel mark |

- **A request's record is sealed.** Nobody but the system may change or remove it. That is
  what makes a rule revision's content and owner immutable.
- **A request is all or nothing.** A directory of charters is one request and one commit.
- **The check is the vetting** (`internal/trigger/vet`), and who may change what stands. A
  rule that cannot stand is refused with the reason, and nothing is installed and left
  waiting. A check that cannot be finished rejects the request, so one bad request does not
  hold the queue.
- **A rejected request is over.** Its revision is spent and its rules never stand. The head
  at its address says why, in `lastError`.
- **A request that changes nothing is applied and changes nothing.** A rule gets a new
  revision only when its content or its owner changed, or when the revision that stood was
  cancelled.
- **A prune is part of the apply.** The answer says what it removed, and a refused request
  removes nothing.
- **A caller waits for its answer.** `viff c -a` waits until `processed` reaches its
  revision, then says "installed" or the error.

**An apply waits for the reconciler; nothing else does.** A new rule looks at everything
standing, and every subject it matches becomes a firing. So an apply at the front of the
queue waits until the reconciler has looked at the last apply's commit, and then 10ms for each
firing of the last apply's revisions that the reconciler could step now, 30s at most. A
request that was rejected is not the last apply: it made no revision stand. A firing that
waits on something named (a running task, an answer, a lift) is not counted. The wait is
pacing. It is not a condition of the commit, and got wrong it only lets a storm start early.
A pending request says it is waiting, for how many firings, and for how long at most.

**Not in the queue:** cancelling a rule revision, cancelling a task, and placing or lifting a
suspension. Each is a mark the reconciler reads, written at once however long the queue is.

**An uninstall does not cancel.** After it is applied the heads are empty and nothing new
fires. Firings taken before it carry on under their retired revisions until each is over. To
stop the work as well, uninstall and cancel.

### What the queue promises

The tests in `internal/trigger/queue` name these by number.

1. **In order, once each.** Requests are processed in revision order, and each is applied or
   rejected exactly once.
2. **Checked against what stands.** A request is checked against the heads exactly as the
   requests before it left them, and applied to those same heads.
3. **All or nothing.** A request changes every head it means to, or none.
4. **Content never changes.** What `name@r` says is what request `r` carried.
5. **Retired is for ever.** A rule revision that has left its head never returns.
6. **Taken only while standing.** No firing is taken under a rule revision that was not
   standing at the commit it matched, or that is cancelled.
7. **A firing never sees its rule change.**
8. **Cancelled is for ever, and implies retired**, from the commit that marks it.
9. **Every request is answered.** For each revision, exactly one of "applied" or "rejected,
   and why" can be read, for as long as history is kept.

## The firing obligation record

**A firing obligation is one record, from the take to the end of its last hook.** It says
where the firing is and what it waits on. The reconciler looks at a record, looks at the
world, and takes the next step.

1. **The record is the firing obligation.** If it stands, something is owed. If not, nothing.
2. **Every step is one conditional commit**, and the subject's writes are made exactly once.
3. **Memory decides nothing.**
4. **A step is conditional on everything it decided on.**

The records are under `mirror.trigger`: `firing.<id>`, `hold.<rule>.<subject>`, `cursor` and
`gap`. A firing's id is its rule, its revision, its subject and the commit it matched at.

| Field | Meaning |
|---|---|
| `at` | where it is: the gate, or the chain of an action and, in a sequence, which element |
| `pending` | the writes of `at` are owed |
| `outside` | what it waits on at `at`, by id: a task, or at the gate the gate's asks |
| `holding` | this firing has the hold |
| `revision` | the rule revision it fired under, fixed for its life |
| `why` | why a step that was tried did not happen, while that is so |

**Only the rule is pinned.** A firing reads its own rule revision for its whole life: its
gate, its action tree, its hooks, its owner. Everything else is read when a step runs: the
subject, permissions, levels, suspensions and cancels. A permission taken away bites at once,
and the write waits.

### Who writes what

One commit has one author, and the store checks a write where it is anchored. So a firing's
writes are made by two principals in separate commits:

| Write | Made as |
|---|---|
| an action's patch to its subject, and what it derives | the rule revision, which the permissions resolve to its owner |
| a task's or an ask's record | the rule revision |
| the firing obligation record, the hold, the cursor | the system |

Three things make the two commits safe:

1. The system's commit that moves the record to a position sets `pending`.
2. The rule works the patch out and writes it with a **mark** in the same write. The mark is
   on the subject at `@sys.charter.<rule>.made.<revision>.<commit>.<position>`, and carries
   the derives worked out. The write lands only if the mark is absent, the record still owes
   this position's writes, the revision is not cancelled, and the suspensions are as read.
   Made a second time, it writes nothing.
3. The system's next commit requires the mark. It clears `pending` and goes on.

- **No rule is woken by a mark**, its own or another rule's.
- **Derives are made after the patch, from the mark, and may be made again.** A derived
  entity's address is a function of the rule and the subject, so making one twice writes the
  same value to the same address.
- **A patch that cannot be worked out is trouble, and is skipped.** The rule writes the mark
  and the trouble, at `@sys.charter.<rule>.trouble`, and the walk goes on. The next write
  that is made takes the trouble away.
- **A firing's position is not on its subject.** Anybody who may write the subject could
  change it there. Only the mark is on the subject, because it must land with the patch.
- **What the mark does not protect against.** Anybody who may write the subject can remove
  the mark, and the patch is then made a second time; or forge it, and the patch is skipped.
  The harm is one position's patch.

### The hold

One hold per rule name and subject, whatever the revision. It names the firing that has it.

- The take sets it, for a subject nobody holds.
- The firing gives it up when its first hook's patch is marked made, or when its record is
  removed, whichever comes first.
- A match that finds the hold taken is not taken. It sets `owed` on the hold, with the commit
  and the revision it matched at. When the hold is given up, the reconciler takes that
  firing, at the commit recorded.

So a rule is held off its subject from the take until its hook has written, and not while
the hook's own task runs.

### The cursor and the take

The reconciler looks at the store's commits in order. **The take at a commit is made in
system commits of at most 16 subjects each**, over every rule standing at that commit: a
record at the gate and the hold for each rule and subject matched and not held, `owed` for
each matched and held. Each of those commits is conditional on the cursor as read, behind
the commit looked at, on each hold as read, and on each revision not cancelled. It does not
move the cursor.

- **A hold says what it was last taken at** (`taken`), so a take that stopped part way is
  finished without taking any subject twice. A hold forgets it once the cursor has passed.
- **The cursor passes a commit in a commit of its own**, and only when every subject matched
  there is taken or its revision is cancelled. Where nothing matched, it is moved every 64
  commits.

A request that applies a rule revision is itself a commit in that order. The old revision is
looked at up to the commit before it, and the new one from it.

**Which subjects a commit names.** A rule is asked about a commit only if the commit changed
something the rule reads that its owner may read. It then names a subject when the subject
is selected at the commit and one of these holds:

- the subject was not selected at the commit before;
- the commit changed the subject;
- what the condition reads of another entity differs from the commit before;
- the rule's `when` came to hold at the commit, or its `on` rose;
- the commit made the rule stand.

A subject selected before and after, with nothing it is asked about changed, is not named. A
rule whose condition reads only its subject is asked about just the subjects the commit
changed, and no others are read.

Whether the owner may read what a commit changed is a question to the store. Unanswered, it
is an error and the commit is asked about again; it is never read as "may not".

**When history no longer reaches the cursor**, the reconciler moves the cursor to the head
and records the gap: from which commit to which, and the rules standing. Every rule then
looks once at the state standing, one rule at a time. A standing condition is still seen. A
change that came and went inside the gap is not, and the record of the gap says so.

### The walk

The next position is a function of the rule, where the record is, and how things ended
there (`Shape.Next`, in `walk.go`). It is the only place the shape of a rule is looked at.

| At | Ended | Next position |
|---|---|---|
| the gate | allowed, or the rule has no gate | the rule's action |
| the gate | denied | the rule's `onDenied`, if there is one |
| an action | `done`, or it starts nothing; more elements follow | the next element |
| an action | `done`, or it starts nothing; it was the last | the `onDone` of whatever carries it, if there is one |
| an action | any other way | its own hook for that, if there is one |
| anywhere | otherwise | none: the firing obligation is over |

- **A record leaves its gate for the action only if the subject still matches**, whatever
  was answered. Where it does not, the record is removed and nothing is written.
- **The rule's own action and a sequence's elements read the state at the firing.** The
  record names the commit matched at, and the state is read there.
- **A hook reads the subject as it stands when the hook's write is made**, and the record of
  the task that ended.

### The reconciler

For each record, in this order:

1. **Is its revision cancelled?** Its task or ask is asked to cancel. Then the record moves
   to the position's `onCancelled`, if there is one, and is removed. Nothing else is written
   or started, suspended or not.
2. **Is it suspended?** No step is taken. Its task or ask is asked to hold.
3. **Otherwise** the step its state calls for:

| Record | World | Step | By |
|---|---|---|---|
| absent | the cursor reaches a commit at which the rule matches | **take** | system |
| due | there is a next position | **move**: `at` the next position, `pending` set | system |
| due | there is none | **remove** the record, and its marks | system |
| `pending` | no mark | **write**: the patch and the mark; or the mark and the trouble | rule |
| `pending` | marked | the derives the mark carries | rule |
| `pending` | marked, derives made | **start**: `pending` cleared, `outside` names what is owed | system |
| `pending` | marked, and what it would start is refused | the task's record is left, ended failed with the reason; then as if the position ended failed | system |
| `outside` owed, its record not standing | | **create** it, by its id | rule |
| `outside` a task, `created`, naming no runner | | **place** it: the runner on its record | rule |
| `outside` not ended | nothing can work the task any more | **end it**: failed and orphaned | system |

A step is **due** when nothing is pending and `outside` is empty or has ended.

- **One firing that cannot be stepped does not stop the others.** A round steps every other
  record, says its pace, and reports the one that went wrong. It is asked again next round.
- **A commit the store will not take is tried again.** It is not a failure of the action.
  The record waits on something named, and `why` says what.
- **A cancel is exact.** No write or start lands after the mark.
- **A suspension is exact.** A step is conditional on the suspensions being exactly what the
  reconciler read. A take is not: a suspended firing is taken and waits at its gate, so a
  suspension loses nothing.
- **A suspension withdraws the gate's asks, and the lift puts them again** under the same
  id, with their ballots and what is left of their clock.
- **An ask a suspension withdrew does not outlive its record.** A cancel, or the remove of a
  record whose subject no longer matches, withdraws it for good with the asks still open.
  Left to be put again, the next firing of the rule about the subject would join it, ballots
  and all.
- **An outside record's end is final**, so a step that read it did not read it stale.

The reconciler runs when something it reads changes, once at start for every record, and on
a slow timer. Run when nothing has changed, it does nothing and commits nothing.

### What a crash is

A crash changes no record. The next engine reconciles every record and carries on from its
cursor. There is no opening sequence.

| Crash falls | Found | Next |
|---|---|---|
| after a commit matched, before its take | the cursor behind that commit | the engine looks at the commit again and takes |
| part way through a take, or before the cursor passed | the cursor behind that commit; holds that say `taken` at it | the rest is taken, none twice; then the cursor passes |
| after the take | a record at the gate, due | its asks are named, or it moves |
| after a move, before the write | `pending`, no mark | write: the patch is worked out now |
| after the write | `pending`, marked | the derives again, then start. The patch is not made again |
| after a start, before the task's record | `outside` owed, not standing | create |
| after the create, before a runner is named | the task is `created` and names no runner | place |
| a task named, or `created`, that can no longer be started | `outside` owed, or `created` and naming no runner | its record is left ended failed, with the reason; the firing goes on from a task that failed |
| after the place, before anything was asked | the task is `created` and names its runner | ask that runner |
| task or ask in hand | `outside` not ended | the ask attaches; wait for the end |
| ended, nobody noticed | `outside` ended | move |

### What it promises

1. **No match is lost unseen, and none is taken twice.** The one exception is history
   compacted past the cursor, and then the gap is recorded.
2. **One holder** for a rule and a subject.
3. **Each position's patch is made exactly once**, crash or no crash; never under a
   suspension, and never after its revision is cancelled.
4. **One outside record per position**, created after that position's patch is marked made.
5. **Never stuck.** Every standing record has a step the reconciler can take, or waits on
   something named.
6. **A suspension only holds.** Nothing is lost by one, and a cancel is not held by one.
7. **A cancelled revision ends, in bounded time.**
8. **A firing never sees its rule change.**
9. **A refused firing is looked at again.**

## The task record

A task's record is at `task:instance:<id>`, and each run of it also writes a record of its
own. Four functions write a record, one commit each (`pkg/mirror/record.go`):

| Function | Writes | Lands only if |
|---|---|---|
| `Open` | a new run's record, `created`, naming no runner | nothing stands at the id, or what stands has an end |
| `Place` | the runner about to be asked | the record is this run's, `created`, and names no runner |
| `update` | the run as it now stands | the record is this run's and has no end |
| `WriteEnd` | the run's end | the record is this run's and has no end |

- **An end is final.** Of two ends written at once, one stands. An update does not land on a
  record that has an end.
- **The record names its runner before the runner is asked.** An engine that crashed after
  asking then knows whom it asked, and asking again joins what the runner has.
- **A launch that finds a live record carries on from what the record says**: placed if it
  names no runner, the named runner asked if none has taken it, attached to if one has.
- **A run is named by its record's `startedAt`**, to the nanosecond.

**A task a rule starts has an id that ends in its firing**: `review@demo.pr.2@12.4480` is the
chain, the subject, the rule's revision and the commit matched at. So two firings down in
the same hook have two tasks. **Nobody types the firing.** Every route on a task, and every
`viff flow` verb, takes the task by its id without it, `review@demo.pr.2`
(`internal/viffd/taskname.go`):

| The name names | When |
|---|---|
| the live task | one is live |
| the task of the latest firing | none is live |
| none, and the refusal lists them | several are live |

The whole id names that task alone.

## How it is known to be right

Each of the two designs has a model, written with `github.com/go-air/lp` and searched whole:
`internal/trigger/design/revisions` (890 states) and `internal/trigger/design/firing`
(12,880 states). A test in each package, `TestTheCodeDoesWhatTheModelDoes`, takes the
model's steps with the real code against the real store, and reads the store back after
each. By default it walks a sample. `VIFF_MODEL_EVERY_RUN=1` walks every run.

Beside the models:

- `TestEachConditionOfEachCommit` makes each condition of each commit fail alone between
  the step's reads and its commit, and no commit lands: 20 commits, 52 conditions.
- `TestACrashAnywhereEndsWhereAnUninterruptedRunEnds` replaces the engine before each moment
  of a walk in turn.
- Each wrong variant of each model is asked of the code, and refused.
- Each row of the task record's tables is a test, in `pkg/mirror/record_test.go` and
  `internal/viffd/launch_test.go`.

`VIFF_LONG_SCENARIOS=1` runs the long story of the repo-charters charter, twenty steps over
a dozen candidates, which takes about nine minutes.

The notes these designs were worked out in, with what was decided and when, are in the
repository's history, under `internal/trigger/`, up to the commit that removed them.
