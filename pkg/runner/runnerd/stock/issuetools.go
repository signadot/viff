package stock

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/delivery"
	"go.viff.dev/viff/pkg/runner/runnerd/viff"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// AN ISSUE TRACKER IS A SYSTEM WITH A NAME, and each tool here is one verb of one system
// (package systems): `git-issue` (a repository's own tracker: create, comment, close, pull,
// push), `github-issue` (the forge's) and `linear-issue` (a Linear team's), each of those two
// create, update, list, read, comment and close. Each verb is a step the task's autonomy decides
// (task.StepGitIssueCreate, …), a read as a write is. The remote trackers' verbs the runner
// performs with a credential.
// A repository's own tracker is written in the checkout, in the task's own process, with no
// credential, as a commit is; `git-issue-push` makes the issues leave, and `git-issue-pull`
// reads the remote's.
var (
	gitIssueCreateTool     = systems.Tool("git-issue", "create")
	gitIssueCommentTool    = systems.Tool("git-issue", "comment")
	gitIssueCloseTool      = systems.Tool("git-issue", "close")
	gitIssuePullTool       = systems.Tool("git-issue", "pull")
	gitIssuePushTool       = systems.Tool("git-issue", "push")
	githubIssueCreateTool  = systems.Tool("github-issue", "create")
	githubIssueUpdateTool  = systems.Tool("github-issue", "update")
	githubIssueListTool    = systems.Tool("github-issue", "list")
	githubIssueReadTool    = systems.Tool("github-issue", "read")
	githubIssueCommentTool = systems.Tool("github-issue", "comment")
	githubIssueCloseTool   = systems.Tool("github-issue", "close")
	linearIssueCreateTool  = systems.Tool("linear-issue", "create")
	linearIssueUpdateTool  = systems.Tool("linear-issue", "update")
	linearIssueListTool    = systems.Tool("linear-issue", "list")
	linearIssueReadTool    = systems.Tool("linear-issue", "read")
	linearIssueCommentTool = systems.Tool("linear-issue", "comment")
	linearIssueCloseTool   = systems.Tool("linear-issue", "close")
)

// issueTools are the issue tools a task has: git-issue's for the repositories the launch names
// under its environment's `git-issue`, github-issue's for the repositories of its `git` where the runner's
// forge is a GitHub (github), and linear-issue's where the runner holds a Linear credential
// (linear-issue).
func issueTools(cl *delivery.Client, ws *workspace.Workspace, trackers []runner.Tracker, github, linear bool) []viff.Tool {
	var all, forge []string
	for _, t := range ws.Trees {
		if slices.ContainsFunc(trackers, func(tr runner.Tracker) bool { return tr.Repo == t.Repo.Repo.Repo }) {
			all = append(all, t.Repo.Name())
		}
		if github {
			forge = append(forge, t.Repo.Name())
		}
	}
	var out []viff.Tool
	if len(all) > 0 {
		out = append(out, gitIssueCreate(ws, all), gitIssueComment(ws, all), gitIssueClose(ws, all),
			gitIssuePull(cl, ws, all), gitIssuePush(cl, ws, all))
	}
	if len(forge) > 0 {
		out = append(out, githubIssueCreate(cl, ws, forge),
			githubIssueVerb(cl, ws, forge, githubIssueUpdateTool, delivery.OpGitHubIssueUpdate, task.StepGitHubIssueUpdate),
			githubIssueList(cl, ws, forge),
			githubIssueVerb(cl, ws, forge, githubIssueReadTool, delivery.OpGitHubIssueRead, task.StepGitHubIssueRead),
			githubIssueVerb(cl, ws, forge, githubIssueCommentTool, delivery.OpGitHubIssueComment, task.StepGitHubIssueComment),
			githubIssueVerb(cl, ws, forge, githubIssueCloseTool, delivery.OpGitHubIssueClose, task.StepGitHubIssueClose))
	}
	if linear {
		out = append(out, linearIssueCreate(cl),
			linearIssueVerb(cl, linearIssueUpdateTool, delivery.OpLinearIssueUpdate, task.StepLinearIssueUpdate),
			linearIssueList(cl),
			linearIssueVerb(cl, linearIssueReadTool, delivery.OpLinearIssueRead, task.StepLinearIssueRead),
			linearIssueVerb(cl, linearIssueCommentTool, delivery.OpLinearIssueComment, task.StepLinearIssueComment),
			linearIssueVerb(cl, linearIssueCloseTool, delivery.OpLinearIssueClose, task.StepLinearIssueClose))
	}
	return out
}

