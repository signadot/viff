# Viff

Viff is a shared space where a team's software delivery work runs: agents, scripts and people
in one viff instance, and the team decides how much of the work runs without asking.

Viff watches the systems the work lives in: a git repository, GitHub, Slack, Linear, an issue
tracker. When something there changes, viff does what your rules say. It starts an agent on a
checkout, opens a pull request, posts a message, or labels an issue. Before a step that matters,
it asks the people the rule names, and nothing happens until they answer.

Viff is not a programming language, and it is not an agent. It is a small runtime. It
coordinates the agents and tools you already have, under rules you write, and it keeps a record
of every decision. The rules are the same for one agent or for many.

One viff instance is shared by a team or an organization. Everything in it is done under a name, a
person's, an agent's or a runner's: a write, a task, an answer, each says who. A question goes
to the people it names, and they answer from wherever they are: the CLI, Slack, a pull request.
A task one person started is visible to everyone who may read it, and whoever holds control over
it steers it. Viff is not a personal automation, and no one person is its orchestrator.

## [Basic concepts](concepts.md)

The four things you work with, data, charters, tasks and asks, and the parts of viff that run
them. Read this first.

## [Tutorial](tutorial/README.md)

The four parts of viff, a page each: data, questions, tasks, and the charters that put them
together. It runs on a viff instance on your own machine, standing in for the shared one.

## [Viff as groundskeeper](groundskeeper.md)

Viff looks after a repository on its own, from charters kept in the repository.

## [Systems](systems/README.md)

The systems viff reads and acts on, a page each: what a charter sees, what a task can do, and
where the credential lives.

## [Control](control.md)

How to stop work without ending it.

## [Glossary](glossary.md)

Each term, defined once. Use it when a page uses a word you do not know.

## [Comparison](comparison.md)

Viff next to GitHub Actions, Temporal and an agent framework, for a reader who knows one of
them.

## [Docker Sandboxes](docker-sandboxes.md)

Viff next to Docker Sandboxes, which sits where a runner's sandbox sits: what each has that the
other does not, and how each keeps a secret and an MCP server's credential from the agent.

## [Reference](reference/README.md)

Every command, and a page for each part of a charter.
