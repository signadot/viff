package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.viff.dev/viff/pkg/entity"
	viffio "go.viff.dev/viff/pkg/io"
)

// Submitted reviews: an approval, a request for changes, or a comment on the whole of a pull
// request, each with the summary its reviewer wrote.
//
// THE COST IS THE DESIGN. GitHub lists comments for a whole repository and has no such listing of
// reviews: REST answers for one pull request at a time, which is a request each on every pass, and
// the budget has no room for it. Two things bring it down to nothing on a quiet repository and one
// request on a busy one:
//
//   - A review moves its pull request's `updated_at`, which the pulls listing has already said. So
//     only a pull request that moved since its reviews were read is asked about (reviewCache).
//   - GraphQL answers for many pull requests by number in one request, reviewsPerAsk of them, and
//     charges one point for it, from a budget of its own beside REST's.
//
// So a pass over a repository where nothing moved asks nothing, and the first pass of a process
// asks once per reviewsPerAsk pull requests it carries.

// reviewsPerAsk is how many pull requests one request asks about, and reviewsPerPull how many of a
// pull request's reviews are kept, the newest. GitHub charges by the connections a query opens, a
// point for a hundred of them.
const (
	reviewsPerAsk  = 100
	reviewsPerPull = 50
)

// submittedReview is one submitted review.
type submittedReview struct {
	ID          int64  `json:"databaseId"`
	State       string `json:"state"` // APPROVED | CHANGES_REQUESTED | COMMENTED | DISMISSED | PENDING
	Body        string `json:"body"`
	URL         string `json:"url"`
	SubmittedAt string `json:"submittedAt"`
	UpdatedAt   string `json:"updatedAt"`
	Author      *struct {
		Type  string `json:"__typename"`
		Login string `json:"login"`
		ID    int64  `json:"databaseId"`
	} `json:"author"`
	Commit *struct {
		OID string `json:"oid"`
	} `json:"commit"`
	Comments struct {
		TotalCount int `json:"totalCount"`
	} `json:"comments"`
}

const reviewFields = `fragment r on PullRequest { reviews(last: %d) { nodes {
  databaseId state body url submittedAt updatedAt
  author { __typename login ... on User { databaseId } ... on Bot { databaseId } }
  commit { oid }
  comments { totalCount }
} } }`

// submittedReviews reads the submitted reviews of the pull requests named, in one request. At most
// reviewsPerAsk numbers.
func (a *api) submittedReviews(ctx context.Context, repo string, numbers []int) (map[int][]submittedReview, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var q strings.Builder
	q.WriteString("query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {")
	for _, n := range numbers {
		fmt.Fprintf(&q, " p%d: pullRequest(number: %d) { ...r }", n, n)
	}
	q.WriteString(" } } ")
	fmt.Fprintf(&q, reviewFields, reviewsPerPull)

	var resp struct {
		Repository map[string]json.RawMessage `json:"repository"`
	}
	if err := a.graphql(ctx, q.String(), map[string]any{"owner": owner, "name": name}, &resp); err != nil {
		return nil, err
	}
	out := make(map[int][]submittedReview, len(numbers))
	for _, n := range numbers {
		var p *struct {
			Reviews struct {
				Nodes []submittedReview `json:"nodes"`
			} `json:"reviews"`
		}
		raw, ok := resp.Repository["p"+strconv.Itoa(n)]
		if ok {
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, fmt.Errorf("github: the reviews of %s#%d: %w", repo, n, err)
			}
		}
		if p == nil {
			// Said, rather than taken for a pull request with no reviews: the answer goes out
			// under a cover, and an empty one deletes.
			return nil, fmt.Errorf("github: no answer about the reviews of %s#%d", repo, n)
		}
		kept := []submittedReview{}
		for _, r := range p.Reviews.Nodes {
			// A PENDING review is a draft only its author sees, this credential's own.
			if r.ID > 0 && r.State != "PENDING" {
				kept = append(kept, r)
			}
		}
		out[n] = kept
	}
	return out, nil
}

// reviewCache is the reviews last read of each pull request a repository pass carries, with the
// `updated_at` it had then. In memory only: a process that starts again asks again.
type reviewCache struct {
	mu    sync.Mutex
	repos map[string]map[int]readReviews
}

type readReviews struct {
	updated string
	settled bool // read long enough after `updated` that nothing can share its second
	reviews []submittedReview
}

// reviewSettle is how long after a pull request's `updated_at` its reviews must be read to stand
// until that moves. GitHub gives the time to the second, so a review submitted just after a read,
// in the second the read saw, moves nothing; the margin covers that and a clock some way off.
const reviewSettle = 15 * time.Second

