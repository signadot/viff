package stock

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/delivery"
	"go.viff.dev/viff/pkg/runner/runnerd/viff"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// The tools a task that names repos is given, beside the agent's own: the verbs of the `git`
// system and of `github`, the forge (package systems). Each is a STEP the task's gates ask
// about (git.push, github.create-pr, github.update-pr), and each is performed by the runner,
// asked over the task's delivery channel: the runner checks it against the launch again, and
// holds the token. git-fetch reads upstream, and github-list-prs and github-read-pr read the
// forge's pull requests; a read is a step too (git.fetch, github.list-prs, github.read-pr).
// github-comment-pr and github-reply-comment comment on a pull request, its conversation and an
// inline comment's thread (github.comment-pr, github.reply-comment), github-review-pr reviews
// one (github.review-pr), and github-close-pr closes one unmerged (github.close-pr).
var (
	pushTool          = systems.Tool("git", "push")
	fetchTool         = systems.Tool("git", "fetch")
	createPRTool      = systems.Tool("github", "create-pr")
	updatePRTool      = systems.Tool("github", "update-pr")
	listPRsTool       = systems.Tool("github", "list-prs")
	readPRTool        = systems.Tool("github", "read-pr")
	commentPRTool     = systems.Tool("github", "comment-pr")
	replyCommentTool  = systems.Tool("github", "reply-comment")
	closePRTool       = systems.Tool("github", "close-pr")
	reviewPRTool      = systems.Tool("github", "review-pr")
	requestReviewTool = systems.Tool("github", "request-review")
	mergePRTool       = systems.Tool("github", "merge-pr")
)

// repoTools are what a task with repositories may ask its runner for: push and fetch for every
// repository, and the pull request tools, the writes and the reads, where the runner's forge is
// a GitHub (github). Each may be called as many times as the work needs, and the task's autonomy
// decides each call.
func repoTools(cl *delivery.Client, ws *workspace.Workspace, github bool) []viff.Tool {
	var all []string
	for _, t := range ws.Trees {
		all = append(all, t.Repo.Name())
	}
	if len(all) == 0 {
		return nil
	}
	out := []viff.Tool{pushToolFor(cl, ws, all)}
	if github {
		out = append(out, prTool(cl, ws, all, createPRTool), prTool(cl, ws, all, updatePRTool),
			listPRsToolFor(cl, ws, all), readPRToolFor(cl, ws, all),
			commentPRToolFor(cl, ws, all), replyCommentToolFor(cl, ws, all), reviewPRToolFor(cl, ws, all),
			requestReviewToolFor(cl, ws, all), mergePRToolFor(cl, ws, all), closePRToolFor(cl, ws, all))
	}
	return append(out, fetchToolFor(cl, ws, all))
}

// treeOf is the repo a use names, or the one there is when it names none.
func treeOf(ws *workspace.Workspace, names []string, in map[string]any) *workspace.Tree {
	name := str(in, "repo")
	if name == "" && len(names) == 1 {
		name = names[0]
	}
	for _, n := range names {
		if n == name {
			return ws.Tree(n)
		}
	}
	return nil
}

// oneOf requires `repo` when there is more than one to choose from.
func oneOf(names []string) []string {
	if len(names) > 1 {
		return []string{"repo"}
	}
	return nil
}

