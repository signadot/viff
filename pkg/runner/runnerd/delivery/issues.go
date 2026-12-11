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

	"go.viff.dev/viff/pkg/io/linear"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/task"
)

// AN ISSUE TRACKER IS A SYSTEM WITH A NAME, and each act on one is a verb of it. GitHub's issues
// and a Linear team are remote trackers, where every call is made with a credential, a read as a
// write is, so each is performed here, by the runner, over the task's channel: `create`,
// `update`, `list`, `read`, `comment` and `close`, of `github-issue` and of `linear-issue`.
// A repository's own git-issue tracker is distributed, the way its code is: a task files,
// comments and closes in its checkout with no credential, in its own process, as it commits;
// `git-issue.push` is what sends the tracker to the remote and is the runner's act, as a push
// is, and `git-issue.pull` brings the remote's tracker into the checkout.
//
// The ops are the steps' names: one word on the wire for one act.
const (
	OpGitIssuePull       = "git-issue.pull"
	OpGitIssuePush       = "git-issue.push"
	OpGitHubIssueCreate  = "github-issue.create"
	OpGitHubIssueUpdate  = "github-issue.update"
	OpGitHubIssueList    = "github-issue.list"
	OpGitHubIssueRead    = "github-issue.read"
	OpGitHubIssueComment = "github-issue.comment"
	OpGitHubIssueClose   = "github-issue.close"
	OpLinearIssueCreate  = "linear-issue.create"
	OpLinearIssueUpdate  = "linear-issue.update"
	OpLinearIssueList    = "linear-issue.list"
	OpLinearIssueRead    = "linear-issue.read"
	OpLinearIssueComment = "linear-issue.comment"
	OpLinearIssueClose   = "linear-issue.close"
)

// gitIssuePull answers a `git-issue.pull`: the mirror's tracker up to the remote's, then the
// checkout's up to the mirror's, and the open issues as the checkout now lists them.
func (s *Server) gitIssuePull(ctx context.Context, tk Task, req Request) (asked, Reply) {
	t := tk.Workspace.Tree(req.Field("repo"))
	if t == nil {
		return before(Reply{Error: fmt.Sprintf("no repository %q in this workspace", req.Field("repo"))})
	}
	return asking(task.NewStep(task.StepGitIssuePull, map[string]string{"repo": t.Repo.Repo.Canonical()}), func() Reply {
		mirror, err := s.Mirrors.FetchIssues(ctx, t.Repo.Remote)
		if err != nil {
			fmt.Fprintf(s.Log, "delivery: %s: pulling the issues of %s: %v\n", tk.ID, t.Repo.Name(), err)
			return Reply{Error: err.Error()}
		}
		moved, open, err := t.RefreshIssues(mirror)
		if err != nil {
			fmt.Fprintf(s.Log, "delivery: %s: refreshing the issues of %s: %v\n", tk.ID, t.Repo.Name(), err)
			return Reply{Error: err.Error()}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "pulled the issues of %s: ", t.Repo.Name())
		if len(moved) == 0 {
			b.WriteString("nothing new. ")
		} else {
			fmt.Fprintf(&b, "%d ref(s) moved. ", len(moved))
		}
		fmt.Fprintf(&b, "%d open:", len(open))
		for _, i := range open {
			fmt.Fprintf(&b, "\n  %s  %s", i.ID, i.Title)
		}
		if len(moved) > 0 {
			fmt.Fprintf(s.Log, "delivery: %s: pulled the issues of %s: %s\n", tk.ID, t.Repo.Name(), strings.Join(moved, ", "))
		}
		return Reply{OK: true, Out: b.String(), Updated: moved}
	})
}

