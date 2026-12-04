# Control on the platform

This page is how the runtime holds and suspends work: the routes of a hold, and what a
suspension does to rules. What a user types and sees is in [control.md](../control.md).

## A hold on a run

The routes of the runtime, `POST /tasks/{id}/pause` and `POST /tasks/{id}/resume`, are the same
hold.

The operator's hold on a task is a mark in the store, `mirror.trigger.taskhold.<task>`, written
by the system. The reconciler reads it each time it would ask the task to go on, so a restart
keeps the hold. The mark is removed by the commit in which the firing's record leaves the task.

## Suspending

A suspension is one record naming a charter (or every charter), a rule of it (or all), and a
subject (or every subject), and it holds the work about that subject in every form until it is
lifted. What an operator does with one, and how it differs from holding a run, is in
[a suspension](../control.md#a-suspension). This section is what a suspension does to a firing.

```tony
# mirror.trigger.suspension."repos.viff.drift.**:*@git.*.head"
charter: repos.viff.drift      # an installed charter's address; "*" for every charter; "" for baseline's
recursive: true               # …and every charter installed beneath it
rule: "*"                     # a rule's name in it, or "*"
subject: git.*.head           # an address, * open in any segment, covering at or beneath; "*" for every subject
held:
  user:you@example.com:
    why: "reading the drift charter's range logic before it runs again"
    since: "2026-09-14T03:10:00Z"
    occurrence: 41872         # the store revision the hold landed at
```

The record is keyed by what it covers, addresses parsed and rendered by segment, so two spellings
of one selector are one record, and suspending the same thing twice adds a holder to it.

The reconciler (`obligation.Engine`) looks at each
[firing obligation](../glossary.md#firing-obligation) record in a fixed order: is its rule
revision cancelled, then is it suspended, then its next step. A suspension covers a record when
some holder's hold lists the record's rule and the suspension's subject covers the record's
subject. While one covers a record, the reconciler takes no step for it.

**A step is conditional on the suspensions as the reconciler read them.** Every suspension is a
record under one place, `mirror.trigger.suspension`. Each commit of a step requires that place
to be exactly what was read. So a suspension placed between the read and the commit stops the
step. A rule's own write to its subject carries the same condition.

**A take is not conditional on a suspension.** A rule that matches a suspended subject has its
firing taken, with its hold on the subject, and the record waits at its gate. So a suspension
loses nothing, and a lift needs no memory of what was missed.

**A firing at its gate** has its question withdrawn, with the suspension as its `why`, and its
ballots and what is left of its clock kept. When the suspension lifts, the record puts the same
question again under the same id, if the rule still selects the subject.

**A firing with a task** has the task asked to hold on its runner. At the lift the task is
asked to go on, unless an operator's hold stands on it.

**A completion hook or a `seq` step** does nothing while suspended. Its writes are conditional
on the suspensions, so they wait, and so does the task it would start. Nothing is recorded
beside the firing's own record: where the record is says what is owed.

**A cancel is not held.** A record whose revision is cancelled ends under a suspension, and its
`onCancelled` writes land.

**A lift is one write**: the suspension's record is removed. The reconciler's next round finds
the records it covered no longer covered, and takes each one's next step. A record that waited
at its gate looks at its subject again: it goes on to the action if the rule still selects the
subject, and is removed if not. So a level rule still matching acts once, one whose condition
came and went does nothing, and an `on` edge that rose during the suspension acts if the
subject still matches.

**Whose it is.** A hold on a suspension is on the rules that stand when it is placed and that
its holder may suspend then. The list is written on the hold, and the reconciler reads it. The
holder may suspend a rule where the holder holds `control` at the rule's charter's address (for
a baseline rule, at the rule's own record), or at the place the suspension's subjects stand
under. A rule the system installed is the system's alone to suspend
([perms](../perms.md#suspending)). A suspension that names no rule its holder may suspend is
refused. A rule `derive` aimed at `mirror.trigger.suspension` is refused at install.