// pushToolFor is the agent's way to send work out of the sandbox: a branch of one repo, pushed,
// deleted or rewritten, as the task's autonomy decides. No branch named is the task's own. The
// runner decides again, knowing more: a deny row refuses there whatever the task sent.
func pushToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	resolve := func(in map[string]any) (t *workspace.Tree, branch, ref string, del, force bool, err error) {
		if t = treeOf(ws, names, in); t == nil {
			return nil, "", "", false, false, fmt.Errorf("there is no repository %q here; it has: %s",
				str(in, "repo"), strings.Join(names, ", "))
		}
		branch = strings.TrimSpace(str(in, "branch"))
		if branch == "" {
			branch = ws.Branch
		}
		del, _ = in["delete"].(bool)
		force, _ = in["force"].(bool)
		ref, err = runner.BranchRef(branch)
		return t, branch, ref, del, force, err
	}
	return viff.Tool{
		Name: pushTool,
		Description: "Push this task's COMMITTED work to a branch of a repository, or delete a branch there. " +
			"Commit what you want delivered first, every commit ending with the Viff-* trailers " +
			"your brief names, which $" + TrailersEnv + " also holds; uncommitted changes are never delivered, and a commit without the trailers " +
			"is refused with what is missing, and a commit authored or committed as anyone other than this " +
			"checkout's identity is refused the same way, except that a commit which rewrites one already on " +
			"the branch may keep that one's author and author date, as git does. `branch` is where it goes; omit it to push your own branch " +
			"under its own name. A push fast-forwards unless `force` says it may rewrite the branch; a " +
			"branch you created is yours to rewrite. A rewrite is refused if somebody moved the branch since " +
			"you last fetched it: fetch, and redo your work on what is there. The task's autonomy decides each push by its " +
			"repository, branch, and whether it deletes or rewrites: your brief says what it decides. The " +
			"runner holds the credential; you never see it. A push may be refused, by the autonomy, by a " +
			"supervisor or by the remote's own rules about its history, and a refusal is an answer, not " +
			"an error to retry. Repositories: " + strings.Join(names, ", ") + ".",
		Params: map[string]any{
			"repo":   map[string]any{"type": "string", "enum": names},
			"branch": map[string]any{"type": "string"},
			"delete": map[string]any{"type": "boolean"},
			"force":  map[string]any{"type": "boolean"},
		},
		Required: oneOf(names),
		Step:     task.StepGitPush,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t, branch, ref, del, force, err := resolve(in)
			if err != nil {
				return nil, false // refused before any question, by Do
			}
			fields := map[string]string{"repo": t.Repo.Repo.Canonical(), "from": t.Repo.From, "ref": ref, "delete": strconv.FormatBool(del), "force": strconv.FormatBool(force)}
			// What the runner knows of the branch, asked for now so the autonomy decides here on
			// the facts the runner decides on at the act. A runner that cannot say leaves them
			// out, and a row that names them does not match.
			if rep, err := askState(cl, t.Repo.Name(), branch); err == nil && rep.OK {
				fields["exists"], fields["own"] = strconv.FormatBool(rep.Exists), strconv.FormatBool(rep.Own)
			}
			return fields, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t, branch, _, del, force, err := resolve(tu.Input)
			if err != nil {
				return "not pushed: " + err.Error(), true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: "push", Fields: map[string]string{
				"repo": t.Repo.Name(), "branch": branch, "delete": strconv.FormatBool(del), "force": strconv.FormatBool(force)}}))
		},
	}
}

