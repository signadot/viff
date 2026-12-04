# Putting the three designs in place

Status: stages 0 to 3 done, and stage 4 against stand-ins; see each stage. Written 2026-12-02.

## Why

Three documents say what the trigger engine should become:

- `TASK-RECORDS.md`: a task's end is final, its record stands before a runner is asked, and
  a launch of something already being worked attaches.
- `RULE-REVISIONS.md`: charter changes go through one queue; a rule is installed as
  revisions that are never changed.
- `OBLIGATION-RECORD.md`: a firing is one record in the store, and the engine reconciles
  records.

They were written to stop the engine's state living in memory across several packages, which
is what made it hard to prove and slow to fix. This document says in what order to build
them, what has to be settled first, and how each stage is known to be right before the next
starts. It does not repeat the designs.

Two facts shape it. **They deploy together**, with every charter removed before the deploy
and installed again after. And **the old engine is deleted, not migrated**: so the new parts
are built beside it and switched to, and no stage has to keep the old engine working on new
records.

## The order, and why

| Stage | What | Built where | Depends on |
|---|---|---|---|
| 0 | settle what is open; measure the store | no code | nothing |
| 1 | task records | in place, in the mirror, viffd and the runner client | 0 |
| 2 | what the store and permissions must offer | in place, in `pkg/entity` | 0 |
| 3 | the queue and the heads | a new package | 2 |
| 4 | the reconciler | a new package | 1, 2, 3 |
| 5 | the switch | viffd wiring; the old engine removed | 4 |
| 6 | docs | `docs/` | 5 |
| 7 | the deploy | operations | 6 |

Stage 1 is first among the code because it changes code that stays, needs none of the open
decisions about firings, and fixes things that are wrong today. Stages 1 and 2 do not touch
each other and can go side by side. Stage 3 comes before 4 because a firing obligation
record names a rule revision, and the reconciler reads heads and cancel marks; the queue
needs nothing from the reconciler but one number, how far behind it is.

## Stage 0. Settle and measure

Nothing is built until these are closed. Each is a line in one of the designs.

**To decide** (Scott's):

- `OBLIGATION-RECORD.md`, "To confirm": eight points, among them where the mark is, the
  read grants, a suspended firing being taken, the history fallback, and what an action's
  patch reads.
- `RULE-REVISIONS.md`, "Chosen here, to confirm" and "Left": eight points, among them one
  queue for the tree, whether a new revision of a standing rule waits for the engine,
  history pruning, and who may add to the queue.
- `TASK-RECORDS.md`, "To confirm": that the first end wins, and what happens at restart to
  a task a person started.

**To read in the code**, because the designs say they were not:

- whether an answer can be written on an ask already withdrawn, and what is meant then;
- ballots;
- what a runner answers when asked to attach to an id it does not have;
- whether any writer replaces a subject whole, which would erase the mark;
- the status of tony issue `sxs8gfghh12ksk3ax1n0`, on reads just inside the history cutoff.

**To measure.** How many conditional commits a second the store takes, with a condition on
the whole suspensions place attached, and how many subjects the largest rule in use matches
when it is installed. A firing costs about five commits a position that spawns. If the
storm that follows from those numbers is too long even one rule at a time, the design
changes before anything is built on it, not after.

Done when: every point above has an answer written into its design, and the measurement is
in `OBLIGATION-RECORD.md` section 12.

**Done 2026-12-03**, except the decisions. What was read and measured is in
`OBLIGATION-RECORD.md`, sections 12 and 13. The measurement does not send the design back.
One writer that replaced subjects whole was found, the source reflector, and fixed. The
points "to decide" are not decided: the build goes ahead on what each design chose, and each
is still Scott's to change. How many subjects the largest rule in use matches was not
measured: it needs a real store.

## Stage 1. Task records

`TASK-RECORDS.md`, steps 1 to 3, in that order: final ends, then the record before the
launch with the `created` status and `IsLive`, then attach. Step 4 changes nothing in how an
ask settles and is done with stage 4.

The old engine keeps running through this stage, so it is also the check that nothing else
moved: the existing tests pass unchanged except where they asserted a behaviour the plan
removes, and each such test is listed with the reason.

Done when: every row of the three test tables in `TASK-RECORDS.md` is a test that passes.

## Stage 2. What the store and permissions must offer

Four things, each small, each tested by itself against the store:

1. A grant that lets a rule's own principal read its firing obligation records, its
   revision's cancel mark and the suspensions place, usable only by the engine. (Tried in a
   throwaway test; to be written properly.)
2. A place where creating a record gives no ownership, for the queue's sealed requests.
3. A principal that names a rule and a revision and resolves to that revision's owner.
4. Reading which rules stand, and a subject, at a past commit, with a plain error when
   history no longer reaches it.

Done when: each has a test with its answer known beforehand, including the refusals: the
rule's owner in person reads none of the granted places; a caller cannot change a request
it added.

**Done 2026-12-03.** `pkg/entity/sealed.go` and `sealed_test.go`. 2 and 3 are one thing: a
record that says its node is sealed, which only the system changes, and beneath which a
place acts as the node's owner. 1 and 4 needed no new code, and are tested. Seven ways of
breaking the code were tried, and each is noticed by a test.

## Stage 3. The queue and the heads

`RULE-REVISIONS.md`. A new package, with no engine: add a request, process it, heads, cancel
marks, what `viff c` reports. The engine's side of pacing is one function the processor
calls, which in this stage is a stub that tests set.

