# Rule and charter revisions

Status: the queue and the heads are built, in `internal/trigger/queue` (section 13); nothing
uses them yet. Written 2026-12-02. Section 12 has the decisions and what is left.

This is written from first principles, not from the code as it stands. It is the companion of
`OBLIGATION-RECORD.md` (the firing obligation as one durable record) and uses its terms.

## Why

A charter changes while its rules have work in progress. Somebody edits a rule whose task is
still running, removes a rule whose hook has not yet been paid, or uninstalls a whole package
with tasks live. Today each of those is handled where it is met:

- a task's hook is looked up in the charter as it stands when the task ends, so it may run a
  hook its firing never saw, or none;
- a sequence that changed shape while it ran is detected and dropped;
- an uninstall locks the package, cancels its tasks, waits until nothing is busy, removes the
  records, and reopens if that fails; the lock lives in memory, so a restart part way comes
  back installed and unlocked;
- an install of several rules is undone by hand, rule by rule, if a later one is refused;
- checks that span charters (one package's reads against another's declaration, a rule
  against its levels) are made against whatever stands at that instant, with locks to keep
  two requests from checking against each other's half-made changes.

Every one of these is an interleaving: of "the charter changed" with "a firing was part way
through", or of one charter request with another. We could not model them together with
claims, crashes and suspensions; it was the largest single source of cases. And an operator
who sends a cancel while an edit lands cannot know which version it will hit.

Making an edit wait for the work in progress, or cancel it, would remove the first kind. But
tasks can run for days, and an edit should not be held up by them or kill them.

So the aim is to make both kinds harmless:

- **a rule that has been installed never changes**; an edit makes a new revision beside it,
- **work in progress finishes under the revision it started under**, and new work starts
  under the new one,
- **charter requests are taken one at a time, in the order they arrived**, each checked
  against the charter as the ones before it left it.

Then a firing never sees its rule change, no two requests ever overlap, and every request has
a number that says where it came in the order. Behaviour is meant to stay as it is except
where section 10 says otherwise. This is not about performance or new features.

## 1. Terms

A **charter** is the rules and levels installed at one address. Addresses form a tree:
`viff-dev.drift` is under `viff-dev`.

A **request** is one thing somebody asks of the charters: apply these files at this address,
remove this rule, uninstall everything under this address.

The **queue** is every request, in the order it arrived. There is one queue for the whole
tree. A request's place in it is its **revision**, a number that goes up by one per request
and is never used twice.

A **rule revision** is one installed content of a rule, written `review@12`: the content the
request with revision 12 carried for `review`. It is immutable, content and owner.

The **head** of a charter is one small record at its address: for each rule name, the rule
revision it names, and the levels as they stand. A rule revision is **standing** while a head
names it and it is not cancelled. One that was applied and is no longer standing is
**retired**.

A rule revision is **done** when it is retired and no firing obligation record carries it.

## 2. The idea

1. **A request is recorded before it is judged.** `viff c -a` and `viff c -d` add to the
   queue and get back a revision. That is all the caller's commit does.
2. **One processor takes requests in order.** For each: check it against the charters as they
   stand now, then either apply it or reject it, in one commit. Then the next.
3. **Content is written once, by whoever asked**, and never changes after (section 3).
   Applying a request makes heads point at it.
4. **Heads change only by the processor.**
5. **A firing obligation carries its rule revision** and reads that revision's action tree at
   every step, from the firing to the end of its last hook.
6. **A firing is taken under the revision standing at the commit it matched.** The engine
   looks at commits in order, and an apply is one of them.

## 3. The queue

**Adding a request** is one commit by the caller: create the record at revision `n`, if `n-1`
stands and `n` does not. Of two callers that try for the same `n`, one lands and the other
tries `n+1`. The record holds what was asked: the kind of request, the address it applies at,
and for an apply, the files. The caller is answered with `n`.

**A request's record is sealed.** Callers may create in the queue and nothing else: nobody
but the system may change or remove a request once it is there. That is what makes a rule
revision's content, and its owner, immutable. In viff whoever creates a record owns it, so
the queue is a place where creating gives no ownership. That is to build.