// prTool opens or updates a pull request from a branch the task pushed: its own when none is
// named, into the branch its checkout started from when no base is named. The task's autonomy
// decides it (github.create-pr, github.update-pr), and the runner requires the branch to be one
// this run pushed.
func prTool(cl *delivery.Client, ws *workspace.Workspace, names []string, name string) viff.Tool {
	resolve := func(in map[string]any) (t *workspace.Tree, head, base string, err error) {
		if t = treeOf(ws, names, in); t == nil {
			return nil, "", "", fmt.Errorf("there is no repository %q here with pull requests to open; it has: %s",
				str(in, "repo"), strings.Join(names, ", "))
		}
		head = strings.TrimPrefix(strings.TrimSpace(str(in, "head")), "refs/heads/")
		if head == "" {
			head = ws.Branch
		}
		if err := runner.CheckBranchName(head); err != nil {
			return nil, "", "", err
		}
		// An update moves the base only when it names one; a proposal opens into the branch the
		// checkout started from unless it names another.
		base = strings.TrimPrefix(strings.TrimSpace(str(in, "base")), "refs/heads/")
		if base == "" && name == createPRTool {
			base = strings.TrimPrefix(t.Repo.From, "refs/heads/")
		}
		return t, head, base, nil
	}
	what := "Open a pull request from a branch this task pushed into a base branch, with the title and body " +
		"given; if one is already open from that branch, it is found and reported rather than opened twice."
	step := task.StepGitHubCreatePR
	if name == updatePRTool {
		what = "Update the open pull request from a branch this task pushed: its title, body or base, as " +
			"given; what is not given stays as it is. Refused when none is open from that branch."
		step = task.StepGitHubUpdatePR
	}
	baseIs := "`base` omitted means the branch the checkout started from"
	params := map[string]any{
		"repo":  map[string]any{"type": "string", "enum": names},
		"head":  map[string]any{"type": "string"},
		"base":  map[string]any{"type": "string"},
		"title": map[string]any{"type": "string"},
		"body":  map[string]any{"type": "string"},
	}
	if name == updatePRTool {
		baseIs = "`base` omitted keeps the pull request's base"
	} else {
		baseIs += "; `draft: true` opens it as a draft"
		params["draft"] = map[string]any{"type": "boolean"}
	}
	return viff.Tool{
		Name: name,
		Description: what + " `head` is the branch, and omitted means your own branch, `" + ws.Branch + "`; " +
			baseIs + ". Push the branch first: a pull " +
			"request proposes what a push put there. The runner holds the credential; you never see it. " +
			"Repositories: " + strings.Join(names, ", ") + ".",
		Params:   params,
		Required: oneOf(names),
		Step:     step,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t, head, base, err := resolve(in)
			if _, stray := untaken(name, in, params); err != nil || stray {
				return nil, false
			}
			fields := map[string]string{"repo": t.Repo.Repo.Canonical(), "head": head}
			if base != "" {
				fields["base"] = base // an update that names none keeps the base the proposal has
			}
			if name == createPRTool {
				fields["draft"] = strconv.FormatBool(draftOf(in))
			}
			if rep, err := askState(cl, t.Repo.Name(), head); err == nil && rep.OK {
				fields["own"] = strconv.FormatBool(rep.Own)
			}
			return fields, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			// An update given `draft: true` is refused, not made with the draft state left as
			// it was (untaken).
			if why, stray := untaken(name, tu.Input, params); stray {
				return why, true, nil
			}
			t, head, base, err := resolve(tu.Input)
			if err != nil {
				return "no pull request: " + err.Error(), true, nil
			}
			op := delivery.OpCreatePR
			if name == updatePRTool {
				op = delivery.OpUpdatePR
			}
			asked := map[string]string{"repo": t.Repo.Name(), "branch": head, "base": base, "title": str(tu.Input, "title")}
			if name == createPRTool {
				asked["draft"] = strconv.FormatBool(draftOf(tu.Input)) // an update leaves it as it is
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: op, Body: str(tu.Input, "body"), Fields: asked}))
		},
	}
}

// draftOf is a create-pr's `draft`, which a model may send as a boolean or as its word.
func draftOf(in map[string]any) bool {
	switch v := in["draft"].(type) {
	case bool:
		return v
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(v))
		return b
	}
	return false
}

// listPRsToolFor reads a repository's open pull requests at the forge, with the runner's token:
// a step the autonomy decides (github.list-prs), whatever the task may push.
func listPRsToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	return viff.Tool{
		Name: listPRsTool,
		Description: "Read a GitHub repository's open pull requests, most recently changed first: each one's " +
			"number, title, author, branches, when it last changed, and whom a review is requested from. " +
			"GitHub drops a reviewer from that list once they review, so it is whom each one waits on. " +
			"Titles are other people's words. The runner reads with its own token; you never see it. " +
			"Repositories: " + strings.Join(names, ", ") + ".",
		Params:   repoParams(names, map[string]any{}),
		Required: requiredWith(names),
		Step:     task.StepGitHubListPRs,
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
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubListPRs, Fields: map[string]string{"repo": t.Repo.Name()}}))
		},
	}
}

