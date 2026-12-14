package delivery

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// THE PARTS OF A PULL REQUEST THAT CHANGE 2 BRINGS, each under the rule of read.go: `files`,
// `commits` and `checks` from GitHub's REST listings, and `threads` from its GraphQL. Each pages
// by `after` and `before`, finding its place in the listing by place and never by comparing ids
// or assuming GitHub's order. The runner gives no diff: the overview and `part: files` hand the
// task the commits to diff in its own checkout (prcheckout.go).

// filesPer is how many files a page of `/pulls/{n}/files` asks for: GitHub's most.
const filesPer = 100

// filesMost is the most files GitHub lists for a pull request; the checkout's diff holds every one.
const filesMost = 3000

// ghFile is a file a pull request changes, as GitHub lists it.
type ghFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
}

// fileItem is a changed file as a read's item: its status, its path (`old -> new` for a rename)
// and the lines it adds and removes. Its path is its id.
func fileItem(f ghFile) item {
	name := f.Filename
	if f.PreviousFilename != "" && f.PreviousFilename != f.Filename {
		name = f.PreviousFilename + " -> " + f.Filename
	}
	return item{id: f.Filename, head: fmt.Sprintf("%s %s +%d -%d", f.Status, name, f.Additions, f.Deletions)}
}

// filesPart is `part: files`: the files pull request p changes, a page at a time, from past
// a.after or just before a.before, under the checkout's notice, the commits to diff them by in
// the checkout and, for a task with a shell, the `git diff` of them. GitHub lists at most
// filesMost; the rest are counted, and for a task with a shell the `git diff` that lists them is
// named.
func filesPart(ctx context.Context, hc *http.Client, token, one string, p ghPR, title string, v checkoutView, c *prCheckout, a readArgs) (string, string, error) {
	head := title
	if v.notice != "" {
		head += "\n" + v.notice
	}
	head += v.idsLine("them")
	if cmd := v.command(c); cmd != "" {
		head += "\nto diff them in the checkout: " + cmd
	}
	files := part{noun: "file(s)", by: "file", name: "files", order: "in the order GitHub lists them"}
	l := newListing(ctx, hc, token, one+"/files", fileItem, a.hints, false)
	l.per = filesPer
	total, err := l.count()
	if err != nil {
		return "", "", fmt.Errorf("reading the files of pull request #%d: %w", p.Number, err)
	}
	files.total = total
	if p.ChangedFiles > total && total >= filesMost {
		rest := "GitHub lists no more, and no read here does"
		if cmd := v.command(c); cmd != "" {
			rest = fmt.Sprintf("in the checkout, git diff --name-status %s...%s lists every one", v.base, v.head)
		}
		files.end = fmt.Sprintf("; GitHub lists %d of the %d files changed, and %d more are not listed: %s", total, p.ChangedFiles, p.ChangedFiles-total, rest)
	}
	room := a.budget - len(head) - 1
	if a.before != "" {
		out, found, err := readBack(l, files, a, room)
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the files of pull request #%d: %w", p.Number, err)
		case !found:
			return "", fmt.Sprintf("no file %s among the files of pull request #%d; read them from the first with part: files", a.before, p.Number), nil
		}
		return head + "\n" + out, "", nil
	}
	items, upTo, found, _, _, err := l.past(a.after, enoughFor(a.budget, a.limit))
	switch {
	case err != nil:
		return "", "", fmt.Errorf("reading the files of pull request #%d: %w", p.Number, err)
	case !found:
		return "", fmt.Sprintf("no file %s among the files of pull request #%d; read them from the first with part: files", a.after, p.Number), nil
	}
	files.items, files.beyond = items, max(0, total-upTo-len(items))
	return head + "\n" + files.page(a.after, room, a.limit), "", nil
}

// changes is the overview's line of what pull request p changes, and the parts that read it.
func changes(p ghPR) string {
	return fmt.Sprintf("%d file(s) changed, +%d -%d: part: files; %d commit(s): part: commits",
		p.ChangedFiles, p.Additions, p.Deletions, p.Commits)
}

