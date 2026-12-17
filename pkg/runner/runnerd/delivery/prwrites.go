package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/systems"
	"go.viff.dev/viff/pkg/task"
)

// A REQUEST FOR A REVIEW: github.request-review. GitHub notifies the reviewer, so the reviewer is
// a field of the step, one login a call: a row matches a person, and nothing has to say how a
// row matches a list. A team is not asked through it. The request is made with the task's
// credential, as a comment is.
const OpGitHubRequestReview = "github.request-review"

// A MERGE: github.merge-pr. Its `base`, `commit` and `own` are the runner's word, read from the pull
// request before the decision, so a row can let a task merge into a feature branch and ask on
// anything into main; `method` is the task's.
//
// A TASK MERGES ONLY A COMMIT THE RUNNER BROUGHT IT. The merge names, as GitHub's `sha`, the
// commit the runner last put at the checkout's `mirror/<head>` (workspace.Tree.Recorded), or the
// one a push of the task's put at the forge since, and never one read back from the checkout,
// whose refs the task's shell can move. GitHub refuses the merge (409) where that is not the pull
// request's head. A head in a fork, or one the runner gave the checkout no commit of, is refused,
// and so is a head that has moved past it, naming git-fetch.
//
// AN ANSWER IS FOR ONE COMMIT. `commit` is the one the merge would send, so a question about a
// merge shows it, and where the task pushes or fetches while the question waits, the merge it then
// asks for is another call (Task.Answered), refused until it is asked about.
//
// A SQUASH MAY NOT BE TIED TO A TASK. It makes one new commit, whose message GitHub composes by
// the repository's settings (by default a lone commit's own message, or the pull request's title
// and a list of the commits), so the Viff-* trailers the task's commits carry may be lost, and
// they are how a commit is tied to the task that made it. A squash of commits that carry a
// `Viff-Task` trailer is refused, naming `merge`, which keeps them; a squash of commits with none
// (a person's) is the row's to decide.
//
// The merge is made with the task's credential. GitHub enforces the repository's own rules
// (branch protection, required reviews and checks, the methods it allows), and a merge they
// refuse is a refusal with GitHub's reason.
const OpGitHubMergePR = "github.merge-pr"

// OpMergeState asks what a merge would be decided on, before the task's own decision: the pull
// request's base, the commit that would merge, and whether it is this task's, which only the
// runner can say. It answers what a read of the pull request would, to a task whose environment gives github.merge-pr, and
// what no merge could be made of is refused as the merge itself would be.
const OpMergeState = "merge-state"

// MergeMethods is the methods a merge may be made with, as a step says them and GitHub spells
// them.
var MergeMethods = []string{"merge", "squash", "rebase"}

// githubRequestReview answers a `github.request-review`: the step decided by the launch's
// autonomy and the runner's ceiling on the pull request and the reviewer as the task named them,
// then the request with the task's credential.
func (s *Server) githubRequestReview(ctx context.Context, tk Task, req Request) (asked, Reply) {
	t := tk.Workspace.Tree(req.Field("repo"))
	if t == nil {
		return before(Reply{Error: fmt.Sprintf("no repository %q in this workspace", req.Field("repo"))})
	}
	if _, has := s.Ceilings["github"]; !has {
		return before(Reply{Refused: "this runner writes nothing at GitHub for its tasks: it has no `github` system"})
	}
	reviewer, why := ReviewerLogin(req.Field("reviewer"))
	if why != "" {
		return before(Reply{Refused: why})
	}
	fields := map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": numbered(req.Field("pr")), "reviewer": reviewer}
	return asking(task.NewStep(OpGitHubRequestReview, fields), func() Reply {
		owner, name, err := RepoPath(t.Repo.Remote)
		if err != nil {
			return Reply{Refused: err.Error()}
		}
		n, err := strconv.Atoi(req.Field("pr"))
		if err != nil || n <= 0 {
			return Reply{Refused: fmt.Sprintf("%q is not a pull request number", req.Field("pr"))}
		}
		tok, err := tk.Credential(t.Repo)
		if err != nil {
			return Reply{Error: err.Error()}
		}
		out, refused, err := RequestGitHubReview(ctx, s.http(), tok, s.Services.GitHubAPI, owner, name, n, reviewer)
		switch {
		case err != nil:
			return Reply{Error: err.Error()}
		case refused != "":
			return Reply{Refused: refused}
		}
		fmt.Fprintf(s.Log, "delivery: %s: %s\n", tk.ID, out)
		return Reply{OK: true, Out: out}
	})
}