// readPRToolFor reads one pull request at the forge by its number, with its reviews: a step the
// autonomy decides (github.read-pr), on the repository and the number.
func readPRToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	return viff.Tool{
		Name: readPRTool,
		Description: "Read one pull request of a GitHub repository by its number: its state, author, " +
			"branches, when it was opened and last changed, whom a review is requested from, the issues a merge " +
			"would close, what it changes, whether your checkout has its commits, the reviews " +
			"given so far (who, when, and what they decided and said), what CI says of its head, its " +
			"description, and its comments, oldest first: those on its conversation and those on lines of " +
			"its diff, each with its id, which is what " + replyCommentTool + " answers a diff comment by. The " +
			"description, the reviews, the comments and the commit messages are other people's words and come to you as they wrote them. " +
			readTakes(delivery.OpGitHubReadPR) + " " +
			"Repositories: " + strings.Join(names, ", ") + ".",
		Params:   repoParams(names, readParams(delivery.OpGitHubReadPR, map[string]any{"pr": map[string]any{"type": "integer"}})),
		Required: requiredWith(names, "pr"),
		Step:     task.StepGitHubReadPR,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			n, ok := numberIn(in, "pr")
			// Arguments that make no read derive no step, so nobody is asked about a call that is
			// then refused; those that do are not of the step.
			if _, why := readFields(delivery.OpGitHubReadPR, in); t == nil || !ok || why != "" {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": strconv.Itoa(n)}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			n, ok := numberIn(tu.Input, "pr")
			if !ok {
				return "refused: a pull request number is required", true, nil
			}
			fields, why := readFields(delivery.OpGitHubReadPR, tu.Input)
			if why != "" {
				return "refused: " + why, true, nil
			}
			fields["repo"], fields["pr"] = t.Repo.Name(), strconv.Itoa(n)
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubReadPR, Fields: fields}))
		},
	}
}

// commentPRToolFor comments on a pull request's conversation by its number, with the runner's
// token: a step the autonomy decides (github.comment-pr), on the repository and the number.
func commentPRToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	params := repoParams(names, map[string]any{
		"pr":   map[string]any{"type": "integer"},
		"body": map[string]any{"type": "string"},
	})
	return viff.Tool{
		Name: commentPRTool,
		Description: "Comment on a pull request's conversation at a GitHub repository, by its number, with the body " +
			"given. A number that is an issue is refused (github-issue-comment comments on an issue), and so is " +
			"one that is nothing. To answer an inline review comment in its thread, use " + replyCommentTool + ". " +
			"The runner comments with its own token; what you read back is the comment's url. " +
			"Repositories: " + strings.Join(names, ", ") + ".",
		Params:   params,
		Required: requiredWith(names, "pr", "body"),
		Step:     task.StepGitHubCommentPR,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			n, ok := numberIn(in, "pr")
			if _, stray := untaken(commentPRTool, in, params); t == nil || !ok || stray {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": strconv.Itoa(n)}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			// A comment given a review comment's id is refused, not made on the conversation
			// where a reply in the thread was meant (untaken).
			if why, stray := untaken(commentPRTool, tu.Input, params); stray {
				return why, true, nil
			}
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			n, ok := numberIn(tu.Input, "pr")
			if !ok {
				return "refused: a pull request number is required", true, nil
			}
			if strings.TrimSpace(str(tu.Input, "body")) == "" {
				return "not commented: a comment needs a body", true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubCommentPR, Body: str(tu.Input, "body"), Fields: map[string]string{"repo": t.Repo.Name(), "pr": strconv.Itoa(n)}}))
		},
	}
}

