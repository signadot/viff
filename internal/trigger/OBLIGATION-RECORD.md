# The firing obligation as one durable record

Status: the reconciler is built and tested against stand-ins for rules, runners and asks
(section 14), and with the real ones (sections 15 to 17); a viffd made `WithReconciler` runs
it beside the old engine (section 18), and no server is made so by default. Written 2026-12-02. Section 13 has the decisions and
what is still to confirm.

This is written from first principles, not from the code as it stands, except where it says
"checked". It supersedes `LIFECYCLE-PROOF.md`.

## Why

When a rule fires, the engine takes on work it must see through: questions to be answered,
writes, a task, perhaps several tasks in order, and whatever the rule says to do when they
end. We want to be able to say, and check, that this work is always either finished or still
accounted for, whatever happens meanwhile: a crash, a suspension, a cancel, the rule being
replaced.

Today that cannot be said in one place, because the state of one firing is not in one place.
It is spread over:

- a claim in the store,
- the task as tracked in memory,
- a parked launch with a record of its own,
- a sequence's progress written on the subject,
- "who takes this task's end", and "a firing is already in the air", held in memory,
- and, after a restart, a separate path that puts these back together in a fixed order.

This design began because the proof work was getting worse, not better:

1. **The promises live at the joins.** Each package could be shown to keep its own promise.
   What matters, that a firing's work passes from one package to the next without being
   dropped or done twice, sat between them, where each side only assumed the other.
2. **The model would not fit.** Describing claims, tasks, crashes, suspensions and charter
   changes together took about twenty facts and an opening sequence with its own ordering.
3. **The checks strained on exactly these parts**, and each fix to the engine moved the
   problem somewhere else.

So the aim is to simplify the engine until what has to be proved is local: one step, one
commit, and what that commit is conditional on. If one firing's state is one record, then:

- a crash changes nothing and needs no path of its own,
- there is nothing held in memory to hand from one package to another,
- and the whole of what the engine promises about a firing is one small table.

Behaviour is meant to stay as it is, except where section 13 lists a decision. This is not
about performance or new features.

## 1. Scope: what the engine may remember

One rule decides what is a record and what is not: **if forgetting it in a crash would change
an outcome, it is a record or a mark in the store. Anything else is worked out again, and may
be lost.**

| What the engine remembers | So it is |
|---|---|
| the charter | records (`RULE-REVISIONS.md`) |
| how far the engine has looked for matches | the engine's cursor (this design) |
| where a firing is, from the moment it is taken | the firing obligation record (this design) |
| "one firing per rule and subject at a time" | the hold (this design) |
| a firing refused because of a hold, owed one look when the hold clears | a flag on the hold (this design) |
| a task or a question that a firing started | its own record, as now; the firing's record waits on it |
| a task or a question a person started | its own record; the engine owes it nothing and keeps nothing |
| an operator's suspension, cancel, or hold on one task | marks the engine reads |
| pacing, throttles, backoff, diagnostics | memory only; losing them lets something run a little early |

Every firing has a record, whether or not it has a hook. There is one path.

**Checked against the code.** An inventory of what the engine holds in memory today found
nothing outside this table, and three things that are lost in a crash today and that the
table makes durable:

- a rule triggered by a change, not by a standing condition, is not looked at again after a
  restart, so a crash between the change and the take loses the firing (the cursor);
- a firing that was allowed at its gate, and crashed before acting, asks the question again
  (the record, which starts before the gate);
- an operator's hold on one task is not read back (a mark: `mirror.trigger.taskhold.<task>`,
  placed and lifted by the operator's command, read by the reconciler each time it would ask
  the task to resume, and removed by the commit in which the firing's record leaves the task).

## 2. Terms

A rule may carry **gates**, each of which asks one question about the subject. Every gate
must pass before the rule's action runs. The gates' asks are put together, and the
**verdict** is given when every one has settled: yes if every ask settled on `proceed`, no
otherwise. How an ask settles (its options,
how many ballots each needs, its deadline) is the ask's own record's business; the engine
does not count. In this document "the gate" is the position at which a firing waits for its
gates' asks. Every firing starts there; one whose rule has no gates asks nothing and leaves
at once, unless a suspension holds it there.

A rule's **action** is a tree. An action may write to its subject, may spawn a task, may carry
a **sequence** (a list of element actions run one after another), and may carry **hooks**
(`onDone`, `onFailed`, `onCancelled`, and for a gate `onDenied`), each of which is again an
action.

An `onCancelled` hook only writes: it may not spawn, carry a sequence, or carry hooks of its
own. A rule whose `onCancelled` does is refused at install.

A **chain** is the address of one action in that tree. It starts with the rule's name:
`review` is the rule's own action, `review.onDone` is its done hook, and an element of a
sequence is addressed by its index under the action that carries the sequence.

An **outside record** is the record of something a firing starts and then waits for: a
**task**, or an **ask** (a question put to somebody). Each has a record of its own, and each
**ends**: a task done, failed or cancelled; an ask by the one answer that settles it, written
on it first and once. An ask may also be **withdrawn**, which is not a verdict. One that a
suspension withdrew is marked so and is put again at the lift; one withdrawn for any other
reason is over. Tasks and
asks also exist that no firing started.

A **firing** is one occasion on which a rule matched a subject. A **firing obligation** is
what that firing owes: to carry the rule through its gate and its action to the end, every
hook included.

A **hold** keeps a rule from firing about a subject again while an earlier firing about it is
still at its gate or at work on the rule's own action.

The engine's **cursor** is the commit up to which it has looked for matches.

## 3. The idea

**A firing obligation is one record in the store, from the take to the end of its last
hook.** The record says where the firing is and what it is waiting on. The engine is a
reconciler of those records. It looks at a record, looks at the world, and takes the next
step.

Four rules carry everything:

1. **The record is the firing obligation.** If it stands, something is owed. If not, nothing.
2. **Every step is one conditional commit**, and the subject's writes are made exactly once,
   by a mark on the subject that lands with them.
3. **Memory decides nothing.** After a restart the engine does what it always does.
4. **A step is conditional on everything it decided on** (section 7).

**Only the rule is pinned.** A firing reads its own rule revision for its whole life.
Everything else is read when a step runs: the subject, permissions, levels, marks. That is
what the docs already say of hooks, which read the subject as it is when they run and not as
the firing saw it.

## 4. Who writes what, and how a write is made once

Checked in viff's store and its permissions, and by tests against the store.

- **One write, many places, one commit**, all or nothing, with preconditions about any place
  the writer may read.
- **One commit has one author**, and a firing's writes have two:

| Write | Made as |
|---|---|
| an action's patch to its subject, and what it derives | the rule, which the permissions resolve to its owner |
| a task's or an ask's record | the rule, as today |
| the firing obligation's record, the hold, the cursor | the system |

- **The store checks a write where it is anchored**, so a rule cannot make one commit that
  spans its subject and the system's records. (A commit by two principals, and a rule's commit
  with a system record riding on it, were both considered and dropped: section 13.)

So the record's move and the subject's writes are two commits, and three things make that
safe:

1. **The record says a position's writes are owed.** The system's commit that moves the
   record to a position sets `pending`. It works nothing out.
2. **The rule works the writes out and makes the patch, with a mark that it was made.** It
   reads what the position reads (section 6), works out the patch and the derives, and
   writes the patch and the mark as one write to one entity. The mark is on the subject, at
   `@sys.charter.<rule>`, keyed by the firing and naming the position, and it carries the
   derives worked out. That is where the engine already keeps a rule's bookkeeping about a
   subject, written as the rule, and a rule is not woken by its own bookkeeping there. No
   rule is woken by a mark, its own or another rule's (decided 2026-12-03, section 18). The
   write is conditional on the mark being absent, on the record still owing this position's
   writes, on the revision not being cancelled, and on the suspensions as read. Made a second
   time, by anybody, it writes nothing.
