# Viff beside other tools

This page places viff next to GitHub Actions, Temporal and an agent framework, and then next
to [Docker Sandboxes](#beside-docker-sandboxes), which is a different kind of tool. The
[basic concepts](concepts.md) are four terms and the loop they run in; read them first if the
words below are new.

Viff works with things it does not own: a repository, a chat workspace, a person's time. Viff
can *observe* them, and it can *ask* that they change. Every real delivery process works this
way. It reads and writes git, an issue tracker, bug reports, a sprint board, the chat at work.

A workflow keeps a position in a plan. That position is a second account of the state of those
things, and it is wrong as soon as one of them changes between two steps. So viff keeps no
plan. It reacts to what it last observed. It stores each observation as a commit with a
revision, and a watch replays the changes from any revision the store still keeps.

Here are six questions a team asks before it lets software act for it, each answered for the
three tools and for viff.

**Where is the plan?**

| | |
|---|---|
| GitHub Actions | a workflow file: jobs and steps, run in order on an event |
| Temporal | workflow code, made durable by replaying its history |
| an agent framework | a graph or a loop in the agent's process |
| **viff** | nowhere: rules over a store of what was last observed |

**What happens when the world moves between two steps?**

| | |
|---|---|
| GitHub Actions | the run continues on the checkout it started with; a concurrency group can cancel it |
| Temporal | whatever the workflow code says; it is code |
| an agent framework | whatever the next tool call reads |
| **viff** | the change is one more change to the data, and it matches a rule or it does not; a stale proposal is retired |

**Who holds the credentials?**

| | |
|---|---|
| GitHub Actions | the job: secrets are in its environment |
| Temporal | the activity worker |
| an agent framework | the agent's process |
| **viff** | the runner; a task never holds the git token, it asks the runner to push |

**How does a person say no?**

| | |
|---|---|
| GitHub Actions | a required reviewer on an environment, or cancel the run |
| Temporal | a signal the workflow code waits for |
| an agent framework | an approval node the author added |
| **viff** | a gate on the rule or on the task, with named answerers, a threshold and a deadline; or a hold or a suspension at any time |

**Whose is it?**

| | |
|---|---|
| GitHub Actions | the repository's: a workflow runs under the repository's token |
| Temporal | the service's: workers run under the service's identity |
| an agent framework | one process, with the identity its author gave it |
| **viff** | a team's: one shared store, every act under a person's or an agent's own name, and the work visible and steerable by whoever holds the permission |

**What is kept afterwards?**

| | |
|---|---|
| GitHub Actions | logs and artifacts, for a retention period |
| Temporal | the event history |
| an agent framework | what the agent logged |
| **viff** | every task, question and answer, as data: who decided what, and when |

The tools are not rivals. GitHub Actions runs a pipeline well, and a viff task can run a
pipeline. Temporal makes a long computation durable; viff makes the state of the world durable,
and no computation. An agent framework gives one agent a loop; viff gives any number of agents,
scripts and people the same store, the same gates and the same record.

## Beside Docker Sandboxes

[Docker Sandboxes](https://docs.docker.com/ai/sandboxes/) runs a coding agent inside a microVM
on a developer's machine. It answers one question: what can this agent reach?

Viff works at a higher level. In viff that question belongs to one part, the sandbox a
[runner](reference/runnerd.md) puts each task in. Docker Sandboxes sits where that part sits.
Above it, viff says which work starts, who agreed to it, and what is kept. So most of what
follows is not one tool against another. It is what a sandbox alone leaves out, and what viff's
own sandbox lacks. What is said of Docker is from its documentation as it stood in December
2026.

| | Docker Sandboxes | **viff** |
|---|---|---|
| **What it is** | a boundary around one agent, started by a developer with `sbx` | rules over shared data that start tasks, each task inside a boundary of its runner's |
| **The wall** | a microVM with its own Linux kernel and its own Docker Engine, on macOS, Windows and Linux | a `bwrap` sandbox on Linux, which shares the host's kernel; none on macOS yet\* |
| **The files** | the project directory, shared read-write, or a private clone of it | a checkout the runner makes for the task, of the repositories its environment names |
| **The network** | closed unless a rule allows the destination; rules name hosts, ports, and HTTP methods and paths | closed unless the environment says otherwise; under `allow`, a proxy of the runner's admits the hosts the environment names |
| **A credential** | kept on the host, and put on a request by a proxy outside the VM | kept by the runner, which makes the call or runs the command itself |
| **An MCP server** | reached through a gateway, which holds the server's key or OAuth token on the host | a remote one is called by the runner, which holds its key, and each call is a step; one on stdio is a command the task runs |
| **How a person says no** | to a network destination: the request is refused, and an approval admits the later ones. Inside the boundary the agent runs unprompted. | to any step: a row of the task's autonomy answers `allow`, `deny` or `ask`, and an `ask` waits for a named person |
| **Whose it is** | a developer's, under their Docker identity; an organization can set policy over its developers' sandboxes | a team's: one store, and every act under a person's or an agent's own name |
| **What is kept** | a log of network requests, allowed and refused, by host | every task, step, question and answer, as data |

\* Viff's sandbox is not implemented on macOS yet. Until it is, a runner on macOS runs its
tasks unconfined, so what this page says of the wall, the files and the network holds on Linux
only, and a macOS runner does not perform `secret`.

### What each has that the other does not

Docker Sandboxes does not have:

- **An autonomy dial.** In viff every step of a task is decided as it is taken: a push, a
  command with a secret, a call of an MCP tool. The task's [autonomy](glossary.md#autonomy)
  allows it, refuses it, or asks a named person, and it can be replaced while the task runs. In
  Docker Sandboxes the boundary is the decision, and inside it the agent runs unprompted.
- **A task that runs natively.** A viff task is a process on the runner's own operating
  system, with that machine's tools. A sandbox is always a Linux guest.
- **Work across an organization.** A sandbox is one developer's session. Viff is one store for
  a team, where a rule one person installs starts work that another person approves.
- **Agents started by data.** A developer starts a sandbox. In viff a rule starts a task when
  the data changes: a check fails, an issue is filed, a question is answered.

Viff does not have:

- **A microVM wall.** Viff's sandbox is a namespace on the host's kernel, and viff does not
  claim more for it. A microVM has its own kernel, and an agent inside it can build and run
  containers. A runner could give its tasks one in future ([together](#together)).
- **One place for every MCP server.** Docker's gateway serves remote servers and programs on
  stdio alike, through one endpoint. Viff treats the two as different things
  ([below](#an-mcp-server-in-each)).
- **A way to run an agent ad hoc on your own machine.** `sbx run` in a project directory is
  made for that: the mounts and the forwarded ports are chosen as the agent is started. In viff
  they belong to the runner, and are set when the runner is deployed, not when a task is
  launched.

### A secret, in each

Both keep a secret away from the agent, and they do it at different places.

**Docker Sandboxes puts the secret on a request.** The agent's environment holds a placeholder.
When the agent sends an HTTPS request to a service the secret is for, a proxy on the host
writes the real value into the request's headers. The value never enters the VM. This covers a
set of built-in services, the model providers and GitHub among them, and a custom secret for
another host is experimental. It fits a credential that travels in an HTTP header. What the
agent may do with it is whatever the network rules allow of that host.

**Viff puts the secret on a command.** A task's environment gives the
[`secret`](systems/secret.md) system: the name of one secret in the runner's store, and the
commands that may run with it.

```tony
secret:
- name: npm-token
  as: NPM_TOKEN
  exec:
  - {argv: "npm publish --ignore-scripts", dir: !glob "packages/*"}
```

The task asks for `npm publish --ignore-scripts`. The runner reads the secret, and runs that
command in a sandbox of its own, over the task's workspace and under the task's network. The
task gets the command's output, with the secret's value replaced by `[secret npm-token]`, and
its exit status. Three things decide each run:

- the **environment** says which secret and which commands, by pattern;
- the **autonomy** says whether this run goes ahead, is refused, or waits for a person;
- the **ceiling**, which the runner's operator writes, bounds both.

So the grant is not "this agent may use the npm token". It is "this task may run this command
with the npm token, in these directories, and a person approves each publish". It fits any
program that reads a credential from its environment, over HTTP or not.

Each has a cost the other does not.

- In viff the command itself holds the secret, and so does anything the command runs. The
  command shapes are the guard: `npm publish --ignore-scripts`, not `npm publish`. A file the
  command writes is not redacted. The network bounds where the value can go, so a `secret`
  block is paired with a network that reaches one host.
- In Docker Sandboxes no process the agent starts holds the secret, which is the stronger
  position. The secret must be one a proxy can put in a header.
- The `secret` system needs the runner's sandbox, so it waits on macOS for the sandbox there\*.

A secret is not the only credential a viff runner keeps. The git token is the runner's, and a
task asks the runner to push ([git](systems/git.md)).

### An MCP server, in each

Both put something between the agent and an MCP server, and both keep the server's credential
out of the agent's reach.

**In Docker Sandboxes that is a gateway.** The agent connects to one MCP endpoint. The gateway
holds each registered server's key or OAuth token on the host, and puts it on the connection. A
developer registers a server with `sbx mcp add`, and the OAuth sign-in runs there. A server
that is a program on stdio runs on the host, outside the sandbox. Which servers and which tools
an agent may call is an organization's policy, under a separate licence, and that policy can
have the developer confirm a call. A developer's own policy covers the network only, and
without an organization's policy every call is allowed.

**In viff that is the runner, for a server over HTTP.** The [`mcp`](systems/mcp.md) system
makes the runner the MCP client. The operator names the servers in the runner's configuration,
each with a key or a token from the runner's secret store. A task's environment says which servers, which of their tools, and with
which arguments:

```tony
environment:
  systems:
    mcp:
    - server: linear
      call:
      - {tool: !or [get_issue, list_issues]}
    - server: linear_w
      call:
      - {tool: save_issue, arguments: {team: ENG}}
autonomy:
- {match: {system: mcp, tool: save_issue}, then: ask}
- {then: allow}
```

The task is offered those tools and no others. Each call is a step, with the server, the tool
and the arguments. So a row of the autonomy can ask a named person about one call, and the
answer performs that call and no other. The call is on the task's record. None of this needs a
separate policy: it is the same environment, autonomy and ceiling that decide a push.

**Viff is not designed around a sign-in.** The runner sends a credential the operator holds,
and reads it from the store at each call. A server that takes an OAuth token works the same
way: the operator gets the token and rotates it in the store. Viff runs no sign-in flow of its
own, where `sbx mcp add` does.

**A server on stdio is a command in viff, not the `mcp` system.** A task starts the program
with [`secret-exec`](systems/secret.md), with the server's secret and its input open, and
speaks to it directly. What is decided is the command that starts the server. The calls made
to it are not steps, so the dial does not reach them yet. Docker's gateway has no such dial for
them either, outside an organization's policy.

So the two kinds of server are apart in viff: a remote one is the runner's to call, and a local
one is a program the task runs. Docker Sandboxes puts both behind the gateway.

### Together

The two are not rivals. Docker Sandboxes makes it safe to let one agent run unattended on a
developer's machine. Viff decides which agents run, on what, for whom, and which of their steps
a person must agree to, and it keeps the record.

Since Docker Sandboxes sits where a runner's sandbox sits, a runner could be built on it, and
give each task a microVM for its wall. Nobody has built one.

## The design in short

### The state of the world is observed durably

Viff stores the state of the world as a tree of documents. A write is a patch, made as one
commit, and a read is the whole document at an address as it stands. [Iods](glossary.md#iod)
carry the world in both directions: an iod writes what a system holds into the store, and
carries what a rule writes back out to the system.

### The state of viff is in the same store

Rules, tasks, questions, iods, runners and permissions are all in the store, under `mirror.*`.
So you read them, watch them and write rules over them as you do any other data.

### Gates are questions

A gate is a question with two sides: who asks, and who answers. A person can answer, and so
can an agent, which may in turn ask somebody else. A question can need several answers before it
settles, and it can have a deadline.

### Rules decide what happens

Rules over the data decide what viff does, and that data includes viff's own records. A rule
reads the store as it stands at one commit, and what it does depends only on what it read.

### Every write has an author

Every write to the store is made by a principal, and viff records who it was.