// reviewPRToolFor reviews a pull request by its number: a step the autonomy decides
// (github.review-pr), on the repository, the number and the event, so a row can let a task
// comment and ask before it approves. The body and the comments on lines are the review's, carried
// to the runner as its body (delivery.Review).
func reviewPRToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	params := repoParams(names, map[string]any{
		"pr":    map[string]any{"type": "integer"},
		"event": map[string]any{"type": "string", "enum": delivery.ReviewEvents},
		"body":  map[string]any{"type": "string"},
		"comments": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string"},
					"line":       map[string]any{"type": "integer"},
					"side":       map[string]any{"type": "string", "enum": []string{"LEFT", "RIGHT"}},
					"start_line": map[string]any{"type": "integer"},
					"start_side": map[string]any{"type": "string", "enum": []string{"LEFT", "RIGHT"}},
					"body":       map[string]any{"type": "string"},
				},
				"required": []string{"path", "line", "body"},
			},
		},
	})
	event := func(in map[string]any) (string, bool) {
		e := strings.TrimSpace(str(in, "event"))
		for _, ok := range delivery.ReviewEvents {
			if e == ok {
				return e, true
			}
		}
		return e, false
	}
	return viff.Tool{
		Name: reviewPRTool,
		Description: "Review a pull request at a GitHub repository, by its number: `event` is approve, request-changes " +
			"or comment, with a `body`, and `comments` on lines of its diff, each a path, a line (the last of a " +
			"range from start_line), a side (RIGHT, the head, absent; LEFT, the base) and a body. A request for " +
			"changes needs a body; a comment needs a body or a comment on a line. An approval is of the commit the " +
			"runner gave your checkout as the pull request's head, and only where that is its head now: fetch it " +
			"with git-fetch and read it first, since with none, or an older one, an approval is refused. The review is made with the runner's reviewing account, which can " +
			"approve a pull request a task opened where the runner has one of its own, and counts toward a " +
			"required review as any approval does; its body ends with a line naming this task and whose it is. " +
			"GitHub keeps one standing review per account, so a later approval or request for changes from any " +
			"task replaces this one's. A number that is an issue, or nothing, is refused, and so is a review " +
			"GitHub will not take, with its reason. Repositories: " + strings.Join(names, ", ") + ".",
		Params:   params,
		Required: requiredWith(names, "pr", "event"),
		Step:     task.StepGitHubReviewPR,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			n, ok := numberIn(in, "pr")
			e, okE := event(in)
			if _, stray := untaken(reviewPRTool, in, params); t == nil || !ok || !okE || stray {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": strconv.Itoa(n), "event": e}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			if why, stray := untaken(reviewPRTool, tu.Input, params); stray {
				return why, true, nil
			}
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			n, ok := numberIn(tu.Input, "pr")
			if !ok {
				return "refused: a pull request number is required", true, nil
			}
			e, ok := event(tu.Input)
			if !ok {
				return fmt.Sprintf("refused: %q is no review event: %s", e, strings.Join(delivery.ReviewEvents, ", ")), true, nil
			}
			r, why := reviewIn(tu.Input)
			if why != "" {
				return "refused: " + why, true, nil
			}
			body, err := codec.Marshal(r, codec.Tony)
			if err != nil {
				return "", false, err
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubReviewPR, Body: string(body),
				Fields: map[string]string{"repo": t.Repo.Name(), "pr": strconv.Itoa(n), "event": e}}))
		},
	}
}

// requestReviewToolFor asks a person to review a pull request, by its number and their login: a
// step the autonomy decides (github.request-review) on the reviewer, since GitHub notifies them.
// The runner makes the request with its credential for the repository.
func requestReviewToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	params := repoParams(names, map[string]any{
		"pr":       map[string]any{"type": "integer"},
		"reviewer": map[string]any{"type": "string"},
	})
	return viff.Tool{
		Name: requestReviewTool,
		Description: "Ask a person to review a pull request at a GitHub repository, by its number and their GitHub " +
			"login (`reviewer`, one a call). GitHub notifies them. A team is not asked through this tool. A closed " +
			"or merged pull request is refused, and so is a reviewer GitHub will not ask (one who cannot see the " +
			"repository, or the pull request's author), with its reason. A number that is an issue, or nothing, is " +
			"refused. Repositories: " + strings.Join(names, ", ") + ".",
		Params:   params,
		Required: requiredWith(names, "pr", "reviewer"),
		Step:     task.StepGitHubRequestReview,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			n, ok := numberIn(in, "pr")
			login, why := delivery.ReviewerLogin(str(in, "reviewer"))
			if _, stray := untaken(requestReviewTool, in, params); t == nil || !ok || why != "" || stray {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": strconv.Itoa(n), "reviewer": login}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			if why, stray := untaken(requestReviewTool, tu.Input, params); stray {
				return why, true, nil
			}
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			n, ok := numberIn(tu.Input, "pr")
			if !ok {
				return "refused: a pull request number is required", true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubRequestReview,
				Fields: map[string]string{"repo": t.Repo.Name(), "pr": strconv.Itoa(n), "reviewer": str(tu.Input, "reviewer")}}))
		},
	}
}