Done when: every statement of the `design/revisions` model is a test against the real store,
and so is each of its four wrong variants, as a test that the wrong thing is refused; and
the worked example of section 11 runs as written.

**Done 2026-12-03**, in `internal/trigger/queue`: `RULE-REVISIONS.md`, section 13. The
checks a charter change is put through today are not in it; the processor takes them as one
function, filled in at stage 5.

## Stage 4. The reconciler

`OBLIGATION-RECORD.md`. A new package. Built step by step in the order of the walk, each
step complete before the next:

1. the cursor and the take, with the hold and `owed`;
2. the gate: asks put, held under a suspension and put again, the verdict, the recheck;
3. move, write, skip, derives, start;
4. create, place, ask a runner, and the ends the system writes;
5. cancel, and `onCancelled`;
6. the history fallback, and pacing.

For every step, three kinds of test:

- **Its commit.** The step makes exactly the commit its row in section 7 says, with exactly
  the conditions its row lists. Each condition has a test in which it alone fails and the
  commit does not land.
- **A crash on either side of it.** The engine is stopped before and after the commit and
  started again, and ends where an uninterrupted run ends. This is section 8's table.
- **The model's statements**, over the real store, for the paths the step completes.

Done when: every row of sections 7 and 8, and every row of "what else can happen" in
section 11, is a test that passes; and every one of the model's nine wrong variants is a
test that the code refuses to do the wrong thing.

**Done 2026-12-03, against stand-ins**, in `internal/trigger/obligation`:
`OBLIGATION-RECORD.md`, section 14. Every row of sections 7, 8 and 11 is a test, and so is
each wrong variant; the whole model is replayed against the store. What a rule says, the
runners and the asks are three interfaces the tests fill with stand-ins. The real ones are
not written: they are the first part of stage 5.

## Stage 5. The switch

viffd is wired to the new packages and the old engine is removed: everything under "What
goes away" in both designs. This is one change, because the two engines do not share
records. The user-facing documents that describe the old behaviour are rewritten in the same
change: `docs/trigger-model.md`, `docs/reference/gates.md` where it describes restart and
the gap after an answer, and the charter commands.

Done when: the existing end-to-end tests pass against the new engine, with each one that
had to change listed and the reason given; and nothing imports the removed packages.

**Begun 2026-12-03, not done.** viffd still runs the old engine; nothing is removed. Built,
in `internal/trigger/bind`, beside it:

- `ShapeOf`: a real rule as the walk's shape. Every rule in the documented examples (59) has
  one; none would start being refused.
- `Checks.Check`: today's charter checks as the queue's check, made of the charters as a
  request would leave them, each rule vetted as whoever its revision is sealed for. A rule
  that would be held today is rejected, with what it waits for. Tested through the real
  queue. The vetting itself is handed in: it is the old engine's (`trigger.CheckHeld`),
  and has to be moved out of the old engine before that is removed.

- `Rules` (done 2026-12-03): what a rule matches at a commit, and a position's patch and
  derives, each carved out of the old engine so that both engines run the same code:
  `OBLIGATION-RECORD.md`, section 15, with what differs from today. It found a bug in stage 3
  (a request's content was written as a patch), fixed.

Left, in the order to build them. Each is the reconciler's interface on one side and code
that exists today on the other, so each can be tested beside the old engine before the switch:

1. (Done.) `Rules.Matched`, `Matches`, `Standing`.
2. (Done.) `Rules.Work`.
3. (Done: `OBLIGATION-RECORD.md`, section 16.) `Tasks`: `Spec` and its refusals from
   `apply.Launch` and the offer check; `Runner`, `Work`, `Hold`, `Resume`, `Cancel` over the
   runner client; `Lost` and `Overdue`.
4. (Done: `OBLIGATION-RECORD.md`, section 17.) `Asks` over the asks' records (`asking`,
   `gate`), with the conditional answer write of
   `OBLIGATION-RECORD.md` section 13 and `TASK-RECORDS.md` step 4.