// repoParams is `repo` among names, and the verb's own parameters beside it.
func repoParams(names []string, own map[string]any) map[string]any {
	all := map[string]any{"repo": map[string]any{"type": "string", "enum": names}}
	for k, v := range own {
		all[k] = v
	}
	return all
}

// requiredWith is the required parameters: `repo` when there is more than one to name, and rest.
func requiredWith(names []string, rest ...string) []string {
	if len(names) > 1 {
		return append([]string{"repo"}, rest...)
	}
	return rest
}

func noSuchRepo(in map[string]any, names []string) string {
	return fmt.Sprintf("there is no repository %q here for this; it has: %s", str(in, "repo"), strings.Join(names, ", "))
}

// gitIssueCreate files an issue in a repository's own tracker, in this checkout: a ref, as `git
// issue create` here would write, and nothing has left until `git-issue-push`. In the task's
// process, with no credential, as a commit is; a step all the same, which a row decides.
func gitIssueCreate(ws *workspace.Workspace, names []string) viff.Tool {
	return viff.Tool{
		Name: gitIssueCreateTool,
		Description: "File an issue in a repository's own git-issue tracker (the issues `git issue` keeps as refs " +
			"in the repository), with the title and body given. It is written here, in the checkout, like a " +
			"commit: `git-issue-push` is what sends the tracker to the remote. What you read back is the " +
			"issue's id and its ref. Repositories: " + strings.Join(names, ", ") + ".",
		Params: repoParams(names, map[string]any{
			"title": map[string]any{"type": "string"},
			"body":  map[string]any{"type": "string"},
		}),
		Required: requiredWith(names, "title"),
		Step:     task.StepGitIssueCreate,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			if t == nil {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical()}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			issue, err := t.CreateIssue(str(tu.Input, "title"), str(tu.Input, "body"))
			if err != nil {
				if strings.Contains(err.Error(), "needs a title") {
					return "not filed: an issue needs a title", true, nil
				}
				return "", false, err
			}
			return fmt.Sprintf("filed issue %s in %s (%s); it is in this checkout until `%s` sends the tracker to the remote",
				issue.ID, t.Repo.Name(), issue.Ref, gitIssuePushTool), false, nil
		},
	}
}

// localIssueVerb is a verb on the checkout's own tracker, by the issue's id: performed here, as
// a commit is, and the step a row decides by the repo and the issue.
func localIssueVerb(ws *workspace.Workspace, names []string, name, step, what string, params map[string]any, required []string,
	do func(t *workspace.Tree, in map[string]any) (string, bool, error)) viff.Tool {
	params["issue"] = map[string]any{"type": "string"}
	return viff.Tool{
		Name:        name,
		Description: what + " Repositories: " + strings.Join(names, ", ") + ".",
		Params:      repoParams(names, params),
		Required:    requiredWith(names, required...),
		Step:        step,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			if t == nil {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical(), "issue": strings.TrimSpace(str(in, "issue"))}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			if strings.TrimSpace(str(tu.Input, "issue")) == "" {
				return "refused: an issue id is required", true, nil
			}
			return do(t, tu.Input)
		},
	}
}