3. **The system's next commit requires the mark.** It clears `pending` and goes on.

For the conditions in 2 the rule's own principal is granted read of its firing obligation
records, of its revision's cancel mark, and of the place the suspensions stand under. Tested:
with those grants the write lands, and it does not land once a suspension is placed or the
revision cancelled; the rule's owner in person can read none of them.

**Derives are made after the patch, from the mark, and may be made again.** They are worked
out with the patch, before it lands, as today, and the mark keeps them. A derived entity's
address is a function of the rule and the subject, so making one twice rewrites one address
with the same value. An engine that finds a position's mark and `pending` still set makes the
derives again before going on.

**A patch that removes the subject** carries no mark. It is written only where the subject
stands, and the system's next commit is then conditional on the subject being absent. For
every other patch the system's next commit requires the mark, and nothing else will do. A patch to a subject that somebody else removed
creates it, with the mark, as a patch to an absent subject does today.

**A rule that patches its subject can write it**, the mark included. One that cannot has the
whole write refused and waits, saying why, as any refused write does (section 7).

**What the mark does not protect against.** Anybody who may write the subject can remove the
mark, or remove the subject and the mark with it, and the patch is then made a second time; or forge it, and the patch is skipped. The
harm is one position's patch. A sequence's progress is exposed the same way today. The record
itself is the system's and cannot be touched.

## 5. The record, the hold and the cursor

**The record**, one per firing, at (rule, subject, the commit it matched at):

| Field | Meaning |
|---|---|
| `at` | where it is: the gate, or the chain of an action and for a sequence which element |
| `pending` | the writes of `at` are owed, until the mark shows the patch made and the derives are made |
| `outside` | what it is owed at `at`, by id: a task, or at the gate the gate's asks |
| `holding` | this firing has the hold |
| `revision` | the rule revision it fired under; fixed for its life |
| `why` | why a step that was tried did not happen, while that is so |

A step is **due** when nothing is pending and `outside` is empty or has ended. There is no
phase.

**The hold**, one per (rule, subject): a mark naming the firing that has it, and a flag,
`owed`.

- It is set by the take, for a subject nobody holds.
- It is given up by the commit that finds the first hook's patch marked made, or the commit
  that removes the record, whichever comes first. That commit sets `holding` false. Only the firing that has the hold
  can give it up, so nothing need be read first.
- A match that finds the hold taken is not taken: it sets `owed` on the hold, with the commit
  it matched at (the latest, if several are turned away).
- A hold given up with `owed` set stays as a mark, naming nobody. The engine then takes the
  firing that was turned away, at the commit recorded, in one commit that clears `owed`. It
  does not look at the subject afresh: a rule triggered by a change would see nothing.

So a rule is held off its subject from the take until its hook has written, and not while the
hook's own task runs. Several records may stand for one (rule, subject): at most one is
`holding`.

**A task's id includes its firing**, so two firings down in the same hook have two tasks.

**An ask's id is made from the rule, the gate and the subject, as today**, and posing is
create or join: an ask of that id still open is joined, with the ballots it has. Once it has
settled, the next firing's ask is a new one, under `<id>-2`, `<id>-3` and so on, also as
today. The record names the ask it waits on by its full id. The hold means only one firing
of a rule is ever at its gate about a subject, so the only join is the same firing posing
again.

**The cursor**, one for the engine. The engine looks at commits in order. **The take at a
commit is one system commit**, conditional on the cursor being behind that commit, and covers
every rule standing at that commit:

- for each rule and subject matched and not held: a record at the gate, `holding`, and the
  hold;
- for each matched and held: `owed` on its hold;
- the cursor moved to that commit.

Where nothing matched, the cursor is moved now and then; losing that only means looking again
at commits that did not match. A request that applies a rule revision is itself a commit in
that order, so a new revision is looked at from the commit that applied it, the state
standing then included, and the old one up to the commit before. Nothing falls between them.

**When history no longer reaches the cursor.** The store keeps history for a set period and
then compacts it. That period is much longer than a restart, and shorter than an engine may
be kept down on purpose. An engine that starts and finds its cursor older than the history
kept does what a new revision does: one system commit moves the cursor to the head and
records the gap it skipped, from which commit to which, and the rules standing; every rule
then looks once at the state standing. That is every rule's install storm at once, so the
rules look one at a time, each when the engine is no longer behind (section 12), and each
is struck from the gap's record by its own take. A standing condition is still seen. A change that came and went
inside the gap is not, and the record of the gap says so. Firing obligation records are not
affected: they are state, not history.

## 6. The walk

**The next position** is a function of the rule, where the record is, and how things ended
there. It is the only place the shape of a rule is looked at.

| At | Ended | Next position |
|---|---|---|
| the gate | allowed, or the rule has no gate | the rule's action |
| the gate | denied | the rule's `onDenied`, if there is one |
| an action | `done`, or it starts nothing; more elements follow | the next element |
| an action | `done`, or it starts nothing; it was the last | the `onDone` of whatever carries it, if there is one |
| an action | any other way | its own hook for that, if there is one |
| anywhere | otherwise | none: the firing obligation is over |

An action with no sequence is a sequence of one element that carries itself.

**A record leaves its gate for the action only if the subject still matches**, whatever was
answered. A firing may wait at its gate for days, under a suspension or for an answer, and
an answer applies to the world it was asked in. The step that leaves the gate looks at the
rule and the subject again, and removes the record if they no longer match. That is what the
gates do today: an answer that arrives after the subject left the selection decides nothing.

**The writes for a position are worked out when they are written**, by the rule's write
(section 4). What they are worked out from depends on the position:

- **The rule's own action, and a sequence's elements**: the state at the firing, as today.
  The record names the commit the firing matched at, and the state is read there. It does
  not go stale; it is what the firing saw.
- **A hook** (`onDone`, `onFailed`, `onCancelled`, `onDenied`): the subject as it stands when
  the hook's write is made, and the record of the task that ended.

**A patch that cannot be worked out is trouble, and is skipped.** Where a patch reads
something that is not there, such as a path the subject does not have, there is no patch to
make. The record carries the trouble in place of the patch; the rule writes the mark and the
trouble, at `@sys.charter.<rule>` where a failed hook is recorded today, and the walk goes
on. This has nothing to do with how often the subject is written: a patch is merged into the
subject as it stands, whatever else has changed.

## 7. The reconciler

For each record, in this order:

**1. Is its revision cancelled?** Then only this is done, suspended or not:

| Record | Step |
|---|---|
| `outside` not ended | ask the task or ask to cancel |
| nothing running; the position has an `onCancelled`, and nothing ended some other way | **move** to it: what was pending is dropped, and `onCancelled`'s writes are pending |
| nothing running, otherwise | **remove** the record |
| at an `onCancelled` | its writes are made and marked as below, then the record is removed |

**2. Is it suspended?** If a suspension covers it, take no step. Ask its task or ask to hold.

**3. Otherwise:**

| Record | World | Step | By |
|---|---|---|---|
| absent | the cursor reaches a commit at which the rule matches | **take**: the record at the gate, `holding`, and the hold | system |
| due | there is a next position | **move**: `at` the next position, `pending` set | system |
| due | there is none | **remove** the record | system |
| `pending` | no mark | **write**: the patch worked out, and the mark carrying the derives | rule |
| `pending`, and the patch could not be worked out | no mark | **skip**: the mark and the trouble, and no patch | rule |
| `pending` | marked | the derives the mark carries, each repeatable | rule |
| `pending` | marked, derives made | **start**: `pending` cleared; `outside` names the task or ask owed. Where the position starts nothing, this is the next **move** | system |
| `pending` | marked, and what it would start is refused: no runner offers it, or it is outside its limits | the record of the task it would have started is left, ended failed with the reason, by the task's id (decided 2026-12-03: a refusal is on record whether or not the rule has an `onFailed`; a task run standalone has none); then **start** as if the position had ended failed, with the reason | system |
| `outside` owed, its record not standing | | **create** it, by its id, if absent | rule |
| `outside` a task, `created`, naming no runner | | **place** it: the runner it is given to, on its record | rule |
| `outside` not ended | nothing can work the task or carry the ask any more | **end it**: failed and orphaned | system |
| `outside` not ended | cancelled, and no end within the cancel's time limit | **end it**: cancelled | system |