// checkoutLines is the overview's lines of the checkout: its notice, the commits to diff the pull
// request by in it, and for a task with a shell the `git diff` of them.
func checkoutLines(v checkoutView, c *prCheckout) string {
	var b strings.Builder
	if v.notice != "" {
		b.WriteString("\n" + v.notice)
	}
	b.WriteString(v.idsLine("it"))
	if cmd := v.command(c); cmd != "" {
		b.WriteString("\nto diff it in the checkout: " + cmd)
	}
	return b.String()
}

// closingQuery asks for the issues a merge of a pull request would close, a page at a time, and
// nothing else: a failure of another field would cost the line too.
const closingQuery = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      closingIssuesReferences(first: 100, after: $after) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes { number repository { nameWithOwner } }
      }
    }
  }
}`

// closingIssues is the issues a merge of pull request n of owner/repo would close, each by its id
// (`#12` in this repository, `owner/other#3` in another), every page of them: GitHub's GraphQL
// `closingIssuesReferences`.
func closingIssues(ctx context.Context, hc *http.Client, token, api, owner, repo string, n int) (ids []string, err error) {
	after := any(nil)
	for range 100 {
		var data struct {
			Repository *struct {
				PullRequest *struct {
					Closing struct {
						PageInfo struct {
							HasNextPage bool   `json:"hasNextPage"`
							EndCursor   string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []struct {
							Number     int `json:"number"`
							Repository struct {
								NameWithOwner string `json:"nameWithOwner"`
							} `json:"repository"`
						} `json:"nodes"`
					} `json:"closingIssuesReferences"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		vars := map[string]any{"owner": owner, "name": repo, "number": n, "after": after}
		if err := githubGraphQL(ctx, hc, token, api, closingQuery, vars, &data); err != nil {
			return nil, err
		}
		if data.Repository == nil || data.Repository.PullRequest == nil {
			return nil, fmt.Errorf("GitHub's GraphQL has no pull request #%d at %s/%s", n, owner, repo)
		}
		pr := data.Repository.PullRequest
		for _, i := range pr.Closing.Nodes {
			if i.Number == 0 {
				// A null node, one the token may not see: no issue to name.
				continue
			}
			id := fmt.Sprintf("#%d", i.Number)
			if !strings.EqualFold(i.Repository.NameWithOwner, owner+"/"+repo) {
				id = i.Repository.NameWithOwner + id
			}
			ids = append(ids, id)
		}
		if !pr.Closing.PageInfo.HasNextPage {
			return ids, nil
		}
		after = pr.Closing.PageInfo.EndCursor
	}
	return nil, fmt.Errorf("GitHub's GraphQL listed the issues pull request #%d closes past 100 pages", n)
}

// closesLine is the overview's line of the issues a merge of pull request p would close, as GitHub
// lists them: each by its id, or that GitHub lists none, and where its base is not the default
// branch, that GitHub closes them only on a merge into that; where GitHub would not say, that it
// was not read, and why. It says no more than GitHub's list: whether the list names every issue a
// merge closes is GitHub's. A merged pull request has no merge to come: its line is the issues
// GitHub lists as closed by it, and none where there are none; a closed one has no line.
func closesLine(p ghPR, owner, repo string, ids []string, err error) string {
	switch {
	case p.Merged && err != nil:
		return fmt.Sprintf("issues GitHub lists as closed by it: not read (%v)", err)
	case p.Merged && len(ids) > 0:
		return "GitHub lists these issues as closed by it: " + strings.Join(ids, ", ")
	case p.Merged || p.State == "closed":
		return ""
	case err != nil:
		return fmt.Sprintf("issues a merge would close: not read (%v)", err)
	}
	out := "GitHub lists no issue this merge closes"
	if len(ids) > 0 {
		out = "a merge closes: " + strings.Join(ids, ", ")
		if p.Base != nil && p.Base.Repo != nil && p.Base.Repo.DefaultBranch != "" && p.Base.Ref != p.Base.Repo.DefaultBranch {
			out += fmt.Sprintf(" (GitHub closes them only on a merge into %s, the default branch of %s/%s, and this pull request is into %s)",
				p.Base.Repo.DefaultBranch, owner, repo, p.Base.Ref)
		}
	}
	return out
}

// commitsMost is the most commits GitHub lists for a pull request.
const commitsMost = 250

// ghCommit is a commit of a pull request, as GitHub lists it.
type ghCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
			Date string `json:"date"`
		} `json:"author"`
	} `json:"commit"`
	Author *ghUser `json:"author"`
}

// who is a commit's author as git and GitHub name them.
func (c ghCommit) who() string {
	switch {
	case c.Author != nil && c.Author.Login != "" && c.Commit.Author.Name != "":
		return fmt.Sprintf("%s (%s)", c.Commit.Author.Name, c.Author.Login)
	case c.Author != nil && c.Author.Login != "":
		return c.Author.Login
	}
	return cmp.Or(c.Commit.Author.Name, "(nobody)")
}

// commitItem is a commit as a read's item: its whole message, under the line that says whose it
// is; its full id is what reads it whole.
func commitItem(c ghCommit) item {
	return item{id: c.SHA, head: fmt.Sprintf("%s %s (commit %s)", c.Commit.Author.Date, c.who(), c.SHA), body: c.Commit.Message}
}

// commitNamed is whether a commit's id is the one a read named by its first digits.
func commitNamed(id, named string) bool { return strings.HasPrefix(id, strings.ToLower(named)) }

// commitsPart is `part: commits`: the commits of pull request p, each with its whole message, a
// page at a time, from past a.after or just before a.before. GitHub lists at most commitsMost;
// the rest are counted, and for a task with a shell the `git log` that lists them is named.
func commitsPart(ctx context.Context, hc *http.Client, token, at, one string, p ghPR, title string, a readArgs) (string, string, error) {
	commits := part{noun: "commit(s)", by: "commit", name: "commits"}
	l := newListing(ctx, hc, token, one+"/commits", commitItem, a.hints, false)
	l.per, l.matches = 100, commitNamed
	total, err := l.count()
	if err != nil {
		return "", "", fmt.Errorf("reading the commits of pull request #%d: %w", p.Number, err)
	}
	commits.total = total
	if p.Commits > total && total >= commitsMost {
		rest := "GitHub lists no more, and no read here does"
		v, err := a.checkout.view(ctx, hc, token, at, p)
		if err != nil {
			return "", "", err
		}
		if cmd := v.command(a.checkout); cmd != "" {
			rest = fmt.Sprintf("in the checkout, git log %s..%s lists every one", v.base, v.head)
		}
		commits.end = fmt.Sprintf("; GitHub lists %d of the %d commits, and %d more are not listed: %s", total, p.Commits, p.Commits-total, rest)
	}
	// A cursor is the first digits of a commit's id, as `commit:` is, and digits that name several
	// are refused the same way, naming them, from the listing's own pages (each read at most once).
	for _, named := range []string{a.after, a.before} {
		if named == "" {
			continue
		}
		var ids []string
		for q := 1; (q-1)*l.per < total; q++ {
			items, err := l.page(q)
			if err != nil {
				return "", "", fmt.Errorf("reading the commits of pull request #%d: %w", p.Number, err)
			}
			for _, it := range items {
				if commitNamed(it.id, named) {
					ids = append(ids, it.id)
				}
			}
		}
		if len(ids) > 1 {
			return "", fmt.Sprintf("commit %s names %d commits of pull request #%d: %s; give more of its digits", named, len(ids), p.Number, strings.Join(ids, ", ")), nil
		}
	}
	room := a.budget - len(title) - 1
	if a.before != "" {
		out, found, err := readBack(l, commits, a, room)
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the commits of pull request #%d: %w", p.Number, err)
		case !found:
			return "", fmt.Sprintf("no commit %s among the commits of pull request #%d; read them from the first with part: commits", a.before, p.Number), nil
		}
		return title + "\n" + out, "", nil
	}
	items, upTo, found, _, _, err := l.past(a.after, enoughFor(a.budget, a.limit))
	switch {
	case err != nil:
		return "", "", fmt.Errorf("reading the commits of pull request #%d: %w", p.Number, err)
	case !found:
		return "", fmt.Sprintf("no commit %s among the commits of pull request #%d; read them from the first with part: commits", a.after, p.Number), nil
	}
	commits.items, commits.beyond = items, max(0, total-upTo-len(items))
	return title + "\n" + commits.page(a.after, room, a.limit), "", nil
}

// readPRCommit is one commit's message whole, or from a.offset on, by the first digits of its id:
// found among the commits GitHub lists for pull request p, so it is known to be one of them and no
// other call is made. Digits that name several are refused naming them; none, as not in it.
func readPRCommit(ctx context.Context, hc *http.Client, token, one string, p ghPR, title string, a readArgs) (string, string, error) {
	var found []ghCommit
	for pg := 1; ; pg++ {
		batch, err := listingPage[ghCommit](ctx, hc, token, one+"/commits", pg, 100)
		if err != nil {
			return "", "", fmt.Errorf("reading the commits of pull request #%d: %w", p.Number, err)
		}
		for _, c := range batch {
			if commitNamed(c.SHA, a.commit) {
				found = append(found, c)
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Sprintf("no commit %s among the commits of pull request #%d", a.commit, p.Number), nil
	case 1:
	default:
		var ids []string
		for _, c := range found {
			ids = append(ids, c.SHA)
		}
		return "", fmt.Sprintf("commit %s names %d commits of pull request #%d: %s; give more of its digits", a.commit, len(found), p.Number, strings.Join(ids, ", ")), nil
	}
	c := found[0]
	lead := fmt.Sprintf("commit %s by %s, %s, its message as its author wrote it", c.SHA, c.who(), c.Commit.Author.Date)
	text, refused := bodyAt(lead, fmt.Sprintf("commit %s's message", c.SHA), c.Commit.Message, a.offset, a.budget-len(title)-1)
	if refused != "" {
		return "", refused, nil
	}
	return title + "\n" + text, "", nil
}

// checksPer is how many check runs or statuses a page of GitHub's listing asks for: its most.
const checksPer = 100

// prCheck is one check on a pull request's head: a check run or a commit status.
type prCheck struct {
	// kind is `run` or `status`, and id the check's number among its kind's: its id is both, so
	// the two kinds' numbers cannot be taken for each other.
	kind                          string
	id                            int64
	name, status, conclusion, url string
}

func (c prCheck) ident() string { return fmt.Sprintf("%s-%d", c.kind, c.id) }

// group is how a check stands: failing, not done, passing or skipped.
func (c prCheck) group() string {
	if c.kind == "status" {
		switch c.status {
		case "success":
			return "passing"
		case "pending":
			return "not done"
		}
		return "failing"
	}
	switch {
	case c.status != "completed":
		return "not done"
	case c.conclusion == "success" || c.conclusion == "neutral":
		return "passing"
	case c.conclusion == "skipped":
		return "skipped"
	}
	return "failing"
}

// state is a check's state as GitHub gives it: a run's status until it completes and then its
// conclusion, a status's state.
func (c prCheck) state() string {
	if c.kind == "run" && c.status == "completed" {
		return c.conclusion
	}
	return c.status
}

// checkItem is a check as a read's item: how it stands, its name, its state and its link.
func checkItem(c prCheck) item {
	kind := "check run"
	if c.kind == "status" {
		kind = "commit status"
	}
	return item{id: c.ident(), head: fmt.Sprintf("%s: %s (%s %s, %s) %s", c.group(), c.name, kind, c.ident(), c.state(), c.url)}
}

// checkList is every check on a commit, by name, and what could not be read of each source.
type checkList struct {
	sha                string
	checks             []prCheck
	runsErr, statusErr error
}

// counts is the line that counts a commit's checks by how they stand, and from which source where
// one was not read.
func (l checkList) counts() string {
	n := map[string]int{}
	for _, c := range l.checks {
		n[c.group()]++
	}
	of := ""
	switch {
	case l.runsErr != nil:
		of = ", from the commit statuses alone"
	case l.statusErr != nil:
		of = ", from the check runs alone"
	}
	var b strings.Builder
	if len(l.checks) == 0 {
		fmt.Fprintf(&b, "\nchecks on %.9s: none reported%s", l.sha, of)
	} else {
		fmt.Fprintf(&b, "\nchecks on %.9s: %d failing, %d not done, %d passing, %d skipped%s", l.sha, n["failing"], n["not done"], n["passing"], n["skipped"], of)
	}
	if l.runsErr != nil {
		fmt.Fprintf(&b, "\n  not read: check runs (%v)", l.runsErr)
	}
	if l.statusErr != nil {
		fmt.Fprintf(&b, "\n  not read: commit statuses (%v)", l.statusErr)
	}
	return b.String()
}

// readChecks is every check run and every commit status on commit sha, each source's every page,
// in the order of their names, then of their kind and their numbers: an order a check does not
// leave when it finishes, so a page read on from one loses none.
func readChecks(ctx context.Context, hc *http.Client, token, api, owner, repo, sha string) checkList {
	at := fmt.Sprintf("%s/repos/%s/%s/commits/%s", api, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))
	l := checkList{sha: sha}
	var runs []prCheck
	for pg := 1; ; pg++ {
		var batch struct {
			Total int `json:"total_count"`
			Runs  []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				URL        string `json:"html_url"`
			} `json:"check_runs"`
		}
		if l.runsErr = githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/check-runs?per_page=%d&page=%d", at, checksPer, pg), nil, &batch, readLimit); l.runsErr != nil {
			runs = nil
			break
		}
		for _, r := range batch.Runs {
			runs = append(runs, prCheck{kind: "run", id: r.ID, name: r.Name, status: r.Status, conclusion: r.Conclusion, url: r.URL})
		}
		if len(batch.Runs) < checksPer || len(runs) >= batch.Total {
			break
		}
	}
	var statuses []prCheck
	for pg := 1; ; pg++ {
		var batch struct {
			Statuses []struct {
				ID      int64  `json:"id"`
				Context string `json:"context"`
				State   string `json:"state"`
				URL     string `json:"target_url"`
			} `json:"statuses"`
		}
		if l.statusErr = githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/status?per_page=%d&page=%d", at, checksPer, pg), nil, &batch, readLimit); l.statusErr != nil {
			statuses = nil
			break
		}
		for _, st := range batch.Statuses {
			statuses = append(statuses, prCheck{kind: "status", id: st.ID, name: st.Context, status: st.State, url: st.URL})
		}
		if len(batch.Statuses) < checksPer {
			break
		}
	}
	l.checks = append(runs, statuses...)
	slices.SortFunc(l.checks, func(a, b prCheck) int {
		return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.kind, b.kind), cmp.Compare(a.id, b.id))
	})
	return l
}

// checksPart is `part: checks`: every check on pull request p's head, by name, a page at a time,
// from past a.after or just before a.before, each page under the counts of them all.
func checksPart(ctx context.Context, hc *http.Client, token, api, owner, repo string, p ghPR, title string, a readArgs) (string, string, error) {
	if p.Head == nil || p.Head.SHA == "" {
		return "", fmt.Sprintf("pull request #%d has no head commit to read the checks of", p.Number), nil
	}
	l := readChecks(ctx, hc, token, api, owner, repo, p.Head.SHA)
	if l.runsErr != nil && l.statusErr != nil {
		return "", "", fmt.Errorf("reading the checks on %.9s: check runs: %v; commit statuses: %v", p.Head.SHA, l.runsErr, l.statusErr)
	}
	head := title + l.counts()
	var items []item
	for _, c := range l.checks {
		items = append(items, checkItem(c))
	}
	checks := part{noun: "check(s)", by: "check", name: "checks", total: len(items), order: "by name"}
	room := a.budget - len(head) - 1
	gone := fmt.Sprintf("no check %s among the checks on %.9s (a check run again is a new one); read them from the first with part: checks", cmp.Or(a.after, a.before), p.Head.SHA)
	if a.before != "" {
		older, ok := itemsBefore(items, a.before)
		if !ok {
			return "", gone, nil
		}
		checks.items = older
		return head + "\n" + checks.back(a.before, room, a.limit), "", nil
	}
	rest, ok := itemsAfter(items, a.after)
	if !ok {
		return "", gone, nil
	}
	checks.items = rest
	return head + "\n" + checks.page(a.after, room, a.limit), "", nil
}

// threadsPer is how many review threads a page of GitHub's GraphQL asks for, each with up to
// threadComments of its comments.
const (
	threadsPer     = 25
	threadComments = 100
)

// threadsQuery asks for a page of a pull request's review threads, each with its state, where it
// is and its comments in order.
var threadsQuery = fmt.Sprintf(`query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: %d, after: $after) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes {
          id isResolved isOutdated path line originalLine
          resolvedBy { login }
          comments(first: %d) {
            totalCount
            nodes { databaseId createdAt body author { login } replyTo { databaseId } }
          }
        }
      }
    }
  }
}`, threadsPer, threadComments)

// ghThread is a review thread as GitHub's GraphQL gives it.
type ghThread struct {
	ID           string  `json:"id"`
	IsResolved   bool    `json:"isResolved"`
	IsOutdated   bool    `json:"isOutdated"`
	Path         string  `json:"path"`
	Line         int     `json:"line"`
	OriginalLine int     `json:"originalLine"`
	ResolvedBy   *ghUser `json:"resolvedBy"`
	Comments     struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			DatabaseID int64   `json:"databaseId"`
			CreatedAt  string  `json:"createdAt"`
			Body       string  `json:"body"`
			Author     *ghUser `json:"author"`
			ReplyTo    *struct {
				DatabaseID int64 `json:"databaseId"`
			} `json:"replyTo"`
		} `json:"nodes"`
	} `json:"comments"`
}

// threadItem is a review thread as a read's item: its line (its id, where it is, whether it is
// resolved and by whom, whether outdated) and its comments in order, each by the REST id that
// `comment` reads it whole by and github.reply-comment answers by. Named rather than held, it is
// its line with each comment's stub: a thread is never cut in place, and no comment of it goes
// unnamed.
func threadItem(th ghThread) item {
	var head strings.Builder
	fmt.Fprintf(&head, "thread %s", th.ID)
	if th.Path != "" {
		head.WriteString(" on " + th.Path)
		switch {
		case th.Line > 0:
			fmt.Fprintf(&head, ":%d", th.Line)
		case th.OriginalLine > 0:
			fmt.Fprintf(&head, ", line %d when it was made", th.OriginalLine)
		}
	}
	if th.IsOutdated {
		head.WriteString(", outdated")
	}
	if th.IsResolved {
		head.WriteString(", resolved")
		if th.ResolvedBy != nil && th.ResolvedBy.Login != "" {
			head.WriteString(" by " + th.ResolvedBy.Login)
		}
	} else {
		head.WriteString(", unresolved")
	}
	fmt.Fprintf(&head, ", %d comment(s)", th.Comments.TotalCount)
	whole, short := head.String(), head.String()
	var last int64
	for _, c := range th.Comments.Nodes {
		line := fmt.Sprintf("%s %s (comment %d", c.CreatedAt, login(c.Author), c.DatabaseID)
		if c.ReplyTo != nil && c.ReplyTo.DatabaseID != 0 {
			line += fmt.Sprintf(", in reply to %d", c.ReplyTo.DatabaseID)
		}
		line += ")"
		if strings.TrimSpace(c.Body) == "" {
			whole += "\n  " + line
		} else {
			whole += "\n  " + line + ": " + written(c.Body)
		}
		short += fmt.Sprintf("\n  %s: left out, %d bytes; read it whole with comment: %d", line, len(c.Body), c.DatabaseID)
		last = c.DatabaseID
	}
	if more := th.Comments.TotalCount - len(th.Comments.Nodes); more > 0 {
		// The rest are later in the flat list, among other threads' comments: said so, and not as if
		// the call read this thread's alone.
		rest := fmt.Sprintf("\n  and %d more comment(s) in this thread, not read here: they are among the comments on the diff after comment %d, "+
			"with other threads' comments, each naming the comment it replies to; read them with part: diff-comments, after: %d", more, last, last)
		whole, short = whole+rest, short+rest
	}
	return item{id: th.ID, text: "\n" + whole, short: "\n" + short}
}

// threadPage is a page of a pull request's review threads.
type threadPage struct {
	items      []item
	next       string
	more       bool
	totalCount int
}

// threads walks a pull request's review threads, a GraphQL page at a time, remembering in the
// task's hints the page each thread was on and the cursor each page is read from, so the next
// read goes straight to its page. A hint is a place to look first: a thread is looked for on the
// page its hint names, and where it is not there, from the first page on. Threads are found by
// their place, never by comparing their ids.
type threads struct {
	ctx                     context.Context
	hc                      *http.Client
	token, api, owner, repo string
	n                       int
	hints                   *readHints
	key                     string
	pages                   map[int]threadPage
	// cursors are the cursors pages are read from, as read this time: a page's is its previous
	// page's end.
	cursors map[int]string
}

func (w *threads) hint(kind, of string) (string, bool) {
	return w.hints.get(w.key + "\x00" + kind + "\x00" + of)
}

// page is page p of the threads, from 0, read from cursor.
func (w *threads) page(p int, cursor string) (threadPage, error) {
	if pg, ok := w.pages[p]; ok && w.cursors[p] == cursor {
		return pg, nil
	}
	var data struct {
		Repository *struct {
			PullRequest *struct {
				Threads struct {
					TotalCount int `json:"totalCount"`
					PageInfo   struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []ghThread `json:"nodes"`
				} `json:"reviewThreads"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": w.owner, "name": w.repo, "number": w.n, "after": nil}
	if cursor != "" {
		vars["after"] = cursor
	}
	if err := githubGraphQL(w.ctx, w.hc, w.token, w.api, threadsQuery, vars, &data); err != nil {
		return threadPage{}, err
	}
	if data.Repository == nil || data.Repository.PullRequest == nil {
		return threadPage{}, fmt.Errorf("GitHub's GraphQL has no pull request #%d at %s/%s", w.n, w.owner, w.repo)
	}
	t := data.Repository.PullRequest.Threads
	pg := threadPage{next: t.PageInfo.EndCursor, more: t.PageInfo.HasNextPage, totalCount: t.TotalCount}
	for _, th := range t.Nodes {
		pg.items = append(pg.items, threadItem(th))
		w.hints.put(w.key+"\x00thread\x00"+th.ID, strconv.Itoa(p))
	}
	w.pages[p], w.cursors[p] = pg, cursor
	if pg.more {
		w.cursors[p+1] = pg.next
		w.hints.put(w.key+"\x00page\x00"+strconv.Itoa(p+1), pg.next)
	}
	return pg, nil
}