func (c *reviewCache) get(repo string, number int, updated string) ([]submittedReview, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.repos[repo][number]
	return r.reviews, ok && r.settled && r.updated == updated
}

func (c *reviewCache) put(repo string, number int, updated string, at time.Time, rs []submittedReview) {
	t, err := time.Parse(time.RFC3339, updated)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.repos == nil {
		c.repos = map[string]map[int]readReviews{}
	}
	if c.repos[repo] == nil {
		c.repos[repo] = map[int]readReviews{}
	}
	c.repos[repo][number] = readReviews{updated: updated, settled: err == nil && at.Sub(t) > reviewSettle, reviews: rs}
}

// keep forgets every pull request of repo but these, so the cache holds what a pass carries.
func (c *reviewCache) keep(repo string, updated map[int]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for n := range c.repos[repo] {
		if _, ok := updated[n]; !ok {
			delete(c.repos[repo], n)
		}
	}
}

// readReviews answers the reviews of pull requests, given the `updated_at` each has: from the cache
// where it has not moved, and asked of GitHub otherwise. What was read before a failure is kept, so
// a first pass that is cut short goes on where it was.
func (g *GitHub) readReviews(ctx context.Context, repo string, numbers []int, updated map[int]string) (map[int][]submittedReview, error) {
	out := make(map[int][]submittedReview, len(numbers))
	var ask []int
	for _, n := range numbers {
		if rs, ok := g.reviews.get(repo, n, updated[n]); ok {
			out[n] = rs
		} else {
			ask = append(ask, n)
		}
	}
	for len(ask) > 0 {
		batch := ask[:min(len(ask), reviewsPerAsk)]
		ask = ask[len(batch):]
		at := time.Now()
		got, err := g.api.submittedReviews(ctx, repo, batch)
		if err != nil {
			return nil, err
		}
		for n, rs := range got {
			out[n] = rs
			g.reviews.put(repo, n, updated[n], at, rs)
		}
	}
	return out, nil
}

// withReviews adds the reviews of every pull request a reflection carries, each after the pull
// request it is on, under covers. A read GitHub refuses is nothing true to say about reviews, so
// neither they nor their covers are added and what stands stays, as for discussions.
func (g *GitHub) withReviews(ctx context.Context, repo string, rn *viffio.Reflection, whole bool, covers ...entity.Pattern) {
	var numbers []int
	updated := map[int]string{}
	for _, e := range rn.Entities {
		in, rest, ok := g.under(e.Ref)
		if !ok || in != repo || len(rest) != 2 || rest[0] != "pr" {
			continue
		}
		n, err := strconv.Atoi(rest[1])
		if err != nil {
			continue
		}
		if _, twice := updated[n]; !twice {
			numbers = append(numbers, n)
		}
		updated[n] = entity.Str(e.Payload, "updatedAt")
	}
	if whole {
		g.reviews.keep(repo, updated)
	}
	got, err := g.readReviews(ctx, repo, numbers, updated)
	if err != nil {
		g.log("github: %s: reflecting no reviews this pass: %v", repo, err)
		return
	}
	rn.Covers = append(rn.Covers, covers...)
	for _, n := range numbers {
		for _, r := range got[n] {
			rn.Add(g.ReviewRef(repo, n, r.ID), reviewPayload(repo, n, r))
		}
	}
}

// ReviewRef is the ref of one submitted review: the pull request it is on, then GitHub's own id.
func (g *GitHub) ReviewRef(repo string, number int, id int64) entity.Ref {
	return entity.RefAt(g.place(repo, "review", strconv.Itoa(number), strconv.FormatInt(id, 10))...)
}

// reviewPayload is what a charter reads a submitted review as. Its comments on lines are comments,
// of kind `review`, and stand with the others; `comments` says how many it has.
func reviewPayload(repo string, number int, r submittedReview) entity.Obj {
	p := entity.Obj{
		"repo": repo, "on": number, "id": r.ID, "state": strings.ToLower(r.State),
		"comments": r.Comments.TotalCount,
	}
	if r.Author != nil && r.Author.Login != "" {
		login := r.Author.Login
		// REST says `cursor[bot]` for the account GraphQL calls `cursor`, and every other payload
		// here is REST's.
		if r.Author.Type == "Bot" && !strings.HasSuffix(login, "[bot]") {
			login += "[bot]"
		}
		p["author"] = login
		if r.Author.ID != 0 {
			p["authorId"] = r.Author.ID
		}
	}
	if r.Commit != nil && r.Commit.OID != "" {
		p["commitId"] = r.Commit.OID
	}
	for k, v := range map[string]string{
		"body": text(r.Body), "url": r.URL, "createdAt": r.SubmittedAt, "updatedAt": r.UpdatedAt,
	} {
		if v != "" {
			p[k] = v
		}
	}
	return p
}