The gate is a position with no writes: its move is the take, and its asks are posed as a
task is created, all together. It has ended when every ask has settled or been withdrawn
for good, or the subject no longer matches. One refusal does not end it while another ask is open: the rule's `onDenied`
is told of the first gate that refused in the rule's order, not the first to answer. That is
how the gates are asked today (`internal/trigger/asking/asking.go:246`).

- **The commit that leaves the gate withdraws the asks still open**, which happens only
  where the subject stopped matching. Withdrawing an ask is
  a write to its record, which the system makes, so it is part of the same commit as the
  record's move. Nothing is left open behind the record.
- **A suspension withdraws the gate's asks and the lift puts them again**, as today. The
  withdrawal marks the ask as the suspension's; it keeps its ballots and what is left of its
  clock. At the lift, a record that finds such an ask, with the subject still matching, puts
  it again under the same id. Today the firing's memory does that waiting; here the record
  does.
- **An ask withdrawn for any other reason is over**: it could be put to nobody. The verdict
  is then not a yes, and not a refusal either.
- **A no runs `onDenied`; a withdrawal runs nothing.** A record removed because its subject
  stopped matching writes nothing, as today.
- **`onDenied` reads the refusal** (`denied.gate`, `denied.option`, `denied.by`) from the
  asks' records when its writes are worked out.

**A task's record names its runner before the runner is asked.** A task's record is created
with the status `created`, naming no runner; the place writes the runner on it; the status
becomes `running` when that runner takes it. Asking the runner named is repeatable: it joins
what it has. With no runner named, an engine that crashed after asking could not know whom
it had asked, and would start the task somewhere else.

Asks that change no record, each repeatable:

| Record | World | Ask |
|---|---|---|
| `outside` not ended | nothing has it | the runner its record names to work the task, or the ask to be put; one already in hand is attached to |
| `outside` not ended | suspended | the task or ask to hold |
| `outside` not ended | not suspended, and it is held by a suspension | the task or ask to resume |
| `outside` not ended | revision cancelled | the task or ask to cancel |
| an ask standing, at the gate | suspended | withdrawn, marked as the suspension's |
| an ask a suspension withdrew, at the gate | not suspended, the subject still matching | the ask to be put again |

**A commit the store will not take is tried again.** It is not a failure of the action:
`onFailed` is about the task. The record waits on something named: the store answering, the
permissions changing, or its revision being cancelled.

**What each commit is conditional on:**

| Commit | Conditional on |
|---|---|
| take | the cursor behind this commit; each hold as read; for each rule, its revision not cancelled. Which rules stand is read at the commit looked at, not at the head |
| the move that leaves the gate | as a move; and each ask as read: its answer, or none, in which case the commit withdraws it |
| move, start | the record as read; the revision not cancelled; the suspensions as read; for start, the mark on the subject; or, where the position's patch removes the subject, the subject absent |
| write | no mark; where the patch removes the subject, the subject standing; the record carrying this position's writes; the revision not cancelled; the suspensions as read |
| a derive | the record carrying this position's writes; the revision not cancelled; the suspensions as read |
| place | the task's record naming no runner, and having no end |
| create | a task: its record absent. An ask: its record absent, or of an earlier asking that has ended |
| under a cancelled revision: move, remove | the record as read |
| under a cancelled revision: `onCancelled`'s write | no mark; the record carrying it |
| end it | the outside record having no end |

- **A cancel is exact.** No write or start lands after the mark.
- **A suspension is exact.** Every suspension is a record under one place, and a step is
  conditional on that place being exactly what the engine read: the whole value compared, or
  absent if nothing has ever stood there. (Tested against the store, as the system and as a
  rule's principal: one added, changed or removed since the read stops the commit, and a
  place emptied by lifts compares as empty. "Unchanged" is not enough: it is a match, and
  does not see an addition.) The condition carries every suspension in each step's commit.
  That is fine while they are few; if they become many, one counter beside them, raised by
  every commit that places or lifts one, does the same job at a fixed cost.
- **A take is not conditional on a suspension.** A suspended firing is taken and waits at its
  gate. So a suspension loses nothing, and a lift needs no memory of what was missed.
- **An outside record's end is final**, so a step that read it did not read it stale.
- **Permissions are checked by the store when a commit is written**, as today.

The reconciler runs for a record whenever something it reads changes, once at start for every
record, and on a slow timer as a backstop. Run when nothing has changed, it does nothing.

## 8. What a crash is

A crash changes no record. The next engine reconciles every record and carries each rule on
from its cursor. There is no opening sequence.

| Crash falls | Found | Next |
|---|---|---|
| after a commit matched, before its take | the cursor behind that commit | the engine looks at the commit again and takes |
| after the take | a record at the gate, due | its ask is created, or it moves |
| after a move, before the write | `pending`, no mark | write: the patch is worked out now |
| after the write | `pending`, marked | the derives again, then start. The patch is not made again |
| after a start, before the task's record | `outside` owed, not standing | create |
| after the create, before a runner is named | the task is `created` and names no runner | place |
| after the place, before anything was asked | the task is `created` and names its runner | ask that runner |
| task or ask in hand | `outside` not ended | the ask attaches; wait for the end |
| ended, nobody noticed | `outside` ended | move |

## 9. What it promises

1. **No match is lost unseen, and none is taken twice.** The engine looks at every commit
   after its cursor, in order, and takes at each once. The one exception is history compacted
   past the cursor, and then the gap is recorded.
2. **One holder.** At most one firing has the hold of a (rule, subject). The hold names a
   standing record that is `holding`, or nobody.
3. **Each position's patch is made exactly once**, crash or no crash; never under a
   suspension, and never after its revision is cancelled. Its derives are made at least once,
   to the same addresses with the same values. This rests on nobody removing or forging the
   mark on the subject.
4. **One outside record per position**, created by its id after that position's patch is
   marked made.
5. **Never stuck.** Every standing record either has a step the engine can take, or is waiting
   on something named: an outside record's end, a lift, the engine starting, or a commit the
   store will not yet take.
6. **A suspension only holds.** No step lands for a record while one covers it, and nothing
   is lost by one. A cancel is not held by one: a record under a cancelled revision is ended,
   `onCancelled`'s writes included, suspended or not.
7. **A cancelled revision ends, in bounded time.** Nothing is started or written under it
   after the mark, except `onCancelled`'s writes. Every record under it is removed after at
   most its outside record's end, which the time limit bounds, and one `onCancelled`.
8. **The walk follows the rule.** `at` changes only by the next-position table.
9. **A refused firing is looked at again.** A match turned away by a hold leaves `owed`.

## 10. Why this is easier to prove

The model is sections 5 to 7 and a crash:

| Fact | Values |
|---|---|
| `Cursor` | behind a matching commit, or not |
| `Record` | absent, standing |
| `At` | gate, first element, last element, hook |
| `Holding`, `Owed` | the record has the hold; a refused match is owed a look |
| `Pending`, `Acked` | the record owes writes; the subject carries their mark |
| `Outside`, `Outside2` | none, owed, created, in hand, ended well, ended otherwise; the second is the gate's second ask |
| `Runner` | the task's record names its runner |
| `Susp`, `Cancelled` | a suspension covers it; its revision is cancelled |
| `Up` | the engine is running |