5. viffd: the charter commands add to the queue and wait for the answer; one `obligation`
   engine and one queue processor replace the engines per package; the views (`flows`,
   troubles, held rules) read records. In parts:

   a. (Done.) A server made `WithReconciler` runs one queue processor and one reconciler
      over its store, with the real rules, tasks and asks and today's checks as the queue's
      check (`internal/viffd/firing.go`). It walks a round when the store has a commit it has
      not seen, and every second besides. The start leaves the tasks that firing obligation
      records name to the reconciler: it resumed or orphaned them. Tested with a started
      server and nothing stepped from outside, and across a restart with one task running
      and one placed and never asked. Four breakages, each noticed. Without the option the
      server runs as before, and its tests pass unchanged.
   b. (Done, but for what is listed below as having no home.) The charter commands, with
      the option, through the queue (`internal/viffd/firingcharter.go`): an install is an
      apply request, a prune an apply with prune, a removal a remove request, an uninstall an
      uninstall request that cancels the revisions that stood. Each waits for the queue's
      answer and answers as it did: 201 or 204 on applied, 400 with the reason on rejected,
      403 where the reason is a refusal. The listing shows the queue's charters beside what
      the server installed itself. A charter written with its fields declares its `reads`,
      and that it reads nothing where it says none, as today; bare rules leave the
      declaration. Refused with 501, saying which, and changing nothing: a scope's charter, a
      charter a task installs, a schedule in a charter file, a `ttl`, `sends`.
      **Who may change what stands** is now part of the queue's check (`bind.Checks`): a
      rule revision is replaced or removed by its owner, as a rule is today; a level or a
      declaration that stands is changed by whoever owns the charter's address; adding needs
      neither; the system may change anything. Neither design said who may; this is today's
      rule for rules, and my reading for levels and declarations, which today are the
      package's.
      Tested over HTTP against a started server. 28 breakages, each noticed
      (`s5-5b-mutations.log`, and five in `bind`). Not tested: a charter a task installs
      (the refusal), prune over HTTP, the marks a listing puts on a rule.
   c. (Done in part.) The views, with the option (`internal/viffd/firingviews.go`):
      - `flows` lists a firing's task as it lists a rule's task today: id, charter, subject,
        and the suspensions that cover it; by task and by selection.
      - A suspension's row counts what it holds among the firings: tasks, firings at their
        gates, firings yet to start; and whether it names a rule that stands.
      - Suspend and resume by selection are today's commands unchanged: the suspension's
        record is what the reconciler reads. An operator's cancel of one task is today's
        command unchanged: the task ends cancelled on its runner and the reconciler reads
        that end. Both tested over HTTP.
      - The charter listing marks a queued rule `suspended` with the suspensions that hold
        it whole.
      20 breakages, each noticed (`s5-5c-mutations.log`).

      Not built, each a decision or a piece of design that is missing:
      - **An operator's hold on one task of a firing's: built 2026-12-03.** A mark by the
        task's id at `mirror.trigger.taskhold.<id>`, saying who placed it
        (`obligation.HoldTask`, `ReleaseTask`, `TaskHeld`). While it stands the reconciler
        asks the task's runner to hold it and does not ask it to resume; a suspension's lift
        leaves it; lifting it while a suspension covers the firing is refused naming the
        suspension, as today; and the commit in which the firing's record leaves the task
        removes it. The listing says `operator` among who holds the task. Tested over HTTP
        and with an engine started fresh every round
        (`TestAnOperatorHoldsOneTaskOfAFirings`,
        `TestAnOperatorsHoldOnATaskIsReadByAnEngineThatJustStarted`); eight breakages,
        noticed. No command is refused as "not carried as records" any more.
      - **Troubles in the listing.** A firing's record says why a step did not happen (`Why`),
        and a subject says which write was skipped (`TroubleOn`). Today's trouble row also
        has a time and a count, which neither keeps.
      - **The flow tree** (`GET /flow/tree`), which today is built in memory from the old
        engine's events.
      - **`held` in the listing and in an install's answer**: a rule written down and not
        armed. A request is applied or rejected whole, so nothing is left held.
      - **Who may hold: decided by Scott, 2026-12-03, and built.** Today a suspension holds
        a rule only while one of its holders may hold it, asked each time the rule is about
        to act. Here that is asked once, when the hold is submitted: a hold is on the rules
        standing then that the suspension names and its holder may then suspend, written on
        the hold (`suspend.Holder.Rules`, worked out by `Server.rulesHeld`), and the
        reconciler reads the list and nothing else of the charter side. So a rule installed
        later is not held, and time does not move under the suspender. Who may is today's
        rule (`mayHold`): the system any rule; nobody else a rule the system installed; the
        controller of a rule's charter; and the controller of the place the suspension's
        subjects stand under, for the rules whose subjects can be among them. A second
        holder's hold has its own list, and the suspension holds the rules of both. A
        suspension that would hold no rule is refused. The subject side is still a pattern:
        a subject that appears later under it is covered.
        Not changed: a person's resume lifts the suspension whoever holds it, as today. The
        old engine is not changed and still asks each time.
        Tested over HTTP (`TestAHoldIsOnTheRulesStandingWhenItIsPlaced`).

   **Found in item 5, and fixed: two rules that kept matching one subject never settled.**
   Each firing's write leaves its mark on the subject (OBLIGATION-RECORD.md, section 4). A
   rule was kept from waking by its own bookkeeping there and by nobody else's, so one rule's
   mark was a change to the other, and two rules whose conditions both still held after they
   acted fired in turn for ever, about twenty commits a second. Today's engine settles,
   because a patch that changes nothing writes nothing. While they went round the reconciler
   was never caught up, and the queue, which waits for it, applied nothing, their uninstall
   included. The model in `design/firing` has one rule and one subject, and did not show it.

   Scott's decision, 2026-12-03: **the marks that firings leave wake no rule**; changing the
   semantics is fine. As built (`edge.onlyOwnBookkeeping`): a commit whose only change to
   what a rule reads is under `@sys.charter.<any rule>.made` on a subject names nobody.
   Nothing else is left out: another rule's other bookkeeping there (its trouble) wakes a
   rule as before, and so does a commit that changes a mark and anything else. A lift writes
   no mark: it changes the suspension's record, which is the system's and not on a subject,
   and a firing held through a suspension has its record and goes on from it. Tested:
   `TestTwoRulesThatKeepMatchingOneSubjectSettle` (viffd, no longer skipped: the two settle,
   a real change wakes both once more, and their uninstall is applied) and the known-answer
   history in `bind` (`TestWhatARuleMatchesAtEachCommit`); four breakages, each noticed
   (`s5-marks-mutations.log`). The old engine writes no such mark, and its suite passes
   unchanged.

   Two rules that each really change what the other reads go round for ever, as they do
   today. **Today's throttle on that (`causal`, `docs/cycle-throttle.md`) is built for the
   reconciler** (2026-12-03, after Scott's correction that `tripDuration` paces firing
   cycles and is not the queue's throttle): `obligation.Chains` and `bind.Chains`, in
   memory, read `tripDuration` at each trip; a tripped firing waits at the gate and then
   runs, or with `tripDuration: 0` is removed (`OBLIGATION-RECORD.md`, with the marks).
   Tested by known answer: with two rules standing the fourth firing is the one that trips,
   after writes of depth 1, 2 and 3, and the report names the four; by a clock the test
   moves, one write for each pace that passes; and on a server at the default pace, at a
   set one, and at zero (`TestRulesThatGoRoundAreHeldToThePace`). Thirty breakages,
   each noticed (`s5-chains-mutations.log`). Measured there: a lap of two such rules takes
   about 230ms beyond the pace, which is the reconciler's rate of looking, below. **They no longer hold the
   queue** (Scott's decision, 2026-12-03): an apply waits 10ms for each firing the engine
   could step, 30s at most, after the engine has looked at the last apply's commit
   (`RULE-REVISIONS.md`, section 3; `queue.Queue.wait`, `obligation.Engine.Pace`). Before,
   it waited for an engine with nothing to do, which was stricter than the design said and
   was what starved. Tested with a clock the test moves (`queue`), on the engine's count
   (`obligation`), and end to end: two such rules, an install applied while they go round,
   and their uninstall, after which the store is still
   (`TestRulesThatGoRoundForEverDoNotHoldTheQueue`). Sixteen breakages, each noticed
   (`s5-pace-mutations.log`).
   Still open: after a gap in history, rules look one at a time in rounds where the engine
   did nothing else; while rules go round there is no such round.

   **What the charter commands do today that neither design mentions**, found reading them
   for (b). Each needs a home before the old engine can go; none is decided:

   - **Scopes: decided by Scott, 2026-12-03, and built.** Every charter command about a
     scope is refused where rules run as records (`Server.scopeRefused`, 400, all six
     routes, tested). Nobody uses scopes or keeps them up; they are to be thought through
     again as a whole, or removed, later.
   - **Schedules: decided by Scott, 2026-12-03, and built.** What a charter arranges
     outside its head is written in the commit that applies its request, so it stands
     exactly while the charter does. The queue has one hook for it (`queue.Queue.Beside`: a
     tree, conditions, and a call when the commit has landed), and a request carries its
     charter's schedules to it; no head keeps them, since their records are the schedule
     daemon's. viffd's hook (`Server.beside`) writes each schedule's record, makes it its
     installer's in the same commit, and removes it, its perms records and its timer at a
     pruning apply that leaves it out and at an uninstall. The perms part needed
     `pkg/entity` to work out a change to a perms record without writing it (`GrantEdit`,
     `OwnerEdit`, `ForgetEdits`): the store's own calls each make a commit of their own, and
     a schedule written by the system with no owner record is anybody's to write (probed).
     Tested in `pkg/entity`, in `queue`, and over HTTP
     (`TestAQueuedChartersSchedulesStandWhileItDoes`); breakages in each, noticed, but one:
     telling the cache a perms change landed is not noticed in viffd, where a watch brings
     the cache up anyway (it is noticed in `pkg/entity`).
     Not changed: removing one schedule by name is still the direct write it is today.
   - **A charter's `ttl`: built 2026-12-03.** The instant it is over is in the charter's
     declaration, which the head keeps, stood from when the request was made (today: from
     when the install ran). When it passes, the timer adds an uninstall of the charter at
     that address alone, as the system, with its rules cancelled (`queue.Request.Only`: one
     under it is a charter of its own, as today), and only while the charter still declares
     that expiry (`Request.Expires`, read by viffd's hook: installed again since, the
     request is rejected). Timers are set when a declaration lands and from the heads at a
     start. Tested with a clock the test moves (`TestAQueuedCharterGoesWhenItsTTLIsOver`)
     and in `queue`; twelve breakages, noticed.
   - **`sends`: built 2026-12-03**, the same way as schedules. The head's declaration
     keeps `sends`; the check refuses a place no registered io reads; and the commit that
     applies a request holds each outbox it now declares out to its io, in place of what it
     held out before, takes back what it no longer declares, and makes a new outbox its
     installer's place (`Server.besideSends`; one record's edit, `entity.OwnerGrantEdit`).
     An io's own going and coming takes back and gives again from the same declarations
     (`outboxesTo` reads the heads). Tested over HTTP
     (`TestAQueuedChartersOutboxIsHeldOutWhileItIsDeclared`); ten breakages, eight noticed.
     The two that are not change nothing that can be seen: the hook's own refusal of a
     place no io reads, which the check makes first, and skipping a declaration that did
     not change.
     A timer or a cache is set once the commit has landed, by the processor; the answer to
     the request does not wait for that, so it can come a moment before.
   - **A charter a task installs: decided by Scott, 2026-12-03, and built.** The server
     checks each rule against the task as an install does today (403), and sets on the
     request the task and what it could hand on (`queue.Request.Task`, `Within`). The queue
     keeps them with the request, which is beside every rule revision the request creates
     (`queue.InstalledBy`); a rule applied again with another stamp, or with none, is a new
     revision though its content and owner are the same. `bind.Rules.Trigger` reads the
     stamp into the rule, and each spawn, bound, is held within it by the check the old
     engine uses (`Server.heldByItsTask`). The listing marks such rules `task: <id>`.
     Tested end to end and in `queue`
     (`TestATasksCharterIsHeldWithinTheTaskWhereRulesRunAsRecords`,
     `TestATasksStampIsBesideTheRevisionsItsRequestCreates`); twelve breakages, noticed.
     **Found on the way and fixed:** the queued install did not ask whether a rule whose
     task acts as whoever wrote its subject (`as: subject`) selects only in a place the
     installer may take; it does now, as an install does today
     (`TestAQueuedRuleActsAsTheSubjectOnlyInItsInstallersPlace`).
     **A refused spawn leaves a failed task record: decided by Scott, 2026-12-03, and
     built.** Before the move that ends the position failed, the reconciler leaves the
     record of the task it would have started, by that task's id, ended failed with the
     reason (`Tasks.Refuse`), so the refusal is on record whether or not the rule has an
     `onFailed`. The walk is unchanged, and the full obligation suite with the model
     replay passes. Tested in `obligation` and over a started server
     (`TestARefusedTaskLeavesItsRecordWhereTheRuleHasNoOnFailed`,
     `TestARefusedSpawnLeavesAFailedTaskWhereTheRuleHasNoOnFailed`); five breakages,
     noticed.
     **To deal with before the deploy, not before the switch (Scott, 2026-12-03): the
     rate of looking.** Measured once, in passing: with a task whose runner reports about
     200 events a second, each a commit, the reconciler looked at about 25 commits a
     second and fell behind without bound until the task was cancelled. The runner is a
     test's; the rate of looking is the reconciler's. It has not been measured properly.
   - **Who owns a package's address**, taken at the first install there.
   - **An install is undone whole on a refusal** today, across several charters. A request is
     applied or rejected whole, so this comes for free.
   - **Prune uninstalls the charters a request leaves out, and cancels their tasks: built
     2026-12-03.** A pruning apply that says `Cancel` cancels every rule revision of a
     charter it leaves out, in the commit that applies it, as an uninstall does (the answer
     comes when it is applied and the tasks are cancelled after, as decided for uninstall);
     the server's prune says it. A rule taken off a charter the request still names is
     removed and not cancelled, as a removed rule is. Tested in `queue` and over HTTP
     (`TestAPruneThatCancelsCancelsTheChartersItLeavesOut`,
     `TestAPruningInstallCancelsTheCharterItLeavesOut`); four breakages, noticed.
   - **The base charter and the system charters: decided by Scott, 2026-12-03, and
     built.** With the option the start adds each to the queue as the system and waits for
     its answer (`Server.installAsSystemQueued`); the reconciler runs their rules and the
     old engine is given none. One rejected for want of its io or runner waits and is added
     again when one is registered, as today. Tested: the base charter's rules, levels and
     schedules stand as the system's and a tick is derived into the clock by the reconciler
     (`TestTheBaseCharterIsInstalledThroughTheQueueAtStart`); a system charter that waits for
     its io (`TestASystemCharterRejectedAtStartWaitsForItsIO`); three breakages, noticed.
     A system charter the config no longer names is taken down at the next start
     (`pruneQueuedSystemCharters`): uninstalled by a request as the system, its rules
     cancelled, and then what it kept at its address removed, in a write conditional on the
     queue having answered nothing since the charters were read
     (`TestAQueuedSystemCharterTheConfigDropsIsOffAfterARestart`; eight breakages,
     noticed). Two engines over one store is not part of the end state (Scott,
     2026-12-03): the switch removes the old engine, and nothing here is built for a store
     both run over.
   - **`wait`**: an install can wait for its rules to be armed. A request that is applied has
     nothing left to wait for.
   **What a records server still asks the old engine, the whole list** (an audit of every
   use of the old engine in `internal/viffd`, 2026-12-03; N1 to N13). Scott's decisions on
   it, the same day: tasks no rule started are kept in a small table in the server, from
   their records (N9); the re-check of waiting rules when a runner is registered or removed
   is dropped for now, a concession and not a standing decision (N11); nothing is built for
   old rule records, because both engines over one store is never the case (N13); and
   `tripDuration` is the pace of firing cycles and stays (N10).

   | # | What | State |
   |---|---|---|
   | N10 | `tripDuration`, the cycle throttle | built: see the throttle, above |
   | N6 | `POST /charter/check` | built: below |
   | N4 | `GET /charter/{name}` | built: the reads, below |
   | N5 | the "that name is over here" hint | built: the reads, below |
   | N3 | trouble marks and schedules in `GET /charter` | built: the reads, below |
   | N1 | `GET /status` | built: the reads, below |
   | N7 | `POST /flow/say` by charter or subject | built: the reads, below |
   | N2 | `GET /flow/tree` | built: the tree, below |
   | N8 | per-rule advice in the install's answer | built: below |
   | N12 | the autonomy answerers check | built: asked of `vet` directly, at all three places |
   | N9 | tasks no rule started | built |
   | N11 | re-check on a runner's registration | dropped for now |
   | N13 | old rule records | nothing to build |

   **N9, tasks no rule started: built 2026-12-04** (`viffd/bare.go`). A task run by hand
   and the task an ask's `then` starts are handed to no engine on a records server. What
   the server says of them is read from their records each time, so there is no table to
   rebuild at a start: such a task is one whose record is live and names no chain. It is
   listed among the flows (by id, by subject, among everything, by no charter), counted in
   the status, drawn in the flow tree, and reached by words said to a selection. An
   operator's hold on one is the mark a firing's task is held by. A suspension holds one as
   today: one of every rule of every charter, about the task's subject, held by somebody who
   holds control at that subject now (anybody where the store attributes nothing); it is held
   on its runner when the suspension is placed or the task is started, and goes on at the
   lift. The reconciler knows nothing of them. Tested: `viffd/bare_test.go` (by hand, whose
   suspension holds, after a restart, an ask's `then`); 43 breakages, each noticed
   (`s5-bare-mutations*.log`), after two pieces of code no test could tell from their absence
   were removed (the system named apart from holding control; a suspension of everything
   said to cover apart from some rule standing, which one always does).

   Also: `trigger.ErrNoOffer` is `vet.ErrNoOffer`, and the server now names it so.
   `trigger.Check` is called only by the old engine's charter check, which a records server
   does not reach (N6), and goes with the engine; so do the waits at start on the old
   engine's restore.

   **N2, the flow tree: built 2026-12-04.** Where rules run as records the tree is drawn by
   the same `flowtree` code from views the server builds over the charters' heads and the
   firings' records (`Server.firingTreeViews`), one for each charter that stands, each read
   once per request. What differs from an engine's view is four answers a view may now
   give (`flowtree.View`):

   - *Whose task it is* (`Minted`). A task is its charter's where its id is the one a
     firing of a rule of that charter gives its task at the position its chain names, about
     its subject (`obligation.Record.TaskID`). It is exact; the old test, a prefix of the
     id, is not asked.
   - *Which firing is drawn* (`Shown`). A rule that fires about a subject again starts
     tasks of new ids, and the earlier firing's stay on record, so two firings' tasks stand
     at one chain. The tree draws each rule's latest firing that started a task, the one
     matched at the later commit, and nothing of an earlier one.
   - *How far a sequence has got* (`Progress`), from the drawn firing's record: standing at
     an element, the elements before it are over; at a hook of the sequence's own, or gone,
     the sequence is over. A carrier whose sequence is over reads done, or as the element
     that stopped it ended.
   - *Which positions' writes were not made* (`Failed`): the rule's last trouble about the
     subject, which the skip leaves on the subject (section 4), where it is the drawn
     firing's. A later firing that started no task and failed is not said of the one drawn.

   What holds a task, and what would hold a subject with no work, are the suspensions as
   the reconciler reads them (`covering`), and the operator's hold on a task.

   Tested (viffd): `TestTheFlowTreeOfAFiring`, `...OfASequenceAndWhatHoldsIt`,
   `...OfASequenceAtItsOwnHook`, `...SaysAHookThatFailed`, `...DoesNotSayAnotherFiringsFailure`,
   `TestWhichChartersFiringStartedATask`. 40 breakages, each noticed
   (`s5-tree-mutations*.log`). Six pieces of code no test could tell from their absence
   were removed, and one of them was a finding: the tree first drew the latest firing only
   because task ids happen to sort that way, which the test now does not rely on.

   **N8, the install's advice: built 2026-12-04.** The queued install's answer says of each
   rule it brought what `advise.On` says, and where a derive of one rule standing at the
   address writes a field another's patch writes, that, in either direction, read from the
   charter as it stands once the request is applied. No rule is held and none is arming.
   Tested: `TestAQueuedInstallSaysWhatARuleMayNotMean`; 9 breakages, each noticed
   (`s5-advice-mutations*.log`).

   **N1, N3, N4, N5, N7, the reads: built 2026-12-03.** Where rules run as records these
   ask no engine. The listing (`GET /charter`) is the root and each head that stands, with
   the schedules declared at each address and each rule's `trouble`; one rule or one level
   (`GET /charter/{name}`) and the hint of where a name is are read from the same heads.
   The status's census is counted off the heads, its flows and what its suspensions hold off
   the firings' records (one count, `Server.heldAmongFirings`, shared with the flows
   listing), `fired` is the firings that left their gate for their action since the server
   started (`obligation.Engine.Fired`), and `firings.failed` is the troubles under the
   revisions that stand. Words said to what a charter or a subject selects reach the tasks
   of the firings it covers, each on its runner, as words said to a task by its id do.

   Trouble: the reconciler tells whoever asks (`obligation.Engine.Troubled`) what went
   wrong at a position and leaves no task to say it, once each: a skip when it is written,
   a write the store refuses when the record first says so, a spawn that cannot start when
   the firing moves on. The server keeps the latest of each kind per rule revision, in
   memory, as the old engine does per rule (`internal/trigger/trouble`); a restart forgets
   it, as there. A rule installed again corrected is a new revision and reads clean. (The
   last skip about a subject also stands on the subject, section 4; the listing does not
   read it, since it is per subject and the listing is per rule.)

   Measured while testing, and as `bind.Rules.Matched` says: a rule is asked about every
   subject it selects at each commit that changes something it reads, so a rule whose patch
   cannot be worked out, and so keeps matching, fires and fails again each time another
   subject under its path changes. The old engine dispatches the same way.

   Tested: `TestWhatGoesWrongAtAFiringIsToldOnce`, `TestFiredCountsFiringsThatLeftTheGateForTheirAction`
   (obligation); `TestWhatARecordsServerSaysOfItsCharters`, `TestTheStatusAndASayReachAFiringsTask`,
   and the status in `TestASuspensionCountsAFiringAtItsGate` (viffd). 42 breakages, each
   noticed (`s5-reads-mutations*.log`); two pieces of code no test could tell from their
   absence were removed (listing an address from its schedules alone: a schedule's address
   always has a head; a second dedupe of held subjects).

   **N6, the charter check: built 2026-12-03.** Where rules run as records the check makes
   the request an install of the tree with a prune would add, as the install makes it, and
   tries it in the queue without adding it (`queue.Queue.Try`, `Server.checkCharterQueued`):
   the same reading of the heads, the same check and the same `Beside`, and no write. The
   verdict is the queue's, in the words the install is then refused with. What would change
   is read off the heads as the request would leave them: a rule is added or changed where
   it would be given a new revision, so a rule that would lose or gain a task's stamp, or
   change owner, is changed. `runners=to-come` lets by a spawn no runner offers and lists
   the rule as held; nothing else is ever held. To make a request triable before it is
   written, the queue now compares contents as the store keeps them, keys in one order and
   without comments or layout tags (`sameValue`), which for two documents read back from the
   store is what it did before. Tested by the old check's scenario with the old check's
   answers, and the queue's own cases (`TestTheCharterCheckSaysWhatTheQueueWouldDo`,
   `TestARequestTriedIsAnsweredAsItWouldBeAndWritesNothing`, and a task's check in
   `TestATasksCharterIsHeldWithinTheTaskWhereRulesRunAsRecords`); twenty-nine breakages,
   noticed (`s5-check-mutations.log`).