**A request whose check cannot be finished is rejected**, with that as the reason. A check
that fails the same way every time must not hold the queue.

**Processing** is the system's, one request at a time. A counter, `processed`, says how far it
has got. For request `n = processed + 1`:

1. Check it against the heads as they stand, and the cancel marks of the revisions they name:
   everything a charter change is checked for today, including checks that span charters, and
   whether the caller may do it.
2. One commit, conditional on `processed` still being `n-1` and on every cancel mark it read
   being as it read it:
   - **applied**: every head the request changes is written, and `processed` becomes `n`; or
   - **rejected**: no head changes, the reason is recorded, and `processed` becomes `n`.

**The processor decides only what the store decides.** A check is a function of the request,
the heads and the marks. Anything that depends on the world outside, such as whether a runner
offers what a rule needs, is not a check on the request: the rule is applied, and stands
unable to start work, with the cause shown, as a firing does (`OBLIGATION-RECORD.md`, section
7). So the queue never waits on the world: only on the store, and before an apply on the
engine's own work (below).

A rejected request is over. Its revision is spent, its rules never stand, and the queue moves
on.

**What a caller sees.** Each charter's record carries:

| Field | Meaning |
|---|---|
| `revision` | the last request applied at this address |
| `lastError` | why the last rejected request at this address was rejected |
| `lastErrorRevision` | that request's revision |

and `viff c` also reports what is **pending** for the charter: the requests not yet processed
that name its address or one above it, each with its revision, what it asks, and who asked.
Those are the requests that may change this charter when the queue reaches them.

A caller holding `n` waits until `processed` reaches `n`, then reads which it was. `viff c -a`
does that wait by default, so it still answers "installed" or the error; a caller that does
not wait has its revision to ask about later.

**The queue waits for the engine before an apply.** A request that makes a rule stand sets
off a storm: the rule looks at everything standing, and every subject it matches becomes a
firing with commits of its own (`OBLIGATION-RECORD.md`, section 12). So an apply at the front
of the queue waits, by how much the engine has to do (decided by Scott, 2026-12-03; before
that the wait was for the engine to have nothing to do, which rules that set each other off
for ever never let happen, and the queue then applied nothing):

- **Steppable firings** are the firing obligation records the engine could step: those that
  took a step in its last round, those the round did not reach, and the rules yet to look
  after a gap in history. **A record waiting on something named does not count**: a task
  running, an answer, a lift, a write the store refuses.
- **The wait is 10ms for each steppable firing, 30s at most**, counted from when the
  processor first saw the request at the front of the queue. It is asked again each time, so
  it shortens as the engine works through them. It is finite whatever the engine does: two
  rules going round are one or two steppable firings, and hold an apply for about as many
  hundredths of a second.
- **First the engine must have looked at the last apply's commit**, so that what that one
  set off is counted. This has no limit, and needs none: the engine looks at every commit in
  the end. It does not mean "at the head": while others write, the cursor is always a little
  behind. A processor that has just started waits for the head as it found it.
- **Only applies wait.** A remove or an uninstall at the front of the queue is processed at
  once: it starts no work. One behind a waiting apply waits with it, since requests are in
  order. Stopping work never waits: a cancel is not in the queue.
- **It is pacing, and decides nothing.** It is read, not a condition of the apply's commit,
  and it is not kept. Got wrong, a storm starts early.
- **It is shown.** A pending request says it is waiting for the engine, for how many
  firings, and for how long at most.

As built: `queue.Queue.wait`, on `queue.Pace` (how far the engine has looked, how many
firings it could step), which the engine says as of the end of its last round
(`obligation.Engine.Pace`).

**Why there is no lock and no "try again later".** Nothing is checked while another request is
half made, because requests are processed whole and in order. A request that arrives while
another is being processed is simply behind it.

## 4. The life of a rule revision

```
queued ──applied──▶ standing ──a later request leaves it out, or it is cancelled──▶ retired ─ ─ ▶ done
   └────rejected──▶ (never stands)
```