// ReviewerLogin is a reviewer as a step says it, a GitHub login in lower case without its `@`,
// or why it is none: a team (`org/team`) is not asked through request-review, and a login is one
// word.
func ReviewerLogin(s string) (login, refused string) {
	login = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "@"))
	switch {
	case login == "":
		return "", "a request for a review names its reviewer, a GitHub login"
	case strings.Contains(login, "/"):
		return "", fmt.Sprintf("%q is a team: request-review asks a person, by their GitHub login", s)
	case strings.ContainsAny(login, " \t\n,"):
		return "", fmt.Sprintf("%q is not one GitHub login: request-review asks one reviewer a call", s)
	}
	return login, ""
}

// RequestGitHubReview asks reviewer to review pull request n, with token. A number that is not a
// pull request, a pull request that is closed or merged, and a reviewer GitHub will not ask (one
// who cannot see the repository, the pull request's author) are refusals naming why.
func RequestGitHubReview(ctx context.Context, hc *http.Client, token, api, owner, repo string, n int, reviewer string) (out, refused string, err error) {
	at := fmt.Sprintf("%s/repos/%s/%s", api, url.PathEscape(owner), url.PathEscape(repo))
	p, refused, err := pullRequestAt(ctx, hc, token, at, owner, repo, n, "a review is requested on a pull request")
	if err != nil || refused != "" {
		return "", refused, err
	}
	switch {
	case p.Merged:
		return "", fmt.Sprintf("pull request #%d is merged: a review is requested on an open pull request", n), nil
	case p.State != "open":
		return "", fmt.Sprintf("pull request #%d is closed: a review is requested on an open pull request", n), nil
	}
	var got struct {
		HTMLURL            string   `json:"html_url"`
		RequestedReviewers []ghUser `json:"requested_reviewers"`
	}
	err = githubAPI(ctx, hc, token, http.MethodPost, fmt.Sprintf("%s/pulls/%d/requested_reviewers", at, n), map[string]any{"reviewers": []string{reviewer}}, &got)
	var st *githubStatus
	if errors.As(err, &st) && st.Code == http.StatusUnprocessableEntity {
		return "", fmt.Sprintf("GitHub would not ask %s to review pull request #%d: %s", reviewer, n, st.Error()), nil
	}
	if err != nil {
		return "", "", fmt.Errorf("requesting a review of pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	waiting := ""
	if !slices.ContainsFunc(got.RequestedReviewers, func(u ghUser) bool { return strings.EqualFold(u.Login, reviewer) }) {
		// GitHub took the request and does not list them among those a review waits on: said,
		// rather than claimed as asked.
		waiting = " (GitHub does not list them among those a review waits on)"
	}
	return fmt.Sprintf("asked %s to review pull request #%d at %s/%s%s: %s", reviewer, n, owner, repo, waiting, got.HTMLURL), "", nil
}

// mergeFacts is what a merge of the task's request would be decided on and would merge: the
// step's fields, read from the pull request with the task's credential (its base, whether its
// head is this task's), and the commit the runner would send as its head. refused is why no
// merge of it can be made, before anybody is asked about one.
func (s *Server) mergeFacts(ctx context.Context, tk Task, t *workspace.Tree, req Request) (fields map[string]string, commit, refused string, err error) {
	method := req.Field("method")
	if !slices.Contains(MergeMethods, method) {
		return nil, "", fmt.Sprintf("%q is no merge method: %s", method, strings.Join(MergeMethods, ", ")), nil
	}
	n, err := strconv.Atoi(req.Field("pr"))
	if err != nil || n <= 0 {
		return nil, "", fmt.Sprintf("%q is not a pull request number", req.Field("pr")), nil
	}
	owner, name, err := RepoPath(t.Repo.Remote)
	if err != nil {
		return nil, "", err.Error(), nil
	}
	tok, err := tk.Credential(t.Repo)
	if err != nil {
		return nil, "", "", err
	}
	hc := s.http()
	at := fmt.Sprintf("%s/repos/%s/%s", s.Services.GitHubAPI, url.PathEscape(owner), url.PathEscape(name))
	p, refused, err := pullRequestAt(ctx, hc, tok, at, owner, name, n, "a merge is of a pull request")
	if err != nil || refused != "" {
		return nil, "", refused, err
	}
	switch {
	case p.Merged:
		return nil, "", fmt.Sprintf("pull request #%d is merged already", n), nil
	case p.State != "open":
		return nil, "", fmt.Sprintf("pull request #%d is closed: a merge is of an open pull request", n), nil
	case p.Head == nil || p.Base == nil:
		return nil, "", fmt.Sprintf("GitHub says no head or base of pull request #%d", n), nil
	}
	if where := headElsewhere(p); where != "" {
		return nil, "", fmt.Sprintf("pull request #%d's head is in %s, not in this checkout: a merge is of a commit the runner gave the task, and it gave it none of this", n, where), nil
	}
	commit, ok := tk.landed[t.Repo.Name()+" refs/heads/"+p.Head.Ref]
	if !ok {
		commit, ok = t.Recorded(p.Head.Ref)
	}
	switch {
	case !ok:
		return nil, "", fmt.Sprintf("the checkout has no commit of %s: a merge is of a commit the runner gave the task, so fetch it with git-fetch and read it first", p.Head.Ref), nil
	case commit != p.Head.SHA:
		return nil, "", fmt.Sprintf("pull request #%d's head is %s, and the checkout's is %s: a merge is of the head the task read, so fetch it with git-fetch and read what changed first", n, short(p.Head.SHA), short(commit)), nil
	}
	if method == "squash" {
		tied, read, err := trailered(ctx, hc, tok, at, n)
		if err != nil {
			return nil, "", "", fmt.Errorf("reading the commits of pull request #%d of %s/%s: %w", n, owner, name, err)
		}
		if tied > 0 {
			return nil, "", fmt.Sprintf("%d commit(s) of pull request #%d carry a Viff-Task trailer, and a squash makes one new commit that may lose them, so what merged might no longer be tied to the task that made it: merge it with `merge`, which keeps the commits", tied, n), nil
		}
		if p.Commits > read {
			return nil, "", fmt.Sprintf("pull request #%d has %d commits and GitHub lists %d of them, so whether the rest carry a Viff-Task trailer, which a squash may lose, is not known: merge it with `merge`, which keeps the commits", n, p.Commits, read), nil
		}
	}
	// Own is create-pr's: the head's tip is a commit this task made, in the checkout with its
	// trailers (workspace.Tree.Made). The tip is GitHub's word, and the commit the runner gave
	// the checkout, which it was just found to be.
	own := t.Made(plumbing.NewHash(commit), tk.Launch)
	fields = map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": strconv.Itoa(n), "base": p.Base.Ref,
		"commit": commit, "method": method, "own": strconv.FormatBool(own)}
	return fields, commit, "", nil
}

// traileredMax is the most commits of a pull request a squash's check reads: GitHub lists no
// more than 250 of them.
const traileredMax = 250

// trailered is how many of pull request n's commits carry a `Viff-Task` trailer: those a squash
// might leave tied to no task. read is how many commits it read, which is fewer than the pull
// request has where GitHub does not list them all.
func trailered(ctx context.Context, hc *http.Client, token, at string, n int) (tied, read int, err error) {
	for page := 1; read < traileredMax; page++ {
		var commits []struct {
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		}
		if err := githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/pulls/%d/commits?per_page=100&page=%d", at, n, page), nil, &commits, readLimit); err != nil {
			return 0, 0, err
		}
		for _, c := range commits {
			if hasTaskTrailer(c.Commit.Message) {
				tied++
			}
		}
		read += len(commits)
		if len(commits) < 100 {
			break
		}
	}
	return tied, read, nil
}