Fourteen facts; twenty with whether the subject still matches, another firing's hold, the
store refusing the rule's writes, being at an `onCancelled`, a patch skipped, and whether the
engine has made the derives since it started.

**The model is written and searched**: `design/firing`, 12,496 states. The rule in it has
two gates that ask, a sequence of two elements and a hook; each writes, derives and spawns.
It holds: one holder, until its hook has written; each position's patch at most once; a
position started only after its derives; a task created only after its position's patch,
and at most once; a task started on one runner; nothing started while writes are owed; the
action begun only if every ask was allowed, with none left open; the walk in order; a match
turned away stays owed until taken; no action begun unasked for a subject that stopped
matching, asked or not; nothing written or started after a cancel but `onCancelled`'s writes. It also
shows that no state is stuck, that a cancelled revision's record is ended by the engine
alone in at most five steps, and that from every state the firing can come to rest.

The search is known to look. Nine things put in one at a time each break what they should:
a suspension read before a cancel; no second look at the gate; `owed` forgotten with the
hold; a cancel read and not required; a write not conditional on its mark; a gate left on
its first answer; a start on the mark alone, before the derives; a runner asked before the
record names it; and a subject writer removing the mark, which breaks "at most once" exactly
as section 4 says it would.

What the model does not show: it takes each step as one commit, so it says nothing about a
step that reads and then writes without the conditions of section 7. That is what has to be
shown of the code. It has one rule and one subject, so a take that covers several rules in
one commit is not in it. A patch that removes the subject is in it only as "what the start
requires", which the model calls the mark.

- **Crash is one step that sets `Up` false.**
- **Promise 5 is a search for a stuck state.**
- **Nothing is handed over.** No memory holds anything; a gate, a sequence, its elements and
  its hooks are one record.
- **What has to be shown of the code is local.** For each step: it makes exactly the commit
  its row says, with the preconditions its row lists. Following what one caller holds across
  packages, and summarising one package for another, are not needed.

Assumed, each somebody else's promise to keep:

- the store's conditional commit does what it says;
- a rule can be evaluated at any past commit the store still keeps, and gives the same answer
  each time.

## 11. A worked example

Rule `review`, revision 3: a gate with one ask, then an action that carries a sequence of two
elements and an `onDone`. Each of the three writes to the subject and spawns a task.

The subject is `demo.pr.7`. The rule matches at commit 100. The record is R. Each step is
conditional as section 7 says.

| # | By | Commit | R afterwards |
|---|---|---|---|
| 1 | system | **take** at 100: create R and the hold; cursor to 100 | at the gate, `holding`; owed Q |
| 2 | rule | **create** the ask Q | waiting on Q |
| | | *Q is put; two days later it is allowed* | |
| 3 | system | **move** | at `review[0]`, `pending` |
| 4 | rule | **write**: W0, worked out from `pr.7` at 100, and its mark, if no mark and R owes it | unchanged |
| 5 | system | **start**, if the mark | at `review[0]`, owed T0 |
| 6 | rule | **create** T0 | waiting on T0 |
| 7 | rule | **place** T0: its runner, on its record | waiting on T0 |
| | | *that runner is asked; T0 is worked; it ends done* | |
| 8–12 | | the same five for `review[1]`: move, write W1, start, create T1, place T1 | waiting on T1 |
| | | *T1 ends done* | |
| 13 | system | **move** | at `review.onDone`, `pending`, still `holding` |
| 14 | rule | **write**: Wh, worked out from `pr.7` as it stands now and T1's record, and its mark | unchanged |
| 15 | system | **start**, if the mark; give up the hold | owed Th, not `holding` |
| 16 | rule | **create** Th | waiting on Th |
| 17 | rule | **place** Th | waiting on Th |
| | | *the rule may now fire about `demo.pr.7` again; Th may run for days* | |
| 18 | system | **remove** R, and its marks on `pr.7` | gone |

Eighteen commits: eight by the system, ten by the rule. One commit per step, had the store
allowed it, would have been six. (As built it is twenty-two: section 14.)

What else can happen:

| When | What | Outcome |
|---|---|---|
| between 1 and 15 | the rule matches `pr.7` again, at 120 | the take at 120 sets `owed` on the hold, with 120, and creates no record. At 15 the hold is given up, and the firing turned away at 120 is taken |
| crash after commit 100, before 1 | | the cursor is behind 100: the next engine looks at 100 again and takes |
| at 2 | Q is denied | the step goes to `review.onDenied` if there is one; else R is removed and the hold given up |
| during 2 | `pr.7` stops matching | one commit removes R and withdraws Q. Nothing is written |
| during 2 | Q is allowed, and `pr.7` stopped matching a moment before | R is removed; the answer decides nothing |
| during 2 | a suspension is placed, then lifted | Q is withdrawn while it holds, and put again at the lift, with its ballots and what was left of its clock |
| crash between 4 and 5 | R is `pending`; `pr.7` carries the mark | 5. W0 is not made again |
| crash between 5 and 6 | R is owed T0, which does not stand | the next engine creates T0 |
| crash between 6 and 7 | T0 is `created` and names no runner | the next engine places it |
| crash between 7 and asking the runner | T0 is `created` and names its runner | the next engine asks that runner |
| a suspension lands before 9 is sent | | nothing more is done. At the lift, 9 |
| a suspension lands as 9 is on its way | | 9 is conditional on the suspensions as read: it does not land. W1 is not written |
| no runner offers T1 | | at 10 the record moves as if `review[1]` failed, with the reason. W1 stands |
| T1's runner is lost for good | | the system ends T1 failed and orphaned; the next move is as failed |
| the store refuses W1 to the rule | | 9 does not land. R stays at `review[1]`, `pending`, saying why, until the permissions change or `@3` is cancelled |
| `@3` is cancelled as 9 is on its way | | 9 does not land. R moves to `review[1]`'s `onCancelled` if it has one, its writes are made and marked, and R is removed |
| `@3` is cancelled while T1 runs, and T1 ignores it | | after the time limit the system ends T1 cancelled; then as the row above |
| T1 alone is cancelled by its id | | T1 ends cancelled; the next move is to `review[1]`'s `onCancelled` if it has one |
| Wh reads `pr.7.x.y`, and `pr.7` has no such path | | 14 writes the mark and the trouble, and no patch. The walk goes on |
| somebody who may write `pr.7` removes W1's mark before 10 | | W1 is made a second time. Section 4 |
| an old, slow engine tries 4 after 4 has landed | | the mark is there: nothing is written |
| a rule that only writes, with no gate, task or hook | | four commits: take, move, write, remove |

## 12. What goes away

The claim as a separate thing; the run claim and the element claims; the parked launch and
its record; a sequence's progress written on the subject; "who takes the end"; "a firing is
in the air"; what a hold refused, remembered in memory; the retry of a failed release; a hook
paid twice after a crash; the opening sequence after a restart; and a second, recordless path
for spawns with no hook.

Rollout is from scratch: every charter is removed before the deploy and installed again after
it.

**The cost is commits, and it shows in a storm.** A firing costs about five commits a
position that spawns, and two for one that only writes, where one would have done, and each is also a commit the cursor looks at. At a
steady rate that is not a concern. When a rule is installed it looks at everything standing:
one take for every subject it matches, and then every one of those records wants its steps at
once. Two things bound that:

- **The queue of charter requests waits for the engine** before it applies the next request
  that can make a rule stand (`RULE-REVISIONS.md`, section 3). So storms come one at a time.
- **The engine steps a bounded number of records at once.** Which, and how many, is pacing:
  memory only (section 1).

A start is not a storm. Nothing is installed at a start: the heads are in the store, the
engine carries on from its cursor, and it looks at no standing state again. Its work is one
reconcile of each record, most of which wait on something. The exception is a cursor older
than the history kept (section 5), which is paced as above.

**Measured** (`design/measure`, 2026-12-03; a fresh logd on the same machine, one writer,
one commit after another; commits a second):

