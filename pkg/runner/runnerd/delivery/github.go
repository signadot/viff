package delivery

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go.viff.dev/viff/pkg/task"
)

// GitHub's pull requests: how a runner whose forge is GitHub carries out the github.create-pr and
// github.update-pr steps, the one forge write it makes that is not a ref, and the github.list-prs
// and github.read-pr steps, which read the forge's pull requests for a task that holds no
// credential, and the github.close-pr step, which closes one unmerged. Another forge's proposals
// (GitLab's merge requests) would be a second implementation beside this one.
//
// A proposal exists for a repository whose default branch nothing may push to: a protected branch takes
// a merge only through a pull request somebody approves, so "merge this into main" has no act to
// release there, and what a task can deliver is the proposal itself. A pull request is FROM a
// branch the task pushed: the push is what the gate approved, and the pull request is what the
// branch means at the forge. ONE open pull request per head: a push to the head updates it, and
// the next push after it merges or closes opens a fresh one, since a merged or closed pull
// request is not open.
//
// The runner performs it, with its own token, as it performs a push: the task asks over the
// channel and is told what happened.

// GitHubPR is one pull request as GitHub's API asks for it.
type GitHubPR struct {
	API   string `tony:"field=api"`
	Owner string `tony:"field=owner"`
	Repo  string `tony:"field=repo"`
	Head  string `tony:"field=head"`
	Base  string `tony:"field=base"`
	Title string `tony:"field=title,omitzero"`
	Body  string `tony:"field=body,omitzero"`
	// Draft opens it as a draft. An update leaves a pull request's draft state as it is.
	Draft bool `tony:"field=draft,omitzero"`
}

// GitHubAPI is github.com's API, where a runner whose forge is github.com opens pull requests
// and files issues. The API host is not the push host, which is why a network that allows hosts
// has to name it separately. A GitHub Enterprise Server forge has its own (`repos.api` in the
// runner's configuration).
const GitHubAPI = "https://api.github.com"

// RepoPath is the owner and name a repository url names at its forge: the two path segments a
// pull request or an issue is addressed by. Refused for a path on this filesystem, which has no
// forge, and so no pull requests and no issues.
func RepoPath(repo string) (owner, name string, err error) {
	u, err := url.Parse(repo)
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("%q is not a forge url, and a pull request or an issue needs one", repo)
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(u.Path, ".git"), "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("%q does not name an owner and a repository", repo)
	}
	return parts[0], parts[1], nil
}

// OpenGitHubPR makes sure an open pull request from the head to the base exists, and opens one if
// none does. Idempotent by asking first: a push that updated an open pull request has nothing to
// open, and the forge refuses a second one for the same head anyway, so asking is what turns
// that refusal into an answer.
func OpenGitHubPR(ctx context.Context, hc *http.Client, token string, s GitHubPR) (string, error) {
	repo := s.API + "/repos/" + url.PathEscape(s.Owner) + "/" + url.PathEscape(s.Repo) + "/pulls"
	q := url.Values{"state": {"open"}, "head": {s.Owner + ":" + s.Head}, "base": {s.Base}}
	var open []struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
	}
	if err := githubAPI(ctx, hc, token, http.MethodGet, repo+"?"+q.Encode(), nil, &open); err != nil {
		return "", fmt.Errorf("listing pull requests from %s: %w", s.Head, err)
	}
	if len(open) > 0 {
		return fmt.Sprintf("pull request #%d from %s is open and now carries this push: %s",
			open[0].Number, s.Head, open[0].URL), nil
	}
	title := s.Title
	if title == "" {
		title = s.Head
	}
	body := map[string]any{"title": title, "head": s.Head, "base": s.Base, "body": s.Body, "draft": s.Draft}
	var made struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
	}
	if err := githubAPI(ctx, hc, token, http.MethodPost, repo, body, &made); err != nil {
		return "", fmt.Errorf("opening a pull request from %s into %s: %w", s.Head, s.Base, err)
	}
	kind := "pull request"
	if s.Draft {
		kind = "draft pull request"
	}
	return fmt.Sprintf("opened %s #%d from %s into %s: %s", kind, made.Number, s.Head, s.Base, made.URL), nil
}

// githubAPI is one call to GitHub's REST API, with the runner's token.
func githubAPI(ctx context.Context, hc *http.Client, token, method, target string, in, out any) error {
	return githubCall(ctx, hc, token, method, target, in, out, 1<<20)
}

// githubStatus is the forge's answer when it was not a success, so a caller can tell a pull
// request that is not there (404) from one it could not read.
type githubStatus struct {
	Code int
	err  error
}

func (e *githubStatus) Error() string { return e.err.Error() }

// githubCall is githubAPI with a bound on the answer it reads. An answer past the bound is said
// to be, rather than cut and handed to the decoder as a document that ends early.
func githubCall(ctx context.Context, hc *http.Client, token, method, target string, in, out any, limit int64) error {
	var payload io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		return &githubStatus{Code: res.StatusCode, err: fmt.Errorf("%s %s: %s: %s", method, target, res.Status, firstLine(string(raw)))}
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("%s %s: the answer is over %d bytes", method, target, limit)
	}
	return json.Unmarshal(raw, out)
}

// githubGraphQL is one query of GitHub's GraphQL API, with the runner's token, decoding its data
// into out. GraphQL answers 200 for a query it could not answer and says why in `errors`: that is
// a failure, never an empty answer.
func githubGraphQL(ctx context.Context, hc *http.Client, token, api, query string, vars map[string]any, out any) error {
	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := githubCall(ctx, hc, token, http.MethodPost, graphqlURL(api), map[string]any{"query": query, "variables": vars}, &answer, readLimit); err != nil {
		return err
	}
	if len(answer.Errors) > 0 {
		var why []string
		for _, e := range answer.Errors {
			why = append(why, e.Message)
		}
		return fmt.Errorf("GitHub's GraphQL: %s", strings.Join(why, "; "))
	}
	if len(answer.Data) == 0 || string(answer.Data) == "null" {
		return errors.New("GitHub's GraphQL answered no data")
	}
	return json.Unmarshal(answer.Data, out)
}

