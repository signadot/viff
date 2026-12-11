package delivery

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
)

// THE PARTS OF A PULL REQUEST THAT CHANGE 2 BRINGS, each under the rule of read.go: `files`,
// `commits` and `checks` from GitHub's REST listings, `threads` from its GraphQL, and `diff`
// from the runner's mirror (prcheckout.go). Each pages by `after` and `before`, finding its
// place in the listing by place and never by comparing ids or assuming GitHub's order.

// filesPer is how many files a page of `/pulls/{n}/files` asks for: GitHub's most.
const filesPer = 100

// filesMost is the most files GitHub lists for a pull request; the diff holds every one.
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
// a.after or just before a.before, under the checkout's notice and, for a task with a shell, the
// `git diff` that gives their diff. GitHub lists at most filesMost; the rest are counted, and
// part: diff, which holds every file, is named.
func filesPart(ctx context.Context, hc *http.Client, token, one string, p ghPR, title string, v checkoutView, c *prCheckout, a readArgs) (string, string, error) {
	head := title
	if v.notice != "" {
		head += "\n" + v.notice
	}
	if cmd := v.command(c, ""); cmd != "" {
		head += "\nto diff them in the checkout: " + cmd
	}
	files := part{noun: "file(s)", by: "file", name: "files"}
	l := newListing(ctx, hc, token, one+"/files", fileItem, a.hints, false)
	l.per = filesPer
	total, err := l.count()
	if err != nil {
		return "", "", fmt.Errorf("reading the files of pull request #%d: %w", p.Number, err)
	}
	files.total = total
	if p.ChangedFiles > total && total >= filesMost {
		files.end = fmt.Sprintf("; GitHub lists %d of the %d files changed, and %d more are not listed: part: diff holds every file", total, p.ChangedFiles, p.ChangedFiles-total)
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
func changes(p ghPR, v checkoutView) string {
	diff := "the diff: part: diff"
	if !v.diffable {
		diff = "the diff: none here"
	}
	return fmt.Sprintf("%d file(s) changed, +%d -%d: part: files; %s; %d commit(s): part: commits",
		p.ChangedFiles, p.Additions, p.Deletions, diff, p.Commits)
}

// checkoutLines is the overview's lines of the checkout: its notice, and for a task with a shell
// the `git diff` of the pull request.
func checkoutLines(v checkoutView, c *prCheckout) string {
	var b strings.Builder
	if v.notice != "" {
		b.WriteString("\n" + v.notice)
	}
	if cmd := v.command(c, ""); cmd != "" {
		b.WriteString("\nto diff it in the checkout: " + cmd)
	}
	return b.String()
}

// closingQuery asks for the issues a merge of a pull request would close, a page at a time, and
// how many review threads it has.
const closingQuery = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      closingIssuesReferences(first: 100, after: $after) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes { number repository { nameWithOwner } }
      }
      reviewThreads(first: 1) { totalCount }
    }
  }
}`

// closingIssues is the issues a merge of pull request n of owner/repo would close, each by its id
// (`#12` in this repository, `owner/other#3` in another), every page of them, and how many review
// threads it has: GitHub's GraphQL `closingIssuesReferences`.
func closingIssues(ctx context.Context, hc *http.Client, token, api, owner, repo string, n int) (ids []string, threads int, err error) {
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
					Threads struct {
						TotalCount int `json:"totalCount"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		vars := map[string]any{"owner": owner, "name": repo, "number": n, "after": after}
		if err := githubGraphQL(ctx, hc, token, api, closingQuery, vars, &data); err != nil {
			return nil, 0, err
		}
		if data.Repository == nil || data.Repository.PullRequest == nil {
			return nil, 0, fmt.Errorf("GitHub's GraphQL has no pull request #%d at %s/%s", n, owner, repo)
		}
		pr := data.Repository.PullRequest
		threads = pr.Threads.TotalCount
		for _, i := range pr.Closing.Nodes {
			id := fmt.Sprintf("#%d", i.Number)
			if !strings.EqualFold(i.Repository.NameWithOwner, owner+"/"+repo) {
				id = i.Repository.NameWithOwner + id
			}
			ids = append(ids, id)
		}
		if !pr.Closing.PageInfo.HasNextPage {
			return ids, threads, nil
		}
		after = pr.Closing.PageInfo.EndCursor
	}
	return nil, 0, fmt.Errorf("GitHub's GraphQL listed the issues pull request #%d closes past 100 pages", n)
}

// closesLine is the overview's line of the issues a merge of pull request p would close: each by
// its id, or none, and where its base is not the default branch, that GitHub closes them only on
// a merge into that; where GitHub would not say, that it was not read, and why.
func closesLine(p ghPR, owner, repo string, ids []string, err error) string {
	if err != nil {
		return fmt.Sprintf("issues a merge would close: not read (%v)", err)
	}
	out := "a merge closes no issue"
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
		if cmd := v.command(a.checkout, ""); cmd != "" {
			rest = fmt.Sprintf("in the checkout, git log %s..%s lists every one", v.base, v.head)
		}
		commits.end = fmt.Sprintf("; GitHub lists %d of the %d commits, and %d more are not listed: %s", total, p.Commits, p.Commits-total, rest)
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
