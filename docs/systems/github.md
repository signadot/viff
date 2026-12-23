# github

The `github` system is GitHub as the forge of a repository that a task checked out. Its verbs
are about pull requests, which belong to the forge and not to git. The runner performs them
with its credential for the repository.

## What a charter sees

`iod github` writes a repository at GitHub into the store: its pull requests, issues,
discussions, workflow runs and comments, and with `-alerts` its Dependabot alerts.

| Address | What it is |
|---|---|
| `github.<org>.<name>.pr.<n>` | a pull request: its state, base, head and sha, its checks, labels and assignees, and whom a review is waiting on (`requestedReviewers`, `requestedTeams`) |
| `github.<org>.<name>.run.<id>` | a workflow run: its status, conclusion, branch and sha |
| `github.<org>.<name>.alert.<n>` | with `-alerts`, a Dependabot alert: its `state` (`open`, `fixed`, `dismissed`, `auto_dismissed`), the advisory's `severity` and `summary`, the `package` and its `ecosystem` and `manifest`, the `vulnerableRange`, the `patched` version where there is one, and `ghsa` and `cve` |
| `github.<org>.<name>.comment.<n>.<id>` | a comment, on the pull request or issue that `on` names. `kind` is `conversation` or `review`, one on a line of the diff, which also says where it is and what it answers: `path`, `line`, `startLine`, `startSide`, `side`, `commitId`, `inReplyTo` (its thread's first comment, on a reply), and `diffHunk`, capped and then marked `diffHunkTruncated: true` |
| `github.<org>.<name>.review.<n>.<id>` | a submitted review of a pull request: its `state` (`approved`, `changes_requested`, `commented`, `dismissed`), `author`, summary (`body`) and the commit it is of |

`requestedReviewers` holds a person until they submit a review, and again when one is requested
of them anew, so a login in it means the pull request is waiting on that person. What
they said is at `review.<n>.<id>`. A task with no store to read has the reviews and the comments
from `github-read-pr`, which reads them at the forge.

A review comment's `diffHunk` ends at the line it is on, so a task asked to address "rename
this" reads what "this" is. The iod keeps the hunk's last 20 lines, or a multi-line comment's
lines and 3 before them ([what github reflects](../reference/iod.md#what-github-reflects)). An
outdated comment has no `line`, and its hunk is the code it was on. A reply's `inReplyTo` is the
thread's first comment, which `github-reply-comment` answers in.

A rule reacts to a pull request as it reacts to any data. Its `checks` is what CI last said
about its head: the newest run's conclusion (`success`, `failure`) or what it is still doing
(`in_progress`). Here, an open pull
request whose checks failed:

```tony
condition:
  subject:
    path: "github.acme.app.pr.*"
    value: {state: open, checks: failure}
```

[iod github](../reference/iod.md#github) has the flags and the whole payload. The issues are
the [`github-issue`](github-issue.md) system's.

## What a charter writes

Comments, reviews, merges, a commit status, a new pull request. With `-out`, the iod carries a
rule's writes back to GitHub. A rule writes an input under `github.<org>.<name>.out`, or in an
outbox its package declares, and the iod does what the input says
([the out half of github](../reference/iod.md#the-out-half-of-github)). So a rule can merge a
pull request once its checks pass, or comment to say why not, with no task.

## What a task can do

A task gets the forge's pull requests with a `github` block for a repository its `git` block
checks out, where the runner's forge is GitHub. The block's verbs and shapes say which pull
requests are within reach; the autonomy decides among them.

```tony
spawn:
  agent: {name: viff}
  prompt: "Make the failing check on $[subject.ref] pass, and open a pull request."
  environment:
    systems:
      network: {mode: open}
      git:
      - repo: acme/app
        from: main
        fetch: {}
        push:
        - {ref: !glob "refs/heads/viff/auto/*", exists: false}
        - {ref: !glob "refs/heads/viff/auto/*", own: true}
      github:
      - repo: acme/app
        create-pr: {base: main, own: true}
  autonomy:
  - {match: {system: github, verb: create-pr}, then: ask}
  - {then: allow}
```

`draft` is whether the pull request opens as a draft, `true` or `false`. A shape naming
`draft: true` (`create-pr: {base: main, own: true, draft: true}`) gives a task drafts only: it
can propose, and a person marks the proposal ready.

`own` on a pull request is the runner's word that the head's tip is a commit this task made, as
it is on a push ([git](git.md#what-a-task-can-do)). The runner refuses a pull request from a
branch this run did not push whatever the autonomy rows say.

| Tool | What it does | Step |
|---|---|---|
| `github-create-pr` | opens a pull request from a branch the task pushed into a base, as a draft when it says `draft: true`; if one is already open from that branch, it finds that one | `github.create-pr`, with `repo`, `base`, `head`, `draft` |
| `github-update-pr` | changes the open pull request from a branch the task pushed: its title, body or base. What it does not name stays as it is. | `github.update-pr`, with `repo`, `head`, and `base` when it moves the base |
| `github-list-prs` | reads the open pull requests, most recently changed first: each one's number, title, author, branches, last change, and whom a review is requested from. It stops at 500 and says so. | `github.list-prs`, with `repo` |
| `github-read-pr` | reads one pull request by its number: its fields (its base and head branches, each with the commit it is at, and a head from a fork as the fork's `owner:branch`), whom a review is requested from, the issues a merge would close, what it changes (files, lines and commits), whether the task's checkout has its commits, the reviews given so far, what CI says of its head (every check run and commit status: failing and unfinished by name and link, passing and skipped counted), its description, and its comments, oldest first: those on its conversation, then those on lines of its diff. Each review and comment has its id, and one on the diff its file and line and the comment it replies to; an outdated one names the line it was made on. As much as fits is held whole, and the rest named by id ([how much a read holds](#how-much-a-read-holds)). It also takes `part` (`description`; `comments`, the conversation; `reviews`; `diff-comments`, the comments on lines of its diff; `threads`, the same comments by review thread; `files`; `commits`; `checks`), `after`, `before`, `limit`, `comment` (of either kind), `review`, `commit` and `offset`, none of them a field of its step ([the parts of a pull request](#the-parts-of-a-pull-request)). | `github.read-pr`, with `repo`, `pr` |
| `github-comment-pr` | comments on a pull request's conversation, by its number, open, closed or merged. A number that is an issue is refused, naming `github-issue-comment`, and one that is nothing is refused as no pull request. | `github.comment-pr`, with `repo`, `pr` |
| `github-review-pr` | reviews a pull request by its number: `event` is `approve`, `request-changes` or `comment`, with a `body` and `comments` on lines of its diff. The review is the runner's reviewing account's, and its body ends with a line naming the task and whose it is; an approval is of the head the checkout has, and only where it is the pull request's ([reviews](#reviews)). A number that is an issue, or nothing, is refused, and so is a review GitHub will not take, with its reason. | `github.review-pr`, with `repo`, `pr`, `event` |
| `github-reply-comment` | replies in the thread of an inline review comment, by the pull request's number and the comment's id. A reply to a reply goes into its thread, and the answer names both: `replied in the thread of comment 900 (902 is a reply in it)`. A conversation comment has no thread and is refused, naming `github-comment-pr`; so is a comment whose thread is on another pull request than `pr`, and an id that is no comment. | `github.reply-comment`, with `repo`, `pr`, `comment` |
| `github-request-review` | asks a person to review a pull request, by its number and their GitHub login (`reviewer`, one a call), with the runner's credential for the repository. GitHub notifies them. A team is not asked ([review requests](#review-requests)). A closed or merged pull request is refused, and so is a reviewer GitHub will not ask (one who cannot see the repository, the pull request's author), with GitHub's reason. A number that is an issue, or nothing, is refused. | `github.request-review`, with `repo`, `pr`, `reviewer` |
| `github-merge-pr` | merges a pull request by its number, with `method` `merge`, `squash` or `rebase`: the commit the runner gave the checkout as its head, and only where that is its head now ([merges](#merges)). A squash of commits a task made is refused, since a squash may lose their trailers. A head in a fork, one the checkout has no commit of, and a merged or closed pull request are refused, and so is a merge GitHub's rules refuse, with GitHub's reason. A merge into the default branch can close issues. | `github.merge-pr`, with `repo`, `pr`, `base`, `commit`, `method`, and `own`; the runner fills `base`, `commit` (the one that merges) and `own` |
| `github-close-pr` | closes a pull request without merging it, by its number. It takes no comment: a task says why with `github-comment-pr` first. One already closed is left as it is, and the answer says so. A merged one is refused, since a close undoes no merge. A number that is an issue is refused, naming `github-issue-close`, and one that is nothing is refused as no pull request. | `github.close-pr`, with `repo`, `pr` |

### Reviews

`github-review-pr` approves a pull request, requests changes on it, or comments, as one review:
a `body`, and `comments` on lines of its diff, each a `path`, a `line` (the last of a range that
starts at `start_line`), a `side` (`RIGHT`, the head, when absent; `LEFT`, the base) and a `body`.
A request for changes needs a body; a comment needs a body or a comment on a line. A script
passes each comment as a document, one `-comments` each, in JSON or tony: `viff-call-tool
github-review-pr -pr 71 -event comment -body "…" -comments '{path: main.go, line: 12, body: "…"}'`.

`event` is a field of the step, so a row can let a task comment and ask a person before it
approves, and a shape can hold a task to comments:

```tony
github:
- repo: acme/app
  review-pr: {event: comment}
```

`review-pr: {}` gives approvals too. A `github` block that names no verbs gives `review-pr` as
`{event: comment}` alone, so a block written before a task could approve does not come to give
approvals: they are given by naming `review-pr`. A runner's ceiling is not narrowed so: an
operator's `{repo: …}` allows approvals to a block that names them. Give them on purpose, since:

- **An approval counts.** GitHub counts an approving review from an account with write access
  toward a branch's required reviews. A task given both `event: approve` and a merge can meet a
  one-approval rule alone, so the row on `event` is the guard.
- **The review is the runner's reviewing account's.** A runner given a reviewing GitHub App
  (`GITHUB_REVIEW_APP_*`, [runnerd](../reference/runnerd.md)) reviews as that App, which is not
  the account its tasks open pull requests as, so a task can approve a pull request a task
  opened. A runner with none reviews with the credential it opens pull requests with, and GitHub
  refuses an approval from a pull request's author: such a task approves only pull requests
  people opened.
- **Reviews from every task are one reviewer's.** Every task's review is the same account's, so
  the runner ends each body with a line naming the task and whose it is. GitHub keeps one
  standing review per account: one task's request for changes is replaced by another's approval.
  A later review that only comments replaces neither.
- **An approval is of what the task had, and of what would merge.** The review names the commit
  the runner gave the task's checkout as the pull request's head, at open or at the task's last
  `git-fetch`, never a ref the task's shell can move, and GitHub records it against that commit.
  An approval is made only where that commit is the pull request's head: GitHub counts an
  approval of an older commit toward a required review wherever stale approvals are not
  dismissed, and the head past it is what would merge, unread. So where the head has moved on,
  or the checkout has no commit of it (a branch it never fetched, a head in a fork), an approval
  is refused, naming `git-fetch`. A request for changes or a comment is made on the checkout's
  commit, and the answer says when the head has moved; with none, on the head as GitHub has it.

### Review requests

`github-request-review` asks one person a call to review a pull request, by their GitHub login,
which the runner lower-cases and takes without a leading `@`. The request is made with the
credential the runner opens pull requests with. A request notifies a person, so `reviewer` is a
field of the step, and a row matches a login:

```tony
autonomy:
- {match: {system: github, verb: request-review, reviewer: ana}, then: allow}
- {match: {system: github, verb: request-review}, then: ask}
```

A team (`org/team`) is refused: a row would have to say how a login matches a team, and a
request to a team notifies everybody in it. A request for a person GitHub will not ask (one who
cannot see the repository, the pull request's author) is refused with GitHub's reason. Where
GitHub takes the request and does not list the person among those a review waits on, the answer
says so.

### Merges

`github-merge-pr` merges a pull request: `method` is `merge` (a merge commit), `squash` or
`rebase`. Its step carries the pull request's `base` as GitHub has it, `commit`, the full id of
the one that would merge, and `own`, whether this task made it, as on `create-pr`. The runner fills all three from the pull
request before the decision, so a row can let a task merge into a feature branch and ask on
anything into `main`:

```tony
github:
- repo: acme/app
  merge-pr: {base: !not main, method: merge, own: true}
```

**A merge is given by naming `merge-pr`.** A `github` block that names no verbs does not give
it, so no grant written before a task could merge comes to give merges. A runner's ceiling is not
narrowed so: an operator's `{repo: …}` allows a merge to a block that names it.

A task hands on only what it is given. Where a task installs a charter or spawns a task, the new
environment must lie within its own, and its own is read as what it gives: under a block that names
no verbs, a block naming `merge-pr` is refused, and so is one naming `review-pr` with anything but
`event: comment`.

**A task merges only a commit the runner brought it.** The runner sends, as the merge's head,
the commit it last put at the checkout's `mirror/<head>` (at open or at the task's last
`git-fetch`), or the one the task's own push put at the forge since, and never a ref the task's
shell can move. GitHub merges only where that is still the pull request's head. So after anybody
else pushes to the pull request, the task fetches it with `git-fetch` and reads what changed
before it merges; a merge of a head that moved is refused, naming `git-fetch`. A pull request
from a fork has no commit in the checkout, and is refused.

**A yes is for one commit.** Where a row asks, the question shows `commit`, and the answer allows a
merge of that commit and no other. If the task pushes to the pull request, or fetches a new head,
while the question waits, the merge is refused as another call, differing in `commit`, and is asked
about again.

**The base is the one read at the decision.** GitHub merges by the head's commit and takes no
condition on the base. A pull request retargeted between the decision and the merge, one request
apart, merges into the new base.

**What each method keeps.** `merge` keeps the commits as they are, and the merge commit GitHub
makes ties them in. `squash` makes one new commit, whose message depends on the repository's
settings and the number of commits: by default GitHub takes a lone commit's own message, and for
more than one the pull request's title and a list of the commits. So it may lose the Viff-*
trailers the task's commits carry, which tie what merged to the task that made it: a squash of a
pull request any of whose commits carries a `Viff-Task` trailer is refused, naming `merge`, and so is a squash of one with more commits than GitHub lists (250), whose trailers
cannot all be read. A squash of commits with none, a person's, is the rows' to decide. `rebase` adds
the commits to the base one by one as new commits, with new ids and an updated committer. A method the repository does not
allow is refused, naming those it allows.

Branch protection, required reviews and required checks are GitHub's to enforce, and a merge they
refuse is refused with GitHub's reason. Give merges on purpose, since:

- **A merge can close issues, with no `close` step.** A merge into the default branch of a pull
  request whose body says `Fixes #12`, or that a person linked to #12, closes #12, and `Fixes
  owner/other#12` closes an issue in another repository the runner's account can write to. A
  commit message that says it does the same when it reaches the default branch. A task can write
  that body with `create-pr` or `update-pr`. Linear's GitHub integration moves a linked Linear
  issue to Done when its pull request merges, and the runner does not see it. So "no `close`
  grant" does not mean "no closes". The overview of `github-read-pr` names the issues a merge
  would close, so whoever is asked can look; the guard is an `ask` row on `merge-pr` (and on a
  push to the default branch, [git](git.md#what-a-task-can-do)). A charter over the reflected
  issues sees every close, whatever caused it.
- **An approval and a merge can meet a one-approval rule alone.** A task given both
  `review-pr` with `event: approve` and `merge-pr` approves as the runner's reviewing account,
  which GitHub counts toward a required review, and merges with the other
  ([reviews](#reviews)). The row on `event` and the row on `merge-pr` are the guards.

A merged pull request takes a comment and nothing else.

A pull request must come from a branch this run pushed. A pull request from any other branch
is refused. Its commits carry the task's trailers, so the iod's copy of the pull request can be
tied to the task that made it. A script calls the same tools with `viff-call-tool`.

The reads are steps too, as a Slack read is: what the forge holds is not the task's until it is
read, and an autonomy row can keep a task from it. A description, a review and a comment are other
people's words, and they come into the task's context as written, each indented under the
line that says whose it is, so none of it reads as a line of the read's own.

### How much a read holds

A read is composed to what its doer keeps of a tool's result whole: its result budget, a size per
doer in the runner's configuration (`agents.<name>.resultBudget`, `script.resultBudget`;
[runnerd](../reference/runnerd.md)), 128 KiB for the viff agent by default. Nothing is cut in
place, and A READ NAMES OR COUNTS EVERY ITEM IT DOES NOT HOLD, AND SAYS THE CALL THAT READS IT. With no
`part`, a pull request's read is its overview: its fields and checks, then its reviews, its
description, and its comments of each kind, sharing what is left of the budget fairly, each
holding as much as fits of its newest. A review or a comment not held is a line with its id, its
size and the call that reads it whole (`review: 5`, `comment: 900`), up to 100 of them for each
part, and the rest counted with the `part` that pages them (`reviews`, `comments`,
`diff-comments`), so every one is reached by a call the read names. Each part's heading gives
one breakdown of them all: `29 comment(s) on the issue, oldest first: the newest 11 here, from
comment 8105, 3 before them named, 15 older counted; read them all in order with part: comments`; one too long for its share is
named so and the read goes on past it, so one long comment does not hide those beside it. A
description that does not fit is named with `part: description`. Failing and unfinished checks
are named up to 50, and the rest counted. The fields and the check lines are written whole and
taken off the budget before the rest is shared, so THE BUDGET IS NOT A HARD LIMIT: at a small
budget, a pull request with many failing checks or reviewers can come out over it, by at most
those lines.

The arguments beside a read's step, the same on `github-issue-read` and `linear-issue-read`:

| Argument | What it does |
|---|---|
| `part` | `description`, the description alone; `comments`, the comments a page at a time, oldest first (on a pull request, those on its conversation). On a pull request also `reviews`, `diff-comments` (the comments on lines of its diff), `threads`, `files`, `commits` and `checks`, a page at a time the same way ([the parts of a pull request](#the-parts-of-a-pull-request)). Omitted, the overview. The parts a later version brings (`diff` on a pull request, `links` on an issue) are refused by name, and so is a part no read has. |
| `after` | with a part of items (`comments`; on a pull request also `reviews`, `diff-comments`, `threads`, `files`, `commits` and `checks`), a page from past the item with this id, one a result named. On GitHub, the comments of a conversation and on a diff are listed in the order made and their ids rise through the listing, so an id no longer listed (a comment deleted since) reads on from the first comment made after it, and the page says so; one with none made after it is refused, naming `part: <part>` with no `after`, the call that starts again. Reviews are listed by when each was submitted, and a review's id is given when it is started, so their ids do not rise through the listing: a review's `after` is found by its place, and one not among them, once every page has been looked at, is refused the same way. A listing of comments found out of id order is searched by place as reviews are. Threads, files, commits and checks are found by their place too (a thread by its id, a file by its path, a commit by 7 to 40 hex digits of its id, a check by its `run-<number>` or `status-<number>`), and one not among them is refused the same way. On Linear an id not among the comments is refused the same way. |
| `before` | with a part of items, the items just before the one with this id, in the part's order (oldest first; `files` in GitHub's order, `checks` by name), up to `limit` or the budget; the page names the `before` that reads further back (its oldest item), or says it reached the first. Not given with `after`, nor with `description`, which is one body. An overview's part names it too, beside `after`. The id is found as `after`'s is: a GitHub comment no longer listed reads back from the last comment made before it, and says so; elsewhere (reviews, threads, files, commits, checks, Linear's comments) an id not among them is refused, naming the call that starts again. |
| `limit` | the most items a page holds; omitted or 0, as many as fit the result (the budget alone). A negative one is refused. |
| `comment` | one comment whole, by its id. On a pull request, a comment of its conversation or of its diff; a comment of another pull request or issue is refused, saying where it is. |
| `review` | on a pull request, one review whole, by its id: who, when, what they decided and said. |
| `commit` | on a pull request, one commit's whole message, by 7 to 40 digits of its id, found among the pull request's commits; digits that name several are refused, naming them, and a commit not in it is refused. The same digits name a commit as `after` or `before` in `part: commits`, refused the same way where they name several. |
| `offset` | with `part: description`, `comment`, `review` or `commit`, the body from this byte on, for one larger than a result: the result says `bytes K-M of N; the rest with offset: M`. |

A page ends between items and says the `after` that reads on, which is the last item it
covered. The runner remembers, for each task, where its reads found each item: a page of a
GitHub listing, or the cursor a Linear page was read from. The next page past one of them goes
there first and checks it by the ids it finds; without it, GitHub's ids find the page in a few
requests, and Linear's comments are walked page by page. So walking a long thread costs about
as many requests as it has pages, not one walk of it per result. A Linear page that stopped
short of the newest comment cannot count those past it, and says `more than N`. Arguments that do not make one read (`after` without `part`, `comment` with `part`, a
negative `limit`) are refused before anybody is asked about the step. None of them is a field
of the step, so an autonomy row or a ceiling that gives a task `read-pr` gives it every part of the pull
request. A pull request that is not there is refused, and the task re-plans on it.

### The parts of a pull request

Each part of items pages by `after` and `before` as the comments do, finding its place in GitHub's
listing by place, never by comparing ids, and names or counts every item a page does not hold.

- **`threads`**: the comments on the diff grouped by review thread, from GitHub's GraphQL: each
  thread by its id, resolved or not (and by whom), outdated, its file and line, and its comments
  in order, each by the id `comment` reads it by and `github-reply-comment` answers, with the one
  it replies to. A thread too long for the result is its line with each comment named, never cut;
  past a thread's first 100 comments the rest are counted, and the read says they are among the
  comments on the diff after the last held (`part: diff-comments` past it), with other threads'
  comments, each naming the comment it replies to. `diff-comments` stays beside it: the same comments as one list, by id.
- **`files`**: each file changed, in the order GitHub lists them, with its status and the lines
  it adds and removes, a rename as `old -> new`; the file's path is its id. GitHub lists a pull
  request's first 3000 files: past them the rest are counted, and a task with a shell is given
  `git diff --name-status <base>...<head>` of the checkout's commits; any other task is told
  GitHub lists no more and no read here does.
- **`commits`**: each commit with its author, date and whole message; one too long for the page is
  named with `commit: <id>`. GitHub lists a pull request's first 250 commits: past them the rest
  are counted, and a task with a shell is given `git log <base>..<head>` of the checkout's
  commits. A task with no shell is told GitHub lists no more: the one place a read cannot name a
  call that returns the rest.
- **`checks`**: every check run and commit status on the head, every page of each, by name (a
  check keeps its place when it finishes), each with how it stands, its state or conclusion and
  its link, under the counts of them all. A check run's id is `run-<id>` and a status's
  `status-<id>`; a check no longer listed (one run again is a new one) is refused, naming
  `part: checks`. The overview counts every check too, and names the failing first.

`diff` is refused by name, as a later part: THE RUNNER NEVER DIFFS. The diff is the task's
checkout's, computed in the task's own process, and a later change gives a task without a shell
a tool for it; a read never fetches either: bringing commits into a checkout is `git.fetch`,
which an environment gives or withholds. The runner records the commit it puts at each
`mirror/<branch>` of a task's checkout when it opens the workspace and at each fetch for the
task; a push records nothing, and the checkout's own refs, which the task can move, are never
read back.

The overview and `part: files` compare the pull request with that record: its head commit with
`mirror/<head>`'s, and its base branch's tip on GitHub with `mirror/<base>`'s. Where both are as
on GitHub, one line says so with their ids. Where either differs, or the runner gave the
checkout no such ref, the read says which, with both ids, and names `git-fetch`, or says the task
cannot fetch where its environment does not give `git.fetch`. Every task is given the two
commits to diff the pull request by in its checkout, stale or not, under that notice; a task with
a shell is also given `git diff <base id>...<head id>`. Nothing is looked for in the runner's
mirror: a recorded commit is one the checkout was given. A pull request whose head is in another
repository (a fork, or one gone) is never matched by its branch's name: it has no commits here
and no command, and the read says why.

A head branch that is gone from GitHub (deleted, as a merged pull request's branch often is) is
not something a fetch can bring: where the checkout does not have the head as on GitHub, the read
looks for the branch on GitHub and, where it is gone, says so and names no `git-fetch`. Where the
checkout still has an older head of it, its commits are given under the notice; where it has
none, the read names `part: files`. A closed or merged pull request whose branch is on GitHub at
another commit than the pull request's head (pushed to since, or over) is said to be at another
commit (no ancestry is looked at): the checkout's `mirror/<head>` is not the pull request's head,
and no fetch brings it, so the read gives no commits to diff and names `part: files`, which lists
what the pull request changed as GitHub has it. An open pull request's branch is not looked at
that way: GitHub may not have caught up with a push yet.

A merged pull request's base branch holds its head, so the diff of the two branches would be
empty. Its base commit, given and in the command, is instead the one GitHub gives the pull
request (its `base.sha`), by its id: what the pull request changed is from there. The checkout may
not have that commit; the read says so, and that a `git-fetch` brings it.

The overview names the issues a merge would close as GitHub lists them (its
`closingIssuesReferences`), `#12` in this repository and `owner/other#3` in another, or says
GitHub lists none; it claims no more than that list. Into a branch that is not the default it adds
that GitHub closes them only on a merge into the default branch. A merged pull request's line names
the issues GitHub lists as closed by it, and there is none where it lists none; a pull request
closed unmerged has no such line. Where GitHub will not say, the line says so and the rest of the
read goes on.

A block that names no verbs gives every verb, the reads and the writes alike, with two
exceptions: `review-pr` comes as `{event: comment}`, and a task approves or requests changes only
where its block names `review-pr` ([reviews](#reviews)); and `merge-pr` does not come at all, and
a task merges only where its block names it ([merges](#merges)). A task that only reads names them: `github: [{repo:
acme/app, read-pr: {}}]`.

A comment carries its pull request in its step, and a reply its comment's id as the task gave
it, so an autonomy row or a shape can hold a task to one pull request. A task woken by a review comment
on pull request 71 can answer there and nowhere else:

```tony
github:
- repo: acme/app
  read-pr: {pr: 71}
  comment-pr: {pr: 71}
  reply-comment: {pr: 71}
```

or, with a block that gives more, by its autonomy rows:

```tony
autonomy:
- {match: {system: github, verb: comment-pr, pr: 71}, then: allow}
- {match: {system: github, verb: reply-comment, pr: 71}, then: allow}
- {match: {system: github}, then: ask}
- {then: allow}
```

The autonomy row decides on the `pr` the task named, before the runner reads anything at the forge. The
runner then checks that the comment's thread is on that pull request, and refuses a reply whose
thread is on another, so a task held to 71 cannot reply on 72 by naming 72's comment.

A close carries its pull request in its step as a comment does, so the same shapes and autonomy rows
hold it: `close-pr: {pr: 71}` gives a task the close of that one pull request. Unlike
`update-pr`, it does not ask that the pull request be from a branch the task pushed: a task
given `close-pr` with no `pr` can close any pull request of the repository, so name the `pr`,
or put an `ask` autonomy row on the verb.

A pull request's conversation is an issue's at GitHub, but a comment on it is this system's
verb: each `github-issue` verb that names a number refuses a pull request's, naming the verb
here that does it (`github-comment-pr`, `github-read-pr`, `github-update-pr`,
`github-close-pr`) ([github-issue](github-issue.md)).

## Where the credential lives

**The iod** needs a fine-grained token or a GitHub App for the repositories it reads. For its
out half, it needs write access on pull requests and issues.

**The task** holds no credential. The runner opens, updates, reads, comments on and closes pull
requests with its token for the forge: `GITHUB_TOKEN`, or the installation token of the GitHub
App its environment names, and then they are `<app>[bot]`'s
([the runner's environment](../reference/runnerd.md#configuration)). For a GitHub Enterprise Server, set `repos.api: https://<host>/api/v3`
in the runner's configuration, and `repos.host` to the host.

**The operator** sets a limit on what any task may propose, in the runner's configuration, under each doer whose tasks may use it:

```tony
agents:
  claude:
    systems:
      github:
        ceiling: {repo: !regexp "^github\\.com/acme/", create-pr: {base: main}, update-pr: {}}
```

Viff refuses to install a spawn whose environment gives proposals beyond the ceiling, saying
what the ceiling gives; the runner holds each proposal at the act to the environment, the autonomy row,
and then the ceiling.

`comment-pr`, `reply-comment` and `close-pr` write at the forge, and a ceiling gives them as it
gives any verb. A ceiling that lists its verbs, as the one above, lacks them until the operator
adds them (`comment-pr: {}, reply-comment: {}, close-pr: {}`). A ceiling block that names no
verb (`github: {ceiling: {}}`) allows every verb of the system, so an operator who wrote one
gives tasks these three writes as well, with no change to the configuration: a runner upgraded
to a release with `close-pr` lets its tasks close pull requests under such a ceiling.
