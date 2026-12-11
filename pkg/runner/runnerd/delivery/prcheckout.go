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

// WHAT A TASK'S CHECKOUT HOLDS OF A PULL REQUEST, AND ITS DIFF. A read never fetches: bringing
// commits into the checkout is `git.fetch`, which a task's environment gives or withholds. So a
// read compares what the runner gave the checkout with the pull request on GitHub, and says
// which differs: the PR's head with the commit the runner put at `mirror/<head>`, and the base
// branch's tip with the one it put at `mirror/<base>`, each at open or at the task's last fetch
// (workspace.Tree.Recorded), never read back from the checkout, whose refs the task's shell can
// move. A stale checkout is never silent: the overview, `part: files` and `part: diff` say it,
// and name git-fetch where the task can fetch. `part: diff` is the diff of the recorded commits,
// computed on the runner's mirror (workspace.Mirrors.Diff), under that notice where it is stale;
// a task with a shell is also given the `git diff` of the same two commits, by their ids, whose
// output is the part's. A head in another repository (a fork) is not in the checkout whatever
// its branch is called, so it is never matched by name, and has no diff and no command. A head
// branch gone from GitHub is not one a fetch brings either: where the checkout lacks the head as
// on GitHub, the read asks GitHub for the branch, and where it is gone, or has moved past the
// pull request's head (a closed pull request's branch pushed to since), names no git-fetch. A
// merged pull request's base branch holds its head, so the diff of the two branches is empty:
// its diff is from the base commit GitHub gives the pull request, by its id, where the mirror
// has it.

// prCheckout is what a task's checkout holds of a pull request, as the runner knows it, and how
// the runner reads its diff: what a read of the pull request compares with GitHub and diffs. It
// is never read back from the checkout, whose refs the task's shell can move.
type prCheckout struct {
	// recorded is the commit the runner put at the checkout's `mirror/<branch>` at open or at its
	// last fetch for the task, false where it put none there (workspace.Tree.Recorded).
	recorded func(branch string) (string, bool)
	// has is whether the runner's mirror still holds a commit (workspace.Mirrors.HasCommit).
	has func(ctx context.Context, id string) (bool, error)
	// diff is a window on the diff of two commits in the runner's mirror (workspace.Mirrors.Diff).
	diff func(ctx context.Context, base, head, path string, from, room, perLine int) (workspace.MirrorDiff, error)
	// shell is whether the task runs commands (commands.run), so a `git diff` it can run is
	// printed; fetch whether it can bring the commits into its checkout (git.fetch).
	shell, fetch bool
}

// mirrorCheckout is the view of a checkout whose record is tree's and whose mirror is the
// runner's mirror of remote.
func mirrorCheckout(t *workspace.Tree, m *workspace.Mirrors, remote string, shell, fetch bool) *prCheckout {
	c := &prCheckout{recorded: t.Recorded, shell: shell, fetch: fetch}
	if m != nil {
		c.has = func(ctx context.Context, id string) (bool, error) { return m.HasCommit(ctx, remote, id) }
		c.diff = func(ctx context.Context, base, head, path string, from, room, perLine int) (workspace.MirrorDiff, error) {
			return m.Diff(ctx, remote, base, head, path, from, room, perLine)
		}
	}
	return c
}

// checkoutView is what a read says of the checkout against one pull request.
type checkoutView struct {
	// notice is the line that says whether the checkout has the pull request's commits, and
	// which side differs and how to bring it where it does not; "" where nothing is known.
	notice string
	// base and head are the recorded commits, where both are in the mirror and the head is this
	// repository's: what part: diff diffs and the command names. diffable says there are.
	base, head string
	diffable   bool
	// why is why there is no diff, where there is none: part: diff's refusal.
	why string
}

