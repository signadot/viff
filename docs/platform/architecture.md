# Architecture

This page describes the parts of viff, how they fit together, and how viff handles data and failure.

## Components

`viff up` runs these in one process. Each is a package behind an interface, so each can
become a service of its own without a change to its callers.

```mermaid
flowchart TB
  cli["cmd/viff (CLI)"]

  subgraph viffd["viffd.Server"]
    direction LR
    obs["observation plane<br/>watch · get · list"]
    ctl["control plane<br/>question approve · flow steer · task control"]
  end

  store["entity.Store<br/>(logd/docd)<br/>Write(conditional) · Get · watch"]
  trig["trigger<br/>charter queue · reconciler of firings<br/>gate registry"]

  subgraph run["task control — how a task RUNS"]
    direction TB
    local["local<br/>runnerd, in-proc"]
    remote["remote<br/>client.HTTP"]
  end

  rt["task runtime (task, pkg/runner/runnerd)<br/>Task · Supervisor · Autonomy · Event stream · gate registry"]

  cli -->|"HTTP"| viffd
  obs --> store
  ctl --> trig
  ctl --> run
  trig -->|"spawn"| rt
  run --> rt
  rt -->|"mirror (task → entity)"| store
```

**`entity`** is the store. It has one write. A write merges a value in at a place, which is a
whole entity or one field inside it. The write carries preconditions, and the store checks
them with the write in one step. Creating, updating, changing a field, removing a field and
claiming an address are all this one call, with different arguments. `entity.Modify` builds
compare-and-swap from it.

`Get` reads one address and `List` reads many. `Observe` is a fast hint, and it may drop
events. The source of truth is the replay, `watch … since=<rev>`, which reads from a cursor.
Every event carries the entity as it was at its commit. logd and docd give the store
durability and copy-on-write scopes. See
[change events](../change-events.md).

**`trigger`** is the engine that reacts. It has two parts, and each is a loop over records in
the store.

- **The queue** (`internal/trigger/queue`) takes the requests that change a charter one at a
  time, in the order they arrived. It checks each against the charters as they stand, and
  applies it or rejects it in one commit. A rule that is applied never changes: an edit makes a
  new revision of it.
- **The reconciler** (`internal/trigger/obligation`) looks at the store's commits in order,
  from a cursor it keeps in the store. Where a rule that stands matches a subject, it takes a
  firing: one record, the firing obligation record, which says where the firing is and what it
  waits on. Then it looks at each record and at the world, and takes the record's next step.
  Every step is one conditional commit.

The engine keeps nothing in memory that decides anything. A crash changes nothing, and a
restart has no path of its own: the engine reads the records and goes on. A spawn is hosted
through task control and mirrored back into the store.

