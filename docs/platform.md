# Platform docs

These pages are for somebody who runs a viff instance, extends it, or changes it. They are read in the
repository, and the site does not publish them. Somebody who uses viff (writes charters, runs
tasks, answers gates) starts at [the docs index](README.md).

## Run a viff instance

- [What a deployment is](platform/deployment.md): the store, viffd, the runners and the iods,
  and the knob or setting each kind of deployment, Kubernetes or local, fills them in with.
- [Starting a viff](reference/up.md): `viff up`, its flags, and the config file.
- [Platform commands](platform/commands.md): `up`, `down`, `runner`, `io` and `resolver`,
  and the smoke test.
- [A viff instance on your machine, with Claude](platform/local-viff.md): the store, viffd and a runner
  offering claude, as pitchfork daemons, with Claude Code reaching it over MCP; Linux and macOS.
- [Runners](runners.md): where work runs, and what removing a runner does to the work on it.
  The surface is [reference/runners.md](reference/runners.md).
- [Where a task runs, walked](platform/runners-walk.md): a remote viff, and a runner you
  install, one command each.
- [Kubernetes deploy](../deploy/README.md): build the image and run viff on a cluster.
- [Permissions on the platform](platform/perms.md): the `system:` parts, the root and the
  config, the seed, and how installed things get their records.

## Build a runner, a resolver or an iod

- [Build a runner and an iod](platform/build-runner-and-io.md): the smallest runner and the
  smallest iod, with every step.
- [Seams](seams.md): the eight places that can be a network, and which side opens each.
- [Task control](task-control.md): the contract a runner serves.
- [Attached resolvers](attached-resolvers.md): a service that answers gates. The surface is
  [reference/resolvers.md](reference/resolvers.md).
- [Iods](io.md): connectors: reflecting git, Slack and Linear in, and acting back out. The
  surface is [reference/io.md](reference/io.md), and the iods viff ships are in
  [reference/iod.md](reference/iod.md).
- [Examples](reference/examples/README.md): a runner, a coding runner and an iod to
  copy and change.

## How viff is built

These pages say why a part is shaped the way it is.

- [Architecture](platform/architecture.md): the parts of viff, the task seam, the data and
  failure model, the extension points and the deployment.
- [How rules run](platform/engine.md): the queue and rule revisions, the firing obligation
  record and the reconciler, a task's record, and how each is known to be right.
- [Change events](change-events.md): why `Op` is `set`/`delete`, and what the entity grain
  costs.
- [The store](reference/store.md): what the store guarantees.
- [The cycle throttle](cycle-throttle.md): how a runaway across rules is caught at runtime.
- [External tasks](external-tasks.md): how the task seam was chosen.
- [Deployment and steering](deployment-and-steering.md): why control is not a store write.
- [Platform glossary](platform/glossary.md): the terms of running, extending and changing
  viff.
- [Control on the platform](platform/control.md): the routes of a hold, and what a
  suspension does to rules.
- [Scopes on the platform](platform/scopes.md): docd, logd and the engine of a
  scope.