// at is page p, read from the cursor this walk read for it, or the one the hints name, or by
// reading on from the first page where neither does.
func (w *threads) at(p int) (threadPage, error) {
	if c, ok := w.cursors[p]; ok || p == 0 {
		return w.page(p, c)
	}
	if c, ok := w.hint("page", strconv.Itoa(p)); ok {
		// A cursor GitHub no longer takes is the hint's failure, not the read's: the walk from
		// the first page answers for itself, a failure of GitHub's included.
		// A page read from a hint is taken where it ends where the next page this walk read
		// begins: else threads made or gone since moved the pages, and the walk reads them anew.
		want, known := w.cursors[p+1]
		if pg, err := w.page(p, c); err == nil && (!known || pg.next == want) {
			return pg, nil
		}
		delete(w.pages, p)
		delete(w.cursors, p)
		if known {
			w.cursors[p+1] = want
		}
	}
	for q := 0; q < p; q++ {
		pg, err := w.at(q)
		if err != nil {
			return threadPage{}, err
		}
		if !pg.more {
			return threadPage{}, nil
		}
	}
	return w.page(p, w.cursors[p])
}

// find is the page thread id is on and its place there, looked for first on the page the task's
// hints name and then from the first page on; found is false where no page has it.
func (w *threads) find(id string) (p, i int, found bool, err error) {
	on := func(pg threadPage) int {
		for k, it := range pg.items {
			if it.id == id {
				return k
			}
		}
		return -1
	}
	if h, ok := w.hint("thread", id); ok {
		if p, _ = strconv.Atoi(h); p >= 0 {
			if pg, err := w.at(p); err != nil {
				return 0, 0, false, err
			} else if i = on(pg); i >= 0 {
				return p, i, true, nil
			}
		}
	}
	for p = 0; ; p++ {
		pg, err := w.at(p)
		if err != nil {
			return 0, 0, false, err
		}
		if i = on(pg); i >= 0 {
			return p, i, true, nil
		}
		if !pg.more {
			return 0, 0, false, nil
		}
	}
}