6. The removal, and the end-to-end tests: about a hundred test files in `internal/trigger`
   are tests of the old engine's insides and go with it; those that say what a charter does
   are kept and listed where they change.

   **Done** (commit `a70ba73c` and those after the docs). The package `internal/trigger`
   (the engine that held rules in memory), `hook`, `parking`, `design/measure` and the tests
   of its insides are gone: 38,000 lines out, 1,500 in. Every server runs the queue and the
   reconciler; `WithReconciler` is no option any more. `go build ./...` and `go vet ./...`
   are clean, and 46 functions the old engine alone called were removed from `action`,
   `apply`, `asking`, `causal`, `charter`, `edge`, `firing`, `flow`, `ids`, `match`,
   `suspend` and `pkg/entity`.

   What the removal showed the new engine did not do yet, each fixed with a test that
   notices its breakage:

   - A condition that reads a place where nothing stands was retried for ever, and held
     every commit after it. It selects nobody at that commit and is counted as unread
     (`refs.ErrAbsent`, `bind.Rules.Unread`, `unread` in the status).
   - A derive replaced what stood at its address; it is merged there, and operators in
     what it writes are data. A subject a derive or a patch creates is owned for the system
     on the rule's behalf before the write.
   - A firing that only derives or spawns marks the subject as the system, so the rule's
     owner needs only read on the subject.
   - A rule's task acts for whoever the rule says (`obligation.TaskAs`).
   - A gate's ask stands `under` the rule's revision, so whoever installed the rule may
     answer; an ask dated from its subject follows the date while it stands.
   - A gate credential's `sub` is the rule's name, stable across revisions.
   - A replacement above what a reader sees is looked into for what the reader sees
     (`entity` `touches`).
   - A charter that only declares schedules is listed.
   - `subject.task`: the id of the task a firing starts, read in the patch beside the
     spawn. A task's id includes its firing, so no charter can spell it, and the
     repo-charters charter spelt its question's id from the old engine's task ids. Its
     propose rule now writes the question's id onto the candidate (`question`), a rule
     `verdict-asked` says it in the verdict, and the pull request and the issue read it
     there; the git io's sweep reads a key up to the `@<firing>`. A derive may not read
     `subject.task`, as it may not read `subject.commit`.

   - A condition reading a path its node does not hold (the node stands, the field does
     not) was an error retried for ever, as the place with nothing standing had been. It is
     `refs.ErrAbsent` too. This, and not the store, was what hung
     `TestTheCheckFindsNoChangeAfterARestart` when the loop was made cheaper.
   - The install's answer says what a prune took out again (`api.Installed.Pruned`): the
     queue writes it in the request's answer, in the commit that applies it
     (`queue.PrunedBy`), and the schedules removed beside it are said with it.
   - A server that is handed requests and never started runs the queue and the reconciler
     (`Server.RunFirings`, called by `viffdtest`): an install waits for the queue. Without
     it `cmd/viff` and `internal/iotests/io` each hung for their ten minutes, and the hang
     hid six tests of `cmd/viff` that failed.

   What made it faster, each with a test that notices its breakage:

   - The loop keeps a watch standing (`Observe`), so `LogdStore.Rev` is a field read where
     it opened a watch on the root and read the state (30ms an asking on a store of a few
     thousand commits); a commit wakes the loop, and the loop pokes the queue, which had
     made a quarter of the process's reads to find nothing.
   - `LogdStore.Since` reads the document at each commit only where patterns are given
     (87ms a call otherwise).
   - A commit that wrote only bookkeeping (a firing's marks, the rule's own trouble) names
     nobody, answered from the commit with no read (`entity.Commit.Without`,
     `edge.wroteOnlyBookkeeping`).
   - A firing's write takes the rule's trouble away only where one stands, and is otherwise
     on the condition that none does. It used to write the removal every time, which woke
     every other rule reading the subject.
   - `Take` reads the cancel marks once a round (`queue.AllCancelled`), and a read at a
     commit already made is kept (`LogdStore` `pastReads`; `ForgetPastReads` after a
     compaction).

   What is different from the old engine, and stays so:

   - No charter runs in a scope; charter and flow routes with a scope are refused.
   - A rule naming a stratum that is not installed is refused by the check (`vet`); there
     is no held rule, and no `--wait` on an install (removed from the CLI and the verbs).
   - No check of a cycle between packages' `reads` at install; rules that keep firing each
     other are held by the cycle throttle.
   - A suspension holds the rules standing when it is placed: suspending a rule that is not
     installed is refused.
   - A pruning install that is refused changes nothing. The old one had uninstalled the
     packages the directory left out by then, and said so.
   - A level that stands is changed by whoever owns the charter's address. For a charter
     with no address that is the root's owner: whoever installed a level there cannot
     re-apply the file with the level changed, as they could.
   - A question asked again (a refused install found to install) is a new question with a
     new id, since a task's id includes its firing.

   The tests. Those of the old engine's insides went with it (102 files in
   `internal/trigger`, and about 100 tests in `internal/viffd` that drove the old engine's
   restore, re-arming, held rules, scope charters, package records and uninstall
   internals); `git show --stat a70ba73c` names them. Those that say what a charter does
   were kept and adapted. The server suite now runs its tests beside each other: each has
   a store and a server of its own (`inParallel` in `serverWith`), and three that measure a
   pace or change something shared say `serial`. Measured on this machine (8 cores):

   | suite | before | after |
   |---|---|---|
   | every package, `go test ./...` | not measured whole | 3m19s on the clock; 52 packages, 2,430 tests, all pass |
   | `internal/viffd` | 343s (542 tests, one at a time) | 165s (537 tests) |
   | `internal/trigger` (old engine) | 74s | gone |
   | `internal/trigger/queue` | 110s sampled; 335s walked whole | 92s |
   | `internal/trigger/obligation` | 131s sampled; about 900s walked whole | 135s |
   | `internal/repocharters` | 91s | 57s, with its long story left out; 529s with it |

   **The server suite is not at the 30s asked for**, and **the repo-charters story is
   slower than it was**: `TestTheRepoChartersReconcilerInstallsWhatIsApproved` took under
   90s on the old engine and takes 509s on this one, so it runs only with
   `VIFF_LONG_SCENARIOS=1`. Its cost is in the design as built ("Matching is today's" in
   OBLIGATION-RECORD.md): at every commit that changes one candidate, each rule about
   candidates is taken again for every candidate it selects, and a firing that writes what
   already stands is still a record, a mark and a hold, about eight commits. The story
   made 5,880 commits in its first 200 seconds. Naming only the subjects a commit changed
   is the change that would bring it back, and it is a change of the design.

   Statement coverage, each package by its own tests: `bind` 72.3% to 73.6%, `viffd` 86.9%
   to 87.1%, `pkg/entity` 77.6% to 78.3%, `obligation` 86.2% to 85.8%, `queue` 89.4% to
   89.2%, `repocharters` 88.9% to 88.6% (its long story left out), `charter` 93.2% to none
   (its tests were of the old engine's package records, and it has none of its own now). The
   old engine's own 84.6% went with it.

   Tests that depended on the machine's pace or the wall clock, found by running the server
   suite over and over under load, and made to wait for what they are about: the claim test
   (wrote its claim while the question's posting was still going), the two-rules settle
   test (allowed two seconds for the last firing), the deadline helpers (a fifty-millisecond
   deadline passed between two looks; three seconds for a release), and the status test
   (counted the base charter's clock, which fires when a minute begins).

   **Found and left, since it is as it was before the removal.**
   `TestWhatTheSystemMakesInItsOwnHalfIsNotAnybodysToTake` fails about one run in forty
   under load, here and on the old engine alike (11 of 96 there): a task the system's rule
   spawns, and the calendar it derives, stand for a moment with no owner record, and a
   stranger's write inside in that moment is made and recorded as the stranger's. The
   record and its owner are two writes. `TestAStrangersRemovalLeavesAScheduleTicking`
   answered 403 to a schedule's owner once in a whole run and once in 48 under load, and
   is not explained; its failure prints the refusal now.

   The models. `TestTheCodeDoesWhatTheModelDoes` in `obligation` and in `queue` walks the
   code along the model's runs: by default a sample (one run in forty; every state once),
   and every run with `VIFF_MODEL_EVERY_RUN=1` (fifteen minutes and five).

## Stage 6. The docs

A pass over the docs which updates the reference material with the full designs and
reference to `lp`.


## Stage 7. The deploy

Every charter is uninstalled, the new viff is deployed, and the charters are installed
again through the queue, which paces them. Tasks running at the uninstall are left to end
or are cancelled first: the new engine owes them nothing.

Before it: one rehearsal against a copy of a real store, to see the install storm with real
subjects and compare it with stage 0's number.

## How it is known to be right

The designs name two models, `design/firing` and `design/revisions`, each searched whole.
They say what the design promises; they say nothing about the code. The link is the tests
of stages 3 and 4: one test per condition of every commit, one per crash point, and one per
wrong variant. That is the whole of what has to be shown of the code, and it is local to
each step, which is what the designs were for.

Whether the static prover is also pointed at the new packages is a separate decision. The
new code is shaped for it, one function per step and one commit per function, but nothing
here depends on it.

## Housekeeping before stage 1

- (Done: the modelling library is in viff, at `internal/lp`, copied from proofex, and the
  two models import it from there. The static prover is a module of its own and is not
  copied.)
- (Done: `LIFECYCLE-PROOF.md`, which these documents supersede, is removed.)
- (Done: the prover work in `claims` and `flow`, which was about the old engine, is dropped,
  and with it the `replace` in `go.mod`.)
- The four documents and the models are committed on a branch before anything is built
  from them.

## What could change this plan

- The measurement in stage 0. It is the one thing that can send the firing design back.
- A writer that replaces subjects whole. The mark would then need a different home.
- A decision that the three do not deploy together after all. Stage 1 would then need the
  in-between behaviour this plan leaves out.