| commit | nothing else standing | 1,000 records and subjects beside | 5,000 beside |
|---|---|---|---|
| take: create a record if absent | 1,050 | 800 | 520 |
| move: record as read, 20 suspensions as read | 600 | 500 | 220 |
| write: no mark, record owing, suspensions as read | 420 | 340 | 160 |
| a patch with no condition | 720 | 740 | 630 |

So a position that spawns, at five commits, is 30 to 100 firings a second on this machine,
and a rule matching 700 subjects is installed in 7 to 25 seconds. That does not send the
design back. Three things the numbers do not say:

- They fall as more stands beside what is written, and were measured to 5,000 only.
  Entities standing elsewhere in the store cost much less: 20,000 of them took a
  one-condition commit from 810 to 420 a second.
- A comment in `pkg/io/reflector.go` gives 3 to 24 conditional commits a second. That was
  not reproduced here, and what it was measured on is not recorded.
- It is one writer on a laptop. A deployed store over a network was not measured, and nor
  was how many subjects the largest rule in use matches: the rehearsal before the deploy
  (`PLAN.md`, stage 7) is where both are seen.

## 13. Decisions, and what is left

**Decided, with Scott:**

- The name is "firing obligation".
- A launch that did not happen is launched; started means the outside record stands.
- Sequences are in the same record. Their progress is not written on the subject.
- A rule is not held off its subject while its hook's own task runs.
- A hook's spawn runs even when another firing's hook is at work on the same subject.
- One record follows the firing all the way down.
- A commit that cannot be made is tried again; it is not a failure of the action.
- A cancelled revision starts nothing and writes only `onCancelled`'s writes. `onCancelled`
  only writes.
- Asks stand to a firing as tasks do: in one or not, each with its own record.
- One commit has one author; a commit by two principals is not asked of tony.
- Derives are addressed by rule and subject, so making one again rewrites one address.
- A rule that patches its subject must be able to write it, `@sys` included; what a rule
  patches and what it derives are its owner's to write. A rule that cannot has its write
  refused, the record says why, and the answer is to change the permissions. It is not a
  case the design supports.
- Hooks read the subject when they run, as documented. So only the rule is pinned.
- A position's writes are worked out when they are written, not before. An action's patch
  is worked out from the state at the firing; a hook's from the subject as it stands then. A patch that cannot be worked out, because what it reads is
  not there, is skipped with trouble recorded.
- A cancel is not held by a suspension: `onCancelled`'s writes can land under one.
- A task's record starts with the status `created`, and becomes `running` when a runner has
  taken it. Code asks "is it live" in one place (`IsLive`).
- A rule's ask carries nothing to run after its answer: what a rule does about a yes is its
  action, and about a no its `onDenied`.
- Everything here, `TASK-RECORDS.md` and `RULE-REVISIONS.md` deploy together.
- One cursor for the engine. A firing is taken under the rule revision standing at the commit
  it matched, even if that revision has been replaced since.

**To confirm, chosen here:**

1. **The mark is at `@sys.charter.<rule>` on the subject**, written as the rule with its
   patch. Anybody who may write the subject can remove or forge it (section 4). This is not ideal, but the alternatives are worse.
2. **The rule's own principal may read its firing obligation records**, its revision's cancel
   mark and the suspensions, by a grant only the engine can use. It writes none of them.
3. **A suspended firing is taken, and waits where every record starts.** Today it is not
   taken. Every record starts at the gate position, whether or not its rule has gates; one
   whose rule has none asks nothing there. Suspended, it takes no step. At the lift it
   leaves as any record leaves the gate: the subject is looked at again, and the record
   goes on to the action if it still matches and is removed if not.
4. **A cursor older than the history kept starts at the head**, with the gap recorded and
   shown, not only logged (section 5). Having go-tony count its retention in running time
   would make that rarer; it is not needed, and not asked for here.
5. **The subject is looked at again on leaving the gate, whether or not anything was
   asked.**
6. **A take that covers very many subjects is still one commit.** If the store will not take
   a commit that large, the take is made in parts, the cursor moved by the last; a part made
   twice finds its records standing.
7. **An action's patch reads the subject at the commit the firing matched at.** Where the
   store no longer keeps that commit, the patch cannot be worked out, and that is trouble as
   any other (section 6). Keeping what the firing read on its record instead would avoid
   that, at the price of a larger take.
8. **The mark carries the derives worked out with the patch**, so they are the same when
   made again. They are then as open to a subject writer as the mark is.

**To build first: `TASK-RECORDS.md`.** Three things this design assumes of a task's or an
ask's record are not so today: an end is final, the record stands before a runner is asked,
and a launch of something already being worked attaches. That work has a plan of its own,
and is built and tested first; it deploys with the rest.

**Checked, and holds:**

- A grant to a rule's own principal lets it put conditions on its record, its revision's
  cancel mark and the suspensions, and gives the owner nothing (tested).