// mergePRToolFor merges a pull request by its number: a step the autonomy decides
// (github.merge-pr) on the pull request's base, the commit and whether it is this task's, which the
// tool asks the runner for before the decision (delivery.OpMergeState), as a push asks for a
// branch's. The runner merges the commit it gave the checkout as the head, never one the task
// names.
func mergePRToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	params := repoParams(names, map[string]any{
		"pr":     map[string]any{"type": "integer"},
		"method": map[string]any{"type": "string", "enum": delivery.MergeMethods},
	})
	return viff.Tool{
		Name: mergePRTool,
		Description: "Merge a pull request at a GitHub repository, by its number, with `method` merge, squash or rebase. " +
			"The runner merges the commit it gave your checkout as the pull request's head, at your last git-fetch " +
			"or your push to it, and only where that is its head now: after anybody else pushes to it, fetch it with " +
			"git-fetch and read what changed first. `merge` keeps the commits as they are, their Viff-* trailers with " +
			"them. `squash` makes one new commit that may lose the trailers, which tie what merged to the task that " +
			"made it, so a squash of commits a task made is refused. `rebase` makes new commits, with new ids. " +
			"Where a person is asked, their yes is for the commit the question showed: push or fetch after it, and the " +
			"merge is asked about again. A merge into the default branch can close the issues the pull " +
			"request's body or its commits name (`Fixes #12`), in other repositories too, and Linear may move linked " +
			"issues to Done. Branch protection, required reviews and checks are GitHub's, and a merge they refuse is " +
			"refused with GitHub's reason. A head in a fork, a merged or closed pull request, and a number that is an " +
			"issue, or nothing, are refused. Repositories: " + strings.Join(names, ", ") + ".",
		Params:   params,
		Required: requiredWith(names, "pr", "method"),
		Step:     task.StepGitHubMergePR,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			n, ok := numberIn(in, "pr")
			method := str(in, "method")
			if _, stray := untaken(mergePRTool, in, params); t == nil || !ok || stray || cl == nil {
				return nil, false
			}
			fields := map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": strconv.Itoa(n), "method": method}
			// The base, commit and own are the runner's word; a merge it would refuse is refused before
			// any gate, and Do says why. Where the runner could not say (GitHub did not answer),
			// the merge is a step still, without them, as a push is: its gates decide it.
			rep, err := cl.Ask(delivery.Request{Op: delivery.OpMergeState, Fields: map[string]string{"repo": t.Repo.Name(), "pr": strconv.Itoa(n), "method": method}})
			switch {
			case err == nil && rep.Refused != "":
				return nil, false
			case err == nil && rep.OK:
				fields["base"], fields["commit"], fields["own"] = rep.Base, rep.Commit, strconv.FormatBool(rep.Own)
			}
			return fields, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			if why, stray := untaken(mergePRTool, tu.Input, params); stray {
				return why, true, nil
			}
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			n, ok := numberIn(tu.Input, "pr")
			if !ok {
				return "refused: a pull request number is required", true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubMergePR,
				Fields: map[string]string{"repo": t.Repo.Name(), "pr": strconv.Itoa(n), "method": str(tu.Input, "method")}}))
		},
	}
}

// reviewIn is the review a call writes: its body, and its comments on lines, each a document as
// the parameters say one (from a shell, viff-call-tool parses each `-comments` into one). A
// comment that is no document, or whose line is no number, is said why; what the runner checks of
// the rest (a path, a body) it says itself.
func reviewIn(in map[string]any) (delivery.Review, string) {
	r := delivery.Review{Body: str(in, "body")}
	var list []any
	switch v := in["comments"].(type) {
	case nil:
	case []any:
		list = v
	default:
		return r, "`comments` is not a list of comments"
	}
	for i, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return r, fmt.Sprintf("comment %d is not one: a path, a line and a body", i+1)
		}
		line, ok := numberIn(m, "line")
		if !ok {
			return r, fmt.Sprintf("comment %d names no line", i+1)
		}
		c := delivery.ReviewComment{Path: str(m, "path"), Line: line, Side: str(m, "side"), StartSide: str(m, "start_side"), Body: str(m, "body")}
		if _, has := m["start_line"]; has {
			if c.StartLine, ok = numberIn(m, "start_line"); !ok {
				return r, fmt.Sprintf("comment %d's start_line is not a line", i+1)
			}
		}
		r.Comments = append(r.Comments, c)
	}
	return r, ""
}

