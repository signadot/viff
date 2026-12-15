# linear-issue

The `linear-issue` system is the issues of a Linear workspace. Each verb is a call that the
runner makes to Linear with its own credential. The task never has the credential. A runner
without one offers none of these verbs.

## What a charter sees

`iod linear` writes each team that its credential can see into the store: the team's issues,
its cycles and the projects it owns.

| Address | What it is |
|---|---|
| `linear.<KEY>.issue.<KEY>-<n>` | an issue: its title, `state` and `stateType`, priority, assignee, labels and url |
| `linear.<KEY>.cycle."<n>"` | a cycle: when it starts and ends |
| `linear.project.<uuid>.owners.<KEY>` | a project, one node for each team that owns it |

A rule reacts to an issue as it reacts to any data. Match on `stateType`, Linear's own word
for the kind of state, rather than on the state's name:

```tony
condition:
  subject:
    path: "linear.ENG.issue.*"
    value: {stateType: started, assignee: null}
```

[iod linear](../reference/iod.md#linear) has the flags and the whole payload.

## What a charter writes

A comment. With `-out`, the iod carries a rule's write back to Linear: it comments on the issue
that a rule names under `linear.<KEY>.out`
([the out half of linear](../reference/iod.md#the-out-half-of-linear)).

## What a task can do

A task gets Linear from its runner, when the runner holds a credential, and from its environment:
a `linear-issue` block gives the verbs, its shapes the teams or issues. Linear is not a checkout,
so the block names no repository. The autonomy decides each call by the team or the issue:

```tony
spawn:
  agent: {name: viff}
  environment: {systems: {network: {mode: open}, linear-issue: {create: {team: ENG}, comment: {}, close: {}}}}
  prompt: "Read $[subject.ref] and file the follow-ups it names in ENG."
  autonomy:
  - {match: {system: linear-issue, verb: create, team: ENG}, then: allow}
  - {match: {system: linear-issue}, then: ask}
  - {then: allow}
```

| Tool | What it does | Step |
|---|---|---|
| `linear-issue-create` | creates an issue in a team, named by its key, with a title and description; the task reads back the identifier (`ENG-42`) and url | `linear-issue.create`, with `team` |
| `linear-issue-update` | changes an issue, by its identifier: its title, its description, or both. What it does not name stays as it is, and an update that names neither is refused. | `linear-issue.update`, with `issue` |
| `linear-issue-list` | reads a team's open issues, by the team's key, most recently changed first: each one's identifier, title, state, priority, labels, assignee, and when it last changed. Open is every state that is neither completed nor canceled. It reads the first 500 and says so. | `linear-issue.list`, with `team` |
| `linear-issue-read` | reads one issue by its identifier: its state, priority, author, assignee, labels, project, cycle and parent, its description, and every one of its comments, oldest first (the reverse of the order Linear lists them in, so comments made in the same second keep one order on every call), each with its id and, for a reply, the comment it replies to; a comment or an issue an integration wrote names it (`Docker Scout (bot)`). As much as fits is held whole, the newest comments first, and the rest named by id. It also takes `part` (`description`, `comments`), `after`, `before`, `limit`, `comment` (a comment's id) and `offset`, as `github-read-pr` does ([how much a read holds](github.md#how-much-a-read-holds)); a comment of another issue is refused, naming it. | `linear-issue.read`, with `issue` |
| `linear-issue-comment` | comments on an issue, by its identifier | `linear-issue.comment`, with `issue` |
| `linear-issue-close` | closes an issue, by its identifier: the issue moves to its team's completed state | `linear-issue.close`, with `issue` |

Every verb is a step, the reads too: what Linear holds is not the task's until it is read, and
an autonomy row can keep a task from it. A title, a description and a comment are other people's words,
and they come into the task's context as written, indented, and composed to the doer's result
budget as GitHub's are ([github](github.md#how-much-a-read-holds)); a read's arguments are not
of its step. In an autonomy row or a shape, `team` is the team's key
and `issue` is the identifier, as a person types them, so `list: {team: ENG}` gives one team's
list and `read: {issue: !glob "ENG-*"}` that team's issues.

An issue is acted on by its identifier as it is now. Linear answers for a uuid, and for the
identifier an issue had before it moved to another team, with the issue under its present
identifier; the step was decided on the name the task gave, so `update`, `read`, `comment` and
`close` refuse such a name and say the identifier the issue has. An issue or a team that is not
there, or that the credential cannot see, is a refusal too, which the task plans again on. A script calls the same tools with `viff-call-tool`, and the
same environment and autonomy rows decide them.

## Where the credential lives

**The iod** needs `LINEAR_API_KEY`. Its value is the `Authorization` header as Linear takes it:
a personal key alone, or an OAuth token as `Bearer …`.

**The task** holds no credential. The runner makes each call with its own credential, in the
same form: `LINEAR_API_KEY`, or a secret of its [secret
store](../reference/runnerd.md#the-secret-store) where its configuration names one
(`secrets: {dir: /secrets, systems: {linear-issue: linear}}`), which is read at each call, so a
rotated key is the next call's. The runner offers the system where a doer's ceiling in its
configuration names it and the credential is there; without it, the runner starts with the
system closed, and a spawn that needs it is refused where it is written. The iod and the runner
may hold one credential or two.

**The operator** sets a limit on what any task may do, in the runner's configuration, under each
doer whose tasks may use it:

```tony
agents:
  claude:
    systems:
      linear-issue:
        ceiling: {create: {team: ENG}, comment: {}}
```