- **One way.** A revision is never used twice, so a retired rule revision never stands again.
- **Retired is not a step of its own.** It means no head names it, or it is cancelled.
- **Done is not a step.** It can be observed, and it stays true once no new record can
  appear under the revision: the engine's cursor has passed the commit that retired it, or it
  is cancelled, since a take under a cancelled revision does not land. Nothing waits for it.
- **Cancelled** is a mark on a rule revision, written directly and at once. It is permanent,
  and a cancelled revision is retired from that commit on, whatever its head says.

## 5. Requests

| Request | Applied as |
|---|---|
| **apply** files at an address | for each charter in the files: its head names the request's own revision for every rule that is new or changed, and keeps the revision it had for every rule that is not |
| **apply with prune** | as apply, and rules and charters under the address that the files do not mention leave their heads |
| **remove** a rule or a level | its head without it |
| **uninstall** an address | every head at or under it, empty |
| **uninstall and cancel** | as uninstall, and every rule revision that stood there marked cancelled |

- **A request is all or nothing.** A directory of charters is one request and one commit.
- **A request that changes nothing** is applied and changes nothing: no rule gets a new
  revision because a file was applied twice. Unchanged means the same content and the same
  owner: a rule applied again by somebody else gets a new revision and fires as them. A
  cancelled revision does not count as there: a file applied over one gives the rule a new
  revision.

**Not requests, and not in the queue**: cancelling a rule revision, cancelling a task by its
id, and placing or lifting a suspension. Each is a mark the engine reads, written directly.

- **Cancel `name@r`** marks that revision cancelled. It does not touch a head, so it has no
  need of the queue, and it takes effect at once however long the queue is. The order it
  lands in against any request does not matter: `name@r` ends up cancelled either way, and no
  request can bring it back. Only an applied revision can be cancelled: the mark is
  conditional on request `r`'s answer standing and saying applied. A request still queued is not cancelled;
  it is followed by another.
- **There is no "cancel a rule by name".** The caller names a revision, or the tool resolves
  the name and says which it is cancelling.
- **A suspension** names a charter, a rule name or a subject, and covers every revision of
  what it names, including ones applied later.

## 6. The tree

There is one queue, so the tree needs nothing of its own.

- **A head at each address that has a charter.** No head knows about another.
- **A request names the address it applies at**, and may change every head at or under it. It
  is processed against all of them as they stand, so "everything under this address" is
  exact: a charter that an earlier request put there is seen, and one that a later request
  puts there is not this request's business.
- **A check that spans charters** reads the other charter's head as it stands when the request
  is processed. No request ahead of it is half made, and none behind it has started.
- **A suspension on an address covers what is under it**, as today.

## 7. What the engine does

**For the queue:** process it, as section 3 says. This is a reconciler like the others: after
a restart it reads `processed` and carries on from the next request.

**For the heads:** the rules armed are the standing ones. When a head changes, the engine arms
what is new and stops arming what has left. A newly standing revision is armed as any newly
installed rule is.

**For a firing**, the engine looks at commits in order (`OBLIGATION-RECORD.md`, section 5),
and at each commit at the rules standing at that commit. An apply is one of those commits: the
old revision is looked at up to the commit before it, and the new one from it. The take is
conditional on the revision not being cancelled.

**A rule revision acts as a principal of its own**, naming the rule and the revision, which
the permissions resolve to that revision's owner. A principal naming only the rule would
change owner under the firings in progress when somebody else applies the rule again. The
grants a rule holds on its firing obligation records are that principal's.

**What a firing is pinned to, and what it is not:**

| | A firing in progress reads |
|---|---|
| the rule: its gate, action tree, hooks, owner | its own revision's, for its whole life |
| what the owner may read and write | as it stands now: a permission taken away bites at once, and the write waits |
| suspensions and cancels | as they stand now |
| the subject, levels and the charter's declarations | as they stand now |

**For a firing obligation record**, the engine reads the content of the record's own rule
revision, standing or retired, for as long as any record carries it, across restarts.

**For a cancelled revision**, as the firing obligation design says: nothing is launched,
running tasks are asked to cancel, and the only writes still made are `onCancelled`'s.

**The hold is per rule name, not per revision.** While `review@9` still holds a subject,
`review@12` does not fire about it. The new revision takes over a subject when the old one's
hold clears, which is when its hook has written.

