# Deployment and steering

One rule shapes the surface of viff: *steering outranks observation*.
[Steering](glossary.md#steering) is acting on work in progress. An intervention that arrives
late has failed. [The tutorial](tutorial/tasks.md#steering) shows steering from the operator's side.
This page explains why viff is built this way.

## Two planes

Everything coordinates through the [store](glossary.md#store), but not everything is
coordination. Viff separates two kinds of work:

| Kind | What it is | How it travels |
|---|---|---|
| *Data coordination* | Actions write entities, and [rules](glossary.md#rule) react to them. | Through the store. It may lag: it is eventual, queued and recoverable. |
| *Control* | Holding a run, cancelling it, answering a gate, changing the [autonomy](reference/tasks.md#the-autonomy) of a task, or sending an instruction with `say`. | Not through the store at all. |

What an operator can stop, and for how long, is in [control](control.md).

**Control is separate from observation of the store, and viff serves it first.** An
intervention is never a store write. The surface shows the same split: the control endpoints
are separate from the read endpoints, so an operator cannot steer by writing.

"Coordinate through the store, with no orchestrator" suggests a different design. In that
design an intervention is a store write: a command entity that something reacts to. Then the
intervention travels on the one channel that it must outrank. It waits in the queue behind the
backlog. Under load, the bounded buffer of the store can drop it. The operator would act, and
nothing would happen. For this reason viff makes the split explicit.

## A hold costs a cursor, not a buffer

A flow that waits at a gate nobody has answered must not collect a growing backlog of unread
changes. An engine that is paused must not either. Neither does, because observation follows a
revision cursor. Every change carries a `Rev` that only increases. A consumer keeps only the
highest `Rev` that it has processed. It catches up with `Since(cursor)`, and it holds no
buffer. A [hold](glossary.md#hold) costs one int, however long it lasts.

The revision cursor makes a dropped event safe:

- `Observe` is a hint with low latency. It may drop events under backpressure.
- `Since` is the source of truth. A drop becomes a gap in the cursor that viff replays. It is
  not a silent loss.
- A hold and a resume, a long gate and dropped events all recover in the same way.

`TestDropRecoveryViaReplay` checks this. In the test, a pause that lasts longer than the live
buffer drops events, and all 300 changes still dispatch on resume.

The cursor is also the only model that works when the store is across a network. A client
cannot hold a buffer on the far side of a network.

## Where it is enforced

| Where | What viff does |
|---|---|
| The task runtime | A [boundary](glossary.md#boundary) serves control before the next action. Cancel beats pause, and pause beats say. The read plane sends and does not wait, so it can never block control. |
| Gate resolution | Viff *observes* a pending gate through the store, because `mirror` projects it. Viff *answers* the gate out of band, through the [resolver](glossary.md#resolver). Firing runs off the observe goroutine, so a gate that waits for a person does not stall observation. |
| The engine | A suspension and a cancel are records in the store. The engine reads them each time it looks at a firing, before it takes the firing's next step: cancelled first, then suspended, then the step. Every step is a commit that is conditional on the suspensions and the cancel mark as the engine read them. So a suspension that lands between the read and the commit stops the step, and an operator can halt a runaway flow however much the engine has to do. |

At the surface, control of a task is per [scope](glossary.md#scope). A steer with `-scope`
reaches the tasks that scope started and nothing inherited. When it cannot reach the work, it
says which scope holds the work. It does not steer baseline from a scope, or a scope from
baseline. No charter runs in a scope, so a suspension is baseline's. What a scope owns
is in [scopes](reference/scopes.md#what-a-scope-owns). That page also says why a control
write cannot be copy-on-write, as a write to the world is.

A [suspension](glossary.md#suspension) has a durable record, and so has an operator's hold on
one task. Neither takes effect by being observed on the stream of changes:

- Every suspension is a record under one place in the store.
- Each step the engine takes for a firing is a commit that requires that place to be exactly
  what the engine read.
- So no step lands for a firing after a suspension that covers it has landed.
- Viff refuses, at install, a rule that writes a suspension record, because no table would see
  that write.
- The table loads in the first phase of a restart. That is before viff attaches tasks again or
  restores the charter. Until the table loads, it holds everything.

The reason for the last point: a suspension that failed open on a restart would resume work
that somebody stopped on purpose ([control](control.md),
[control](control.md#suspending)).

## What runs where

`viff up` runs the engine, the task runtime and the HTTP surface in one process. It either
starts logd and docd as child processes or attaches to a docd that is already running.
Everything else is a client of that process.

The pieces can be split into separate services behind the interfaces that they use today:

- The store is reached through a client. It is not embedded.
- The task runtime is an HTTP control plane and read plane.
- [Task control](task-control.md) runs a task on another machine.

So a split is a change of deployment, not a new design.

Next: [the reference](reference/README.md#commands) for the commands of this design, and
[scopes](reference/scopes.md) for how a developer works beside a running viff instance without touching it.
