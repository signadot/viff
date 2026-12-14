package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
)

// WHAT A TASK'S CHECKOUT HOLDS OF A PULL REQUEST. A read never fetches: bringing commits into the
// checkout is `git.fetch`, which a task's environment gives or withholds. So a read compares what
// the runner gave the checkout with the pull request on GitHub, and says which differs: the PR's
// head with the commit the runner put at `mirror/<head>`, and the base branch's tip with the one
// it put at `mirror/<base>`, each at open or at the task's last fetch (workspace.Tree.Recorded),
// never read back from the checkout, whose refs the task's shell can move. A stale checkout is
// never silent: the overview and `part: files` say it, and name git-fetch where the task can
// fetch. The runner never diffs: it hands every task the two commits to diff in its own checkout,
// and a task with a shell also the `git diff` of them, by their ids. A head in another repository
// (a fork) is not in the checkout whatever its branch is called, so it is never matched by name,
// and has no commits to diff and no command. A head branch gone from GitHub is not one a fetch
// brings either: where the checkout lacks the head as on GitHub, the read asks GitHub for the
// branch, and where it is gone names no git-fetch; where a closed or merged pull request's branch
// is at another commit than its head, the checkout's is not the pull request's, so the read hands
// out no commits and names part: files. A merged pull request's base branch holds its head, so
// the diff of the two branches is empty: its base is the commit GitHub gives the pull request, by
// its id, which the checkout may not have.

// prCheckout is what a task's checkout holds of a pull request, as the runner knows it: what a
// read of the pull request compares with GitHub. It is never read back from the checkout, whose
// refs the task's shell can move.
type prCheckout struct {
	// recorded is the commit the runner put at the checkout's `mirror/<branch>` at open or at its
	// last fetch for the task, false where it put none there (workspace.Tree.Recorded).
	recorded func(branch string) (string, bool)
	// shell is whether the task runs commands (commands.run), so a `git diff` it can run is
	// printed; fetch whether it can bring the commits into its checkout (git.fetch).
	shell, fetch bool
}

// treeCheckout is the view of a checkout whose record is tree's.
func treeCheckout(t *workspace.Tree, shell, fetch bool) *prCheckout {
	return &prCheckout{recorded: t.Recorded, shell: shell, fetch: fetch}
}

// checkoutView is what a read says of the checkout against one pull request.
type checkoutView struct {
	// notice is the line that says whether the checkout has the pull request's commits, and
	// which side differs and how to bring it where it does not; "" where nothing is known.
	notice string
	// base and head are the commits to diff the pull request by in the checkout, where the read
	// hands them out: both recorded (or a merged pull request's base, as GitHub gives it), the head
	// this repository's, and its branch not at another commit than a closed pull request's head.
	// ids says the read hands them out.
	base, head string
	ids        bool
}

// idsLine is the line that gives every task the commits to diff the pull request by in its
// checkout, of them where of is "them" (a page of files), "" where the read hands out none.
func (v checkoutView) idsLine(of string) string {
	if !v.ids {
		return ""
	}
	return fmt.Sprintf("\nthe commits to diff %s by in the checkout: base %s, head %s", of, v.base, v.head)
}

// command is the `git diff` a task with a shell runs in its checkout for the pull request's diff:
// "" where the read hands out no commits or the task has no shell.
func (v checkoutView) command(c *prCheckout) string {
	if c == nil || !c.shell || !v.ids {
		return ""
	}
	return fmt.Sprintf("git diff %s...%s", v.base, v.head)
}

// headElsewhere is where a pull request's head is when it is not in this repository (a fork, or
// a repository gone since), "" where it is this one's.
func headElsewhere(p ghPR) string {
	switch {
	case p.Base == nil || p.Head == nil:
		return ""
	case p.Head.Repo == nil && p.Base.Repo != nil:
		return "a repository that is gone"
	case p.Head.Repo != nil && p.Base.Repo != nil && !strings.EqualFold(p.Head.Repo.FullName, p.Base.Repo.FullName):
		return "the fork " + p.Head.Repo.FullName
	}
	return ""
}