// closePRToolFor closes a pull request by its number, unmerged, with the runner's token: a step
// the autonomy decides (github.close-pr), on the repository and the number.
func closePRToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	params := repoParams(names, map[string]any{"pr": map[string]any{"type": "integer"}})
	return viff.Tool{
		Name: closePRTool,
		Description: "Close a pull request at a GitHub repository without merging it, by its number. A number " +
			"that is an issue is refused (github-issue-close closes an issue), and so is one that is nothing " +
			"or a pull request already merged. It takes no comment: say why first with " + commentPRTool + ". " +
			"The runner closes it with its own token. Repositories: " + strings.Join(names, ", ") + ".",
		Params:   params,
		Required: requiredWith(names, "pr"),
		Step:     task.StepGitHubClosePR,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			n, ok := numberIn(in, "pr")
			if _, stray := untaken(closePRTool, in, params); t == nil || !ok || stray {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": strconv.Itoa(n)}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			// A close given a body is refused, not closed without it (untaken).
			if why, stray := untaken(closePRTool, tu.Input, params); stray {
				return why, true, nil
			}
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return noSuchRepo(tu.Input, names), true, nil
			}
			n, ok := numberIn(tu.Input, "pr")
			if !ok {
				return "refused: a pull request number is required", true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubClosePR, Fields: map[string]string{"repo": t.Repo.Name(), "pr": strconv.Itoa(n)}}))
		},
	}
}

// replyCommentToolFor replies in the thread of an inline review comment, by the pull request and
// the comment's id: a step the autonomy decides (github.reply-comment), on the repository, the
// number and the id as the task gave them. The runner checks that the thread is on that pull
// request.
func replyCommentToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	fields := func(in map[string]any) (t *workspace.Tree, pr, comment int, ok bool) {
		t = treeOf(ws, names, in)
		pr, okPR := numberIn(in, "pr")
		comment, okC := numberIn(in, "comment")
		return t, pr, comment, t != nil && okPR && okC
	}
	return viff.Tool{
		Name: replyCommentTool,
		Description: "Reply in the thread of an inline review comment (a comment on a pull request's diff), " +
			"by the pull request's number and the comment's id, with the body given. A reply to a reply goes " +
			"into the thread it is in. A comment on the pull request's conversation has no thread and is " +
			"refused: answer it with " + commentPRTool + ". So is a comment on another pull request. The " +
			"runner replies with its own token; what you read back is the reply's url. " +
			"Repositories: " + strings.Join(names, ", ") + ".",
		Params: repoParams(names, map[string]any{
			"pr":      map[string]any{"type": "integer"},
			"comment": map[string]any{"type": "integer"},
			"body":    map[string]any{"type": "string"},
		}),
		Required: requiredWith(names, "pr", "comment", "body"),
		Step:     task.StepGitHubReplyComment,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t, pr, comment, ok := fields(in)
			if !ok {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": strconv.Itoa(pr), "comment": strconv.Itoa(comment)}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t, pr, comment, ok := fields(tu.Input)
			switch {
			case t == nil:
				return noSuchRepo(tu.Input, names), true, nil
			case !ok:
				return "refused: a pull request number and a comment id are required", true, nil
			case strings.TrimSpace(str(tu.Input, "body")) == "":
				return "not replied: a reply needs a body", true, nil
			}
			return relay(cl.Ask(delivery.Request{Decision: tu.Decision, Op: delivery.OpGitHubReplyComment, Body: str(tu.Input, "body"), Fields: map[string]string{"repo": t.Repo.Name(), "pr": strconv.Itoa(pr), "comment": strconv.Itoa(comment)}}))
		},
	}
}