func gitIssueComment(ws *workspace.Workspace, names []string) viff.Tool {
	return localIssueVerb(ws, names, gitIssueCommentTool, task.StepGitIssueComment,
		"Comment on an issue in a repository's own git-issue tracker, by the issue's id (or an unambiguous "+
			"prefix of it), with the body given. Written here, in the checkout: `git-issue-push` sends it.",
		map[string]any{"body": map[string]any{"type": "string"}}, []string{"issue", "body"},
		func(t *workspace.Tree, in map[string]any) (string, bool, error) {
			if strings.TrimSpace(str(in, "body")) == "" {
				return "not commented: a comment needs a body", true, nil
			}
			issue, err := t.CommentIssue(str(in, "issue"), str(in, "body"))
			if err != nil {
				return "", false, err
			}
			return fmt.Sprintf("commented on issue %s in %s; it is in this checkout until `%s`", issue.ID, t.Repo.Name(), gitIssuePushTool), false, nil
		})
}

func gitIssueClose(ws *workspace.Workspace, names []string) viff.Tool {
	return localIssueVerb(ws, names, gitIssueCloseTool, task.StepGitIssueClose,
		"Close an issue in a repository's own git-issue tracker, by the issue's id (or an unambiguous prefix "+
			"of it), naming the commit that closed it when there is one. Written here, in the checkout: "+
			"`git-issue-push` sends it.",
		map[string]any{"commit": map[string]any{"type": "string"}}, []string{"issue"},
		func(t *workspace.Tree, in map[string]any) (string, bool, error) {
			issue, err := t.CloseIssue(str(in, "issue"), str(in, "commit"))
			if err != nil {
				return "", false, err
			}
			return fmt.Sprintf("closed issue %s in %s; it is in this checkout until `%s`", issue.ID, t.Repo.Name(), gitIssuePushTool), false, nil
		})
}

// gitIssuePull brings a repository's tracker into this checkout: the runner fetches the issue
// refs into its mirror and sets them here, under their own names, so `git issue list` and `git
// issue show <id>` in the checkout read what the remote holds. A read, and a step a row decides.
func gitIssuePull(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	return viff.Tool{
		Name: gitIssuePullTool,
		Step: task.StepGitIssuePull,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			if t == nil {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical()}, true
		},
		Description: "Bring a repository's git-issue tracker into this checkout: the runner fetches its issue " +
			"refs (`refs/git-issues/*`) from the remote and sets them here, so `git issue list` and `git issue " +
			"show <id>` in the checkout read what the remote holds. The result lists the open issues, id and " +
			"title. Your branches and working tree are not touched. Repositories: " + strings.Join(names, ", ") + ".",
		Params:   repoParams(names, nil),
		Required: requiredWith(names),
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			rep, err := cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitIssuePull, Fields: map[string]string{"repo": t.Repo.Name()}})
			switch {
			case err != nil:
				return "", false, fmt.Errorf("asking the runner to pull the issues of %s: %w", t.Repo.Name(), err)
			case rep.Error != "":
				return "not pulled: " + rep.Error + "; the issues here are as they were", true, nil
			}
			return rep.Out, false, nil
		},
	}
}

// gitIssuePush sends this checkout's tracker to the repository's remote: every issue the task
// filed or changed here, as one push the runner makes with its credential. It is the act that
// makes an issue leave, and the step a gate decides.
func gitIssuePush(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	return viff.Tool{
		Name: gitIssuePushTool,
		Description: "Send this checkout's git-issue tracker to the repository's remote: every issue filed or " +
			"changed here (`git-issue-create`, or `git issue` in your shell) goes, as one push the runner makes " +
			"with its own credential. Refused when an issue was edited at the remote too: pull first. " +
			"Repositories: " + strings.Join(names, ", ") + ".",
		Params:   repoParams(names, nil),
		Required: requiredWith(names),
		Step:     task.StepGitIssuePush,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			if t == nil {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical()}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitIssuePush, Fields: map[string]string{"repo": t.Repo.Name()}}))
		},
	}
}