- The suspensions stand under one place, and a whole-value condition there sees every change
  (tested, as the system and as a rule's principal).
- A read at a past commit that the store cannot answer exactly is an error, and a replay from
  below the kept history is refused with `ErrReplayTooOld`, naming the commit history is kept
  from. Tony issue `sxs8gfghh12ksk3ax1n0` is open (read 2026-12-03): a read at a commit
  shortly after a compaction can be refused as too old though the commit is inside what is
  kept. For point 7 above that is a patch that cannot be worked out, and so trouble, sooner
  than the retention says. It is an error and not a wrong answer.
- Ordinary writes merge, so another writer of the subject leaves the mark alone.

**Read in the code for stage 0, 2026-12-03:**

- **A writer did replace subjects whole: the source reflector.** It compared what a source
  answered with the subject as stored, `@sys` included, so a subject carrying anything under
  `@sys` never equalled the answer, was written again at every pass, and the write removed
  `@sys`. That erased today's sequence progress as it would have erased the mark. Fixed in
  `pkg/io/reflector.go`: what stands under `@sys` is not the source's and is left out of
  the comparison and of the replace (`TestAReflectionLeavesTheReservedPartStanding`). The
  mark stays where point 1 puts it. `entity.ReplaceAt` and `entity.Raw` still remove
  `@sys` for any other caller that hands them a value read whole.
- **An answer on a withdrawn ask of a rule's is refused today by memory, not by the
  record.** `settle` (`internal/viffd/server.go`) writes no claim for a gate question
  nobody in this process waits on. The reconciler has no waiter. So for a rule's ask the
  answer is one conditional write: `followed` and `status: answered` together, if the
  status is `pending` and no `followed` stands. A withdrawn or settled ask refuses it, and
  the reconciler reads the answer from the record.
- **Ballots** that do not settle are written on the ask's record as they are cast, and the
  one that reaches the threshold rides the settling write. Nothing here depends on them.
- **A runner asked to attach to a task it does not have** answers 404 with the `Answered`
  header, which a caller can tell from a runner that cannot be reached.
- **"No mark" as a condition** is `Absent` required at the mark's path inside the subject,
  the path given segment by segment (`ref.At("@sys", "charter", rule, …)`). It holds where
  the mark is absent and where anything above it is (tested).

**Considered and dropped**, for getting the record's move and the subject's writes into one
commit:

- **A commit by two principals.** No storage system offers it; not asked of tony.
- **The system making the subject's writes**, with the rule named as data. The store skips
  its checks for a system writer and records no owner for what is created.
- **The rule making the whole step**, under a grant to write its own records. Every part is
  permitted (tested), but the store checks a write where it is anchored and will not take
  them as one commit.
- **A rider**: a plain update to a system record carried on the rule's write. Small in
  itself, but it wants its own tests in the code that keeps owner records in step, and it
  covers only the patch: derives and the task are separate creating writes either way.
- **The whole record on the subject.** Every writer of the subject could then change it, and
  it would go with the subject.

## 14. As built (2026-12-03)

`internal/trigger/obligation`. It is not wired into viffd: what a rule says, the runners and
the asks are three interfaces (`Rules`, `Tasks`, `Asks`), filled by stand-ins in the tests and
by the real things at the switch (`PLAN.md`, stage 5). Everything else is the real store, the
real queue (`internal/trigger/queue`) and the real task records (`pkg/mirror`).

**One function per step, one commit per function**, named as the model names them:

| Function | Section 7's row | By |
|---|---|---|
| `Take(commit)`, `Pass(commit)` | take; the cursor moved now and then | system |
| `TakeOwed(rule, subject)` | the firing a hold turned away | system |
| `Step(id)` | move, remove, and the gate: its asks named, the verdict, the recheck | system |
| `Write(id)` | write, skip | rule |
| `Derive(id)` | the derives the mark carries | rule |
| `Start(id)` | start, and start as failed where refused | system |
| `Create(id, i)`, `Place(id)` | create, place | rule |
| `Ask(id, i)` | the runner named asked, or the ask put: no record changes | |
| `Hold(id)`, `Repose(id)` | an ask withdrawn for a suspension, and put again | system, rule |
| `EndCancelled(id)`, `FinishCancel(id)` | what a cancelled revision asks | system |
| `Orphan(id)` | end it: failed and orphaned | system |
| `Skip()`, `TakeStanding(rule)` | history that no longer reaches the cursor | system |
| `Reconcile(id)` | the order of section 7: cancelled first, then suspended, then the steps | |
| `Once(limit)`, `Pace()`, `Run` | a round of at most `limit` steps; the queue's question: how far it has looked, how many firings it could step | |

`walk.go` is section 6's table as one function, `Shape.Next`.

**Where the records stand**, under `mirror.trigger`: `firing.<id>`, `hold.<rule>.<subject>`,
`cursor`, `gap`. The id of a firing is its rule, revision, subject and the commit it matched
at. The mark is on the subject at `@sys.charter.<rule>.made.<revision>.<commit>.<position>`.

**How it is known to be right.**

- `TestTheCodeDoesWhatTheModelDoes` reaches every state of `design/firing` against the real
  store, each step taken by the engine's own function for it, or brought about by the test
  where it is the world's, and reads the store back after each: 12,496 states, 6,136 runs,
  117,784 steps against the store, twelve minutes on eight stores at once, run when asked by name (`VIFF_MODEL_EVERY_RUN=1`). Otherwise, one
  run in forty: eleven seconds. Crash and start of the engine are steps of the model, so they
  are taken in every state.
- `TestEachConditionOfEachCommit`: for each row of "what each commit is conditional on", and
  each condition in it, the world makes that condition alone fail between the step's reads and
  its commit, and no commit lands; with nothing in between, the same step lands. 20 commits,
  52 conditions.
- `TestACrashAnywhereEndsWhereAnUninterruptedRunEnds`: the engine is replaced before each
  moment of a whole walk in turn, and the outcome is the uninterrupted one. Every row of
  section 8 is among what the new engines found, and the test fails if one is not.
- One test for each of the model's nine wrong variants, asking the code for the wrong thing;
  the worked example; and each row of "what else can happen" (`promises_test.go`).
- Twelve ways of breaking the code were tried, the nine wrong variants among them, and each
  is noticed by a test (`viff-overnight-logs/s4-mutations.log`).

**Not as the design said.** Each is small; each is Scott's to change.

- **The gate's asks are named by a move of their own**, after the take, not by the take: the
  id of an ask depends on whether an earlier asking has ended, which is read when it is named.
  The model has this step. It is one more system commit a firing with gates.
- **A task's creation is two commits by the rule**, its record and its run's
  (`mirror.Create`, as `mirror.Open`). So the worked example of section 11 is 22 commits, 9 by
  the system and 13 by the rule, where the table says 18. A rule that only writes is 4, as it
  says. A crash between the two leaves the run's record unwritten, as it does for any task
  today; that is not fixed here.
- **Giving up the hold is conditional on the hold as read.** So a hold that names nobody and
  owes nothing is removed, and does not stand for every subject a rule ever fired about. A
  take that lands in between makes the giving-up commit try again.
- **The hold says its rule and subject, and `owed` says the commit and the revision** that
  stood there, so the firing turned away is taken under the revision it matched under. Where
  that revision is cancelled by then, nothing is taken and `owed` is cleared.
- **The read grants are by place, to every rule revision**: the firing obligation records and
  the suspensions are held out to `via:mirror.trigger.request.*`, as the cancel marks are
  (`RULE-REVISIONS.md`, section 13). A rule's owner in person still reads none of them.
- **Removing a record removes its firing's marks**, and leaves `@sys.charter.<rule>.made`
  standing empty on the subject.
- **Which derives are made is the engine's memory**, as the model has it: a new engine makes
  them again before a start.
- **"Now and then"** for the cursor is every 64 commits that matched nothing. An idle engine
  commits nothing (tested).
- **After a gap** the cursor is moved to the head that was read, not to the commit that
  records the gap, so commits landing meanwhile are looked at in the ordinary way; the takes
  that follow name the gap's end as the commit matched at.
- **A gate whose ask was withdrawn for good, and none refused,** removes the record: the
  verdict is not a yes and not a refusal, and section 6 has no row for it.
- **Under a cancelled revision, a task created and never taken is ended by the system at
  once**; one in hand is asked to cancel, and ended by the system when `Tasks.Overdue` says
  the time limit has passed.
- **Hold and resume of a task in hand are asked every round** while they apply. Both are
  repeatable; whether a runner holds a task for a suspension is the runner's to know.
- **"End it" is built for tasks only.** Nothing here decides that an ask can no longer be
  carried.

**Not built here**, and owed at the switch: `Tasks` over the runners and their limits, and
`Asks` over the asks' records, with the conditional answer write of section 13 and
`TASK-RECORDS.md` step 4. `Rules` over a real charter is section 15.

## 15. The real rules, as built (2026-12-03)

`internal/trigger/bind`, type `Rules`: what the reconciler asks of a rule revision, answered
from the revision's content in the request that carried it, and read from the store as the
revision reads, which is as whoever it is sealed for. It is not wired into viffd.

| Function | What it answers | From today's code |
|---|---|---|
| `Shape(rev)` | the rule's shape for the walk | `ShapeOf` |
| `Matched(rev, commit)` | the subjects the rule matches at a commit | `edge.Look.At`, carved out of the old engine's `Rises`, which now calls it too |
| `Standing(rev)` | the same, asked at the head as at the commit that makes a rule stand | the same |
| `Matches(rev, subject)` | whether `when` holds and the subject is selected, as things stand | `edge.Look.Selects`, the old `SelectsNow` |
| `Work(record)` | a position's patch and derives, worked out and not made | `apply.Applier.Resolve`, carved out of the old `applyClaimed`, which now calls it too |

The old engine and the new share one evaluation of a condition and one resolution of a patch
and its derives, so the old engine's tests are tests of both.

**How it is known to be right.**

- **Matching.** A history of 15 commits written out by hand is asked of four rules at every
  commit number, in both orders, the second time by a `Rules` that has kept nothing; 14 answers
  name somebody and the rest nobody. It covers the backlog at the commit that makes a rule
  stand, `on` as an edge and not a level, `when`, a rule's own bookkeeping, what the owner may
  not read, and a commit made after the others were read. Eleven breakages, each noticed.
- **Writes.** Four real rules that only write are walked by the reconciler from the take to
  the end over the real store, and what stands afterwards is compared with what was written
  down beforehand: a constant, a value read at the firing, a nested merge, a field removed, an
  entity derived, a patch that would land on an array (trouble, nothing written), two ordered
  writes, a derive outside the charter's address (trouble). What each kind of position reads
  is asked of `Work` directly. A subject written by somebody else between the working out and
  the write is not overwritten. Fourteen breakages, each noticed.
- **Cost of looking** (a local store, 500 commits): reading the commits from the store, once,
  83 ms; a commit that touches what the rule reads, 2.3 ms; one that does not, 3 µs. The
  commits are read whole from the root, which on a large store is the whole document: not
  measured on a real one.

**A bug of stage 3, found here and fixed.** The queue wrote a request's content as a patch,
so the store carried out the operators in it: a rule's `patch: {tmp: !delete null}` was read
back without the field, and a level with `!not` could not be added at all. A request's
rules, levels and declaration are now written as data (`queue`, with a test).

**Not as the design said, or not as today.** Each is Scott's to change.

- **Matching is today's, not what section 14's interface said.** At a commit that changes
  anything a rule reads, every subject it selects is named, changed by that commit or not.
  A rule that does not latch is taken again for every subject at every such commit, as today.
- **After a gap, a rule with an `on` names nobody** unless its `on` rose at the head: the
  rule looks at the state standing as a new revision does, and an edge that rose where
  history no longer reaches is not seen.
- **A change the owner may not read still wakes the rule** where it is beneath a place the
  owner reads, as today. The subject is not selected.
- **A patch makes the whole of the subject, on the condition that the subject is as it was
  read**, as `entity.Modify` does today. The write of section 4 has that one condition more.
  Refused, it is worked out again at once (`Engine.Stale`).
- **The rule's own action reads the state at the firing for every name.** Today
  `subject.value` reads there, and a bare name (`.[stage]`) reads the subject at the head.
- **A sequence's element reads the state at the firing, as section 6 says. Today an element
  that follows a task reads that task** (`result`, `data`). A charter that does that would
  have the element skipped with trouble. None of the 59 documented rules does.
- **`onDenied` reads the subject as it stands**, as section 6 says of hooks. Today it reads
  the state at the firing.
- **A `patch` beside a `seq` is refused** by the shape: the walk has no position for it.
  `docs/reference/action.md` says it is allowed. It can be written as the first element.
- **Trouble outlasts the firing.** Stage 4 kept it on the mark, which goes with the record.
  A skip now also says it at `@sys.charter.<rule>.trouble` on the subject, until a write of
  the rule's about that subject is made (`TroubleOn`).
- **What is derived is merged at its address.** Today it is applied as a patch, so an
  operator in a derive's content would be carried out; here it is not.
- **A patch that leaves the subject null removes it.**
- **A hook whose task's record is gone is skipped with trouble.**

**The throttle on rules that keep firing each other through the store** (`causal`,
`docs/cycle-throttle.md`) is built, in memory as section 1 says (`obligation.Chains`,
`bind.Chains`; described with the marks, below). `onDenied` reads the refusal through a function
the asks fill in (`Rules.Denied`).

## 16. The real tasks, as built (2026-12-03)

`obligation.Tasks`, filled by viffd beside the old engine, which still runs. As with the
rules, the code is carved out of what runs today, so both engines run the same lines.

| Asked | Answered by | Out of |
|---|---|---|
| what a position starts, bound | `bind.Rules.Spawn` | `apply.Applier.SpawnBinding` and `Spec`, cut out of the old `applyClaimed` and `Launch` |
| the task's record as opened, or why it cannot start | `firingTasks.Spec` | `Server.prepare`, cut out of the old spawner (`spawnerFor`), which calls it |
| the runner it goes to | `firingTasks.Runner` | the same, for its routing |
| work it | `firingTasks.Work` | launch: `prepare`, then the last lines of `Server.launch`. Attach: `Server.follow`, cut out of the restart's `resumeTasks` |
| hold, resume, cancel | `firingTasks.Hold`, `Resume`, `Cancel` | the task's handle: the one this process follows, or one attached on the runner the record names |
| lost | `firingTasks.Lost` | the restart's rule: being worked, on no runner that outlives viff, and not followed here |
| overdue | `firingTasks.Overdue` | new: the time since the first ask to cancel, kept in memory |

**How it is known to be right** (`internal/viffd/firingtasks_test.go`, over a server's own
store, routing and runner, which runs the scripts):

- Three real rules with spawns and hooks are walked to their ends by the reconciler: a task
  that ends done, one that fails, and one no runner takes. Each subject ends where its hook
  put it and the hook read the task's end. Run with one engine, and with a new engine and new
  tasks before every single step.
- A revision cancelled while its task runs: the runner is asked, the record ends cancelled,
  `onCancelled` is run.
- A suspension over a running task: the runner is asked to hold, then to go on.
- viff stopped with a task on its runner: the next server follows nothing, attaches, launches
  nothing, and the end reaches the record and the hook.
- A task whose runner is gone by the time it would be asked ends failed with the reason.
- Which tasks are lost, and when a cancel is overdue, asked directly.
- Thirteen breakages, each noticed.
- The old spawner now calls `prepare`, and the restart calls `follow`: viffd's own tests pass
  unchanged.

**Found here and fixed.**

- A step that made no derives counted as a step (`Derive`). An engine replaced before every
  step never got past it. It is now no step where the mark has nothing to derive.
- A hook after a start that was refused had no task to read: no record is made for a task
  that is not started (section 7). The hook now reads the end the firing's record carries:
  `status: failed`, and `err` the reason, under the id the task would have had.

**Not as today.** Each is Scott's to change.

- **A task that is refused before it starts has no record.** Today the spawner writes a
  failed record for it. `onFailed` reads the same `status` and `err`; `viff ps` no longer
  shows it. The reason is on the firing's record while it stands, and nowhere after.
- **A rule's task is named by its revision and the commit it matched**
  (`<charter>.<rule><position>@<subject>@<revision>.<commit>`), not by today's id.
- **The task's record is the rule revision's**, written as the principal that names the
  revision. Today a task that acts for somebody (`as: subject`) has a record that is theirs.
  The task still acts as the pair.
- **Who holds a task is not on its record** (`heldBy`). The suspensions say it.
- **A credential (`credential: {audience}`) is minted when the runner is asked**, not when
  the record is opened, so a task refused at its opening has had none minted. A spawn that
  cannot be given one is found out only then, and ends failed.
- **An engine replaced before every step never passes a position that has derives**: derives
  are made again by a new engine before it starts (section 8), and that is a step. No real
  restart does this.

**Not tested**: a task that acts for somebody (`as: subject`) through `firingTasks`. The
spec's `ActsFor` is tested in `bind`; that the pair is formed from it here is three lines
the old spawner has too, and nothing checks them on this path.

## 17. The real asks, as built (2026-12-03)

`obligation.Asks`, filled by viffd beside the old engine. An ask of a firing is the record
every ask is, on the docket, with one field more: `firing`, the firing obligation record that
poses it. Nothing waits on it in memory.

| Asked | Answered by | Out of |
|---|---|---|
| the question of a gate | `bind.Rules.Question` | `asking.Asker.Question`, cut out of the old `Ask`, which calls it |
| its id | `firingAsks.Name` | today's ids (`ids.GateID`, `ids.AskingName`) |
| how it stands | `firingAsks.State` | the record: a claim (`followed`) is the verdict; `orphaned` is withdrawn, to be put again where it says `suspended` |
| create it | `firingAsks.Create` | `mirror.PostQuestion`, as the registry's post does today |
| put it | `firingAsks.Put` | the clock armed (`Server.armQuestion`) |
| withdraw it | `firingAsks.Withdraw` | the write `mirror.DropQuestion` and `HoldQuestion` make, as a value for the reconciler's own commit |
| put it again | `firingAsks.Repose` | `mirror.ResumeDeadline`, then posted again |
| the answer | `Server.settle` → `settleFiringAsk` → `mirror.SettleFiringAsk` | new: the one conditional write of section 13 |
| what the gates passed, and what refused | `firingAsks.Passed`, `Denied` → `bind.Rules.PassedOf`, `DeniedOf` | `asking.PassedBy`, `firing.DeniedRecord` |

**The answer.** `POST /asks/{id}/answer` reaches `Server.settle` as today. Where nobody waits
on the ask in memory and its record names a firing, the answer is one write: the claim and
`status: answered` together, on the condition that the ask is pending and has no claim. A
withdrawn ask refuses it, and a second answer is told whose stands. The deadline's timer
settles through the same write.

**How it is known to be right** (`internal/viffd/firingasks_test.go`, over a server's own
store and its answer route):

- A gate asked, answered yes and answered no, with one engine and with a new engine at every
  round: the ask's record, that nothing waits in memory, the claim, a second answer refused,
  and the subject as the action or `onDenied` left it, `denied.gate`, `denied.by` and
  `denied.option` read.
- Two gates: one refusal does not end the firing while the other ask is open, and `onDenied`
  is told of the first gate in the rule's order.
- A subject that leaves while its ask stands: the ask withdrawn in the commit that removes
  the firing, and an answer afterwards refused.
- A suspension: the ask withdrawn as the suspension's, an answer meanwhile refused, the ask
  put again under the same id with the time it had left, and its answer then read.
- A deadline settling an ask by its default.
- A gate that reads whom it asks from the subject, which names nobody: nothing runs.
- What a firing passed and what refused it, read from its own asks and not another firing's;
  the next ask's number; an ask naming its firing from its creation.
- Settling asked directly: not a firing's ask, the first answer, the same again, another, and
  an answer on a withdrawn ask.
- A start leaves a firing's ask pending, and its answer is then read.
- Twenty-one breakages, each noticed.
- The old asker now calls `Question`: the old engine's tests pass unchanged.

**Not as the design said, or not as today.** Each is Scott's to change.

- **The ask's record is the docket's**, written as the system, as every question is today.
  Section 7 has the rule create it.
- **Creating an ask is several writes**, as posing one is today (who may answer it, the
  record, then `firing`). An engine stopped between them leaves an ask that is on the docket
  and names no firing; an answer then is refused as today's is when nobody waits. The next
  engine's first look writes `firing` (`Put`).
- **A gate that does not block is not an ask.** The walk's shape leaves it out, and it is on
  the firing's account as passed without asking, as today.
- **An ask withdrawn for good is over**, and the next firing asks under the next number.
  Today a firing that comes back to an ask orphaned at a restart takes it up under the same
  id. Here the record names the ask, and the start leaves a firing's ask standing
  (`reconcileQuestions`; it orphaned every rule's ask, which the walk would have read as
  withdrawn for good).
- **A date a gate reads from its subject (`deadline.atFrom`) is read when the ask is
  created and when its clock is armed.** Today it is also followed while the ask stands: an
  edit of the date moves the clock. Not built.
- **A `pose` that does not expand** leaves the ask without its words, as today, and says so
  nowhere. Today it is a trouble on the rule.
- **`need` above one, and options of a gate's own**, go through the ballot code that runs
  before `settle`, which is not changed. Not tested on this path.
- **The clock after a restart** is armed by the start as today (`armDeadlines`), and by the
  first look of an engine at each open ask. Not tested across a restart here.

## 18. In viffd, as built (2026-12-03)

A server made `WithReconciler` runs one queue processor and one reconciler over its root
store, beside the old engine (`internal/viffd/firing.go`). Without the option nothing runs
differently. `PLAN.md`, stage 5, items 5 and 6, has what was built and tested, piece by piece.

- **The loop.** The queue is stepped every 20ms. The reconciler walks a round when the store
  has a commit it has not looked at, again at once after a round that did something, and
  every second besides.
- **The start** leaves to the reconciler the tasks that firing obligation records name, and
  the asks that name a firing.
- **The charter commands** add a request and wait for its answer
  (`internal/viffd/firingcharter.go`). **The views** read the records
  (`internal/viffd/firingviews.go`).
- **The queue's check** is today's vetting (`internal/trigger/vet`), and who may change what
  stands (`bind.Checks`).

**Found here, and fixed: two rules that kept matching one subject never settled.** Section 4
had a firing's write leave its mark on the subject, and said only that a rule is not woken by
its own bookkeeping there. It was woken by another rule's mark. So two rules whose conditions
still held after they acted fired about the subject in turn for ever, where today's engine
settles, because a patch that changes nothing writes nothing. The model in `design/firing`
has one rule and one subject, and did not show it. While they went round, the reconciler was
never caught up and the queue, which waits for it, applied nothing.

Decided by Scott, 2026-12-03: the marks that firings leave wake no rule. A commit whose only
change to what a rule reads is under `@sys.charter.<any rule>.made` on a subject names
nobody. Everything else wakes as before: another rule's trouble there, and a lift, which
writes the suspension's record and no mark.

Rules that each really change what the other reads go round for ever, as today, and are
held to the cycle throttle's pace as today (`docs/cycle-throttle.md`), built 2026-12-03:

- Every write a rule makes for a firing, its patch and each derive, is recorded in memory
  with its depth: one more than the commit the firing matched at, where that commit changed
  the firing's subject, the rule has no gate that waits, and no task of the firing's has
  ended; else 1 (`bind.Chains`, over the same `causal.Tracker`).
- A firing just taken, whose subject still matches, is asked of the throttle once, before
  its first step. Where the commit it matched at is deeper than the number of rule revisions
  standing, it trips: it waits `tripDuration` (a second unless config says) at the gate and
  then runs as any firing does; with `tripDuration: 0` it is removed as one whose subject no
  longer matches is, and nothing is written. The trip is reported once for a chain, naming
  the rules (`obligation.Engine.throttled`, `Step`).
- While it waits it is a record at the gate like any other: its subject stopping matching
  removes it, a suspension holds it, a cancel ends it. A match turned away by its hold is
  owed and taken after it, as always.
- All of it is memory. An engine that has just started knows no chain, so a firing then
  runs without waiting, which is what today's does after a restart.
- The bound is the number of rule revisions standing in the whole store, where today's is
  one engine's, a package's: one reconciler walks every charter's rules.

They no longer hold the queue: an apply waits by how many
firings the engine could step, 10ms each and 30s at most, and not for the engine to have
nothing to do (`RULE-REVISIONS.md`, section 3; decided by Scott, 2026-12-03). So an install
is applied while they go round, and so is the uninstall that stops them
(`TestRulesThatGoRoundForEverDoNotHoldTheQueue`).

Still open: after a gap in history the rules look one at a time, each in a round in which
the engine did nothing else (section 5). While rules go round there is no such round, and
the gap's rules do not look until the round is stopped.

**Not as the design said, or not as today.** Each is Scott's to change.

- **The old engine still runs**, and still holds the base charter and the system charters,
  which the server installs itself.
- **Only the root store.** A scope has a store and an engine of its own today; neither
  design says what a scope is to the queue. A scope's charter is refused.
- **Refused by name, changing nothing**: a charter a task installs, a schedule in a charter
  file, a charter's `ttl`, `sends`, and an operator's hold on one task of a firing's. None
  has a place in the queue's design or the record's; the last has a line in section 1 and
  nothing after it.
- **Who may change what stands** was not in either design. As built: a rule revision by its
  owner, as a rule today; a level or a declaration by the owner of the charter's address.
- **A hold on a suspension is on the rules standing when it was submitted** that its holder
  might then suspend, written on the hold; the reconciler reads that list. Today the
  permission is asked each time a rule is about to act, and a rule installed later is held
  too. Decided by Scott, 2026-12-03. The subject side is still a pattern.
- **An uninstall answers when the request is applied**, and its rules' tasks are cancelled
  after. Today it waits for them to end. Accepted by Scott, 2026-12-03.
- **Not shown**: troubles in the listing, the flow tree, `held` on a rule.