## 8. What "uninstalled" means now

After an uninstall is applied the heads are empty and nothing new fires. Records taken before
it carry on under their retired revisions until each is over. So:

- **Uninstall does not cancel, wait, lock or reopen.**
- **A charter is draining** while retired revisions of it are not done, and that is shown.
- **To stop the work as well**, ask for uninstall and cancel.
- **An engine exists for an address while it has a standing rule or a record.**

## 9. What it promises

1. **In order, once each.** Requests are processed in revision order, and each is applied or
   rejected exactly once.
2. **Checked against what stands.** A request is checked against the heads exactly as the
   requests before it left them, and applied to those same heads.
3. **All or nothing.** A request changes every head it means to, or none.
4. **Content never changes.** What `name@r` says is what request `r` carried.
5. **Retired is for ever.** A rule revision that has left its head never returns.
6. **Taken only while standing.** No firing obligation record is created under a rule revision
   that was not standing at the commit it matched, or that is cancelled. The engine's cursor
   passes each commit once, so done, once the cursor has passed the commit that retired the
   revision, stays true.
7. **A firing never sees its rule change.** Every step of a record reads the record's own
   revision for the rule. Permissions and marks are read as they stand (section 7).
8. **Cancelled is for ever, and implies retired**, from the commit that marks it.
9. **Every request is answered.** For each revision, exactly one of "applied" or "rejected,
   and why" can be read, for as long as history is kept.

**The model** is small, and separate from the firing obligation's:

| Fact | Values |
|---|---|
| `Queued` | how many requests stand unprocessed: 0, 1 or 2 |
| `Head` | which of two revisions of one rule is standing, or none |
| `Cancelled1`, `Cancelled2` | each revision's mark |
| `Records1`, `Records2` | a firing obligation record carries that revision |
| `Matched` | the revision that stood at a commit the cursor is still behind, or none |
| `Up` | the processor is running |

**The model is written and searched**: `design/revisions`, 588 states. It holds: requests in
order and answered once; the head names an applied rule; retired is for ever; a firing is
taken only under the revision that stood at the commit it matched, and not under a cancelled
one; done, once the cursor has passed, stays done; and neither the queue nor the cursor waits
on anything but the engine.

The search is known to look. Four ways of writing it wrong each break what they should: a
take under a revision whatever stood at the commit matched; a take that ignores a cancel;
calling a revision done while the cursor is behind a commit it matched at; and an answer not
conditional on how far the processor had got.

The join to the firing obligation model is two things that model reads: the revision a
firing is taken under, and whether that revision is cancelled.

Assumed: the store's conditional commit does what it says. Nothing here depends on timing.

## 10. What goes away, and what changes

Gone:

- the uninstall lock, closing, waiting until not busy, and reopening;
- cancelling tasks as part of an uninstall;
- the lock every charter operation shares, and "try again later";
- undoing a half-applied install by putting back what stood;
- replacing and restoring a rule or a level in place;
- a hook looked up in the charter as it stands when its task ends;
- "the sequence changed while it was running";
- a rule removed while its task runs, as a case.

Changes in behaviour:

1. **A request is accepted before it is checked.** The answer to "was it installed" comes when
   the queue reaches it. The tool waits for that by default.
2. **A rejected request leaves a record**: its revision, and why. Today a refused install
   leaves nothing.
3. **Work in progress finishes under the old revision.** An edit made to fix a hook does not
   reach tasks already running. To cut them short, cancel the old revision.
4. **Uninstall does not stop work.** It stops new work. Stopping is the cancel.
5. **The hold is per rule name across revisions** (section 7). Per revision would let the old
   and the new run about one subject at once.
6. **A rule that names a level not in the charter is rejected**, not held until the level
   arrives. Requests are whole and ordered, so there is no order of arrival to be tolerant of.
7. **A suspension never names one revision.**

Rollout is from scratch, with the firing obligation change: every charter is removed before
the deploy and installed again after it. The queue starts empty.

## 11. A worked example

Charter `sdlc`. `review@4` is standing; `processed` is 6. The subject is `demo.pr.7`.