// threadsPart is `part: threads`: the pull request's comments on its diff grouped by review
// thread, with each thread's state, a page at a time, from past a.after or just before a.before.
func threadsPart(ctx context.Context, hc *http.Client, token, api, owner, repo string, p ghPR, title string, a readArgs) (string, string, error) {
	w := &threads{ctx: ctx, hc: hc, token: token, api: api, owner: owner, repo: repo, n: p.Number, hints: a.hints,
		key: fmt.Sprintf("threads\x00%s\x00%s/%s#%d", api, owner, repo, p.Number), pages: map[int]threadPage{}, cursors: map[int]string{}}
	failed := func(err error) (string, string, error) {
		return "", "", fmt.Errorf("reading the review threads of pull request #%d of %s/%s: %w", p.Number, owner, repo, err)
	}
	thr := part{noun: "review thread(s)", by: "thread", name: "threads"}
	room := a.budget - len(title) - 1
	enough := enoughFor(a.budget, a.limit)
	var pi, i int
	if id := cmp.Or(a.after, a.before); id != "" {
		var found bool
		var err error
		if pi, i, found, err = w.find(id); err != nil {
			return failed(err)
		} else if !found {
			return "", fmt.Sprintf("no thread %s among the review threads of pull request #%d; read them from the first with part: threads", id, p.Number), nil
		}
	}
	first, err := w.at(pi)
	if err != nil {
		return failed(err)
	}
	thr.total = first.totalCount
	if a.before != "" {
		items := append([]item{}, first.items[:i]...)
		q := pi
		for ; q > 0 && !enough(items); q-- {
			pg, err := w.at(q - 1)
			if err != nil {
				return failed(err)
			}
			items = append(append([]item{}, pg.items...), items...)
		}
		thr.items, thr.beyond = items, q*threadsPer
		return title + "\n" + thr.back(a.before, room, a.limit), "", nil
	}
	items, upTo := first.items, pi*threadsPer
	if a.after != "" {
		items, upTo = first.items[i+1:], upTo+i+1
	}
	items = append([]item{}, items...)
	last := first
	for q := pi + 1; last.more && !enough(items); q++ {
		if last, err = w.at(q); err != nil {
			return failed(err)
		}
		items = append(items, last.items...)
	}
	thr.items = items
	if last.more {
		thr.beyond = max(1, thr.total-upTo-len(items))
	}
	return title + "\n" + thr.page(a.after, room, a.limit), "", nil
}
