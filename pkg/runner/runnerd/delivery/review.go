package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/task"
)

// A REVIEW OF A PULL REQUEST: github.review-pr. Its `event` is a field of the step, so a row can
// let a task comment and ask a person before it approves; the body and the comments on lines of
// the diff are the review's, not the step's.
//
// The review is made with the runner's REVIEWING credential (Services.GitHubReview), a GitHub
// App of its own where the runner has one: GitHub refuses an approval from a pull request's
// author, and a pull request a task opened is the runner's own. Where it has none, the review is
// made with the task's credential, and an approval of a task's pull request is refused by GitHub,
// which the task hears as a refusal. The pull request is read with the task's credential, as a
// comment reads it, so that a number that is an issue is told apart from nothing.
//
// Every review is one account's, whichever task made it, so the runner ends the body with a line
// naming the task and whose it is.
//
// AN APPROVAL IS OF WHAT THE TASK HAD. The review names the commit the runner put at the
// checkout's `mirror/<head>`, at open or at the task's last fetch (workspace.Tree.Recorded), and
// never one read back from the checkout, whose refs the task's shell can move, and GitHub records
// the review against that commit. An approval is made only where that commit is the pull
// request's head: GitHub counts an approval of an older commit toward a required review wherever
// stale approvals are not dismissed, and the head past it is what would merge, unread. Where the
// runner gave the checkout no commit of the head (a fork, or a branch it never fetched), or the
// head has moved past it, an approval is refused, naming git-fetch; a request for changes or a
// comment is made against the checkout's commit, or the pull request's head where it has none.
const OpGitHubReviewPR = "github.review-pr"

// The events of a review, as a step says them, and as GitHub's API spells each.
var reviewEvents = map[string]string{
	"approve":         "APPROVE",
	"request-changes": "REQUEST_CHANGES",
	"comment":         "COMMENT",
}

// ReviewEvents is the events a review may be, in the order a refusal lists them.
var ReviewEvents = []string{"approve", "request-changes", "comment"}

// Review is a review as the task wrote it, carried as the request's body, in tony: its body, and
// its comments on lines of the pull request's diff. Its JSON is what GitHub is sent.
type Review struct {
	Body     string          `tony:"field=body,omitzero" json:"body,omitempty"`
	Comments []ReviewComment `tony:"field=comments,omitzero" json:"comments,omitempty"`
}

// ReviewComment is one comment of a review on a line of the diff, or on a range of lines ending
// at Line where StartLine is set. Side is LEFT, the base, or RIGHT, the head; absent is RIGHT.
type ReviewComment struct {
	Path      string `tony:"field=path" json:"path"`
	Line      int    `tony:"field=line" json:"line"`
	Side      string `tony:"field=side,omitzero" json:"side,omitempty"`
	StartLine int    `tony:"field=start_line,omitzero" json:"start_line,omitempty"`
	StartSide string `tony:"field=start_side,omitzero" json:"start_side,omitempty"`
	Body      string `tony:"field=body" json:"body"`
}

// check is why the review cannot be made as written, "" where it can.
func (r Review) check(event string) string {
	for i, c := range r.Comments {
		switch {
		case strings.TrimSpace(c.Path) == "":
			return fmt.Sprintf("comment %d names no path", i+1)
		case c.Line <= 0:
			return fmt.Sprintf("comment %d on %s names no line", i+1, c.Path)
		case c.StartLine < 0 || (c.StartLine > 0 && c.StartLine >= c.Line):
			return fmt.Sprintf("comment %d on %s starts at line %d, which is not before its line %d", i+1, c.Path, c.StartLine, c.Line)
		case strings.TrimSpace(c.Body) == "":
			return fmt.Sprintf("comment %d on %s:%d has no body", i+1, c.Path, c.Line)
		}
		for _, side := range []string{c.Side, c.StartSide} {
			if side != "" && side != "LEFT" && side != "RIGHT" {
				return fmt.Sprintf("comment %d on %s:%d is on side %q: LEFT, the base, or RIGHT, the head", i+1, c.Path, c.Line, side)
			}
		}
	}
	if event != "approve" && strings.TrimSpace(r.Body) == "" && len(r.Comments) == 0 {
		return "a review that is not an approval needs a body or a comment on a line"
	}
	if event == "request-changes" && strings.TrimSpace(r.Body) == "" {
		return "a request for changes needs a body that says what to change"
	}
	return ""
}

// whose is the line the runner ends a review's body with: the task, and whose it is.
func whose(tk Task) string {
	line := "viff task `" + tk.ID + "`"
	if tk.Launch != nil && tk.Launch.Provenance.Principal != "" {
		line += ", for " + tk.Launch.Provenance.Principal
	}
	return line
}