// view is the checkout against pull request p, whose repository's API route is at: the base
// branch's tip read at GitHub, and both sides compared with what the runner recorded. Nothing is
// looked for in the runner's mirror: what the checkout has is what the runner recorded.
func (c *prCheckout) view(ctx context.Context, hc *http.Client, token, at string, p ghPR) (checkoutView, error) {
	if c == nil || p.Base == nil || p.Head == nil {
		return checkoutView{}, nil
	}
	if where := headElsewhere(p); where != "" {
		return checkoutView{
			notice: fmt.Sprintf("the head is in %s, not in this repository: its commits are not in this checkout, and no fetch of this repository brings them, so there is nothing of it here to diff and no command to diff it. part: files lists the files it changed", where),
		}, nil
	}
	type side struct {
		what, branch, recorded, github, unread string
		has                                    bool
		// gone is whether the side's branch is not on GitHub (git/ref answers 404), so no fetch
		// brings it; merged whether the side is a merged pull request's base, the commit GitHub
		// gives the pull request as its base and not the branch.
		gone, merged bool
		// elsewhere is a closed pull request's head branch's tip on GitHub where it is at another
		// commit than the pull request's head, "" where it is not or was not read: no fetch brings
		// the head then, and the checkout's is not the pull request's.
		elsewhere string
	}
	sides := []*side{{what: "base", branch: p.Base.Ref}, {what: "head", branch: p.Head.Ref, github: p.Head.SHA}}
	base, head := sides[0], sides[1]
	if p.Merged && p.Base.SHA != "" {
		// A merged pull request's base branch holds its head, so the diff of the branch's tip and
		// the head is empty: its base is the commit GitHub gives the pull request, by its id.
		base.merged, base.has, base.recorded, base.github = true, true, p.Base.SHA, p.Base.SHA
	} else {
		tip, err := branchTip(ctx, hc, token, at, p.Base.Ref)
		switch {
		case isNoBranch(err):
			base.unread, base.gone = err.Error(), true
		case err != nil:
			base.unread = err.Error()
		default:
			base.github = tip
		}
	}
	if head.github == "" {
		head.unread = "GitHub gave no head commit"
	}
	for _, s := range sides {
		if !s.merged {
			s.recorded, s.has = c.recorded(s.branch)
		}
	}
	// A head the checkout does not have as on GitHub is looked for on GitHub, since no fetch
	// brings a branch GitHub no longer has: a merged pull request's, deleted, most often.
	if !head.has || head.unread == "" && head.recorded != head.github {
		switch tip, err := branchTip(ctx, hc, token, at, head.branch); {
		case isNoBranch(err):
			head.gone = true
		case err == nil && head.unread == "" && tip != head.github && (p.Merged || p.State == "closed"):
			// A closed pull request's branch is at another commit than its head (pushed to since,
			// or pushed over): a fetch brings the branch's tip, never the head. No ancestry is
			// looked at, so nothing is said of which way it moved.
			head.elsewhere = tip
		}
	}
	var stale, said []string
	// fetchable is whether a git-fetch brings any side up to GitHub; stuck, whether a side the
	// checkout does not have as on GitHub is one no fetch is known to bring (gone, at another
	// commit, or not read), so a fetch brings only the sides fetches names.
	fetchable, stuck := false, false
	var fetches []string
	for _, s := range sides {
		mirror := "mirror/" + s.branch
		gone := ""
		switch {
		case s.gone:
			gone = fmt.Sprintf(", and the pull request's %s branch %s is gone from GitHub, so no git-fetch brings it", s.what, s.branch)
		case s.elsewhere != "":
			gone = fmt.Sprintf(", and the pull request's %s branch %s is at another commit on GitHub, %s, so no git-fetch brings the pull request's %s", s.what, s.branch, s.elsewhere, s.what)
		}
		switch {
		case s.merged:
			bring := "a git-fetch brings it"
			if !c.fetch {
				bring = "this task cannot bring it: its environment gives no git.fetch"
			}
			said = append(said, fmt.Sprintf("the pull request is merged, so its diff is from the base commit GitHub gives it, %s, and not from %s, and the checkout may not have that commit: %s", s.recorded, mirror, bring))
		case !s.has:
			stale = append(stale, fmt.Sprintf("the runner gave this checkout no %s (the pull request's %s)%s", mirror, s.what, gone))
		case s.unread != "":
			said = append(said, fmt.Sprintf("%s is at %s, and the pull request's %s on GitHub was not read (%s)", mirror, s.recorded, s.what, s.unread))
		case s.recorded != s.github:
			on := "its head on GitHub is at"
			if s.what == "base" {
				on = s.branch + " on GitHub is at"
			}
			stale = append(stale, fmt.Sprintf("%s is at %s, and %s %s%s", mirror, s.recorded, on, s.github, gone))
		default:
			said = append(said, fmt.Sprintf("%s at %s, as on GitHub", mirror, s.recorded))
		}
		if !s.merged && !s.gone && s.elsewhere == "" && (!s.has || s.unread == "" && s.recorded != s.github) {
			fetchable = true
			fetches = append(fetches, s.what)
		} else if !s.merged && !(s.has && s.unread == "" && s.recorded == s.github) {
			stuck = true
		}
	}
	v := checkoutView{}
	if base.has && head.has && head.elsewhere == "" {
		v.base, v.head, v.ids = base.recorded, head.recorded, true
	}
	if len(stale) == 0 {
		has := "the checkout has the pull request's commits: "
		if base.merged {
			has = "the checkout has the pull request's head: "
		}
		v.notice = has + strings.Join(said, "; ")
		return v, nil
	}
	var bring []string
	switch {
	case fetchable && c.fetch && stuck:
		bring = append(bring, "A git-fetch brings the "+strings.Join(fetches, " and ")+" up to GitHub; read again after it")
	case fetchable && c.fetch:
		bring = append(bring, "A git-fetch brings the checkout up to GitHub; read again after it")
	case fetchable && stuck:
		bring = append(bring, "This task cannot bring the "+strings.Join(fetches, " and ")+": its environment gives no git.fetch")
	case fetchable:
		bring = append(bring, "This task cannot bring them: its environment gives no git.fetch")
	}
	switch {
	case head.elsewhere != "":
		bring = append(bring, "So the checkout has no commits that are the pull request's to diff: part: files lists the files it changed, as GitHub has them")
	case !v.ids && (!fetchable || stuck):
		bring = append(bring, "part: files lists the files it changed")
	}
	v.notice = "the checkout is behind the pull request: " + strings.Join(append(stale, said...), "; ") + "."
	if len(bring) > 0 {
		v.notice += " " + strings.Join(bring, ". ")
	}
	return v, nil
}

// noBranch is a branch GitHub does not have: git/ref answered 404.
type noBranch string

func (b noBranch) Error() string { return fmt.Sprintf("no branch %s on GitHub", string(b)) }

// isNoBranch is whether err says GitHub has no such branch.
func isNoBranch(err error) bool {
	var nb noBranch
	return errors.As(err, &nb)
}

// branchTip is the commit branch is at on GitHub, in the repository whose API route is at.
func branchTip(ctx context.Context, hc *http.Client, token, at, branch string) (string, error) {
	var segs []string
	for _, s := range strings.Split(branch, "/") {
		segs = append(segs, url.PathEscape(s))
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err := githubCall(ctx, hc, token, http.MethodGet, at+"/git/ref/heads/"+strings.Join(segs, "/"), nil, &ref, readLimit)
	var st *githubStatus
	switch {
	case errors.As(err, &st) && st.Code == http.StatusNotFound:
		return "", noBranch(branch)
	case err != nil:
		return "", err
	case ref.Object.SHA == "":
		return "", fmt.Errorf("GitHub gave no commit for %s", branch)
	}
	return ref.Object.SHA, nil
}