// hasTaskTrailer is whether a commit message's trailers, its last paragraph as git reads them,
// name a task.
func hasTaskTrailer(msg string) bool {
	paras := strings.Split(strings.TrimRight(msg, "\n"), "\n\n")
	for _, line := range strings.Split(paras[len(paras)-1], "\n") {
		if k, _, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Viff-Task") {
			return true
		}
	}
	return false
}

// mergeOutside is why a merge of the repository is outside the task's environment whatever its
// other fields, "" where some merge of it is given. It is read before the pull request is: a
// task given no merge has nothing read at GitHub for one.
func mergeOutside(tk Task, t *workspace.Tree, req Request) string {
	env := tk.environment()
	if env.Reaches("github", []string{"merge-pr"}, map[string]*ir.Node{"repo": ir.FromString(t.Repo.Repo.Canonical())}) {
		return ""
	}
	why, _ := env.Refuses(task.StepGitHubMergePR, systems.FieldsDoc(task.StepGitHubMergePR,
		map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": numbered(req.Field("pr")), "method": req.Field("method")}))
	return "refused: outside the environment: " + cmp.Or(why, "the environment gives `github` no block for "+t.Repo.Repo.Canonical()+" with a `merge-pr`")
}

// mergeState answers a `merge-state`: a merge's base, head and own, before the task's own decision,
// or the refusal the merge would be.
func (s *Server) mergeState(ctx context.Context, tk Task, req Request) (asked, Reply) {
	t := tk.Workspace.Tree(req.Field("repo"))
	if t == nil {
		return before(Reply{Error: fmt.Sprintf("no repository %q in this workspace", req.Field("repo"))})
	}
	if why := mergeOutside(tk, t, req); why != "" {
		return before(Reply{Refused: why})
	}
	fields, _, refused, err := s.mergeFacts(ctx, tk, t, req)
	switch {
	case err != nil:
		return before(Reply{Error: err.Error()})
	case refused != "":
		return before(Reply{Refused: refused})
	}
	return before(Reply{OK: true, Base: fields["base"], Commit: fields["commit"], Own: fields["own"] == "true"})
}

// githubMerge answers a `github.merge-pr`: the pull request read and the merge's facts found
// before the decision, the step decided on them, then the merge of the commit the runner gave
// the checkout, with the task's credential.
func (s *Server) githubMerge(ctx context.Context, tk Task, req Request) (asked, Reply) {
	t := tk.Workspace.Tree(req.Field("repo"))
	if t == nil {
		return before(Reply{Error: fmt.Sprintf("no repository %q in this workspace", req.Field("repo"))})
	}
	if _, has := s.Ceilings["github"]; !has {
		return before(Reply{Refused: "this runner writes nothing at GitHub for its tasks: it has no `github` system"})
	}
	if why := mergeOutside(tk, t, req); why != "" {
		return before(Reply{Refused: why})
	}
	fields, commit, refused, err := s.mergeFacts(ctx, tk, t, req)
	switch {
	case err != nil:
		return before(Reply{Error: err.Error()})
	case refused != "":
		return before(Reply{Refused: refused})
	}
	return asking(task.NewStep(OpGitHubMergePR, fields), func() Reply {
		owner, name, err := RepoPath(t.Repo.Remote)
		if err != nil {
			return Reply{Refused: err.Error()}
		}
		n, _ := strconv.Atoi(fields["pr"])
		tok, err := tk.Credential(t.Repo)
		if err != nil {
			return Reply{Error: err.Error()}
		}
		out, refused, err := MergeGitHubPR(ctx, s.http(), tok, s.Services.GitHubAPI, owner, name, n, fields["base"], fields["method"], commit)
		switch {
		case err != nil:
			return Reply{Error: err.Error()}
		case refused != "":
			return Reply{Refused: refused}
		}
		fmt.Fprintf(s.Log, "delivery: %s: %s\n", tk.ID, out)
		return Reply{OK: true, Out: out}
	})
}

// MergeGitHubPR merges pull request n, into base, with method, as commit: GitHub merges it only where commit
// is the pull request's head. A head that moved past it (409), and a merge the repository's rules
// refuse (405: not mergeable, branch protection, a method it does not allow), are refusals naming
// why: the task re-plans on them.
func MergeGitHubPR(ctx context.Context, hc *http.Client, token, api, owner, repo string, n int, base, method, commit string) (out, refused string, err error) {
	at := fmt.Sprintf("%s/repos/%s/%s", api, url.PathEscape(owner), url.PathEscape(repo))
	var got struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	err = githubAPI(ctx, hc, token, http.MethodPut, fmt.Sprintf("%s/pulls/%d/merge", at, n), map[string]any{"sha": commit, "merge_method": method}, &got)
	var st *githubStatus
	switch {
	case errors.As(err, &st) && st.Code == http.StatusConflict:
		return "", fmt.Sprintf("pull request #%d's head has moved past %s, the commit the checkout has: fetch it with git-fetch and read what changed, then merge (%s)", n, short(commit), st.Error()), nil
	case errors.As(err, &st) && st.Code == http.StatusMethodNotAllowed:
		if allows := mergeMethodsAllowed(ctx, hc, token, at); len(allows) > 0 && !slices.Contains(allows, method) {
			return "", fmt.Sprintf("%s/%s does not allow a %s merge; it allows %s", owner, repo, method, strings.Join(allows, ", ")), nil
		}
		return "", fmt.Sprintf("GitHub would not merge pull request #%d: %s", n, st.Error()), nil
	case errors.As(err, &st) && st.Code == http.StatusUnprocessableEntity:
		return "", fmt.Sprintf("GitHub would not merge pull request #%d: %s", n, st.Error()), nil
	case err != nil:
		return "", "", fmt.Errorf("merging pull request #%d of %s/%s: %w", n, owner, repo, err)
	case !got.Merged:
		return "", fmt.Sprintf("GitHub did not merge pull request #%d: %s", n, got.Message), nil
	}
	return fmt.Sprintf("merged pull request #%d at %s/%s into %s, by %s of %s: %s is GitHub's commit", n, owner, repo, base, method, short(commit), short(got.SHA)), "", nil
}

// mergeMethodsAllowed is the merge methods the repository at at allows, as a step says them, or
// none where GitHub does not say (a token that cannot read its settings).
func mergeMethodsAllowed(ctx context.Context, hc *http.Client, token, at string) []string {
	var r struct {
		Merge  *bool `json:"allow_merge_commit"`
		Squash *bool `json:"allow_squash_merge"`
		Rebase *bool `json:"allow_rebase_merge"`
	}
	if err := githubCall(ctx, hc, token, http.MethodGet, at, nil, &r, readLimit); err != nil || r.Merge == nil || r.Squash == nil || r.Rebase == nil {
		return nil
	}
	var allows []string
	for _, m := range []struct {
		name string
		ok   bool
	}{{"merge", *r.Merge}, {"squash", *r.Squash}, {"rebase", *r.Rebase}} {
		if m.ok {
			allows = append(allows, m.name)
		}
	}
	return allows
}