// command is the `git diff` a task with a shell runs for the diff part gives, of one path where
// path is not "": "" where there is no diff or no shell.
func (v checkoutView) command(c *prCheckout, path string) string {
	if c == nil || !c.shell || !v.diffable {
		return ""
	}
	cmd := fmt.Sprintf("git diff %s...%s", v.base, v.head)
	if path != "" {
		cmd += " -- " + path
	}
	return cmd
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
// branch's tip read at GitHub, and both sides compared with what the runner recorded.
func (c *prCheckout) view(ctx context.Context, hc *http.Client, token, at string, p ghPR) (checkoutView, error) {
	if c == nil || p.Base == nil || p.Head == nil {
		return checkoutView{why: "this read has no checkout to diff"}, nil
	}
	if where := headElsewhere(p); where != "" {
		return checkoutView{
			notice: fmt.Sprintf("the head is in %s, not in this repository: its commits are not in this checkout, so there is no diff of it here, and no command to diff it", where),
			why:    fmt.Sprintf("pull request #%d's head is in %s, not in this repository: its commits are not in this checkout, and no fetch of this repository brings them, so there is no diff of it here", p.Number, where),
		}, nil
	}
	type side struct {
		what, branch, recorded, github, unread string
		has, present                           bool
		// gone is whether the side's branch is not on GitHub (git/ref answers 404), so no fetch
		// brings it; merged whether the side is a merged pull request's base, diffed from the
		// commit GitHub gives the pull request as its base and not from the branch.
		gone, merged bool
		// tip is the side's branch's tip on GitHub where it is past the pull request's head, ""
		// where it is not or was not read: no fetch brings the head then.
		tip string
	}
	sides := []*side{{what: "base", branch: p.Base.Ref}, {what: "head", branch: p.Head.Ref, github: p.Head.SHA}}
	base, head := sides[0], sides[1]
	var err error
	if p.Merged && p.Base.SHA != "" {
		// A merged pull request's base branch holds its head, so the diff of the branch's tip and
		// the head is empty: its diff is from the base GitHub gives the pull request, by its id.
		base.merged, base.has, base.present, base.recorded, base.github = true, true, true, p.Base.SHA, p.Base.SHA
		if c.has != nil {
			if base.present, err = c.has(ctx, base.recorded); err != nil {
				return checkoutView{}, fmt.Errorf("looking for %s in the runner's mirror: %w", base.recorded, err)
			}
		}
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
		if s.merged {
			continue
		}
		if s.recorded, s.has = c.recorded(s.branch); s.has {
			s.present = true
		}
		if s.has && c.has != nil {
			if s.present, err = c.has(ctx, s.recorded); err != nil {
				return checkoutView{}, fmt.Errorf("looking for %s in the runner's mirror: %w", s.recorded, err)
			}
		}
	}
	// A head the checkout does not have as on GitHub is looked for on GitHub, since no fetch
	// brings a branch GitHub no longer has: a merged pull request's, deleted, most often.
	if !head.has || !head.present || head.unread == "" && head.recorded != head.github {
		switch tip, err := branchTip(ctx, hc, token, at, head.branch); {
		case isNoBranch(err):
			head.gone = true
		case err == nil && head.unread == "" && tip != head.github:
			// The branch is on GitHub but past the pull request's head, as a closed pull request's
			// branch pushed to since is: a fetch brings the branch's tip, never the head.
			head.tip = tip
		}
	}
	var stale, said []string
	fetchable := false
	for _, s := range sides {
		mirror := "mirror/" + s.branch
		gone := ""
		switch {
		case s.gone:
			gone = fmt.Sprintf(", and the pull request's %s branch %s is gone from GitHub, so no git-fetch brings it", s.what, s.branch)
		case s.tip != "":
			gone = fmt.Sprintf(", and the pull request's %s branch %s has moved past the pull request's %s %s: it is at %s on GitHub, so no git-fetch brings the pull request's %s", s.what, s.branch, s.what, s.github, s.tip, s.what)
		}
		switch {
		case s.merged && !s.present:
			stale = append(stale, fmt.Sprintf("the pull request is merged, and the base commit GitHub gives it, %s, is not in the runner's mirror", s.recorded))
			fetchable = true
		case s.merged:
			said = append(said, fmt.Sprintf("the pull request is merged, so its diff is from the base commit GitHub gives it, %s, and not from %s", s.recorded, mirror))
		case !s.has:
			stale = append(stale, fmt.Sprintf("the runner gave this checkout no %s (the pull request's %s)%s", mirror, s.what, gone))
		case !s.present:
			stale = append(stale, fmt.Sprintf("%s's commit %s is no longer in the runner's mirror%s", mirror, s.recorded, gone))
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
		switch {
		case s.merged || s.gone:
		case s.tip != "":
			// A fetch brings the branch's tip and no further: it helps only a checkout behind it.
			if !s.has || !s.present || s.recorded != s.tip {
				fetchable = true
			}
		case !s.present || s.unread == "" && s.recorded != s.github:
			fetchable = true
		}
	}
	v := checkoutView{}
	if base.present && head.present {
		v.base, v.head, v.diffable = base.recorded, head.recorded, true
	}
	if len(stale) == 0 {
		v.notice = "the checkout has the pull request's commits: " + strings.Join(said, "; ")
		return v, nil
	}
	bring := ""
	switch {
	case fetchable && c.fetch:
		bring = " A git-fetch brings the checkout up to GitHub; read again after it"
	case fetchable:
		bring = " This task cannot bring them: its environment gives no git.fetch"
	case !v.diffable:
		bring = " part: files lists the files it changed"
	}
	v.notice = "the checkout is behind the pull request: " + strings.Join(append(stale, said...), "; ") + "." + bring
	if !v.diffable {
		v.why = "there is nothing here to diff: " + strings.Join(stale, "; ") + "." + bring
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

// diffIndent is what a read adds to each line of the diff it holds, as it does to anything
// somebody wrote, so no line of it passes for one of the read's own.
const diffIndent = "    "

// diffPart is `part: diff`: the diff of the recorded commits, of one file where a.path is
// given, from a.offset on, under the checkout's notice; refused where there is nothing to diff.
func (c *prCheckout) diffPart(ctx context.Context, v checkoutView, title string, a readArgs) (string, string, error) {
	switch {
	case !v.diffable:
		return "", v.why, nil
	case c.diff == nil:
		return "", "this runner has no mirror to diff the pull request in", nil
	}
	lead := fmt.Sprintf("the diff, git diff %s...%s", v.base, v.head)
	if a.path != "" {
		lead += " -- " + a.path
	}
	head := title + "\n" + v.notice + "\n" + lead
	// Room for the diff, less the most the line that says which bytes these are comes to.
	room := a.budget - len(head) - len(", bytes 0000000000-0000000000 of 0000000000; the rest with offset: 0000000000\n") - len(diffIndent)
	d, err := c.diff(ctx, v.base, v.head, a.path, a.offset, room, len(diffIndent))
	switch {
	case err != nil:
		return "", "", fmt.Errorf("the diff of %s...%s: %w", v.base, v.head, err)
	case d.Missing != "":
		return "", fmt.Sprintf("commit %s is no longer in the runner's mirror, so there is nothing here to diff. %s", d.Missing, cmpFetch(c)), nil
	case d.Size == 0 && a.offset == 0:
		if a.path != "" {
			return fmt.Sprintf("%s\n%s\nno change to %s between %s and %s", title, v.notice, a.path, v.base, v.head), "", nil
		}
		return fmt.Sprintf("%s\n%s\nno change between %s and %s", title, v.notice, v.base, v.head), "", nil
	case a.offset >= d.Size && a.offset > 0:
		return "", fmt.Sprintf("offset %d is past the end of the diff, which is %d bytes", a.offset, d.Size), nil
	case d.To == d.From:
		return "", "the diff is too long for this read to hold any of it", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s, bytes %d-%d of %d", head, d.From, d.To, d.Size)
	if d.To < d.Size {
		fmt.Fprintf(&b, "; the rest with offset: %d", d.To)
	}
	b.WriteString("\n" + diffIndent + strings.ReplaceAll(d.Text, "\n", "\n"+diffIndent))
	return b.String(), "", nil
}

// cmpFetch is what brings a checkout's commits, as a refusal says it.
func cmpFetch(c *prCheckout) string {
	if c.fetch {
		return "A git-fetch brings the checkout up to GitHub; read again after it"
	}
	return "This task cannot bring them: its environment gives no git.fetch"
}