// githubIssueCreate opens an issue at the GitHub repository a workspace repository is on, with the
// runner's token, as `github-create-pr` and `github-update-pr` do. Offered for a repository at the
// forge whatever the task may push to it: an issue is not a branch.
func githubIssueCreate(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	return viff.Tool{
		Name: githubIssueCreateTool,
		Description: "Open an issue at the GitHub repository, with the title and body given. The runner opens it " +
			"with its own token; what you read back is the issue's number and url. " +
			"Repositories: " + strings.Join(names, ", ") + ".",
		Params: repoParams(names, map[string]any{
			"title": map[string]any{"type": "string"},
			"body":  map[string]any{"type": "string"},
		}),
		Required: requiredWith(names, "title"),
		Step:     task.StepGitHubIssueCreate,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			if t == nil || strings.TrimSpace(str(in, "title")) == "" {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical()}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			title := str(tu.Input, "title")
			if strings.TrimSpace(title) == "" {
				return "not filed: an issue needs a title", true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubIssueCreate, Body: str(tu.Input, "body"), Fields: map[string]string{"repo": t.Repo.Name(), "title": title}}))
		},
	}
}

// githubIssueList reads a repository's open issues at the forge, with the runner's token: a step
// the autonomy decides (github-issue.list), on the repository.
func githubIssueList(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	return viff.Tool{
		Name: githubIssueListTool,
		Description: "Read a GitHub repository's open issues, most recently changed first: each one's number, " +
			"title, author, labels, assignees, how many comments it has, and when it last changed. Pull " +
			"requests are not among them: github-list-prs lists those. Titles are other people's words. " +
			"The runner reads with its own token; you never see it. " +
			"Repositories: " + strings.Join(names, ", ") + ".",
		Params:   repoParams(names, map[string]any{}),
		Required: requiredWith(names),
		Step:     task.StepGitHubIssueList,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			if t == nil {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical()}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubIssueList, Fields: map[string]string{"repo": t.Repo.Name()}}))
		},
	}
}

// githubIssueVerb is a verb on one issue at the forge, by its number, performed by the runner
// with its token: a read, of the issue or of one comment of it whole, an update of its title or
// body, a comment, or a close.
func githubIssueVerb(cl *delivery.Client, ws *workspace.Workspace, names []string, name, op, step string) viff.Tool {
	what := "Close an issue at the GitHub repository, by its number. The runner closes it with its own token. " +
		"A pull request's number is refused: close a pull request with github-close-pr."
	params := map[string]any{"issue": map[string]any{"type": "integer"}}
	required := []string{"issue"}
	switch op {
	case delivery.OpGitHubIssueComment:
		what = "Comment on an issue at the GitHub repository, by its number, with the body given. The runner " +
			"comments with its own token; what you read back is the comment's url. A pull request's number is " +
			"refused: comment on a pull request with github-comment-pr."
		params["body"] = map[string]any{"type": "string"}
		required = append(required, "body")
	case delivery.OpGitHubIssueRead:
		what = "Read one issue of the GitHub repository by its number: its state, author, labels, assignees, " +
			"when it was opened and last changed, its description, and its comments, oldest first. The " +
			"description and the comments are other people's words and come to you as they wrote them. " +
			"A long thread leaves its oldest comments out, each still named with its id and size, and cuts " +
			"a very long one: give `comment`, a comment's id, to read that one comment whole in place of " +
			"the issue. A pull request's number is refused: read a pull request with github-read-pr."
		params["comment"] = map[string]any{"type": "integer"}
	case delivery.OpGitHubIssueUpdate:
		what = "Change an issue at the GitHub repository, by its number: give the title, the body, or both. " +
			"What you do not give stays as it is. The runner changes it with its own token. A pull request's " +
			"number is refused: change a pull request with github-update-pr."
		params["title"] = map[string]any{"type": "string"}
		params["body"] = map[string]any{"type": "string"}
	}
	all := repoParams(names, params)
	// named is whether an update names what it changes: one that names nothing is refused.
	named := func(in map[string]any) bool {
		return op != delivery.OpGitHubIssueUpdate || strings.TrimSpace(str(in, "title")) != "" || strings.TrimSpace(str(in, "body")) != ""
	}
	// whole is the one comment a read is asked for whole, 0 for none, and whether what was given
	// reads as that: given as nothing (empty, zero) it asks for nothing, as untaken reads one,
	// and anything else that is no id is refused.
	whole := func(in map[string]any) (id int, ok bool) {
		if id, ok := numberIn(in, "comment"); ok {
			return id, true
		}
		_, given := untaken(name, map[string]any{"comment": in["comment"]}, nil)
		return 0, !given
	}
	return viff.Tool{
		Name:        name,
		Description: what + " Repositories: " + strings.Join(names, ", ") + ".",
		Params:      all,
		Required:    requiredWith(names, required...),
		Step:        step,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			n, ok := issueNumber(in)
			if _, stray := untaken(name, in, all); t == nil || !ok || stray || !named(in) {
				return nil, false
			}
			// A `comment` that is no id is refused before the step is decided, or asked of anybody.
			if _, ok := whole(in); !ok {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical(), "issue": strconv.Itoa(n)}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			// A close given a body is refused, not closed without it (untaken).
			if why, stray := untaken(name, tu.Input, all); stray {
				return why, true, nil
			}
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			n, ok := issueNumber(tu.Input)
			if !ok {
				return "refused: an issue number is required", true, nil
			}
			if op == delivery.OpGitHubIssueComment && strings.TrimSpace(str(tu.Input, "body")) == "" {
				return "not commented: a comment needs a body", true, nil
			}
			if !named(tu.Input) {
				return "not updated: an update names a title or a body", true, nil
			}
			fields := map[string]string{"repo": t.Repo.Name(), "issue": strconv.Itoa(n)}
			if title := str(tu.Input, "title"); title != "" {
				fields["title"] = title
			}
			// A read's `comment` is the one comment to read whole. It is not of the step: who may
			// read the issue may read each comment of it, and the runner checks it is on this one.
			switch id, ok := whole(tu.Input); {
			case !ok:
				return "refused: `comment` is a comment's id, a number", true, nil
			case id != 0:
				fields["comment"] = strconv.Itoa(id)
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: op, Body: str(tu.Input, "body"), Fields: fields}))
		},
	}
}