The designs are in `internal/trigger/OBLIGATION-RECORD.md` (the firing obligation),
`RULE-REVISIONS.md` (the queue and the revisions) and `TASK-RECORDS.md` (a task's record), in
the repository. Each design has a model, in `internal/trigger/design/firing` and
`internal/trigger/design/revisions`, written with `internal/lp` and searched whole. A test in
each package, `TestTheCodeDoesWhatTheModelDoes`, walks the real code against the real store
along the model's runs. By default it walks a sample; `VIFF_MODEL_EVERY_RUN=1` walks every
run. The long story of the repo-charters charter, twenty steps over a dozen candidates, takes
nine minutes and runs with `VIFF_LONG_SCENARIOS=1`.

**`task`** is the task runtime. A `Task` runs a *driver*: the viff agent's loop, a script, or
one you write. A `Supervisor` governs it: a step outside the task's `Environment` is refused,
and the rows of its `Autonomy` decide the rest, the last deciding a step that no other matches. The task emits a stream of events. The stream has a cursor, keeps a
bounded number of events, and can be resumed. The task posts its gate decisions to a registry.

**`pkg/runner/runnerd`** hosts a runner's tasks. `runnerd` serves it over HTTP, with each task in a
process of its own under bwrap, and `viff up` starts one beside itself as its local runner; a
test serves one over HTTP (`pkg/runner/runnerd/runnerdtest`). **`pkg/runner/runnerd/viff`**, **`codex`** and **`claude`** are the agents: viff's own, and
two foreign CLIs gated inside the run. **`pkg/runner/runnerd/stock`** is the runner viff ships,
running the agents its configuration names and scripts.

**`mirror`** writes a task's state onto its entity, `mirror.task.instance.<id>`. It writes the
status, a preview of what the task said, the last tool output, the final `result`, the
`cursor` to resume from, and the `runner`. It writes one way only.
It is an index, and it does not keep the transcript.

A task that a rule starts has its firing in its id, so a rule that fires again starts a task
with a new id. A task run by hand again under one id is a new run, and the instance holds the
latest run. Each run also writes `mirror.task.run.<id>@<occurrence>`
([tasks](../reference/tasks.md)). Ask the instance what the work is doing now. Ask the runs what
happened before.

**`viffd`** assembles the parts and serves HTTP. It owns *scopes*: each scope is a
copy-on-write view of the store. One engine runs the rules of every charter, on the root store;
no charter runs in a scope. At
start it reconciles the tasks a previous run left: it resumes some and orphans the others.

**`runner`** is how a task runs outside the viff process. It is described below.

**`iod`** reflects external state into the store: Git, GitHub and the others, each writing the
place it owns. See [iods](../io.md).

## Design decisions

### The engine reacts to a durable store with a cursor

The store is the truth. The stream of changes is a cursor into the store. `Observe` may drop
events under load, because it is only a signal to look. Correctness comes from the replay,
`since=<rev>`. So a reader that waits a long time costs a cursor, and not a buffer.

A write that may conflict states its precondition, and the store checks it with the write.
For this reason the engine, a restarted viff, and a second reader all reach the same state
without coordinating.

### Observation and control are separate planes

A read may be late. Steering may not. Steering is `question approve|deny` and
`flow suspend|resume|say|cancel`. It travels out of band and is served before observation. It
never travels on the stream of changes.

An intervention that waits behind a backlog of observations arrives too late. With two planes,
you can always stop a flow in time. See
[deployment and steering](../deployment-and-steering.md).

### How a task runs is a seam

A *seam* is a boundary between two parts that can become a network connection.

`task.Runner` has `Spawn`, `Attach` and `Ref`. `Spawn` and `Attach` return a `task.Handle`,
which has `Subscribe`, `Pause`, `Resume`, `Cancel`, `Steer`, `SetAutonomy` and `Result`. The
engine drives every task through the handle. It never touches the runtime directly, and no
local path has special rights.

Three implementations stand behind the seam.

| Implementation | What it is |
|---|---|
| local | the `runnerd` daemon embedded in the viff process, reached by a Go call |
| remote | `client.HTTP(baseURL)`. It drives another viff instance or host over HTTP: `GET /tasks`, `GET /tasks/{id}/events?since=N`, and control POSTs. |

The seam is the same for both. So `viff task get/attach/cancel/say/approve` works for a
local and a remote task. See [task control](../task-control.md).

## Data and failure model

**Addresses and cursors.** An address is a path in one tree, and a path may have any length.

| Address | What it names |
|---|---|
| `demo.pr."1"` | a node |
| `demo.pr."1".labels.urgent` | a node inside that node |
| `viff-dev.drift.head.abc` | a node that a package derived |
| `demo.pr` | the node that holds the pull requests |
| `demo.pr.*` | the pull requests |

The segment `mirror` at the front of viff's own records is a segment like any other.
[Entities](../reference/entities.md#addressing) gives the grammar, in both of its spellings.

A revision of the store always grows, and the numbers have gaps. Viff treats a revision as an
opaque cursor. The event stream of a task has a cursor of its own, for resuming. Nothing
assumes that the numbers are dense, and every reader catches up with `since`.

**Scopes.** A scope is a copy-on-write overlay. A read sees the scope on top of baseline. A
write lands in the scope only. Your own work and your flows in progress live in a
private scope. The scope is isolated from baseline and from other developers, and one
`DeleteScope` removes it.

A scope holds a copy of the world. It does not hold a copy of the program: tasks and gates
are referenced, and no charter runs in a scope. So a scope steers and answers the tasks it
started, and viff refuses the rest. A grant made in a scope governs that scope alone
([what a scope owns](../reference/scopes.md#what-a-scope-owns)).

**The charter is durable.** A charter is records: each request that changed it, with the rules
it carried, and a head that names the rule revisions that stand. Nothing is installed again at
a restart. The engine goes on from its cursor, so viff acts on a change that arrived while it
was down. See
[the charter](../reference/charter.md#the-charter-is-durable).

**Resume, not orphan.** At a restart, `viffd.reconcileTasks` looks at each task that had not
ended.

- If the work outlasted viff, for example on a remote runner, viff attaches to it again. It
  replays the events, so it learns of an end that the task reached while viff was down.
- If the runtime was in the viff process, it ended with the previous run. Viff marks the
  task orphaned.

The open questions of a task follow the task. A resumed task keeps its questions on the
docket, and they can still be answered. The questions of an orphaned task are settled and
leave the docket.

**Compare-and-swap at every write that may conflict.** A store write carries its
preconditions, and the store checks them with the write in one step (docd's `PatchIf`). The
mirror adds one more: **terminal once.** The first writer of a terminal status wins, and a
later report changes nothing.

## Extension points

| Point | What you supply |
|---|---|
| Driver | how a task decides what to do next: the viff agent, a script, or your own `Next` |
| Task control | where and how a task runs: a Kubernetes Job, a lambda, another viff instance |
| Store | logd and docd, or anything that implements the `Store` interface |
| Iod | a program that reflects an external system into a place it owns in the store. You deploy it and install it ([iods](../io.md)). |

An iod is not a *docd controller*. A controller serves bytes that somebody asks for. An iod
writes facts that something reacts to ([iods](../io.md#a-source-is-not-a-docd-controller-and-cannot-be)).

## Deployment

`viff up` runs the engine, the task runtime and the HTTP server in one process. It starts
logd and docd as child processes, or it attaches to a docd that is already running.

The store, the engine (`viffd`) and the task runtime (`task`) can be separate services behind
the same interfaces. Task control already lets a task run on another machine.

[Seams](../seams.md) says which seams can be a network connection, and which side opens each
connection. The side that opens it decides what the seam is good for. It is also why two
seams that carry nearly the same payload in opposite directions must both exist.