| # | What happens | Queue | `sdlc` head | Records |
|---|---|---|---|---|
| 1 | `review@4` fires about `pr.7`. Take lands: `review@4` stood at the commit matched | processed 6 | `review@4`, revision 4 | A under `@4`, holding `pr.7` |
| 2 | Ana runs `viff c -a` with an edited `review`. Her request is recorded | 7 queued | unchanged | A |
| 3 | Ben runs `viff c -a` with a rule that reads a package that is not installed | 7, 8 queued | unchanged | A |
| 4 | The processor checks 7 against the heads; it passes. One commit | processed 7; 8 queued | `review@7`, revision 7 | A under `@4`, holding |
| 5 | The processor checks 8 against the heads as 7 left them; it fails. One commit | processed 8 | `review@7`, revision 7, lastError "reads a package that is not installed", lastErrorRevision 8 | A |
| 6 | `pr.7` changes. `review@7` would fire, but A's hold stands | | | A |
| 7 | A's task ends. A moves to `review@4`'s `onDone`, as `@4` wrote it, makes its writes, launches the hook's task. The hold clears | | | A under `@4`, in its hook |
| 8 | `pr.7` changes. `review@7` fires; its take lands | | | A; B under `@7`, holding |
| 9 | The operator cancels `review@4`: one mark, at once, not in the queue | processed 8 | unchanged | A's hook task is asked to cancel |
| 10 | A's task ends cancelled. A is removed. `review@4` is done | | | B |

Ana's tool, waiting on 7, answers "installed, revision 7". Ben's, waiting on 8, answers the
error. Neither saw the other.

What else can happen:

| When | What | Outcome |
|---|---|---|
| between 2 and 4 | a firing of `review@4` about `pr.9` is evaluated | if the commit it matched at comes before step 4's, it is taken under `@4` and finishes under it, even if the take lands after step 4. If it comes after, `review@7` is what looks at `pr.9` |
| before 4 | the operator cancels `review@4` while it still stands | `@4` stops firing at once, and A is ended as cancelled. The head still names `@4` until step 4, which changes nothing: a cancelled revision is not standing. Ana's request applies `review@7` as before |
| between 2 and 4 | somebody runs `viff c` on `sdlc` | revision 4, and pending: 7 (apply, Ana), 8 (apply, Ben) |
| any time | a suspend of rule `review` | a mark, not a request. A is held, and whichever revision stands is held |
| between 2 and 4 | the engine crashes | request 7 is in the store. The next engine reads `processed` (6) and processes 7, then 8 |
| during 4 | the engine crashes before the commit | nothing was written; 7 is processed again |
| during 4 | the engine crashes after the commit | `processed` is 7; the next engine starts at 8, reads the heads, and arms `review@7` |

## 12. Decisions and what is left

**Decided, with Scott:**

- Cancelling a rule revision is a mark, written directly; it is not a request in the queue.
- A request's record is sealed: nobody but the system may change or remove it.
- The queue waits for the engine before an apply, so storms come one at a time.
- `viff c` reports the requests pending for a charter.
- A firing is taken under the revision standing at the commit it matched (one cursor for the
  engine).
- Revisions, each standing then retired, one way, with history kept.
- Checks span charters, so charter requests cannot be independent per address.
- A queue: a request is recorded with its intent and answered with its revision; checks happen
  in order against current state; a request that fails its checks leaves the queue and is not
  installed; a charter shows `revision`, `lastError` and `lastErrorRevision`.

**Chosen here, to confirm:**

1. **One queue for the whole tree.** A queue per address would bring back the question of
   which queues a spanning check must wait on.
2. **A request's rules stay in the request's record**, written by the caller, and heads point
   at them. This is what lets the processor be the system while a rule still fires as whoever
   installed it.
3. **Suspensions and task cancels are not requests either.** They are marks, written
   directly, and take effect at once.
4. **The tool waits for its revision by default.**
5. **Every apply waits for the engine, a new revision of an existing rule included.** A new
   revision looks at everything standing, as a new rule does, so it sets off the same storm.
   If a new revision of a rule that already stands were not to look at what stands, only a
   new rule name would need to wait; that would be a change to what an edited rule fires
   about, and is not made here.