// gitIssuePush answers a `git-issue.push`: the checkout's tracker sent to the remote with the
// repository's credential (workspace.Mirrors.PushIssues).
func (s *Server) gitIssuePush(ctx context.Context, tk Task, req Request) (asked, Reply) {
	t := tk.Workspace.Tree(req.Field("repo"))
	if t == nil {
		return before(Reply{Error: fmt.Sprintf("no repository %q in this workspace", req.Field("repo"))})
	}
	return asking(task.NewStep(task.StepGitIssuePush, map[string]string{"repo": t.Repo.Repo.Canonical()}), func() Reply {
		tok, err := tk.Credential(t.Repo)
		if err != nil {
			return Reply{Error: err.Error()}
		}
		n, refusal, err := s.Mirrors.PushIssues(ctx, t.Dir, t.Repo.Remote, workspace.TokenAuth(tok)(t.Repo.Remote))
		switch {
		case err != nil:
			return Reply{Error: err.Error()}
		case refusal != "":
			return Reply{Refused: refusal}
		case n == 0:
			return Reply{OK: true, Out: "nothing to push: the remote has every issue this checkout holds"}
		}
		out := fmt.Sprintf("pushed the issues of %s (%d ref(s)) to %s", t.Repo.Name(), n, t.Repo.Remote)
		fmt.Fprintf(s.Log, "delivery: %s: %s\n", tk.ID, out)
		return Reply{OK: true, Out: out}
	})
}

