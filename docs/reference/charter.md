# The charter

This page describes a [charter](../glossary.md#charter) as a whole:

- how a charter is installed at an address, as a package;
- what a package may read and write;
- what `viff charter` shows;
- how viff stores a [rule](../glossary.md#rule), so that a charter survives a restart;
- what an install does not check.

[The charter reference](../trigger-model.md) describes the rules a charter holds, and
[the tutorial's charters pages](../tutorial/charters.md) write one, step by step.

One example runs through the page: comment-drift, the charter in
[examples/comment-drift/](examples/comment-drift/drift.tony), written for the viff repository. It has two halves. `drift`, at `repos.viff.drift`, reviews what lands on
`main` and records what it finds. `merge`, at `repos.viff.merge`, turns each branch a review's fix
delivers into a proposal that somebody decides.

## A charter can be installed at an address

A charter installed at an [address](../glossary.md#address) is a
**[package](../glossary.md#package)**. A package may write only inside that address.

The address is where the install points: the path after `-a`, or the file's `at:`. The install
takes the address:

- The address gets an owner record that names the installer.
- What the package derives beneath the address is owned through that record.
- Viff refuses an install at an address that somebody else owns ([perms.md](../perms.md)).

```sh
viff c -a repos.viff.drift -f drift.tony   # its rules write under repos.viff.drift
viff c -a -f charter.tony                   # baseline: may write anywhere
```

So two groups can keep rules in one store without agreeing on anything to avoid a collision.
The *engine* keeps a package inside its address, not the rules installed in it. It does this in
two ways:

- A `derive` that lands outside the address does not install.
- When a rule fires, viff refuses a write that lands outside the address.

The second way matters more, because the address of a derive can be a template that only the
firing fills in.
[Confinement belongs to the engine](../design/reference-charter.md#confinement-belongs-to-the-engine) gives the reason.

**A rule may select anywhere it only reads.** The subject is a write when the action patches
it, and a read otherwise. So a rule of a package can select what an [iod](../glossary.md#iod)
wrote and derive from it. Most rules of a package do this. The first rule of `merge` selects
each branch a fix delivered, which the git iod wrote, and derives a proposal from it:

```tony
at: repos.viff.merge       # where this package writes — its rules are confined to it
reads: [git, repos.viff.drift]   # …and what it may read besides
strata:
- name: reflected           # the level the source sits at
  level: 0
  match: {path: "git"}
- name: merge
  level: 30
  match: {path: "repos.viff.merge.proposal"}
rules:
- name: proposal-appeared
  stratum: reflected
  condition:
    subject:                # a source: read, never written
      path: "git.viff.ref.*"
      value: {name: !glob "viff/auto/*"}
  action:
    derive:
    - path: "repos.viff.merge.proposal"
      id: .[subject.value.name]
      value: {repo: .[subject.value.repo], branch: .[subject.value.name], sha: .[subject.value.sha]}
```

Two packages that both react to `git.*` are normal.

**Reads are declared**, in the `reads:` line of the example. A package reads inside its own
address and what it names in `reads:`, and nothing else. A rule that reads anything else does
not install, and the refusal says which line to add. A rule of `merge` that copies the review's
report onto a proposal reads `repos.viff.drift.range`, so `merge` declares `repos.viff.drift`.
With `reads: [git]` alone, the refusal is:

```
rule "proposal-says" reads repos.viff.drift.range.*, which repos.viff.merge.* does not
declare: a charter installed at an address reads inside it and what it declares, so that the
graph over packages can be checked for a cycle. Add it: `reads: [repos.viff.drift.range]` (it
reads git)
```

A package without `reads:` reads only inside itself. It does not read "everything". A package
that reads nothing outside cannot interfere with anybody, and every edge of the graph below is
written down.

**Sends are declared too.** An [iod](../glossary.md#iod) works in both directions: it writes
what a system holds into the store, and it carries writes back out to the system. It reads
those writes at its own out place. A package writes only inside its address, so it cannot write
to that out place directly. It writes to an [outbox](../glossary.md#outbox) instead: a place
inside the package that the package declares the iod reads.

`merge` asks about each batch of proposals in Slack through its gate's label, and so needs no
outbox. For it to post a message of its own there, it would declare one:

```tony
at: repos.viff.merge
sends:
- from: out.slack                # inside this package's address
  to: slack.Signadot.out         # an iod's out place, as its registration names it
```

- `from` is relative to the package's address. `to` is an out place that a registered iod
  reads. One `from` sends to one iod.
- The install grants that iod the outbox. The iod may read what is asked there, and own each
  status it writes beside an input. It may do nothing else in the package.
- The package's rules derive inputs into the outbox like any other write inside the address.
  They read each `~status` beside an input, to see what became of it.
- A place is an outbox only because its package says so. A package that happens to have an
  `out.slack` place sends nothing.
- The grant stands while the package declares the outbox and an iod reads the place it sends to.
  Installing the package without the entry, removing the package, or removing the iod takes it
  back. Installing the iod again grants the outboxes still declared for it.

The install refuses a `to` that no iod reads, a `from` sent twice, and `sends:` on a charter
with no address. [The out half](io.md#the-out-half) says what an iod does with an outbox.

**A charter can stand for a while.** `ttl:` says how long, as a duration. To try the review for
three days before it stays, install it with a ttl:

```tony
at: repos.viff.drift
ttl: 72h
rules:
- …
```

- The install says when the charter goes: its own time plus the ttl. At that time viff removes
  the package as `viff charter -r` removes it: its rules, levels, schedules and declaration, and
  nothing it wrote. A charter installed under its address is a package of its own, and stays.
- Like `reads:` and `sends:`, the ttl is the package's declaration, and each install of the file
  replaces it. Installing the file again starts the ttl over. Installing it without `ttl:` makes
  it stand until it is removed. Rules installed at the address on their own leave the ttl as it
  is.
- `viff charter` writes the ttl in the file, which installs back as it was written. It says
  when the charter goes in a note beside the file, as it says a rule is suspended.
- Anyone who installs a charter may give it a ttl, and nobody has to.

The install refuses two things:

| What the install is given | Why it is refused |
|---|---|
| a ttl that is not a duration | a ttl is how long the charter stands, such as `72h` or `30m` |
| `ttl:` on a charter with no address | baseline is not removed whole |

**A charter a task installs launches within the task.** A task installs a charter as the person
it runs for ([the viff system](../systems/viff.md)), and the charter stands after the task
ends. Every spawn among its rules is held within the task:

- its environment no wider than the task's, less `viff.charter-install`, so nothing a task
  installs installs charters;
- its autonomy no looser than the task's when it installs;
- the task's credential, named as the task's spawn named it, where the spawn spends one: a
  script spends none, and may name none;
- any runner.

The hold is on spawns. A rule's `patch` and `derive`, a write into an outbox among them, are the
person's own writes, as any charter's are, held by nothing the task was: a task given
`viff.charter-install` installs rules that write what the person may write, whether or not the
task itself has `viff.data-put`. A spawn's author who gives a task charter-install gives it
that.

The install and `viff charter --check` refuse a spawn beyond the task, and an attribute still to
be bound, such as `repo: $[subject.value.repo]`, is within where some value of it could be. The rule
records the task, and what the task could hand on when it installed it. At each firing the spawn,
bound, is held to that, after the task has ended too and whatever becomes of the task's record: a
firing that binds a repository the task never reached fails, with the reason in `err`. A task in a
scope installs in baseline, as everything a task does on viff is done. `viff charter` says which
task installed a rule in a note beside the file. A rule the person installs over the task's is theirs, held by
nothing the task was.

**One file is one charter, and a directory holds several.** Each file says where its charter
goes with its own `at:`, so the layout of the directory is free.

So `examples/comment-drift/` holds the two packages, `drift.tony` and `merge.tony`. One
`viff c -a -d docs/reference/examples/comment-drift` installs both, or neither.

<a id="an-install-is-a-request"></a>
**An install is one request, applied as one step.** `viff c -a` adds a request to a queue. The
queue holds every request to change a charter, in the order it arrived, and each has a number.
Viff takes the requests one at a time:

1. It checks the request against the charters as the requests before it left them.
2. It applies the request in one commit, or rejects it in one commit.

So the declaration, the levels and the rules of every file in the request install together or
not at all. A rejected request changes nothing, and there is nothing to put back. The command
waits for the answer. A refusal ends with
`nothing was installed: a charter request is applied as one step`
([strata](../strata.md#installing-and-the-order-it-does-not-depend-on)).

A removal and an uninstall are requests in the same queue. So no two changes to the charters
overlap, and each is checked against exactly what stands.

**Its levels are its own.** Each charter has one head record, by its address
(`mirror.trigger.head."repos.viff.drift"`), which names its rules and holds its levels. So two
packages may each declare a level of one name, and neither overwrites the other. `merge` declares
`reflected` for the git refs it selects. If `drift` came to select git refs too, it could declare
its own `reflected`.

The levels are not confined. The lowest level of a package owns the place that the package
*reads*. Its rules select from there and derive above it.

Because a package writes only inside its address, no derive crosses packages. So there is no
order across packages to define. Two packages may both declare a level 10, and the two levels
mean nothing to each other.

**Viff does not check whether packages read each other in a loop.** Suppose `a` reads what `b`
writes, and `b` reads what `a` writes. That is a feedback loop, and neither author can see it
in their own file. The install accepts it. One engine runs the rules of every charter, so
[the cycle throttle](../cycle-throttle.md) counts a chain of firings that runs from one package
into the other and back, paces it, and names the rules.

`viff charter` reads the charter at an address, as `viff data` reads the store at one. What
it prints is **the file that installs that charter**: the same keys, and `at:` naming the
address. So what you read is what you can keep, edit and install again:

```sh
viff charter repos.viff.drift > drift.tony    # the `drift` package, as its file
viff charter -a -f drift.tony                  # …installs it back where it came from
viff charter                                   # baseline's, which has no `at:`
viff c repos.viff.drift rules claim           # one rule by name, which also installs as it stands
```

```tony
at: repos.viff.drift
reads: [git]
rules: [ … the rules, in full, comments and all … ]
strata: [ … ]
```

Keys come out in one order, whatever order the file you installed wrote them in: `at`, `reads`,
`sends`, `ttl`, `rules`, `schedules`, `strata`. A key the charter does not have is left out.

`viff charter` prints the rules themselves, not their names. The charter is the program viff
runs, and a list of names would need another command per rule to show what it *does*.

**What a file cannot hold goes to stderr.** A rule that is suspended, installed by a task,
or has failed at a firing is marked there, and so is when a charter's ttl ends. Those are facts
about the running charter, not part of the file, and an install would refuse them. The charters
under the address are named there too:

```
note: under here: repos viff drift, repos viff merge — `viff c -d <dir>` writes every charter to a file of its own
```

No rule is listed as installed and waiting. A request is applied whole or rejected whole, so
every rule that is listed stands.

**A tree of charters is a directory**, one file per charter. `-d` writes every charter at or
under an address, and `-a -d` installs every charter file under a directory in one step:

```sh
viff charter repos.viff -d out/              # out/repos/viff/drift/charter.tony, …
viff charter -a -d out/                       # each at its own `at:`, all of them or none
viff charter -a repos.viff -d out/ --prune   # …and remove what out/ leaves out at and under repos.viff
```

An install adds and replaces by name, so a rule missing from the directory stays installed.
`--prune` makes the directory the whole truth under an address. It is still one request, and
one commit:

- A package with no file is taken down, as `viff c -R` takes it down: its rules are cancelled
  ([removing a package](#removing-a-package)).
- A rule, level or schedule missing from a file is removed from its package.
- Rules the directory keeps as they are go on running. They are not stopped and started again.
- Every file must be at or under the address.
- If the request is rejected, nothing is changed: no package was taken down.

**A rule that is installed never changes.** Each install of a rule that differs makes a new
*revision* of the rule, named by the number of its request: `review@12`. The charter's head
names the revision that stands.

- A rule applied again with the same content, by the same installer, gets no new revision. A
  file applied twice changes nothing.
- A [firing](../glossary.md#firing) reads the revision it started under for its whole life: its
  gates, its action and its hooks. So an edit to a rule does not reach work in progress. New
  firings start under the new revision.
- The new revision does not fire about a subject while a firing of the old one still holds it
  ([a rule holds its subject](action.md#a-rule-holds-its-subject)).
- Only the rule is fixed. A firing reads the subject, the permissions, the levels and the
  suspensions as they stand when each step runs.

**An install answers when its request is applied or rejected.** A rule that is applied stands
from that commit. It looks at what stands in the store then, and at every commit after.
Nothing is left arming behind the answer.

An install may wait a short time before it is applied. A new rule looks at everything that
stands, and each subject it matches becomes a firing. So the queue lets the engine work through
the firings it has before it applies the next install: 10ms for each firing the engine could
step, and 30 seconds at most. A removal at the front of the queue does not wait. Requests are
taken in order, so one behind a waiting install waits with it.

**`--check` asks what an install would do, and does none of it.** It takes `-d` or `-f`, as
`-a <address> -d <dir> --prune` would install them, and answers a verdict, `installs` or `refused`
with the install's own words, and for each package the rules and levels it would add, change,
remove, and the packages the prune would take away:

```sh
viff charter --check repos.viff -d out/        # verdict: installs, packages: […], pruned: […]
viff charter --check repos.viff -f drift.tony  # a directory holding this one file
```

The check tries the request in the queue without adding it, so the verdict is the install's
own. A spawn no runner offers is refused by the check, as the install refuses it. When the
runners are not up yet, `--runners-to-come` lets such a rule by and names it under `held`,
where the install would refuse it.

```sh
viff charter --check repos.viff -d out/ --runners-to-come
```

A check with `-f` is the check of a directory that holds that one file, the prune included: the
answer names what `-a repos.viff -d` with `--prune` would take from under `repos.viff`, which
`-a -f` never takes. So the check of `drift.tony` alone names `merge` among what the prune takes.
The file says its own `at:`, as a file in a directory does.

A refusal is the answer, not an error, so the command succeeds either way. What the check
cannot say is what the store answers on the day, which is the install's own.

`-d` lays the files out by address. That layout is a default, not a rule: the `at:` in each file
says where it goes. A directory laid out any other way, by project and with READMEs beside the
charters, installs the same. `--paths` lists every charter as one path per rule and level.

<a id="removing-a-package"></a>
A package is removed whole: its rules, its levels, its schedules, its declaration (what it
reads, what it sends, its ttl) and the grants on its outboxes. What the package *wrote* stays.
`viff data -rm` removes that.

```sh
viff c -r repos.viff.merge
viff c -R repos.viff                   # …and every charter under that address
```

**Removing a package cancels its rules.** The uninstall is one request. The commit that applies
it empties the package's head and marks every rule revision that stood there cancelled. From
that commit:

1. The rules fire about nothing more.
2. Each firing in progress is ended as cancelled. Its running task is asked to cancel, and its
   open question is withdrawn.
3. Where the firing's position has an `onCancelled`, its writes are made. Nothing else is
   written, and nothing more is started.

The command answers when the request is applied. It does not wait for the tasks to end. A task
whose runner does not answer the cancel is asked again until it ends.

`viff c -r` on a package with charters under it is refused, and names them. `-R` takes them
down too.

**Removing one rule does not cancel it.** `viff c -r <address> rules <name>` takes the rule off
its head. The rule fires about nothing more. A firing in progress finishes under the revision
it started under, hooks included. To stop a task of it, cancel the task
(`viff flow cancel -task <id>`).

**Two things a package does not confine:**

| Thing | Why a package does not confine it |
|---|---|
| a spawn | A task acts in the world, outside the store. What it may do there is its [environment](tasks.md#the-doer), held to its runner's ceiling, and its [autonomy](tasks.md#the-autonomy) decides each step. |
| viff's own records, such as the mirror of a task or a posed question | The engine writes them into [`viff`'s own part of the tree](entities.md). No charter may be installed there, and no charter may write there. |

## The charter is durable

The charter is records in the store, all under `mirror.trigger`:

| Place | What it holds |
|---|---|
| `queue` | how far the queue has been processed |
| `request.<n>` | what request `n` asked, and then its answer: applied, or rejected and why |
| `head.<address>` | the charter at the address: each rule's name and the revision that stands, the levels, the declaration, the last request applied there, and why the last rejected one was rejected. Baseline's head is `"."`. |
| `cancel.<n>.<address>.<rule>` | the mark that a rule revision is cancelled |

**A rule's content stays in the request that carried it**, at
`mirror.trigger.request.<n>.charters.<address>.rules.<name>`. A request's record is sealed:
nobody but the system may change or remove it. So what `review@12` says is what request 12
carried, for good.

**A rule acts as whoever installed it.** A request's record is sealed for whoever asked. A
rule revision acts as a principal of its own, `via:` the place of its content, and the
permissions resolve that principal to whoever the request is sealed for
([records](perms.md#records)). For the charter the deployment names, the owner is
`system:charter`.

A viff instance comes back running the program it stopped with, because nothing is put back at
a start. The rules that stand are the ones the heads name.

Everything else that a restart needs is durable in the same way.

| Thing | How it is durable |
|---|---|
| a task | it is mirrored |
| a firing, from the moment it is taken to the end of its last hook | its [firing obligation](../glossary.md#firing-obligation) record, which says where the firing is and what it waits on |
| the position of a sequence | on the firing obligation record |
| "one firing of a rule about a subject at a time" | the hold, a record by rule and subject |
| how far the engine has looked for matches | the engine's cursor |
| an open question | a record, with its ballots on it |
| an open selection | a channel, with its ballots beside it |
| a suspension, and an operator's hold on a task | records |

The engine keeps nothing in memory that decides anything. After a restart it reads these
records and takes each firing's next step, as it does at any other time. It looks at the
commits made while it was down in order, from its cursor.

**A rule is stored as structure, under the `!raw` tag.** `!raw` says *the tags beneath me are
data*. The store keeps the subtree as written, and runs no operator beneath it at any depth. The
store removes the `!raw` itself, so the rule lands with its own tags.
[A rule is stored under `!raw`](../design/reference-charter.md#a-rule-is-stored-under-raw) gives the reason.

Without `!raw`, a record that holds a rule would run the rule's own operators when it is
written.

The gain is that the record is the rule:

- The content of a revision is a document that you read field by field.
- Nothing has to parse the rule again to ask a question about it.

**A rule keeps the comments it was written with.** So the record carries the reasons, not
only the shape. The rule `review` in [The trigger](../trigger-model.md#the-trigger) reads back
with all three of its notes in place.

A comment belongs to the *value* it is written about. It stands above the value, or beside it on
the same line. Something must carry the comment: the type of the value, the field that holds the
value, or the codec of what the value sits inside. Together they cover a charter:

| a comment on | kept by |
|---|---|
| the rule, `action:`, `gating:`, `spawn:`, a gate entry | the value's own type |
| a `patch:` or `derive:` body | nothing needed: the value is stored as-is |
| `name:`, `stratum:`, `condition:`, `gates:`, `seq:`, a gate's `name:`/`mode:` | the *field* holding it. In this way a value whose own type cannot carry a comment still keeps it. |
| `subject:`, `on:`, `when:` | Condition's own codec, which is hand-written and so carries them by hand |

The two positions are one question asked twice, and viff carries both.
`name: review # the short name` reads back as it was written, and so does
`# what this rule is for` above it.

The exception is the fields of a spawn: `prompt:`, `agent:`, `environment:` and the rest. Viff
keeps a comment above or beside `spawn:`. It does not keep a comment on a field inside the
spawn.

**A comment above a list and one above its first entry are the same comment.** A block list
begins at its first element, and an object at its first field. So both comments belong to the
container: they merge, and come back together above it. Every entry after the first keeps its
own comment.

So a comment above `subject:` reads back in one of two places: above the condition when
`subject:` is written first, and beside the field when it is not. The text is kept either way.

```tony
gates:
# both of these merge onto the list…
- name: approval
  mode: ask
# …while this one stays with its entry
- name: security
  mode: ask
```

The same holds one level out, for a charter file that is a list of rules: a comment above the
first rule belongs to the file. To attach the comment to the rule, write it inside the item.

```tony
- # what this rule is for
  name: review
```

**A rule that is applied acts on what already matches it**
([the backlog](condition.md#the-backlog)). Nothing is restored at a restart, so a restart is not
an install: the engine goes on from its cursor, and acts on what arrived while viff was down.

Where viff was down for longer than the store keeps history, the engine cannot look at each
commit it missed. It moves its cursor to the head and records the gap. Then each rule looks
once at the state that stands, as a newly installed rule does. A condition that still holds is
seen. A change that came and went inside the gap is not.

**No charter runs in a scope.** A charter command with `-scope` is refused, and nothing is
changed ([scopes](scopes.md#the-charter-a-scope-runs)).

**The charter is a place in the store**, like any other. `mirror.trigger.*` and
`mirror.task.*` are the engine's own records. A rule reaches either only with a path that
names the place, so a rule does not react to its own records by accident.

The permissions records (`mirror.perms`) belong to the system, and no grant opens them to
anybody. So only the system's own charter can read them. Viff refuses at install a rule of
anybody else that names them, rather than installing a rule that matches nothing
([viff's own half](../perms.md#viffs-own-half)). A rule reads as its owner, all the way down.

## What an install does not check

An install refuses an unknown field of a rule or of a spawn, an unknown operator in a `value`
predicate, a spawn with no [latch](../glossary.md#latch), a spawn naming a runner, and a spawn no
runner takes as written: an agent no runner offers, or one whose every runner refuses a setting,
a system, an environment beyond its ceilings. It accepts each of these:

| What the rule holds | What happens |
|---|---|
| a key spelled wrongly inside `patch:` or inside the `value` of a `derive` | Viff writes the key as spelled. The keys of a payload are yours. |
| an expression that names nothing, such as `.[subject.valeu.x]` | The patch is skipped, and the firing goes on. The rule gets `trouble`. |
| a spawn whose `runner:` was removed after the install | The patch of the action lands, and the task fails at once: `viff task` shows `status: failed` and the reason in `err`. The rule gets no `trouble`. |
| a condition over a place that the rule's owner may not read | The rule selects nothing, and nothing reports it. A rule reads the store as its owner does. |

In the second row the patch is not made, so the subject still matches, and the rule fires again
at the next commit that changes the subject. Read the rule's `trouble`
([when a rule does nothing](../trigger-model.md#when-a-rule-does-nothing)). In the third row the
subject is already past the latch, so the rule does not fire for it again. Give the action an
`onFailed` hook, which writes a state you can see.

## Why it is this way

The reasons for this design are in [reference-charter.md](../design/reference-charter.md), in the repository.
