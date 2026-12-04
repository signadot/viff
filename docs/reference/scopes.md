# Scopes

A scope is a private copy of the [store](../glossary.md#store) for one party: a developer, a
sandbox, a trial. A write in a scope lands in the scope. It does not touch
[baseline](../glossary.md#baseline), the store everybody shares. A read in a scope sees the
scope on top of baseline. So your changes and your flows stay apart from other people's work.

<a id="scopes"></a>
## Using a scope

Every client command takes `-scope <name>`. Without it, the command works on baseline. A scope
is a copy-on-write overlay:

- a read sees the scope on top of baseline;
- a write lands in the scope, and baseline does not change.

A scope exists from its first write. Nothing creates one ahead of time.

```sh
viff data -scope me demo x 1 -put '{k: v}' # in the scope only
viff data -scope me demo x 1                # the scope: there
viff data demo x 1                          # baseline: not there
viff watch -scope me                        # the scope's changes, baseline's beneath
```

An operator drops a scope with `POST /scope/delete?scope=<name>`. That removes every write of
the scope in one step. Before it does, viff stops what the scope started:

1. its sources stop;
2. viff cancels every live task that it launched in the scope.

How the store makes a scope is in [scopes.md](../platform/scopes.md), in the repository.

## The charter a scope runs

**No charter runs in a scope.** One engine runs the rules of every charter, on the store that
everybody shares. So a scope has no charter of its own, and the rules of baseline do not act on
what a scope wrote.

Every charter command with `-scope` is refused, a read included, and nothing is changed:

```
scope me: a scope has no charter on a server that runs rules as records; nothing was changed
```

The same refusal answers `viff flow` with `-scope`, for the listing and for a suspension. A
task run by hand in a scope (`viff task run -scope me`) still runs. It is not listed as a flow.

<a id="what-a-scope-owns"></a>
## What a scope owns

A scope has two halves, and they layer in two different ways.

**The world is copied.** The data a charter is about, under `demo`, `git`, `notes` or any
other place, use the copy-on-write overlay ([using a scope](#scopes)).

**The program is referenced.** Rules, tasks, gates and flows are records in the store. A scope
owns what it created:

- the tasks that `task run -scope` started;
- the gates that those tasks raised.

Everything else the scope can see belongs to baseline. The scope reads that record through the
overlay ([the program of a scope](../platform/scopes.md#the-program-of-a-scope), in the
repository).

So a write of the [control plane](../glossary.md#control-plane) in a scope reaches only what the
scope created. These are the control writes: `task cancel|say|autonomy` and
`question <id> --answer`. A suspension is not a scope's ([control](../control.md#scopes)).

Viff **refuses** a control write in a scope that names something the scope did not create. The
refusal names the scope that holds it, and baseline is the scope with no name:

```
task review@demo.pr.1@12.4480 is baseline's; scope me did not create it — act on it without --scope
```

The same holds from baseline: a task that a scope started belongs to that scope, and baseline
cannot cancel it without naming the scope.

Viff does not refuse `task run -scope me`, because creating is what makes a thing the scope's
own.

**Grants are copied, like the world** ([permissions](../perms.md#scopes)).

## Why it is this way

The reasons for this design are in [reference-scopes.md](../design/reference-scopes.md), in the
repository.