// fetchToolFor is the agent's way to see upstream move: the runner fetches, and the checkout's
// `mirror/*` refs and tags move to where upstream's branches and tags are. What to do with them is
// the agent's own git: rebase, merge, diff, or nothing.
func fetchToolFor(cl *delivery.Client, ws *workspace.Workspace, names []string) viff.Tool {
	return viff.Tool{
		Name: fetchTool,
		Description: "Bring this checkout's view of a repository's upstream up to date: the runner fetches " +
			"the remote and moves the `mirror/*` refs here (`mirror/main`, …) and the tags to where its branches " +
			"and tags now are. Your own branch and working tree are not touched; rebase onto or diff against `mirror/<branch>` " +
			"yourself. Use it when the base may have moved under you, before pushing to a branch that must " +
			"fast-forward, or to read what another task delivered. Repositories: " + strings.Join(names, ", ") + ".",
		Params:   map[string]any{"repo": map[string]any{"type": "string", "enum": names}},
		Required: oneOf(names),
		Step:     task.StepGitFetch,
		Fields: func(in map[string]any) (map[string]string, bool) {
			t := treeOf(ws, names, in)
			if t == nil {
				return nil, false
			}
			return map[string]string{"repo": t.Repo.Repo.Canonical(), "from": t.Repo.From}, true
		},
		Do: func(ctx context.Context, tu task.ToolUse) (string, bool, error) {
			t := treeOf(ws, names, tu.Input)
			if t == nil {
				return fmt.Sprintf("there is no repository %q here; it has: %s",
					str(tu.Input, "repo"), strings.Join(names, ", ")), true, nil
			}
			rep, err := cl.Ask(delivery.Request{Decision: tu.Decision, Op: "fetch", Fields: map[string]string{"repo": t.Repo.Name()}})
			switch {
			case err != nil:
				return "", false, fmt.Errorf("asking the runner to fetch %s: %w", t.Repo.Name(), err)
			case rep.Error != "":
				// An answer rather than a failure: the agent can work around a remote it can't
				// reach now, and mirror/* stand.
				return "not fetched: " + rep.Error + "; mirror/* and the tags are as they were", true, nil
			case len(rep.Updated) == 0:
				return "fetched " + t.Repo.Name() + ": nothing new; mirror/* and the tags already match upstream", false, nil
			}
			return "fetched " + t.Repo.Name() + ": " + strings.Join(rep.Updated, ", "), false, nil
		},
	}
}

// relay turns the runner's answer into the tool's: a refusal is an answer the agent re-plans on,
// a failure is an error, and anything else is what happened.
func relay(rep delivery.Reply, err error) (string, bool, error) {
	switch {
	case err != nil:
		return "", false, fmt.Errorf("asking the runner: %w", err)
	case rep.Refused != "":
		return "refused: " + rep.Refused, true, nil
	case rep.Error != "":
		return "", false, fmt.Errorf("%s", rep.Error)
	}
	return rep.Out, false, nil
}

// repoBrief tells the agent what its working directory holds, and how its work leaves: commit
// it, with the trailers and as the checkout's identity, then push, as the autonomy decides. It
// rides the prompt, for the reason #16 gave: the default frame is derived from the tools and
// gates, and this is the runner's convention, not advice.
func repoBrief(ws *workspace.Workspace, trailers []string, l *runner.Launch) string {
	b := ws.Brief()
	if !ws.Deliverable(l) {
		if len(ws.Trees) > 0 {
			b += "Nothing here is delivered anywhere: the task's autonomy refuses every push.\n\n"
		}
		return b
	}
	b += "To deliver work, commit it in the repository it belongs to, then call `git-push`, naming the " +
		"branch it goes to; with no branch it pushes your own branch, `" + ws.Branch + "`, under that " +
		"name. What the task's autonomy decides about a push (by repo, ref, delete, force): " +
		l.Autonomy.About(task.StepGitPush) + ". Only commits are delivered; uncommitted " +
		"changes stay here. End every commit message with these trailers, as its last paragraph, exactly:\n"
	for _, line := range trailers {
		b += "  " + line + "\n"
	}
	id := workspace.IdentityFor(l)
	b += "A push of a commit without them is refused and tells you what is missing. Commit as `" +
		id.Name + " <" + id.Email + ">`, the identity this checkout is configured with: leave it as it " +
		"is, and set no GIT_AUTHOR_*/GIT_COMMITTER_* or user.* of your own; a commit carrying another " +
		"identity is refused at push. If upstream may " +
		"have moved since you started, `git-fetch` updates the `mirror/*` refs and the tags here and you " +
		"rebase onto them yourself.\n\n"
	return b
}

// askState is what the runner knows of a branch (delivery.OpState), for a tool deciding a step
// about it; a tool built with no channel, as a test builds one, is told nothing.
func askState(cl *delivery.Client, repo, branch string) (delivery.Reply, error) {
	if cl == nil {
		return delivery.Reply{}, errors.New("no delivery channel")
	}
	return cl.Ask(delivery.Request{Op: delivery.OpState, Fields: map[string]string{"repo": repo, "branch": branch}})
}
