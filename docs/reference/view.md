# viff view

`viff view` draws [charters](../glossary.md#charter) as a flow in a browser: what starts each rule,
whom it asks, what it runs, and where each outcome leads. When it reads a running viff, it also shows
how far each subject has got.

```sh
viff view                          # every charter the viff runs, live
viff view release                  # only the charters at and under an address
viff view --file release.tony      # a charter file, before it is installed
```

| Flag | Default | What it sets |
|---|---|---|
| `--port` | `9799` | the port of the page. `0` takes a free one. |
| `--file`, `-f` | | a charter file to draw instead |

It prints the address of the page. It finds the viff, and who you are, as every `viff` command does.

It reads and never writes. For a question that waits, the page shows the `viff question` command for
each answer. The command acts as whoever runs it. The page listens on this machine alone, because
whoever opens it sees what the person who started it may see. Another account on the same machine can
open it too.

`viff tui` draws a charter's rules in the terminal, one by one. `viff view` follows what a rule writes
into the rules that read it.

## What it can and cannot say

The flow is read from the charters alone, and no rule is run. One rule leads to another where what it
writes satisfies the [condition](condition.md) of the other: its subject, its `on` or its `when`.
Where that turns on a value that is only known when the rule fires, or that another rule may have
changed meanwhile, the arrow says what it turns on.

It does not follow a write that reaches the store any other way, such as `viff data --put` in a
script or a write by an [iod](iod.md). A rule that only such a write starts is drawn as a start of its
own. In a circle of rules that nothing else leads into, the first rule is drawn as the start.

- Viff asks the questions of one rule at the same time. They are drawn one after another.
- A step from another charter is drawn beside the ones it leads to, with that charter's name.
- When a subject goes round again, the page shows the latest time each step was taken, and leaves out
  the steps of the earlier round that this one has not reached yet.
- A task that waits for permission of its own to run is shown as running.

The page keeps the 50 newest subjects of each charter. It reads tasks and questions every 2 seconds
while it is open, and the charters every 10 seconds.

## Changing the page

The page is built from `web/flow` into one file, `internal/flowview/page.html`, which `viff` embeds.
After a change, run `make flow-page` and commit both. `make check-flow-page` fails if they differ.