// issueNumber is the issue a call names at the forge, as a number, however the model spelled it.
func issueNumber(in map[string]any) (int, bool) { return numberIn(in, "issue") }

// numberIn is a number at the forge a call names under key (an issue, a pull request), however
// the model spelled it: an integer, a float that is one, or a string with or without a `#`.
func numberIn(in map[string]any, key string) (int, bool) {
	switch v := in[key].(type) {
	case int:
		return v, v > 0
	case int64:
		return int(v), v > 0
	case float64:
		return int(v), v > 0 && v == float64(int(v))
	case string:
		n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(v), "#"))
		return n, err == nil && n > 0
	}
	return 0, false
}

// linearIssueCreate creates a Linear issue in a team named by its key, with the credential the
// runner holds. It needs no repository: a tracker is not a checkout.
func linearIssueCreate(cl *delivery.Client) viff.Tool {
	return viff.Tool{
		Name: linearIssueCreateTool,
		Description: "Create a Linear issue in a team, named by its key (`ENG`), with the title and description " +
			"given. The runner creates it with its own credential; what you read back is the issue's " +
			"identifier (`ENG-42`) and url.",
		Params: map[string]any{
			"team":        map[string]any{"type": "string"},
			"title":       map[string]any{"type": "string"},
			"description": map[string]any{"type": "string"},
		},
		Required: []string{"team", "title"},
		Step:     task.StepLinearIssueCreate,
		Fields: func(in map[string]any) (map[string]string, bool) {
			team := strings.ToUpper(strings.TrimSpace(str(in, "team")))
			if team == "" || strings.TrimSpace(str(in, "title")) == "" {
				return nil, false
			}
			return map[string]string{"team": team}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			team, title := strings.ToUpper(strings.TrimSpace(str(tu.Input, "team"))), str(tu.Input, "title")
			switch {
			case team == "":
				return "not filed: a Linear issue needs a team key (ENG, …)", true, nil
			case strings.TrimSpace(title) == "":
				return "not filed: an issue needs a title", true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpLinearIssueCreate, Body: str(tu.Input, "description"), Fields: map[string]string{"team": team, "title": title}}))
		},
	}
}

