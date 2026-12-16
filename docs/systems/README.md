# Systems

A system is a set of verbs that a runner performs for a task: push to a repository, comment
on an issue, post to Slack, run a command with a secret. The task calls a verb, and the runner
makes the call, with its own credential where the verb needs one. The task's environment, its
autonomy and the runner's ceiling decide each call.

Most systems stand for something outside viff: a repository, its issue tracker, a forge,
Linear, Slack. Some are what a task does inside its own run ([files, commands and
agent](inside.md)), and the [viff system](viff.md) is viff itself, acted on by a task as the
person it runs for would.

Some outside systems are also connected to the store, by an [iod](../glossary.md#iod). The iod
writes what the system holds into the store, where a charter reads it, and carries what a
charter writes back out to the system: a comment, a tag, a message. So a charter and a task
meet such a system in two places ([basic concepts](../concepts.md#what-viff-is-made-of)). An
iod is not part of what makes something a system, and most systems have none. The list under
the table below says which have one.

Viff keeps one document for each system, at `mirror.systems.<name>`. The document names the
system's verbs and the params of each verb:

```sh
viff d mirror systems git-issue
```

A verb is written three ways, one for each reader:

| Spelling | Example | Who reads it |
|---|---|---|
| the tool, `<system>-<verb>` | `git-issue-push` | the task that calls it: an agent, or a script with `viff-call-tool` |
| the step, `<system>.<verb>` | `git-issue.push` | the task's environment, which gives it, and its [autonomy](../glossary.md#autonomy), whose autonomy rows match it by its params |
| the autonomy row, `{system, verb, <params>}` | `{system: git-issue, verb: push, repo: github.com/acme/app}` | the author of a spawn, and the operator who writes the runner's [ceiling](../glossary.md#ceiling) |

A task's events and its questions name the step and its params. So you can see what the task
called, which autonomy row decided it, and what happened.

## A block gives verbs

A spawn's `environment.systems` gives a task what it may do, one block per system (or per
repository, for the systems that name one). A block names the verbs it gives, each with its
shapes: `git: {repo: acme/app, fetch: {}, push: {ref: !regexp "^refs/heads/viff/"}}`.

**A block that names no verb gives every verb of its system, any call**: `files: {}`,
`question: {}`, `git-issue: {repo: acme/app}`. Once one verb is written, only the verbs written
are given: `git-issue: {repo: acme/app, pull: {}}` gives `pull` alone. The network is apart:
`network: {mode: open}` is its mode, and under `allow` its `tcp-client` shapes name the hosts.
One verb comes with less than all of it: a verb's document can say what of it a block naming no
verb implies, and `github`'s `review-pr` comes as `{event: comment}`, so an approval is given only
by naming `review-pr` ([reviews](github.md#reviews)). And one does not come at all: `github`'s
`merge-pr` is given only by naming it ([merges](github.md#merges)).

A runner's ceiling is written the same way, and an empty ceiling block allows every verb of its
system, whole: what a verb implies is a block's, not a ceiling's. A `git` block can be written empty too, and then gives every push, forced or deleting,
of any branch; a charter that ships writes its git push shapes instead.

The table below is generated from the system documents in `pkg/systems` — the same ones viff
serves at `mirror.systems.<name>` — so the verbs are always what the code honours, not a second
copy that can fall behind it. Each system's page says which iod backs it, or why it has none.

<!-- gen:systems-table -->

The iods ship for `git`, `git-issue`, `github`, `github-issue`, `linear-issue` and `slack`;
`secret`, `mcp`, `pkg`, `viff`, `question`, `files`, `commands` and `agent` are performed by the
runner itself, and `network` is the connections a run opens through its runner's proxy. The
runner uses its own credential, and stays within the ceiling its configuration puts over each
system ([the viff runner](../reference/runnerd.md#configuration)).

## What a task lacks

Three of the systems exist for what a task's image and its own hands do not give it, and they are
one design read three ways. A tool the image does not carry is [`pkg`](pkg.md)'s: the runner
installs it into the task's read-only prefix, and the tool then runs inside the task, as the
task's own. A command that needs a credential is [`secret`](secret.md)'s: the runner runs it
once, in a sandbox of its own, with one secret of its store, which the task never holds. A remote
service's tools are [`mcp`](mcp.md)'s: the runner calls them with the server's credential, and
the task never reaches the server. In each the task only asks; the same environment, autonomy and
ceiling grammar decides; and the trust is the runner's, never the task's — the [secret
store](../reference/runnerd.md#the-secret-store) under `secret` and `mcp`, and for `pkg` the
signed index of the repositories the operator names, so that system holds no credential at all.
None has an iod: these are what a task does, decided as it is done, not something viff watches.