// graphqlURL is the GraphQL endpoint beside a REST base, as pkg/io/github derives it: `/graphql`
// on github.com, and `/api/graphql` beside GitHub Enterprise Server's `/api/v3`.
func graphqlURL(api string) string {
	if strings.HasSuffix(api, "/api/v3") {
		return strings.TrimSuffix(api, "/v3") + "/graphql"
	}
	return api + "/graphql"
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if len(s) > 72 {
		s = s[:72]
	}
	return s
}

// UpdateGitHubPR changes the open pull request from the head: its title, body and base, each only
// where the spec says one. Refused, as an error the task reads, when none is open from that
// head: an update of nothing is a proposal that was never made.
func UpdateGitHubPR(ctx context.Context, hc *http.Client, token string, s GitHubPR) (string, error) {
	repo := s.API + "/repos/" + url.PathEscape(s.Owner) + "/" + url.PathEscape(s.Repo) + "/pulls"
	q := url.Values{"state": {"open"}, "head": {s.Owner + ":" + s.Head}}
	var open []struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
	}
	if err := githubAPI(ctx, hc, token, http.MethodGet, repo+"?"+q.Encode(), nil, &open); err != nil {
		return "", fmt.Errorf("listing pull requests from %s: %w", s.Head, err)
	}
	if len(open) == 0 {
		return "", fmt.Errorf("no pull request is open from %s to update; create-pr opens one", s.Head)
	}
	body := map[string]string{}
	if s.Title != "" {
		body["title"] = s.Title
	}
	if s.Body != "" {
		body["body"] = s.Body
	}
	if s.Base != "" {
		body["base"] = s.Base
	}
	var made struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
	}
	if err := githubAPI(ctx, hc, token, http.MethodPatch, fmt.Sprintf("%s/%d", repo, open[0].Number), body, &made); err != nil {
		return "", fmt.Errorf("updating pull request #%d from %s: %w", open[0].Number, s.Head, err)
	}
	return fmt.Sprintf("updated pull request #%d from %s: %s", made.Number, s.Head, made.URL), nil
}

// The pull request reads: github.list-prs and github.read-pr. Each is a step the task's autonomy
// decides and the runner's ceiling bounds, as the writes are, and each is a GET with the runner's
// token, so the task reads the forge without holding a credential for it.
const (
	OpGitHubListPRs = "github.list-prs"
	OpGitHubReadPR  = "github.read-pr"
)

// How the reads page: a listing item carries both repositories whole, and an issue or a comment a
// body of up to 65536 characters, so readLimit holds a page of 50 whose every body is as long as
// GitHub lets one be, in four-byte characters. most is where a list stops and says so rather
// than walking a repository of thousands of open pull requests for one task; a read of one pull
// request or issue is not bounded by it, and reads a part as far as its result needs.
const (
	prsPerPage = 50
	prsMost    = 500
	readLimit  = 16 << 20
)

// ghUser and the rest are what the reads decode of GitHub's answers: what the task is told, no
// more.
type ghUser struct {
	Login string `json:"login"`
}

type ghRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
	// Label is the branch as `owner:branch`, and Repo the repository it is in: null where that
	// repository is gone (a fork deleted since).
	Label string  `json:"label"`
	Repo  *ghRepo `json:"repo"`
}

// ghRepo is a repository a branch of a pull request is in.
type ghRepo struct {
	FullName string `json:"full_name"`
	// DefaultBranch is the branch a merge must be into for GitHub to close the issues the pull
	// request names.
	DefaultBranch string `json:"default_branch"`
}

// branches is a pull request's base and head as its overview says them: each branch with the
// commit it is at, and a head from another repository (a fork) as `owner:branch`, so it does not
// read as a branch of this one, whose `mirror/*` refs do not hold it.
func branches(base, head *ghRef) string {
	at := func(r *ghRef, name string) string {
		if r.SHA != "" {
			return name + " at " + r.SHA
		}
		return name
	}
	h := head.Ref
	from := ""
	switch {
	case head.Repo == nil && base.Repo != nil:
		from = ", from a repository that is gone"
	case head.Repo != nil && base.Repo != nil && !strings.EqualFold(head.Repo.FullName, base.Repo.FullName):
		h = cmp.Or(head.Label, head.Repo.FullName+":"+head.Ref)
		from = ", from the fork " + head.Repo.FullName
	}
	return at(base, base.Ref) + " <- " + at(head, h) + from
}