**Left:**

1. **History.** Processed requests and done revisions are kept. Whether and when they are
   pruned is not decided. Two things depend on it: the newest request must stay, since adding
   the next is conditional on it, and a revision's request must stay until it is done.
2. **Levels and declarations have no revisions of their own**, so a firing in progress reads
   them as they stand. That follows the firing obligation design: only the rule is pinned,
   and everything else is read when a step runs, as hooks already read the subject.
3. **Who may add to the queue.** Adding is cheap and unchecked by design; whether the caller
   may do what they ask is checked when the request is processed. Whether anybody at all may
   add is a permissions question outside this design.

## 13. As built (2026-12-03)

`internal/trigger/queue`, with no engine. Three commits, one function each:

| Function | The commit | Conditional on |
|---|---|---|
| `Add` | request `n`'s record, sealed for whoever asked | `n-1` stands; `n` does not, nor a record for it |
| `Queue.Step` | every head the request changes, the marks of an uninstall and cancel, the request's answer, `processed` = `n` | `processed` is `n-1`; every cancel mark read is as read |
| `Cancel` | the revision's mark | no mark stands; the request's answer says applied |

**Where the records stand**, all under `mirror.trigger`:

| Place | Holds |
|---|---|
| `queue` | `processed` |
| `request.<n>` | what was asked, sealed; then `answer`, written by the processor |
| `head.<address>` | `rules` (name to revision), `levels`, `declare`, `revision`, `lastError`, `lastErrorRevision`. The address is one name; the root's charter is `"."` |
| `cancel.<n>.<address>.<rule>` | a rule revision's cancel mark |

A rule revision's content is at `request.<n>.charters.<address>.rules.<rule>`, and the
revision acts as `via:` that place, which the permissions resolve to whoever the request is
sealed for (`pkg/entity/sealed.go`).

**What the engine reads:** `Standing` (from the store, or from a snapshot at a commit),
`Content`, `Done`, and the condition `Rev.NotCancelled`. **What it gives:** `Queue.Pace`.

**How it is known to be right.**

- `TestTheCodeDoesWhatTheModelDoes` takes every step the model can take from every state it
  can reach, against the real store, and reads the store back after each: 588 states, 1,983
  steps, 1,396 runs, 12,979 steps against the store, about four minutes. With `-short`,
  every state and not every step: 294 runs, under a minute. In every state it also asks the
  code for what the model does not allow there. The cursor and the firing obligation
  records are a stand-in that uses this package's reads.
- One test per promise of section 9, per row of section 5, and per wrong variant; the worked
  example of section 11 as written; and the crash rows. Fourteen ways of breaking the code
  were tried, and each is noticed by a test, except one that the shape of the commit makes
  impossible (a rejection carrying head changes).

**What the replay found.** Two faults in `Done` as first written (a request that carried no
rule was called done; the record was read before the cancel mark), and one place where the
model was stricter than the design: a cancelled revision takes nothing more, so it is done
once no record carries it, wherever the cursor is. The model says so now (588 states, from
550), and section 4 does.

**Not as the design said:**

- `Add` is made by the system for the caller, not by the caller. A place where creating
  gives no ownership turned out to be a record that says its node is sealed, written with
  the node in one commit, and only the system can write that. Whether the caller may ask at
  all is the door's to decide before `Add`; section 12, "Left", 3 is still open.
- Every rule revision may read every cancel mark: one grant on the marks' place, where the
  design had one per revision. A mark says a revision is cancelled and nothing else. The
  owner in person reads none (tested).
- A rejection says why on the head at the request's address, so an address nothing was ever
  installed at can have a head that holds only an error.
- The check is one function the processor is given (`Queue.Check`). What a charter change
  is checked for today is not moved into it yet: that is stage 5. Any error from it rejects.
- `Done` asks whether the revision stood in the state at the cursor's commit, which is
  exactly "the cursor has passed the commit that retired it" and needs nothing recorded.
- `Run` and `Wait` ask again after a pause. Nothing depends on the pause.