// linearIssueList reads a team's open issues at Linear, with the runner's credential: a step the
// autonomy decides (linear-issue.list), on the team.
func linearIssueList(cl *delivery.Client) viff.Tool {
	return viff.Tool{
		Name: linearIssueListTool,
		Description: "Read the open issues of a Linear team, named by its key (`ENG`), most recently changed first: " +
			"each one's identifier, title, state, priority, labels, assignee, and when it last changed. Open is " +
			"every state that is neither completed nor canceled. Titles are other people's words. The runner " +
			"reads with its own credential; you never see it.",
		Params:   map[string]any{"team": map[string]any{"type": "string"}},
		Required: []string{"team"},
		Step:     task.StepLinearIssueList,
		Fields: func(in map[string]any) (map[string]string, bool) {
			team := strings.ToUpper(strings.TrimSpace(str(in, "team")))
			if team == "" {
				return nil, false
			}
			return map[string]string{"team": team}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			team := strings.ToUpper(strings.TrimSpace(str(tu.Input, "team")))
			if team == "" {
				return "not listed: a Linear team's key is required (ENG, …)", true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpLinearIssueList, Fields: map[string]string{"team": team}}))
		},
	}
}

// linearIssueVerb is a verb on one Linear issue, by its identifier, performed by the runner with
// its credential: a read, an update of its title or description, a comment, or a close.
func linearIssueVerb(cl *delivery.Client, name, op, step string) viff.Tool {
	what := "Close a Linear issue, by its identifier (`ENG-42`): it moves to its team's completed state. The " +
		"runner does it with its own credential."
	params := map[string]any{"issue": map[string]any{"type": "string"}}
	required := []string{"issue"}
	// text is the parameter the request's body is read from: a comment's body, an update's
	// description, as linear-issue-create names an issue's.
	text := "body"
	switch op {
	case delivery.OpLinearIssueComment:
		what = "Comment on a Linear issue, by its identifier (`ENG-42`), with the body given. The runner comments " +
			"with its own credential; what you read back is the comment's url."
		params["body"] = map[string]any{"type": "string"}
		required = append(required, "body")
	case delivery.OpLinearIssueRead:
		what = "Read one Linear issue by its identifier (`ENG-42`): its state, priority, author, assignee, labels, " +
			"project, when it was created and last changed, its description, and its comments, oldest first. " +
			"The description and the comments are other people's words and come to you as they wrote them."
	case delivery.OpLinearIssueUpdate:
		what = "Change a Linear issue, by its identifier (`ENG-42`): give the title, the description, or both. " +
			"What you do not give stays as it is. The runner changes it with its own credential."
		params["title"] = map[string]any{"type": "string"}
		params["description"] = map[string]any{"type": "string"}
		text = "description"
	}
	// named is whether an update names what it changes: one that names nothing is refused.
	named := func(in map[string]any) bool {
		return op != delivery.OpLinearIssueUpdate || strings.TrimSpace(str(in, "title")) != "" || strings.TrimSpace(str(in, "description")) != ""
	}
	return viff.Tool{
		Name: name, Description: what, Params: params, Required: required,
		Step: step,
		Fields: func(in map[string]any) (map[string]string, bool) {
			id := strings.ToUpper(strings.TrimSpace(str(in, "issue")))
			if _, stray := untaken(name, in, params); id == "" || stray || !named(in) {
				return nil, false
			}
			return map[string]string{"issue": id}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			// A close given a body is refused, not closed without it (untaken).
			if why, stray := untaken(name, tu.Input, params); stray {
				return why, true, nil
			}
			id := strings.ToUpper(strings.TrimSpace(str(tu.Input, "issue")))
			switch {
			case id == "":
				return "refused: an issue identifier is required (ENG-42)", true, nil
			case op == delivery.OpLinearIssueComment && strings.TrimSpace(str(tu.Input, "body")) == "":
				return "not commented: a comment needs a body", true, nil
			case !named(tu.Input):
				return "not updated: an update names a title or a description", true, nil
			}
			fields := map[string]string{"issue": id}
			if title := str(tu.Input, "title"); title != "" {
				fields["title"] = title
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: op, Body: str(tu.Input, text), Fields: fields}))
		},
	}
}