// githubReview answers a `github.review-pr`: the step decided by the launch's autonomy and the
// runner's ceiling, on the pull request and the event as the task named them, then the review
// with the runner's reviewing credential.
func (s *Server) githubReview(ctx context.Context, tk Task, req Request) (asked, Reply) {
	t := tk.Workspace.Tree(req.Field("repo"))
	if t == nil {
		return before(Reply{Error: fmt.Sprintf("no repository %q in this workspace", req.Field("repo"))})
	}
	if _, has := s.Ceilings["github"]; !has {
		return before(Reply{Refused: "this runner writes nothing at GitHub for its tasks: it has no `github` system"})
	}
	event := req.Field("event")
	if _, ok := reviewEvents[event]; !ok {
		return before(Reply{Refused: fmt.Sprintf("%q is no review event: %s", event, strings.Join(ReviewEvents, ", "))})
	}
	var r Review
	if strings.TrimSpace(req.Body) != "" {
		if err := codec.UnmarshalStrict([]byte(req.Body), &r, codec.Tony); err != nil {
			return before(Reply{Refused: "the review is not one: " + err.Error()})
		}
	}
	// What cannot be a review is said before anybody is asked about it.
	if why := r.check(event); why != "" {
		return before(Reply{Refused: why})
	}
	fields := map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": numbered(req.Field("pr")), "event": event}
	return asking(task.NewStep(OpGitHubReviewPR, fields), func() Reply {
		owner, name, err := RepoPath(t.Repo.Remote)
		if err != nil {
			return Reply{Refused: err.Error()}
		}
		n, err := strconv.Atoi(req.Field("pr"))
		if err != nil || n <= 0 {
			return Reply{Refused: fmt.Sprintf("%q is not a pull request number", req.Field("pr"))}
		}
		read, err := tk.Credential(t.Repo)
		if err != nil {
			return Reply{Error: err.Error()}
		}
		reviewer, err := s.Services.GitHubReview.read()
		if err != nil {
			return Reply{Error: "the runner's reviewing credential: " + err.Error()}
		}
		if reviewer == "" {
			reviewer = read
		}
		r.Body = strings.TrimRight(r.Body, "\n")
		if r.Body != "" {
			r.Body += "\n\n"
		}
		r.Body += "— " + whose(tk)
		out, refused, err := ReviewGitHubPR(ctx, s.http(), read, reviewer, s.Services.GitHubAPI, owner, name, n, event, r, t.Recorded)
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

// ReviewGitHubPR reviews pull request n with event (approve, request-changes, comment), reading
// the pull request with read and reviewing with reviewer. recorded is the commit the runner gave
// the task's checkout at `mirror/<branch>`: the review is of the head's, where there is one, and
// an approval is refused where there is none or it is not the pull request's head. A number that is not a pull request is a refusal
// naming what it is, and so is a review GitHub will not take (its own pull request's approval, a
// line that is not in the diff): the task re-plans on it.
func ReviewGitHubPR(ctx context.Context, hc *http.Client, read, reviewer, api, owner, repo string, n int, event string, r Review, recorded func(branch string) (string, bool)) (out, refused string, err error) {
	at := fmt.Sprintf("%s/repos/%s/%s", api, url.PathEscape(owner), url.PathEscape(repo))
	p, refused, err := pullRequestAt(ctx, hc, read, at, owner, repo, n, "a review is of a pull request")
	if err != nil || refused != "" {
		return "", refused, err
	}
	if p.Merged && event != "comment" {
		return "", fmt.Sprintf("pull request #%d is merged: what it merged is not approved or changed by a review; comment on it instead", n), nil
	}
	commit := ""
	if where := headElsewhere(p); where == "" && p.Head != nil && recorded != nil {
		commit, _ = recorded(p.Head.Ref)
	} else if where != "" && event == "approve" {
		return "", fmt.Sprintf("pull request #%d's head is in %s, not in this checkout: an approval is of a commit the runner gave the task, and it gave it none of this", n, where), nil
	}
	if commit == "" && event == "approve" {
		branch := "its head"
		if p.Head != nil {
			branch = p.Head.Ref
		}
		return "", fmt.Sprintf("the checkout has no commit of %s: an approval is of a commit the runner gave the task, so fetch it with git-fetch and read it first", branch), nil
	}
	if event == "approve" && p.Head != nil && p.Head.SHA != "" && commit != p.Head.SHA {
		// An approval of an older commit still counts toward a required review wherever stale
		// approvals are not dismissed, and the head past it is what would merge: what the task
		// approves is what would merge, or nothing.
		return "", fmt.Sprintf("pull request #%d's head is %s, and the checkout's is %s: an approval is of the head the task read, so fetch it with git-fetch and read what changed first", n, short(p.Head.SHA), short(commit)), nil
	}
	in := map[string]any{"event": reviewEvents[event], "body": r.Body}
	if commit != "" {
		in["commit_id"] = commit
	}
	if len(r.Comments) > 0 {
		in["comments"] = r.Comments
	}
	var made struct {
		ID       int64  `json:"id"`
		HTMLURL  string `json:"html_url"`
		CommitID string `json:"commit_id"`
		State    string `json:"state"`
		User     *struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	err = githubAPI(ctx, hc, reviewer, http.MethodPost, fmt.Sprintf("%s/pulls/%d/reviews", at, n), in, &made)
	var st *githubStatus
	if errors.As(err, &st) && st.Code == http.StatusUnprocessableEntity {
		return "", fmt.Sprintf("GitHub would not take the review of pull request #%d: %s", n, st.Error()), nil
	}
	if err != nil {
		return "", "", fmt.Errorf("reviewing pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	did := map[string]string{"approve": "approved", "request-changes": "requested changes on", "comment": "commented in a review on"}[event]
	who := ""
	if made.User != nil && made.User.Login != "" {
		who = " as " + made.User.Login
	}
	of := ""
	if made.CommitID != "" {
		of = " at " + short(made.CommitID)
		if p.Head != nil && p.Head.SHA != "" && p.Head.SHA != made.CommitID {
			of += fmt.Sprintf(" (the checkout's head; the pull request's is now %s)", short(p.Head.SHA))
		}
	}
	lines := ""
	if len(r.Comments) > 0 {
		lines = fmt.Sprintf(", with %d comment(s) on lines", len(r.Comments))
	}
	return fmt.Sprintf("%s pull request #%d at %s/%s%s%s%s: %s", did, n, owner, repo, of, who, lines, made.HTMLURL), "", nil
}

// short is a commit's id as people read one.
func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