type ghPR struct {
	Number    int     `json:"number"`
	Title     string  `json:"title"`
	State     string  `json:"state"`
	Draft     bool    `json:"draft"`
	Merged    bool    `json:"merged"`
	User      *ghUser `json:"user"`
	Base      *ghRef  `json:"base"`
	Head      *ghRef  `json:"head"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
	HTMLURL   string  `json:"html_url"`
	Body      string  `json:"body"`
	// Comments and ReviewComments are how many comments it has on its conversation and on its
	// diff: what a read pages them from the newest by.
	Comments       int `json:"comments"`
	ReviewComments int `json:"review_comments"`
	// Commits, ChangedFiles, Additions and Deletions are what it changes, as the overview counts
	// it: the parts that read each are named beside them.
	Commits            int      `json:"commits"`
	ChangedFiles       int      `json:"changed_files"`
	Additions          int      `json:"additions"`
	Deletions          int      `json:"deletions"`
	RequestedReviewers []ghUser `json:"requested_reviewers"`
	RequestedTeams     []struct {
		Slug string `json:"slug"`
	} `json:"requested_teams"`
}

type ghReview struct {
	ID             int64   `json:"id"`
	User           *ghUser `json:"user"`
	State          string  `json:"state"`
	SubmittedAt    string  `json:"submitted_at"`
	Body           string  `json:"body"`
	PullRequestURL string  `json:"pull_request_url"`
}

// reviewItem is a review as a read's item.
func reviewItem(r ghReview) item {
	return item{id: strconv.FormatInt(r.ID, 10), head: fmt.Sprintf("%s %s %s (review %d)", r.SubmittedAt, login(r.User), r.State, r.ID), body: r.Body}
}

// githubPages reads a listing a page at a time until a short page or most items, and says whether
// most cut it short.
func githubPages[T any](ctx context.Context, hc *http.Client, token, target string, perPage, most int) ([]T, bool, error) {
	var all []T
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	for page := 1; ; page++ {
		var batch []T
		if err := githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s%sper_page=%d&page=%d", target, sep, perPage, page), nil, &batch, readLimit); err != nil {
			return nil, false, err
		}
		all = append(all, batch...)
		if len(batch) < perPage {
			return all, false, nil
		}
		if len(all) >= most {
			return all[:most], true, nil
		}
	}
}

// readPage is how many items one request of a read's listing asks for: a page readLimit holds
// at its worst (prsPerPage). GitHub lists an issue's comments and a pull request's review
// comments oldest first, and its reviews in the order they were given, so a read pages them as
// they are listed.
const readPage = prsPerPage

// listingPage is one page of a listing of a read's, oldest first, per items a page.
func listingPage[T any](ctx context.Context, hc *http.Client, token, target string, page, per int) ([]T, error) {
	var batch []T
	err := githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s?per_page=%d&page=%d", target, per, page), nil, &batch, readLimit)
	return batch, err
}

// lastPage is the page of a listing of count items its last is on, as an overview starts there.
func lastPage(count int) int { return max(1, (count+readPage-1)/readPage) }

// readBack is part p, its noun and its total said, read back from just before a.before in the
// listing l, within room bytes: false where a.before is not among them (a listing searched by
// place).
func readBack[T any](l *listing[T], p part, a readArgs, room int) (string, bool, error) {
	items, older, found, gone, err := l.before(a.before, enoughFor(a.budget, a.limit))
	if err != nil || !found {
		return "", found, err
	}
	p.items, p.beyond, p.gone = items, older, gone
	p.total = max(p.total, older+len(items))
	return p.back(a.before, room, a.limit), true, nil
}

// enoughFor is whether a read holds enough of a part's items for a result of budget bytes and
// limit items: with a limit, the limit and the stubsNamed past them and one to say there are
// more, all a page of it can use; else more than the budget holds whole, and as many again as it
// names past them.
func enoughFor(budget, limit int) func([]item) bool {
	return func(items []item) bool {
		if limit > 0 && len(items) >= limit+stubsNamed+1 {
			return true
		}
		size := 0
		for _, it := range items {
			size += len(it.whole())
		}
		return size >= budget && len(items) > stubsNamed
	}
}

// ListGitHubPRs is the repository's open pull requests, one line each, newest change first as
// GitHub orders them.
func ListGitHubPRs(ctx context.Context, hc *http.Client, token, api, owner, repo string) (string, error) {
	pulls := api + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/pulls?state=open&sort=updated&direction=desc"
	prs, cut, err := githubPages[ghPR](ctx, hc, token, pulls, prsPerPage, prsMost)
	if err != nil {
		return "", fmt.Errorf("listing the open pull requests of %s/%s: %w", owner, repo, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s/%s: %d open pull request(s), most recently changed first", owner, repo, len(prs))
	if cut {
		fmt.Fprintf(&b, "; the first %d, and more may be open", prsMost)
	}
	for _, p := range prs {
		b.WriteString("\n")
		b.WriteString(prLine(p))
	}
	return b.String(), nil
}

// prLine is one pull request on one line: what a list says of each.
func prLine(p ghPR) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#%d %s — by %s", p.Number, p.Title, login(p.User))
	if p.Draft {
		b.WriteString(", draft")
	}
	if p.Base != nil && p.Head != nil {
		fmt.Fprintf(&b, ", %s <- %s", p.Base.Ref, p.Head.Ref)
	}
	fmt.Fprintf(&b, ", updated %s; %s", p.UpdatedAt, waitingOn(p))
	return b.String()
}

// waitingOn is whom a review is requested from: GitHub drops a reviewer once they review and adds
// them back on a re-request, so these are the people and teams the pull request waits on.
func waitingOn(p ghPR) string {
	var people, teams []string
	for _, u := range p.RequestedReviewers {
		people = append(people, u.Login)
	}
	for _, t := range p.RequestedTeams {
		teams = append(teams, t.Slug)
	}
	if len(people) == 0 && len(teams) == 0 {
		return "no review requested"
	}
	out := "review requested from " + strings.Join(people, ", ")
	if len(teams) > 0 {
		if len(people) > 0 {
			out += ", "
		}
		out += "teams " + strings.Join(teams, ", ")
	}
	return out
}

func login(u *ghUser) string {
	if u == nil || u.Login == "" {
		return "(nobody)"
	}
	return u.Login
}

// ReadGitHubPR is one pull request as a task asked for it (readArgs). The overview: its fields,
// whom it waits on, its reviews oldest first, what CI says of its head, its description, and its
// comments in the order they were made, those on its conversation and those on lines of its
// diff, as much of each as its share of the budget holds, the newest first, and each review and
// comment it does not hold named by its id with the call that reads it whole. Each comment
// carries its id, which is what github.reply-comment answers by. `part` reads its description
// alone, or its conversation, its reviews or the comments on its diff a page at a time; `comment`
// one comment of either kind whole, and `review` one review. What other people wrote is indented under the line that says whose it is,
// so nothing in a description or a comment passes for a line of the read's own.
func ReadGitHubPR(ctx context.Context, hc *http.Client, token, api, owner, repo string, n int, a readArgs) (out, refused string, err error) {
	if a.budget <= 0 {
		a.budget = DefaultResultBudget
	}
	at := fmt.Sprintf("%s/repos/%s/%s", api, url.PathEscape(owner), url.PathEscape(repo))
	one := fmt.Sprintf("%s/pulls/%d", at, n)
	var p ghPR
	err = githubCall(ctx, hc, token, http.MethodGet, one, nil, &p, readLimit)
	var st *githubStatus
	switch {
	case errors.As(err, &st) && st.Code == http.StatusNotFound:
		return "", fmt.Sprintf("there is no pull request #%d at %s/%s", n, owner, repo), nil
	case err != nil:
		return "", "", fmt.Errorf("reading pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	state := p.State
	if p.Merged {
		state = "merged"
	}
	if p.Draft {
		state += ", draft"
	}
	title := fmt.Sprintf("#%d %s (%s) %s", p.Number, p.Title, state, p.HTMLURL)
	room := a.budget - len(title) - 1
	conversation := part{noun: "comment(s) on the conversation", by: "comment", name: "comments"}
	reviews := part{noun: "review(s)", by: "review", name: "reviews"}
	diff := part{noun: "comment(s) on the diff", by: "comment", name: "diff-comments"}
	switch {
	case slices.Contains(prPartsToCome, a.part):
		return "", fmt.Sprintf("this read does not give %q yet", a.part), nil
	case a.commit != "":
		return readPRCommit(ctx, hc, token, one, p, title, a)
	case a.part == "commits":
		return commitsPart(ctx, hc, token, at, one, p, title, a)
	case a.comment != "":
		id, _ := strconv.ParseInt(a.comment, 10, 64)
		return readPRComment(ctx, hc, token, at, owner, repo, n, title, id, a)
	case a.review != "":
		id, _ := strconv.ParseInt(a.review, 10, 64)
		return readPRReview(ctx, hc, token, one, owner, repo, n, title, id, a)
	case a.part == "description":
		out, refused := descriptionRead(title, p.Body, a)
		return out, refused, nil
	case a.part == "files" || a.part == "diff":
		v, err := a.checkout.view(ctx, hc, token, at, p)
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading pull request #%d of %s/%s: %w", n, owner, repo, err)
		case a.part == "files":
			return filesPart(ctx, hc, token, one, p, title, v, a.checkout, a)
		}
		return a.checkout.diffPart(ctx, v, title, a)
	case a.part == "comments" && a.before != "":
		conversation.total = p.Comments
		out, found, err := readBack(newListing(ctx, hc, token, fmt.Sprintf("%s/issues/%d/comments", at, n), issueComment, a.hints, true), conversation, a, room)
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the comments of pull request #%d of %s/%s: %w", n, owner, repo, err)
		case !found:
			return "", fmt.Sprintf("no comment %s among the comments of pull request #%d; read them from the first with part: comments", a.before, n), nil
		}
		return title + "\n" + out, "", nil
	case a.part == "comments":
		items, upTo, found, gone, more, err := newListing(ctx, hc, token, fmt.Sprintf("%s/issues/%d/comments", at, n), issueComment, a.hints, true).past(a.after, enoughFor(a.budget, a.limit))
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the comments of pull request #%d of %s/%s: %w", n, owner, repo, err)
		case !found:
			return "", fmt.Sprintf("no comment %s among the comments of pull request #%d, nor any made after it; read them from the first with part: comments", a.after, n), nil
		}
		conversation.items, conversation.total, conversation.gone = items, upTo+len(items), gone
		if more {
			conversation.total = max(conversation.total+1, p.Comments)
			conversation.beyond = conversation.total - upTo - len(items)
		}
		return title + "\n" + conversation.page(a.after, room, a.limit), "", nil
	case a.part == "reviews" && a.before != "":
		l := newListing(ctx, hc, token, one+"/reviews", reviewItem, a.hints, false)
		total, err := l.count()
		reviews.total = total
		out, found := "", false
		if err == nil {
			out, found, err = readBack(l, reviews, a, room)
		}
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the reviews of pull request #%d of %s/%s: %w", n, owner, repo, err)
		case !found:
			return "", fmt.Sprintf("no review %s among the reviews of pull request #%d; read them from the first with part: reviews", a.before, n), nil
		}
		return title + "\n" + out, "", nil
	case a.part == "reviews":
		// GitHub does not count a pull request's reviews: where the page is not their last, they
		// are counted from the listing's last page, which is found as a page is.
		l := newListing(ctx, hc, token, one+"/reviews", reviewItem, a.hints, false)
		items, upTo, found, gone, more, err := l.past(a.after, enoughFor(a.budget, a.limit))
		total := upTo + len(items)
		if err == nil && found && more {
			total, err = l.count()
		}
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the reviews of pull request #%d of %s/%s: %w", n, owner, repo, err)
		case !found:
			return "", fmt.Sprintf("no review %s among the reviews of pull request #%d; read them from the first with part: reviews", a.after, n), nil
		}
		reviews.items, reviews.total, reviews.gone = items, total, gone
		reviews.beyond = total - upTo - len(items)
		return title + "\n" + reviews.page(a.after, room, a.limit), "", nil
	case a.part == "diff-comments" && a.before != "":
		diff.total = p.ReviewComments
		out, found, err := readBack(newListing(ctx, hc, token, one+"/comments", diffComment, a.hints, true), diff, a, room)
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the review comments of pull request #%d of %s/%s: %w", n, owner, repo, err)
		case !found:
			return "", fmt.Sprintf("no comment %s among the comments on the diff of pull request #%d; read them from the first with part: diff-comments", a.before, n), nil
		}
		return title + "\n" + out, "", nil
	case a.part == "diff-comments":
		items, upTo, found, gone, more, err := newListing(ctx, hc, token, one+"/comments", diffComment, a.hints, true).past(a.after, enoughFor(a.budget, a.limit))
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the review comments of pull request #%d of %s/%s: %w", n, owner, repo, err)
		case !found:
			return "", fmt.Sprintf("no comment %s among the comments on the diff of pull request #%d, nor any made after it; read them from the first with part: diff-comments", a.after, n), nil
		}
		diff.items, diff.total, diff.gone = items, upTo+len(items), gone
		if more {
			diff.total = max(diff.total+1, p.ReviewComments)
			diff.beyond = diff.total - upTo - len(items)
		}
		return title + "\n" + diff.page(a.after, room, a.limit), "", nil
	}
	// The reviews, which GitHub does not count, from their last page back, as the comments are.
	rl := newListing(ctx, hc, token, one+"/reviews", reviewItem, a.hints, false)
	last, err := rl.end()
	var rs []item
	var older int
	if err == nil {
		rs, older, err = rl.newest(last, enoughFor(a.budget, a.limit))
	}
	if err != nil {
		return "", "", fmt.Errorf("reading the reviews of pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	reviews.items, reviews.total, reviews.beyond = rs, older+len(rs), older
	conv, older, err := newListing(ctx, hc, token, fmt.Sprintf("%s/issues/%d/comments", at, n), issueComment, a.hints, true).newest(lastPage(p.Comments), enoughFor(a.budget, a.limit))
	if err != nil {
		return "", "", fmt.Errorf("reading the comments of pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	conversation.items, conversation.total, conversation.beyond = conv, older+len(conv), older
	inline, older, err := newListing(ctx, hc, token, one+"/comments", diffComment, a.hints, true).newest(lastPage(p.ReviewComments), enoughFor(a.budget, a.limit))
	if err != nil {
		return "", "", fmt.Errorf("reading the review comments of pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	diff.items, diff.total, diff.beyond = inline, older+len(inline), older
	fields := fmt.Sprintf("%s\nby %s", title, login(p.User))
	if p.Base != nil && p.Head != nil {
		fields += ", " + branches(p.Base, p.Head)
	}
	fields += fmt.Sprintf("; created %s, updated %s\n%s", p.CreatedAt, p.UpdatedAt, waitingOn(p))
	v, err := a.checkout.view(ctx, hc, token, at, p)
	if err != nil {
		return "", "", fmt.Errorf("reading pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	closes, threads, cerr := closingIssues(ctx, hc, token, api, owner, repo, n)
	fields += "\n" + closesLine(p, owner, repo, closes, cerr) + "\n" + changes(p, v) + checkoutLines(v, a.checkout)
	diff.aside = "; part: threads reads them grouped by thread, with whether each is resolved"
	if cerr == nil {
		diff.aside = fmt.Sprintf("; part: threads reads them grouped in their %d thread(s), with whether each is resolved", threads)
	}
	checks := ""
	if p.Head != nil && p.Head.SHA != "" {
		checks = prChecks(ctx, hc, token, api, owner, repo, p.Head.SHA)
	}
	// Each review and comment the overview does not hold is named, or counted with the part that
	// pages it (`reviews`, `comments`, `diff-comments`), so every one is reached by a call it names.
	return overview([]section{
		{fixed: fields},
		reviews.section(a.limit),
		{fixed: checks},
		descriptionSection(p.Body),
		conversation.section(a.limit),
		diff.section(a.limit),
	}, a.budget), "", nil
}

// prPartsToCome are the parts the commits that follow this one bring.
var prPartsToCome = []string{"threads", "checks"}

// diffComment is a comment on a line of a pull request's diff as a read's item: it names its file
// and line, and the comment it replies to; an outdated one, whose code has changed under it, has
// no line, and names the line it was made on.
func diffComment(c ghComment) item {
	return item{id: strconv.FormatInt(c.ID, 10), head: fmt.Sprintf("%s %s (comment %d%s)", c.CreatedAt, login(c.User), c.ID, c.where()), body: c.Body}
}

// where is where a comment on a diff is, and the comment it replies to, as the line that says
// whose it is says it: "" for a comment on a conversation.
func (c ghComment) where() string {
	var e strings.Builder
	if c.Path != "" {
		e.WriteString(", on " + c.Path)
		switch {
		case c.Line > 0:
			fmt.Fprintf(&e, ":%d", c.Line)
		case c.OriginalLine > 0:
			fmt.Fprintf(&e, ", outdated: line %d when it was made", c.OriginalLine)
		}
	}
	if c.InReplyTo != 0 {
		fmt.Fprintf(&e, ", in reply to %d", c.InReplyTo)
	}
	return e.String()
}

// readPRComment is one comment of pull request n, of either kind, by its id, whole, or from
// a.offset on: looked up as github.reply-comment does, on the diff first and then on the
// conversation, and checked to be on pull request n, since the step was decided on n.
func readPRComment(ctx context.Context, hc *http.Client, token, at, owner, repo string, n int, title string, id int64, a readArgs) (out, refused string, err error) {
	var c struct {
		ghComment
		PullRequestURL string `json:"pull_request_url"`
		IssueURL       string `json:"issue_url"`
	}
	err = githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/pulls/comments/%d", at, id), nil, &c, readLimit)
	var st *githubStatus
	if errors.As(err, &st) && st.Code == http.StatusNotFound {
		err = githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/issues/comments/%d", at, id), nil, &c, readLimit)
		switch {
		case errors.As(err, &st) && st.Code == http.StatusNotFound:
			return "", fmt.Sprintf("there is no comment %d at %s/%s", id, owner, repo), nil
		case err != nil:
			return "", "", fmt.Errorf("reading comment %d of %s/%s: %w", id, owner, repo, err)
		}
		switch on := issueOfURL(c.IssueURL); {
		case on == 0:
			return "", fmt.Sprintf("comment %d is not on pull request #%d", id, n), nil
		case on != n:
			return "", fmt.Sprintf("comment %d is on #%d, not on pull request #%d", id, on, n), nil
		}
	} else if err != nil {
		return "", "", fmt.Errorf("reading review comment %d of %s/%s: %w", id, owner, repo, err)
	} else if on := prOfURL(c.PullRequestURL); on != n {
		return "", fmt.Sprintf("comment %d is on pull request #%d, not #%d", id, on, n), nil
	}
	lead := fmt.Sprintf("comment %d by %s, %s%s, as its author wrote it", c.ID, login(c.User), c.CreatedAt, c.where())
	text, refused := bodyAt(lead, fmt.Sprintf("comment %d", id), c.Body, a.offset, a.budget-len(title)-1)
	if refused != "" {
		return "", refused, nil
	}
	return title + "\n" + text, "", nil
}

// readPRReview is one review of pull request n, by its id, whole, or from a.offset on: who gave
// it, when, and what they decided and said.
func readPRReview(ctx context.Context, hc *http.Client, token, one, owner, repo string, n int, title string, id int64, a readArgs) (out, refused string, err error) {
	var r ghReview
	err = githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/reviews/%d", one, id), nil, &r, readLimit)
	var st *githubStatus
	switch {
	case errors.As(err, &st) && st.Code == http.StatusNotFound:
		return "", fmt.Sprintf("no review %d on pull request #%d", id, n), nil
	case err != nil:
		return "", "", fmt.Errorf("reading review %d of %s/%s: %w", id, owner, repo, err)
	}
	if on := prOfURL(r.PullRequestURL); r.PullRequestURL != "" && on != n {
		return "", fmt.Sprintf("review %d is on pull request #%d, not #%d", id, on, n), nil
	}
	lead := fmt.Sprintf("review %d by %s, %s, %s, as its author wrote it", r.ID, login(r.User), r.SubmittedAt, r.State)
	if strings.TrimSpace(r.Body) == "" {
		return title + "\n" + strings.TrimSuffix(lead, ", as its author wrote it") + ", with nothing written", "", nil
	}
	text, refused := bodyAt(lead, fmt.Sprintf("review %d", id), r.Body, a.offset, a.budget-len(title)-1)
	if refused != "" {
		return "", refused, nil
	}
	return title + "\n" + text, "", nil
}

// checksNamed is how many failing and unfinished checks a read names; the rest are counted.
const checksNamed = 50

// ghComment is a comment as the reads decode it: one on a conversation, an issue's or a pull
// request's, or one on a line of a pull request's diff, which also says where it is and, on a
// reply, the comment whose thread it is in.
type ghComment struct {
	ID        int64   `json:"id"`
	User      *ghUser `json:"user"`
	CreatedAt string  `json:"created_at"`
	Body      string  `json:"body"`
	Path      string  `json:"path"`
	Line      int     `json:"line"`
	// OriginalLine is the line the comment was made on, which GitHub keeps when the code under
	// it has changed since and the comment has no line any more (an outdated comment).
	OriginalLine int   `json:"original_line"`
	InReplyTo    int64 `json:"in_reply_to_id"`
}

// prChecks is what CI says of a pull request's head: its check runs and its commit statuses,
// those failing and those not yet done by name and link, those passing counted. A task that
// opened or pushed to a pull request reads here whether it is green, without a credential of its
// own. A source the forge will not give is said in its own line, and the counts say which source
// they are from, so a read of half the checks never reads as a green one; the rest of the read
// goes on.
func prChecks(ctx context.Context, hc *http.Client, token, api, owner, repo, sha string) string {
	at := fmt.Sprintf("%s/repos/%s/%s/commits/%s", api, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))
	var runs struct {
		Runs []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			URL        string `json:"html_url"`
		} `json:"check_runs"`
	}
	var combined struct {
		Statuses []struct {
			Context string `json:"context"`
			State   string `json:"state"`
			URL     string `json:"target_url"`
		} `json:"statuses"`
	}
	runsErr := githubCall(ctx, hc, token, http.MethodGet, at+"/check-runs?per_page=100", nil, &runs, readLimit)
	statusErr := githubCall(ctx, hc, token, http.MethodGet, at+"/status?per_page=100", nil, &combined, readLimit)
	if runsErr != nil && statusErr != nil {
		return fmt.Sprintf("\nchecks on %.9s: not read (check runs: %v; commit statuses: %v)", sha, runsErr, statusErr)
	}
	// What a failed call decoded, if anything, is not counted.
	if runsErr != nil {
		runs.Runs = nil
	}
	if statusErr != nil {
		combined.Statuses = nil
	}
	var failing, pending []string
	passing, skipped := 0, 0
	for _, r := range runs.Runs {
		switch {
		case r.Status != "completed":
			pending = append(pending, fmt.Sprintf("%s (%s) %s", r.Name, r.Status, r.URL))
		case r.Conclusion == "success" || r.Conclusion == "neutral":
			passing++
		case r.Conclusion == "skipped":
			skipped++
		default:
			failing = append(failing, fmt.Sprintf("%s (%s) %s", r.Name, r.Conclusion, r.URL))
		}
	}
	for _, st := range combined.Statuses {
		switch st.State {
		case "success":
			passing++
		case "pending":
			pending = append(pending, fmt.Sprintf("%s (pending) %s", st.Context, st.URL))
		default:
			failing = append(failing, fmt.Sprintf("%s (%s) %s", st.Context, st.State, st.URL))
		}
	}
	// Counts of one source alone say so, where the other was not read.
	of := ""
	switch {
	case runsErr != nil:
		of = ", from the commit statuses alone"
	case statusErr != nil:
		of = ", from the check runs alone"
	}
	var b strings.Builder
	if len(failing)+len(pending)+passing+skipped == 0 {
		fmt.Fprintf(&b, "\nchecks on %.9s: none reported%s", sha, of)
	} else {
		fmt.Fprintf(&b, "\nchecks on %.9s: %d failing, %d not done, %d passing, %d skipped%s", sha, len(failing), len(pending), passing, skipped, of)
	}
	if runsErr != nil {
		fmt.Fprintf(&b, "\n  not read: check runs (%v)", runsErr)
	}
	if statusErr != nil {
		fmt.Fprintf(&b, "\n  not read: commit statuses (%v)", statusErr)
	}
	// By name up to checksNamed, the failing first: the counts above are of all of them.
	named := 0
	for _, f := range failing {
		if named++; named <= checksNamed {
			b.WriteString("\n  failing: " + f)
		}
	}
	for _, p := range pending {
		if named++; named <= checksNamed {
			b.WriteString("\n  not done: " + p)
		}
	}
	if named > checksNamed {
		fmt.Fprintf(&b, "\n  and %d more, failing or not done, not named here", named-checksNamed)
	}
	return b.String()
}

// githubRead answers a `github.list-prs` or a `github.read-pr`: the step decided by the launch's
// autonomy and the runner's ceiling, then the read with this runner's token. A pull request that
// is not there is a refusal, an answer to re-plan on, where a forge that fails is an error.
func (s *Server) githubRead(ctx context.Context, tk Task, req Request) (asked, Reply) {
	t := tk.Workspace.Tree(req.Field("repo"))
	if t == nil {
		return before(Reply{Error: fmt.Sprintf("no repository %q in this workspace", req.Field("repo"))})
	}
	if _, has := s.Ceilings["github"]; !has {
		return before(Reply{Refused: "this runner reads nothing at GitHub for its tasks: it has no `github` system"})
	}
	fields := map[string]string{"repo": t.Repo.Repo.Canonical()}
	var read readArgs
	if req.Op == OpGitHubReadPR {
		fields["pr"] = numbered(req.Field("pr"))
		// A read's arguments that make no read are refused before anybody is asked about it.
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
		var out string
		if req.Op == OpGitHubListPRs {
			out, err = ListGitHubPRs(ctx, s.http(), tok, s.Services.GitHubAPI, owner, name)
		} else {
			n, nerr := strconv.Atoi(req.Field("pr"))
			if nerr != nil || n <= 0 {
				return Reply{Refused: fmt.Sprintf("%q is not a pull request number", req.Field("pr"))}
			}
			var refused string
			env := tk.environment()
			read.checkout = mirrorCheckout(t, s.Mirrors, t.Repo.Remote, env.Gives(task.StepCommandsRun), env.Gives(task.StepGitFetch))
			if out, refused, err = ReadGitHubPR(ctx, s.http(), tok, s.Services.GitHubAPI, owner, name, n, read); refused != "" {
				return Reply{Refused: refused}
			}
		}
		if err != nil {
			return Reply{Error: err.Error()}
		}
		fmt.Fprintf(s.Log, "delivery: %s: %s of %s/%s\n", tk.ID, req.Op, owner, name)
		return Reply{OK: true, Out: out}
	})
}

// The pull request comments: github.comment-pr, on a pull request's conversation, and
// github.reply-comment, in the thread of an inline review comment. GitHub keeps a pull request's
// conversation as an issue's, so an issue's comment route would take either; these ask what the
// number is first, so a comment meant for a pull request lands on one and says so, and an issue
// is left to github-issue. Each step carries the pull request's number, and a reply the comment's
// id as the task gave it, so a row or a ceiling pins a task to one pull request.
//
// github.close-pr closes a pull request by its number, as a comment names one, and is asked and
// answered the same way.
const (
	OpGitHubCommentPR    = "github.comment-pr"
	OpGitHubReplyComment = "github.reply-comment"
	OpGitHubClosePR      = "github.close-pr"
)

// prComment is what the replies decode of a review comment: the thread it is in, and the pull
// request it is on.
type prComment struct {
	ID             int64  `json:"id"`
	InReplyTo      int64  `json:"in_reply_to_id"`
	PullRequestURL string `json:"pull_request_url"`
	HTMLURL        string `json:"html_url"`
}

// pullRequestAt reads pull request n, for an act on it. A number that is not a pull request is a
// refusal naming what it is: an issue, which the issue tool named acts on (`comment on it with
// github-issue-comment`), or nothing.
func pullRequestAt(ctx context.Context, hc *http.Client, token, at, owner, repo string, n int, issues string) (p ghPR, refused string, err error) {
	err = githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/pulls/%d", at, n), nil, &p, readLimit)
	var st *githubStatus
	if errors.As(err, &st) && st.Code == http.StatusNotFound {
		var issue struct {
			Number int `json:"number"`
		}
		ierr := githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/issues/%d", at, n), nil, &issue, readLimit)
		switch {
		case ierr == nil:
			return p, fmt.Sprintf("#%d is an issue: %s", n, issues), nil
		case errors.As(ierr, &st) && st.Code == http.StatusNotFound:
			return p, fmt.Sprintf("there is no pull request #%d at %s/%s", n, owner, repo), nil
		}
		return p, "", fmt.Errorf("reading #%d of %s/%s: %w", n, owner, repo, ierr)
	}
	if err != nil {
		return p, "", fmt.Errorf("reading pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	return p, "", nil
}

// CommentGitHubPR comments on pull request n's conversation. A number that is not a pull request
// is a refusal naming what it is: an issue, which github-issue-comment comments on, or nothing.
// A closed or merged pull request takes a comment, as GitHub lets it.
func CommentGitHubPR(ctx context.Context, hc *http.Client, token, api, owner, repo string, n int, body string) (out, refused string, err error) {
	at := fmt.Sprintf("%s/repos/%s/%s", api, url.PathEscape(owner), url.PathEscape(repo))
	if _, refused, err := pullRequestAt(ctx, hc, token, at, owner, repo, n, "comment on it with github-issue-comment"); err != nil || refused != "" {
		return "", refused, err
	}
	var c struct {
		HTMLURL string `json:"html_url"`
	}
	if err := githubAPI(ctx, hc, token, http.MethodPost, fmt.Sprintf("%s/issues/%d/comments", at, n), map[string]string{"body": body}, &c); err != nil {
		return "", "", fmt.Errorf("commenting on pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	return fmt.Sprintf("commented on pull request #%d at %s/%s: %s", n, owner, repo, c.HTMLURL), "", nil
}

// CloseGitHubPR closes pull request n without merging it. A number that is not a pull request is
// a refusal naming what it is: an issue, which github-issue-close closes, or nothing. A merged
// pull request is refused, since what was merged is not undone by a close; one already closed is
// left as it is, and the answer says so.
func CloseGitHubPR(ctx context.Context, hc *http.Client, token, api, owner, repo string, n int) (out, refused string, err error) {
	at := fmt.Sprintf("%s/repos/%s/%s", api, url.PathEscape(owner), url.PathEscape(repo))
	p, refused, err := pullRequestAt(ctx, hc, token, at, owner, repo, n, "close it with github-issue-close")
	switch {
	case err != nil || refused != "":
		return "", refused, err
	case p.Merged:
		return "", fmt.Sprintf("pull request #%d is merged, and a close does not undo a merge", n), nil
	case p.State == "closed":
		return fmt.Sprintf("pull request #%d at %s/%s was closed already: %s", n, owner, repo, p.HTMLURL), "", nil
	}
	var made struct {
		HTMLURL string `json:"html_url"`
	}
	if err := githubAPI(ctx, hc, token, http.MethodPatch, fmt.Sprintf("%s/pulls/%d", at, n), map[string]string{"state": "closed"}, &made); err != nil {
		return "", "", fmt.Errorf("closing pull request #%d of %s/%s: %w", n, owner, repo, err)
	}
	return fmt.Sprintf("closed pull request #%d at %s/%s, unmerged: %s", n, owner, repo, made.HTMLURL), "", nil
}

// ReplyGitHubComment replies in the thread of review comment id, on pull request n. GitHub
// threads one level deep, so a reply to a reply is posted to the thread's first comment, and the
// answer names both. The thread is checked to be on pull request n: the step was decided on n,
// and a reply elsewhere is not what was decided. A conversation comment has no thread and is
// refused, naming github-comment-pr; an id that is no comment is refused as one.
func ReplyGitHubComment(ctx context.Context, hc *http.Client, token, api, owner, repo string, n int, id int64, body string) (out, refused string, err error) {
	at := fmt.Sprintf("%s/repos/%s/%s", api, url.PathEscape(owner), url.PathEscape(repo))
	var c prComment
	err = githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/pulls/comments/%d", at, id), nil, &c, readLimit)
	var st *githubStatus
	if errors.As(err, &st) && st.Code == http.StatusNotFound {
		var conv struct {
			ID int64 `json:"id"`
		}
		cerr := githubCall(ctx, hc, token, http.MethodGet, fmt.Sprintf("%s/issues/comments/%d", at, id), nil, &conv, readLimit)
		switch {
		case cerr == nil:
			return "", fmt.Sprintf("comment %d is on a conversation, not in a review thread, and has no thread to reply in: comment on the pull request with github-comment-pr", id), nil
		case errors.As(cerr, &st) && st.Code == http.StatusNotFound:
			return "", fmt.Sprintf("no comment %d at %s/%s", id, owner, repo), nil
		}
		return "", "", fmt.Errorf("reading comment %d of %s/%s: %w", id, owner, repo, cerr)
	}
	if err != nil {
		return "", "", fmt.Errorf("reading review comment %d of %s/%s: %w", id, owner, repo, err)
	}
	if on := prOfURL(c.PullRequestURL); on != n {
		return "", fmt.Sprintf("comment %d is on pull request #%d, not #%d", id, on, n), nil
	}
	root := id
	if c.InReplyTo != 0 {
		root = c.InReplyTo
	}
	var made struct {
		HTMLURL string `json:"html_url"`
	}
	if err := githubAPI(ctx, hc, token, http.MethodPost, fmt.Sprintf("%s/pulls/%d/comments/%d/replies", at, n, root), map[string]string{"body": body}, &made); err != nil {
		return "", "", fmt.Errorf("replying to comment %d on pull request #%d of %s/%s: %w", root, n, owner, repo, err)
	}
	thread := fmt.Sprintf("comment %d", root)
	if root != id {
		thread = fmt.Sprintf("comment %d (%d is a reply in it)", root, id)
	}
	return fmt.Sprintf("replied in the thread of %s on pull request #%d at %s/%s: %s", thread, n, owner, repo, made.HTMLURL), "", nil
}

// numbered is a pull request's or an issue's number as a step carries it: the one spelling of
// the number the act is performed on, so `071` and `+71` are decided as 71, the number they act
// on. What is not a number is carried as given, and the act refuses it.
func numbered(field string) string {
	if n, err := strconv.Atoi(field); err == nil && n > 0 {
		return strconv.Itoa(n)
	}
	return field
}

// prOfURL is the number a pull request's API url ends in (`…/pulls/71`), 0 for none.
func prOfURL(u string) int {
	i := strings.LastIndex(u, "/pulls/")
	if i < 0 {
		return 0
	}
	n, _ := strconv.Atoi(u[i+len("/pulls/"):])
	return n
}

// githubComment answers a `github.comment-pr`, a `github.reply-comment` or a `github.close-pr`: the
// step decided by the launch's autonomy and the runner's ceiling, on the pull request and the
// comment as the task named them, then the comment or the close with this runner's token. What
// the number or the id turns out to be at the forge is a refusal to re-plan on, where a forge
// that fails is an error.
func (s *Server) githubComment(ctx context.Context, tk Task, req Request) (asked, Reply) {
	t := tk.Workspace.Tree(req.Field("repo"))
	if t == nil {
		return before(Reply{Error: fmt.Sprintf("no repository %q in this workspace", req.Field("repo"))})
	}
	if _, has := s.Ceilings["github"]; !has {
		return before(Reply{Refused: "this runner writes nothing at GitHub for its tasks: it has no `github` system"})
	}
	fields := map[string]string{"repo": t.Repo.Repo.Canonical(), "pr": numbered(req.Field("pr"))}
	if req.Op == OpGitHubReplyComment {
		fields["comment"] = req.Field("comment")
	}
	return asking(task.NewStep(req.Op, fields), func() Reply {
		owner, name, err := RepoPath(t.Repo.Remote)
		if err != nil {
			return Reply{Refused: err.Error()}
		}
		n, err := strconv.Atoi(req.Field("pr"))
		if err != nil || n <= 0 {
			return Reply{Refused: fmt.Sprintf("%q is not a pull request number", req.Field("pr"))}
		}
		var id int64
		if req.Op == OpGitHubReplyComment {
			if id, err = strconv.ParseInt(req.Field("comment"), 10, 64); err != nil || id <= 0 {
				return Reply{Refused: fmt.Sprintf("%q is not a comment id", req.Field("comment"))}
			}
		}
		if req.Op != OpGitHubClosePR && strings.TrimSpace(req.Body) == "" {
			return Reply{Refused: "a comment needs a body"}
		}
		tok, err := tk.Credential(t.Repo)
		if err != nil {
			return Reply{Error: err.Error()}
		}
		var out, refused string
		switch req.Op {
		case OpGitHubCommentPR:
			out, refused, err = CommentGitHubPR(ctx, s.http(), tok, s.Services.GitHubAPI, owner, name, n, req.Body)
		case OpGitHubClosePR:
			out, refused, err = CloseGitHubPR(ctx, s.http(), tok, s.Services.GitHubAPI, owner, name, n)
		default:
			out, refused, err = ReplyGitHubComment(ctx, s.http(), tok, s.Services.GitHubAPI, owner, name, n, id, req.Body)
		}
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