// ghIssue is an issue as the reads decode it. PullRequest is only asked whether it is there:
// GitHub keeps a pull request's conversation as an issue's, so its issue routes answer for a pull
// request's number too, and absent or null is what says the number is an issue's.
type ghIssue struct {
	Number      int      `json:"number"`
	Title       string   `json:"title"`
	State       string   `json:"state"`
	StateReason string   `json:"state_reason"`
	User        *ghUser  `json:"user"`
	Assignees   []ghUser `json:"assignees"`
	Labels      []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Milestone *struct {
		Title string `json:"title"`
	} `json:"milestone"`
	Comments    int    `json:"comments"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	HTMLURL     string `json:"html_url"`
	Body        string `json:"body"`
	PullRequest any    `json:"pull_request"`
	// RepositoryURL is the repository the issue is in, as the API addresses it
	// (`…/repos/acme/app`): what tells an issue of this repository from one transferred out of
	// it, which GitHub answers for by redirecting to where it went.
	RepositoryURL string `json:"repository_url"`
}

// elsewhere is why an issue GitHub answered with is not issue n of owner/repo, "" where it is.
// GitHub redirects a transferred issue's old number to the issue in its new repository, and the
// client follows; the step was decided on this repository and this number, so an answer about
// another is refused, saying where it is. A RENAMED repository redirects too, to itself under
// its new name, and that is no transfer: where the issue's repository is not the one asked for
// by name, the repository asked for is read, and an issue in the repository it is now called is
// this repository's. A repository that cannot be read is not taken for a rename.
func (s *Server) elsewhere(ctx context.Context, tok, owner, repo string, n int, i ghIssue) string {
	refused := func() string {
		where := i.HTMLURL
		if where == "" {
			where = i.RepositoryURL
		}
		return fmt.Sprintf("issue #%d of %s/%s is not there any more: it is now %s", n, owner, repo, where)
	}
	in := func(full string) bool {
		return strings.HasSuffix(strings.ToLower(i.RepositoryURL), "/repos/"+strings.ToLower(full))
	}
	switch {
	case i.Number != 0 && i.Number != n:
		return refused()
	case i.RepositoryURL == "" || in(owner+"/"+repo):
		return ""
	}
	var now struct {
		FullName string `json:"full_name"`
	}
	at := fmt.Sprintf("%s/repos/%s/%s", s.Services.GitHubAPI, url.PathEscape(owner), url.PathEscape(repo))
	if err := githubCall(ctx, s.http(), tok, http.MethodGet, at, nil, &now, readLimit); err != nil || now.FullName == "" || !in(now.FullName) {
		return refused()
	}
	return ""
}

// tagged is how an issue is labelled and whom it is assigned to, in words, with none said as
// none.
func (i ghIssue) tagged() string {
	var labels, people []string
	for _, l := range i.Labels {
		labels = append(labels, l.Name)
	}
	for _, u := range i.Assignees {
		people = append(people, u.Login)
	}
	out := "no labels"
	if len(labels) > 0 {
		out = "labelled " + strings.Join(labels, ", ")
	}
	if len(people) == 0 {
		return out + "; nobody assigned"
	}
	return out + "; assigned to " + strings.Join(people, ", ")
}

// ListGitHubIssues is the repository's open issues, one line each, newest change first as GitHub
// orders them. GitHub lists pull requests among a repository's issues, and those are left out:
// they are github.list-prs's to list. The read stops at its most of the two together, and says so.
func ListGitHubIssues(ctx context.Context, hc *http.Client, token, api, owner, repo string) (string, error) {
	target := api + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/issues?state=open&sort=updated&direction=desc"
	all, cut, err := githubPages[ghIssue](ctx, hc, token, target, prsPerPage, prsMost)
	if err != nil {
		return "", fmt.Errorf("listing the open issues of %s/%s: %w", owner, repo, err)
	}
	var lines []string
	for _, i := range all {
		if i.PullRequest != nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("#%d %s — by %s, %s; %d comment(s), updated %s", i.Number, i.Title, login(i.User), i.tagged(), i.Comments, i.UpdatedAt))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s/%s: %d open issue(s), most recently changed first", owner, repo, len(lines))
	if cut {
		fmt.Fprintf(&b, "; those among the first %d open issues and pull requests, and more may be open", prsMost)
	}
	for _, l := range lines {
		b.WriteString("\n" + l)
	}
	return b.String(), nil
}

// readGitHubIssue is one issue, already read at the forge, as a task asked for it (readArgs):
// the overview, its fields, its description and its newest comments as far as the budget holds
// them; its description alone; a page of its comments; or one comment whole. Each comment
// carries its id, which is what reads it whole and what a page reads on past.
func readGitHubIssue(ctx context.Context, hc *http.Client, token, one, owner, repo string, i ghIssue, a readArgs) (out, refused string, err error) {
	state := i.State
	if i.StateReason != "" {
		state += ", " + i.StateReason
	}
	title := fmt.Sprintf("#%d %s (%s) %s", i.Number, i.Title, state, i.HTMLURL)
	switch {
	case a.comment != "":
		id, _ := strconv.ParseInt(a.comment, 10, 64)
		return readGitHubIssueComment(ctx, hc, token, one, owner, repo, i, title, id, a)
	case a.part == "description":
		out, refused := descriptionRead(title, i.Body, a)
		return out, refused, nil
	}
	target := one + "/comments"
	comments := part{noun: "comment(s) on the issue", by: "comment", name: "comments"}
	if a.part == "comments" && a.before != "" {
		comments.total = i.Comments
		out, found, err := readBack(newListing(ctx, hc, token, target, issueComment, a.hints, true), comments, a, a.budget-len(title)-1)
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the comments of issue #%d of %s/%s: %w", i.Number, owner, repo, err)
		case !found:
			return "", fmt.Sprintf("no comment %s among the comments of issue #%d; read them from the first with part: comments", a.before, i.Number), nil
		}
		return title + "\n" + out, "", nil
	}
	if a.part == "comments" {
		items, upTo, found, gone, more, err := newListing(ctx, hc, token, target, issueComment, a.hints, true).past(a.after, enoughFor(a.budget, a.limit))
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the comments of issue #%d of %s/%s: %w", i.Number, owner, repo, err)
		case !found:
			return "", fmt.Sprintf("no comment %s among the comments of issue #%d, nor any made after it; read them from the first with part: comments", a.after, i.Number), nil
		}
		comments.items, comments.total, comments.gone = items, upTo+len(items), gone
		if more {
			comments.total = max(comments.total+1, i.Comments)
			comments.beyond = comments.total - upTo - len(items)
		}
		return title + "\n" + comments.page(a.after, a.budget-len(title)-1, a.limit), "", nil
	}
	items, older, err := newListing(ctx, hc, token, target, issueComment, a.hints, true).newest(lastPage(i.Comments), enoughFor(a.budget, a.limit))
	if err != nil {
		return "", "", fmt.Errorf("reading the comments of issue #%d of %s/%s: %w", i.Number, owner, repo, err)
	}
	comments.items, comments.total, comments.beyond = items, older+len(items), older
	fields := fmt.Sprintf("%s\nby %s; created %s, updated %s\n%s", title, login(i.User), i.CreatedAt, i.UpdatedAt, i.tagged())
	if i.Milestone != nil && i.Milestone.Title != "" {
		fields += "; milestone " + i.Milestone.Title
	}
	return overview([]section{{fixed: fields}, descriptionSection(i.Body), comments.section(a.limit)}, a.budget), "", nil
}

// issueComment is a comment of a conversation, an issue's or a pull request's, as a read's item.
func issueComment(c ghComment) item {
	return item{id: strconv.FormatInt(c.ID, 10), head: fmt.Sprintf("%s %s (comment %d)", c.CreatedAt, login(c.User), c.ID), body: c.Body}
}

// readGitHubIssueComment is one comment of issue i, by its id, whole, or from a.offset on where
// it is larger than a result. The comment is read at the repository and checked to be on this
// issue, since the step was decided on the issue: a task held to one issue reads no comment of
// another, nor of a pull request, by naming its id. GitHub answers no comment of another
// repository at this one's route.
func readGitHubIssueComment(ctx context.Context, hc *http.Client, token, one, owner, repo string, i ghIssue, title string, id int64, a readArgs) (out, refused string, err error) {
	var c struct {
		ghComment
		IssueURL string `json:"issue_url"`
	}
	issues := one[:strings.LastIndex(one, "/")]
	err = githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/comments/%d", issues, id), nil, &c, readLimit)
	var st *githubStatus
	switch {
	case errors.As(err, &st) && st.Code == http.StatusNotFound:
		return "", fmt.Sprintf("there is no comment %d at %s/%s", id, owner, repo), nil
	case err != nil:
		return "", "", fmt.Errorf("reading comment %d of %s/%s: %w", id, owner, repo, err)
	}
	if on := issueOfURL(c.IssueURL); on != i.Number {
		if on == 0 {
			return "", fmt.Sprintf("comment %d is not on issue #%d", id, i.Number), nil
		}
		return "", fmt.Sprintf("comment %d is on #%d, not on issue #%d", id, on, i.Number), nil
	}
	lead := fmt.Sprintf("comment %d by %s, %s, as its author wrote it", c.ID, login(c.User), c.CreatedAt)
	text, refused := bodyAt(lead, fmt.Sprintf("comment %d", id), c.Body, a.offset, a.budget-len(title)-1)
	if refused != "" {
		return "", refused, nil
	}
	return title + "\n" + text, "", nil
}

// issueOfURL is the number an issue's API url ends in (`…/issues/22`), 0 for none.
func issueOfURL(u string) int {
	i := strings.LastIndex(u, "/issues/")
	if i < 0 {
		return 0
	}
	n, _ := strconv.Atoi(u[i+len("/issues/"):])
	return n
}

// readRequest is a read's arguments as its request gives them, each read as its op's entry in
// the table says (ops), and what they come to for a task: the budget its doer's results are
// composed to. A request whose arguments make no read is said why.
func readRequest(tk Task, req Request) (readArgs, string) {
	f := map[string]string{}
	for _, name := range []string{"part", "after", "before", "comment", "review", "commit", "path"} {
		if req.op == nil || slices.Contains(req.op.takes, name) {
			f[name] = req.Field(name)
		}
	}
	for _, name := range []string{"limit", "offset"} {
		if n := req.Int(name); n != 0 {
			f[name] = strconv.Itoa(n)
		}
	}
	a, why := readArgsOf(req.Op, f)
	a.budget, a.hints = budgetOf(tk), tk.hints
	return a, why
}

// onAPullRequest is what each issue verb that names a number says of one that is a pull
// request's: the verb of the `github` system that does it there.
var onAPullRequest = map[string]string{
	OpGitHubIssueUpdate:  "update it with github-update-pr",
	OpGitHubIssueRead:    "read it with github-read-pr",
	OpGitHubIssueComment: "comment on it with github-comment-pr",
	OpGitHubIssueClose:   "close it with github-close-pr",
}

// githubIssue answers a verb of `github-issue` at the forge with the runner's token for the
// repository. A verb that names a number reads it first: one that is a pull request is refused,
// naming the `github` verb that does it there, and one that is nothing is refused as no issue.
func (s *Server) githubIssue(ctx context.Context, tk Task, req Request) (asked, Reply) {
	t := tk.Workspace.Tree(req.Field("repo"))
	if t == nil {
		return before(Reply{Error: fmt.Sprintf("no repository %q in this workspace", req.Field("repo"))})
	}
	if _, has := s.Ceilings["github-issue"]; !has {
		return before(Reply{Refused: "this runner reads and files nothing at GitHub's issues for its tasks: it has no `github-issue` system"})
	}
	fields := map[string]string{"repo": t.Repo.Repo.Canonical()}
	if req.Op != OpGitHubIssueCreate && req.Op != OpGitHubIssueList {
		fields["issue"] = numbered(req.Field("issue"))
	}
	// A read's arguments that make no read are refused before anybody is asked about it.
	var read readArgs
	if req.Op == OpGitHubIssueRead {
		var why string
		if read, why = readRequest(tk, req); why != "" {
			return before(Reply{Refused: why})
		}
	}
	return asking(task.NewStep(req.Op, fields), func() Reply {
		owner, name, err := RepoPath(t.Repo.Remote)
		if err != nil {
			return Reply{Refused: err.Error()}
		}
		tok, err := tk.Credential(t.Repo)
		if err != nil {
			return Reply{Error: err.Error()}
		}
		issues := fmt.Sprintf("%s/repos/%s/%s/issues", s.Services.GitHubAPI, owner, name)
		var out string
		switch req.Op {
		case OpGitHubIssueCreate:
			var issue struct {
				Number  int    `json:"number"`
				HTMLURL string `json:"html_url"`
			}
			if err := githubAPI(ctx, s.http(), tok, http.MethodPost, issues, map[string]string{"title": req.Field("title"), "body": req.Body}, &issue); err != nil {
				return Reply{Error: err.Error()}
			}
			out = fmt.Sprintf("opened issue #%d at %s/%s: %s", issue.Number, owner, name, issue.HTMLURL)
		case OpGitHubIssueList:
			out, err := ListGitHubIssues(ctx, s.http(), tok, s.Services.GitHubAPI, owner, name)
			if err != nil {
				return Reply{Error: err.Error()}
			}
			fmt.Fprintf(s.Log, "delivery: %s: %s of %s/%s\n", tk.ID, req.Op, owner, name)
			return Reply{OK: true, Out: out}
		default:
			n, err := strconv.Atoi(req.Field("issue"))
			if err != nil || n <= 0 {
				return Reply{Refused: fmt.Sprintf("%q is not an issue number", req.Field("issue"))}
			}
			one := fmt.Sprintf("%s/%d", issues, n)
			// GitHub keeps a pull request's conversation as an issue's, so the issue routes take a pull
			// request's number too; asking first is what keeps an issue verb off a pull request.
			var is ghIssue
			err = githubCall(ctx, s.http(), tok, http.MethodGet, one, nil, &is, readLimit)
			var st *githubStatus
			switch {
			case errors.As(err, &st) && st.Code == http.StatusNotFound:
				return Reply{Refused: fmt.Sprintf("there is no issue #%d at %s/%s", n, owner, name)}
			case err != nil:
				return Reply{Error: fmt.Sprintf("reading issue #%d of %s/%s: %v", n, owner, name, err)}
			case is.PullRequest != nil:
				return Reply{Refused: fmt.Sprintf("#%d is a pull request: %s", n, onAPullRequest[req.Op])}
			}
			if why := s.elsewhere(ctx, tok, owner, name, n, is); why != "" {
				return Reply{Refused: why}
			}
			switch req.Op {
			case OpGitHubIssueRead:
				out, refused, err := readGitHubIssue(ctx, s.http(), tok, one, owner, name, is, read)
				switch {
				case err != nil:
					return Reply{Error: err.Error()}
				case refused != "":
					return Reply{Refused: refused}
				}
				fmt.Fprintf(s.Log, "delivery: %s: %s #%d of %s/%s\n", tk.ID, req.Op, n, owner, name)
				return Reply{OK: true, Out: out}
			case OpGitHubIssueComment:
				var c struct {
					HTMLURL string `json:"html_url"`
				}
				if err := githubAPI(ctx, s.http(), tok, http.MethodPost, one+"/comments", map[string]string{"body": req.Body}, &c); err != nil {
					return Reply{Error: err.Error()}
				}
				out = fmt.Sprintf("commented on issue #%d at %s/%s: %s", n, owner, name, c.HTMLURL)
			case OpGitHubIssueUpdate:
				// What the update does not name stays as it is, as a pull request's does.
				change := map[string]string{}
				if strings.TrimSpace(req.Field("title")) != "" {
					change["title"] = req.Field("title")
				}
				if strings.TrimSpace(req.Body) != "" {
					change["body"] = req.Body
				}
				if len(change) == 0 {
					return Reply{Refused: "an update names a title or a body"}
				}
				var i struct {
					HTMLURL string `json:"html_url"`
				}
				if err := githubAPI(ctx, s.http(), tok, http.MethodPatch, one, change, &i); err != nil {
					return Reply{Error: err.Error()}
				}
				out = fmt.Sprintf("updated issue #%d at %s/%s: %s", n, owner, name, i.HTMLURL)
			case OpGitHubIssueClose:
				var i struct {
					State   string `json:"state"`
					HTMLURL string `json:"html_url"`
				}
				if err := githubAPI(ctx, s.http(), tok, http.MethodPatch, one, map[string]string{"state": "closed"}, &i); err != nil {
					return Reply{Error: err.Error()}
				}
				out = fmt.Sprintf("closed issue #%d at %s/%s: %s", n, owner, name, i.HTMLURL)
			default:
				// A verb of the table with no act here is not performed as another's.
				return s.bug(tk, "%s names an issue and has no act of its own", req.Op)
			}
		}
		fmt.Fprintf(s.Log, "delivery: %s: %s\n", tk.ID, out)
		return Reply{OK: true, Out: out}
	})
}

// linearRead is one Linear issue as a task asked for it (readArgs), read as the GitHub reads
// are composed: the overview, its fields, its description and its newest comments as far as the
// budget holds them; its description alone; or a page of its comments, oldest first, from past
// `after`. Linear's read holds every comment, so a page is made here, by the comments' ids.
func linearRead(i linear.Issue, a readArgs) (out, refused string) {
	title := fmt.Sprintf("%s %s (%s) %s", i.Identifier, i.Title, linearState(i), i.URL)
	var items []item
	for _, c := range i.Comments {
		items = append(items, linearItem(c))
	}
	comments := part{noun: "comment(s)", by: "comment", name: "comments", items: items, total: len(items)}
	switch a.part {
	case "description":
		return descriptionRead(title, i.Description, a)
	case "comments":
		if a.before != "" {
			older, ok := itemsBefore(items, a.before)
			if !ok {
				return "", fmt.Sprintf("no comment %s among the comments of %s; read them from the first with part: comments", a.before, i.Identifier)
			}
			comments.items = older
			return title + "\n" + comments.back(a.before, a.budget-len(title)-1, a.limit), ""
		}
		rest, ok := itemsAfter(items, a.after)
		if !ok {
			return "", fmt.Sprintf("no comment %s among the comments of %s; read them from the first with part: comments", a.after, i.Identifier)
		}
		comments.items = rest
		return title + "\n" + comments.page(a.after, a.budget-len(title)-1, a.limit), ""
	}
	fields := fmt.Sprintf("%s\nby %s; created %s, updated %s\n%s", title, cmp.Or(i.Creator, "(nobody)"), i.CreatedAt, i.UpdatedAt, linearTagged(i))
	if i.Project != "" {
		fields += "; project " + i.Project
	}
	if i.Cycle != 0 {
		fields += fmt.Sprintf("; cycle %d", i.Cycle)
	}
	if i.Parent != "" {
		fields += "; parent " + i.Parent
	}
	return overview([]section{{fixed: fields}, descriptionSection(i.Description), comments.section(a.limit)}, a.budget), ""
}

// linearItem is a comment of a Linear issue as a read's item: a reply says the comment it
// replies to.
func linearItem(c linear.IssueComment) item {
	return item{id: c.ID, head: fmt.Sprintf("%s %s (comment %s%s)", c.At, cmp.Or(c.By, "(nobody)"), c.ID, linearReply(c)), body: c.Body}
}

func linearReply(c linear.IssueComment) string {
	if c.Parent == "" {
		return ""
	}
	return ", in reply to " + c.Parent
}

// linearComment is one comment of a Linear issue, by its id, whole, or from a.offset on.
func linearComment(identifier string, c linear.IssueComment, a readArgs) (string, string) {
	lead := fmt.Sprintf("%s: comment %s by %s, %s%s, as its author wrote it", identifier, c.ID, cmp.Or(c.By, "(nobody)"), c.At, linearReply(c))
	return bodyAt(lead, "comment "+c.ID, c.Body, a.offset, a.budget)
}

// linearState is an issue's state as its team names it, with Linear's word for the kind of
// state where the two differ.
func linearState(i linear.Issue) string {
	if i.StateType == "" || strings.EqualFold(i.State, i.StateType) {
		return i.State
	}
	return i.State + ", " + i.StateType
}

// linearTagged is an issue's priority, its labels and whom it is assigned to, in words.
func linearTagged(i linear.Issue) string {
	out := "priority " + cmp.Or(i.Priority, "(none)")
	if len(i.Labels) == 0 {
		out += "; no labels"
	} else {
		out += "; labelled " + strings.Join(i.Labels, ", ")
	}
	if i.Assignee == "" {
		return out + "; nobody assigned"
	}
	return out + "; assigned to " + i.Assignee
}

// linearFailed is the answer to a call Linear did not perform: a refusal where Linear answered
// about what was asked for (an issue or a team that is not there, an issue that goes by another
// name now), which a task plans again on, and an error where the call itself failed.
func linearFailed(err error) Reply {
	if linear.IsRefusal(err) {
		return Reply{Refused: strings.TrimPrefix(err.Error(), "linear: ")}
	}
	return Reply{Error: err.Error()}
}

// linearIssue answers a verb of `linear-issue` with the runner's Linear credential. A runner
// without one answers so, naming how it gets one.
func (s *Server) linearIssue(ctx context.Context, tk Task, req Request) (asked, Reply) {
	// The credential is read here, as the request is, and the act is performed with what was read.
	auth, err := s.Services.LinearAuth.read()
	switch {
	case err != nil:
		return before(Reply{Error: "this runner cannot act on a Linear issue: " + err.Error()})
	case auth == "":
		return before(Reply{Error: "this runner has no Linear credential (LINEAR_API_KEY), so it cannot act on a Linear issue"})
	}
	fields := map[string]string{}
	if req.Op == OpLinearIssueCreate || req.Op == OpLinearIssueList {
		fields["team"] = strings.ToUpper(strings.TrimSpace(req.Field("team")))
	} else {
		fields["issue"] = strings.ToUpper(strings.TrimSpace(req.Field("issue")))
	}
	// A read's arguments that make no read are refused before anybody is asked about it.
	var read readArgs
	if req.Op == OpLinearIssueRead {
		var why string
		if read, why = readRequest(tk, req); why != "" {
			return before(Reply{Refused: why})
		}
	}
	return asking(task.NewStep(req.Op, fields), func() Reply {
		base, hc := s.Services.LinearAPI, s.http()
		var out string
		switch req.Op {
		case OpLinearIssueCreate:
			created, err := linear.CreateIssue(ctx, auth, base, hc, req.Field("team"), req.Field("title"), req.Body)
			if err != nil {
				return linearFailed(err)
			}
			out = fmt.Sprintf("created %s: %s", created.Identifier, created.URL)
		case OpLinearIssueList:
			team := fields["team"]
			issues, cut, err := linear.ListIssues(ctx, auth, base, hc, team, prsMost)
			if err != nil {
				return linearFailed(err)
			}
			var b strings.Builder
			fmt.Fprintf(&b, "%s: %d open issue(s), most recently changed first", team, len(issues))
			if cut {
				fmt.Fprintf(&b, "; the first %d, and more may be open", prsMost)
			}
			for _, i := range issues {
				fmt.Fprintf(&b, "\n%s %s — %s, %s; updated %s", i.Identifier, i.Title, linearState(i), linearTagged(i), i.UpdatedAt)
			}
			fmt.Fprintf(s.Log, "delivery: %s: %s of %s\n", tk.ID, req.Op, team)
			return Reply{OK: true, Out: b.String()}
		case OpLinearIssueRead:
			var refused string
			if read.comment != "" {
				c, err := linear.ReadComment(ctx, auth, base, hc, fields["issue"], read.comment)
				if err != nil {
					return linearFailed(err)
				}
				out, refused = linearComment(fields["issue"], c, read)
			} else {
				// A page past an id goes first to where the task last saw it, and walks every
				// page only where that does not hold.
				ok := false
				if read.part == "comments" && read.after != "" {
					if out, ok, err = linearPageByHints(ctx, auth, base, hc, fields["issue"], read); err != nil {
						return linearFailed(err)
					}
				}
				if !ok {
					i, err := linear.ReadIssue(ctx, auth, base, hc, fields["issue"])
					if err != nil {
						return linearFailed(err)
					}
					rememberLinear(read.hints, fields["issue"], i.CommentPages, true)
					out, refused = linearRead(i, read)
				}
			}
			if refused != "" {
				return Reply{Refused: refused}
			}
			fmt.Fprintf(s.Log, "delivery: %s: %s %s\n", tk.ID, req.Op, fields["issue"])
			return Reply{OK: true, Out: out}
		case OpLinearIssueUpdate:
			if strings.TrimSpace(req.Field("title")) == "" && strings.TrimSpace(req.Body) == "" {
				return Reply{Refused: "an update names a title or a description"}
			}
			u, err := linear.UpdateIssue(ctx, auth, base, hc, fields["issue"], req.Field("title"), req.Body)
			if err != nil {
				return linearFailed(err)
			}
			out = fmt.Sprintf("updated %s: %s", u.Identifier, u.URL)
		case OpLinearIssueComment:
			c, err := linear.Comment(ctx, auth, base, hc, req.Field("issue"), req.Body)
			if err != nil {
				return linearFailed(err)
			}
			out = fmt.Sprintf("commented on %s: %s", strings.ToUpper(req.Field("issue")), c.URL)
		case OpLinearIssueClose:
			c, err := linear.CloseIssue(ctx, auth, base, hc, req.Field("issue"))
			if err != nil {
				return linearFailed(err)
			}
			out = fmt.Sprintf("closed %s (%s): %s", c.Identifier, c.State, c.URL)
		}
		fmt.Fprintf(s.Log, "delivery: %s: %s\n", tk.ID, out)
		return Reply{OK: true, Out: out}
	})
}

func (s *Server) http() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return http.DefaultClient
}
