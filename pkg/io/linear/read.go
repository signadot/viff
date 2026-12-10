package linear

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	viffio "go.viff.dev/viff/pkg/io"
)

// Reading one issue, listing a team's open ones and changing an issue's words, for a runner's
// `linear-issue-read`, `-list` and `-update` tools. They are beside the writes (create.go) for
// the reason those are here: one client reads Linear's error envelope.

// Issue is an issue as a task is told of it: what a person sees on its page, by name.
type Issue struct {
	Identifier string // what a person types: `ENG-42`
	Title      string
	URL        string
	State      string // the state's name, as the team calls it
	StateType  string // Linear's word for the kind of state: started, completed, …
	Priority   string // the priority's label
	Creator    string
	Assignee   string
	Labels     []string
	Project    string
	Cycle      int    // the cycle's number, 0 for none
	Parent     string // the parent's identifier
	CreatedAt  string
	UpdatedAt  string
	// Description and Comments are what ReadIssue reads and ListIssues does not: every comment
	// of the issue, oldest first, which is the reverse of Linear's newest-first listing.
	Description string
	Comments    []IssueComment
	// CommentPages is how Linear paged the comments ReadIssue read, in its order: the cursor
	// each page was read from ("" for the first) and the ids on it. ReadIssueFrom reads one
	// of them again, so a caller that remembers where a comment was reads on from there
	// without walking every page.
	CommentPages []CommentPage
}

// CommentPage is one page of an issue's comments as Linear listed them.
type CommentPage struct {
	// After is the cursor the page was read from, "" for the first.
	After string
	// IDs are the comments on it, in Linear's order.
	IDs []string
}

// IssueComment is one comment of an issue's discussion.
type IssueComment struct {
	// ID is Linear's id for the comment, which reads it alone (ReadComment).
	ID   string
	At   string
	By   string
	Body string
	// Parent is the id of the comment this one replies to in its thread, "" for none.
	Parent string
}

// person is a user as the reads ask for one, and who is the name a task is told: the display
// name, the full name where there is none, and "" for no user (an integration's comment, which
// author names by its bot).
type person struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// bot is what Linear says wrote a comment or made an issue where no user did (`botActor`, an
// ActorBot): an integration, an API client, a workflow. Unverified against the live API.
type bot struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// author is who wrote a comment or made an issue: the user, else the bot or integration Linear
// names, said as one (`Docker Scout (bot)`), and "" where Linear names neither.
func author(p *person, b *bot) string {
	if w := who(p); w != "" {
		return w
	}
	if b == nil {
		return ""
	}
	name := b.Name
	if name == "" {
		name = b.Type
	}
	if name == "" {
		return ""
	}
	return name + " (bot)"
}

func who(p *person) string {
	if p == nil {
		return ""
	}
	if p.DisplayName != "" {
		return p.DisplayName
	}
	return p.Name
}

// read is an issue as the reads' queries answer it.
type read struct {
	Identifier    string `json:"identifier"`
	Title         string `json:"title"`
	URL           string `json:"url"`
	PriorityLabel string `json:"priorityLabel"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`
	Description   string `json:"description"`
	State         struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"state"`
	Creator  *person `json:"creator"`
	BotActor *bot    `json:"botActor"`
	Assignee *person `json:"assignee"`
	Labels   struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Project *struct {
		Name string `json:"name"`
	} `json:"project"`
	Cycle *struct {
		Number int `json:"number"`
	} `json:"cycle"`
	Parent *struct {
		Identifier string `json:"identifier"`
	} `json:"parent"`
	Comments comments `json:"comments"`
}

// comments is a page of an issue's comments as the reads' queries answer it.
type comments struct {
	PageInfo pageInfo  `json:"pageInfo"`
	Nodes    []comment `json:"nodes"`
}

// comment is one comment as the reads' queries answer it.
type comment struct {
	ID        string  `json:"id"`
	CreatedAt string  `json:"createdAt"`
	Body      string  `json:"body"`
	User      *person `json:"user"`
	BotActor  *bot    `json:"botActor"`
	Parent    *struct {
		ID string `json:"id"`
	} `json:"parent"`
}

func (c comment) comment() IssueComment {
	out := IssueComment{ID: c.ID, At: c.CreatedAt, By: author(c.User, c.BotActor), Body: c.Body}
	if c.Parent != nil {
		out.Parent = c.Parent.ID
	}
	return out
}

// commentFields is what the reads ask of a comment.
const commentFields = `id createdAt body user { name displayName } botActor { name type } parent { id }`

func (r read) issue() Issue {
	i := Issue{Identifier: r.Identifier, Title: r.Title, URL: r.URL, State: r.State.Name, StateType: r.State.Type,
		Priority: r.PriorityLabel, Creator: author(r.Creator, r.BotActor), Assignee: who(r.Assignee),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Description: r.Description}
	for _, l := range r.Labels.Nodes {
		i.Labels = append(i.Labels, l.Name)
	}
	if r.Project != nil {
		i.Project = r.Project.Name
	}
	if r.Cycle != nil {
		i.Cycle = r.Cycle.Number
	}
	if r.Parent != nil {
		i.Parent = r.Parent.Identifier
	}
	for _, c := range r.Comments.Nodes {
		i.Comments = append(i.Comments, c.comment())
	}
	return i
}

// oldestFirst puts comments, as Linear listed them newest first, oldest first: the exact reverse
// of the listing, by its positions. It is not sorted by createdAt: comments an integration writes
// in a burst share a second (ENG-1389), and their order among themselves is Linear's listing's,
// which a page read on from a cursor (ReadIssueFrom) sees too. So the walk, a page read from a
// cursor, and every count and window made from either agree on one order.
func oldestFirst(cs []IssueComment) {
	slices.Reverse(cs)
}

// issueFields is what both reads ask of an issue; ReadIssue asks for its words beside them.
const issueFields = `identifier title url priorityLabel createdAt updatedAt
  state { name type } creator { name displayName } botActor { name type } assignee { name displayName }
  labels(first: 50) { nodes { name } } project { name } cycle { number } parent { identifier }`

// CommentsMost is how many of an issue's comments one request of ReadIssue asks for. Linear
// pages a connection by a cursor (pageInfo.endCursor, given back as `after`), and ReadIssue
// walks every page, so the read holds every comment however many there are.
const CommentsMost = 100

// ReadIssue reads an issue a person names (`ENG-42`), with its description and every one of its
// comments, oldest first (the reverse of Linear's listing, oldestFirst), with their ids and the
// comment each replies to, as the credential auth. An issue the credential cannot see is refused by name.
func ReadIssue(ctx context.Context, auth, base string, hc *http.Client, identifier string) (Issue, error) {
	a := newAPI(auth, base, hc)
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return Issue{}, fmt.Errorf("linear: an issue identifier is required (ENG-42)")
	}
	i, next, err := a.issueFrom(ctx, identifier, "")
	if err != nil {
		return Issue{}, err
	}
	// The pages past the first, by the cursor each ends at, asking for the comments alone.
	const moreQ = `query($id: String!, $comments: Int!, $after: String) { issue(id: $id) {
  identifier
  comments(first: $comments, after: $after) { pageInfo { hasNextPage endCursor } nodes { ` + commentFields + ` } }
} }`
	for page := (pageInfo{HasNextPage: next != "", EndCursor: next}); page.HasNextPage; {
		after := page.EndCursor
		var more struct {
			Issue *struct {
				Identifier string   `json:"identifier"`
				Comments   comments `json:"comments"`
			} `json:"issue"`
		}
		if err := a.lookup(ctx, moreQ, map[string]any{"id": identifier, "comments": CommentsMost, "after": after}, &more, "issue "+identifier); err != nil {
			return Issue{}, err
		}
		if more.Issue == nil || more.Issue.Identifier == "" {
			return Issue{}, noIssue(identifier)
		}
		if err := sameIssue(identifier, more.Issue.Identifier); err != nil {
			return Issue{}, err
		}
		listed := CommentPage{After: after}
		for _, c := range more.Issue.Comments.Nodes {
			i.Comments = append(i.Comments, c.comment())
			listed.IDs = append(listed.IDs, c.ID)
		}
		i.CommentPages = append(i.CommentPages, listed)
		page = more.Issue.Comments.PageInfo
		if page.HasNextPage && page.EndCursor == "" {
			return Issue{}, fmt.Errorf("linear: the comments of %s go on past a page with no cursor to read on from", identifier)
		}
		if page.HasNextPage && page.EndCursor == after {
			return Issue{}, fmt.Errorf("linear: the comments of %s page on from %s to the same cursor", identifier, after)
		}
	}
	oldestFirst(i.Comments)
	return i, nil
}

// ReadIssueFrom reads an issue a person names, as ReadIssue does, with one page of its comments:
// the page Linear lists from cursor after ("" for its first), as one of Issue.CommentPages names
// it. Its comments are in Linear's order, which a caller checks before it relies on it, and next
// is the cursor of the page past it, "" where there is none.
func ReadIssueFrom(ctx context.Context, auth, base string, hc *http.Client, identifier, after string) (i Issue, next string, err error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return Issue{}, "", fmt.Errorf("linear: an issue identifier is required (ENG-42)")
	}
	return newAPI(auth, base, hc).issueFrom(ctx, identifier, after)
}

// issueFrom is the issue named identifier with the page of its comments from cursor after, in
// Linear's order, and the cursor of the page past it.
func (a *api) issueFrom(ctx context.Context, identifier, after string) (Issue, string, error) {
	var r struct {
		Issue *read `json:"issue"`
	}
	const q = `query($id: String!, $comments: Int!, $after: String) { issue(id: $id) {
  ` + issueFields + `
  description
  comments(first: $comments, after: $after) { pageInfo { hasNextPage endCursor } nodes { ` + commentFields + ` } }
} }`
	vars := map[string]any{"id": identifier, "comments": CommentsMost}
	if after != "" {
		vars["after"] = after
	}
	if err := a.lookup(ctx, q, vars, &r, "issue "+identifier); err != nil {
		return Issue{}, "", err
	}
	if r.Issue == nil || r.Issue.Identifier == "" {
		return Issue{}, "", noIssue(identifier)
	}
	if err := sameIssue(identifier, r.Issue.Identifier); err != nil {
		return Issue{}, "", err
	}
	i := r.Issue.issue()
	listed := CommentPage{After: after}
	for _, c := range i.Comments {
		listed.IDs = append(listed.IDs, c.ID)
	}
	i.CommentPages = []CommentPage{listed}
	page := r.Issue.Comments.PageInfo
	if !page.HasNextPage {
		return i, "", nil
	}
	switch page.EndCursor {
	case "":
		return Issue{}, "", fmt.Errorf("linear: the comments of %s go on past a page with no cursor to read on from", identifier)
	case after:
		return Issue{}, "", fmt.Errorf("linear: the comments of %s page on from %s to the same cursor", identifier, after)
	}
	return i, page.EndCursor, nil
}

// ReadComment reads one comment of the issue a person names (`ENG-42`), by its id, as the
// credential auth. A comment of another issue is refused, saying which, since a caller that
// decided on the issue decided on its comments; one this credential cannot see is refused as
// no comment.
func ReadComment(ctx context.Context, auth, base string, hc *http.Client, identifier, id string) (IssueComment, error) {
	a := newAPI(auth, base, hc)
	identifier, id = strings.TrimSpace(identifier), strings.TrimSpace(id)
	if identifier == "" || id == "" {
		return IssueComment{}, fmt.Errorf("linear: an issue identifier (ENG-42) and a comment id are required")
	}
	var r struct {
		Comment *struct {
			comment
			Issue *struct {
				Identifier string `json:"identifier"`
			} `json:"issue"`
		} `json:"comment"`
	}
	const q = `query($id: String!) { comment(id: $id) { ` + commentFields + ` issue { identifier } } }`
	if err := a.lookup(ctx, q, map[string]any{"id": id}, &r, "comment "+id); err != nil {
		return IssueComment{}, err
	}
	if r.Comment == nil || r.Comment.ID == "" {
		return IssueComment{}, refusal("linear: no comment %s this credential can see", id)
	}
	if r.Comment.Issue == nil || !strings.EqualFold(r.Comment.Issue.Identifier, identifier) {
		on := "no issue"
		if r.Comment.Issue != nil {
			on = r.Comment.Issue.Identifier
		}
		return IssueComment{}, refusal("linear: comment %s is on %s, not on %s", id, on, strings.ToUpper(identifier))
	}
	return r.Comment.comment.comment(), nil
}

// sameIssue is an error where the issue Linear answered with is not the one asked for by name.
// `issue(id:)` takes a uuid as well as an identifier, and an identifier an issue had before it
// moved to another team; a caller that decided on `ENG-42` (a row, a shape, a ceiling) decided
// on that name, so an answer that is `SEC-7` is refused rather than read or changed.
func sameIssue(asked, answered string) error {
	if strings.EqualFold(asked, answered) {
		return nil
	}
	return refusal("linear: %s is the issue %s now, or its id: name it as %s", asked, answered, answered)
}

// Refusal is an answer about what was asked for rather than a failure to ask: an issue or a team
// the credential cannot see, an issue that goes by another name now. The same request meets it
// again (viffio.Permanent), and a caller that asked for a task tells the task so, to plan again
// on, where a failure of the call is an error.
type Refusal struct{ why string }

func (r *Refusal) Error() string { return r.why }

func refusal(format string, args ...any) error {
	return viffio.Permanent(&Refusal{why: fmt.Sprintf(format, args...)})
}

// lookup is a query that finds what a name names: an issue by its identifier, a team by its key,
// a comment by its id; what says what was asked for, as a person reads it (`issue ENG-42`). An
// error Linear says is the request's own is, there, an answer about the name, and a Refusal that
// says what was asked for: `issue(id:)` fails for an issue that is not there or cannot be seen
// (`Entity not found: Issue`), where this client once took it to answer null, and that is said as
// the null answer is (`no issue ENG-42 this credential can see`); another such error is said with
// what was asked for and Linear's words. ONLY A LOOKUP reads such an error so. The same mark on a
// mutation is on what the caller may do or sent (a credential without the scope, an input Linear
// will not take), which an operator is to see as the failure it is, not a task to plan around.
func (a *api) lookup(ctx context.Context, q string, vars map[string]any, out any, what string) error {
	err := a.query(ctx, q, vars, out)
	var r requestError
	if errors.As(err, &r) {
		said := strings.TrimPrefix(r.Error(), "linear: ")
		if strings.Contains(said, "Entity not found") {
			return refusal("linear: no %s this credential can see", what)
		}
		return refusal("linear: %s could not be read: Linear says %s", what, said)
	}
	return err
}

// IsRefusal is whether err, or anything it wraps, is a Refusal.
func IsRefusal(err error) bool {
	var r *Refusal
	return errors.As(err, &r)
}

// noIssue and noTeam are the refusals of a name that names nothing here. An issue or a team
// nobody made and one this credential may not see answer alike, so they are said alike.
func noIssue(identifier string) error {
	return refusal("linear: no issue %s this credential can see", identifier)
}

func noTeam(key string) error { return refusal("linear: no team %s this credential can see", key) }

// named resolves the identifier a person types (`ENG-42`) into the uuid Linear's mutations take,
// for an act decided on that name: the issue Linear answers with must go by it (sameIssue).
func (a *api) named(ctx context.Context, identifier string) (string, error) {
	var found struct {
		Issue *struct {
			ID         string `json:"id"`
			Identifier string `json:"identifier"`
		} `json:"issue"`
	}
	const q = `query($id: String!) { issue(id: $id) { id identifier } }`
	if err := a.lookup(ctx, q, map[string]any{"id": identifier}, &found, "issue "+identifier); err != nil {
		return "", err
	}
	if found.Issue == nil || found.Issue.ID == "" {
		return "", noIssue(identifier)
	}
	if err := sameIssue(identifier, found.Issue.Identifier); err != nil {
		return "", err
	}
	return found.Issue.ID, nil
}

// listPage is how many issues one request of ListIssues asks for.
const listPage = 50

// ListIssues reads the open issues of the team whose key is teamKey (`ENG`), most recently
// changed first, as the credential auth: those whose state is neither of Linear's two closed
// kinds, completed and canceled. It stops at most and says whether it did. A team the credential
// cannot see is refused by name.
func ListIssues(ctx context.Context, auth, base string, hc *http.Client, teamKey string, most int) (issues []Issue, cut bool, err error) {
	a := newAPI(auth, base, hc)
	teamKey = strings.TrimSpace(teamKey)
	if teamKey == "" {
		return nil, false, fmt.Errorf("linear: a team key is required (ENG, …)")
	}
	const q = `query($key: String!, $after: String, $page: Int!) {
  teams(filter: {key: {eq: $key}}, first: 1) { nodes {
    issues(first: $page, after: $after, orderBy: updatedAt, filter: {state: {type: {nin: ["completed", "canceled"]}}}) {
      pageInfo { hasNextPage endCursor }
      nodes { ` + issueFields + ` }
    }
  } }
}`
	after := ""
	for {
		vars := map[string]any{"key": teamKey, "page": listPage}
		if after != "" {
			vars["after"] = after
		}
		var out struct {
			Teams struct {
				Nodes []struct {
					Issues struct {
						PageInfo pageInfo `json:"pageInfo"`
						Nodes    []read   `json:"nodes"`
					} `json:"issues"`
				} `json:"nodes"`
			} `json:"teams"`
		}
		if err := a.lookup(ctx, q, vars, &out, "team "+teamKey); err != nil {
			return nil, false, err
		}
		if len(out.Teams.Nodes) == 0 {
			return nil, false, noTeam(teamKey)
		}
		page := out.Teams.Nodes[0].Issues
		for _, r := range page.Nodes {
			issues = append(issues, r.issue())
		}
		switch {
		case len(issues) >= most:
			return issues[:most], len(issues) > most || page.PageInfo.HasNextPage, nil
		case !page.PageInfo.HasNextPage:
			return issues, false, nil
		}
		after = page.PageInfo.EndCursor
	}
}

// Updated is the issue Linear answered an update with.
type Updated struct {
	Identifier string
	URL        string
}

// UpdateIssue changes the title or the description of an issue a person names (`ENG-42`), each
// only where one is given, as the credential auth. An update that names neither is refused
// before anything is asked of Linear, and an issue the credential cannot see is refused by name.
func UpdateIssue(ctx context.Context, auth, base string, hc *http.Client, identifier, title, description string) (Updated, error) {
	a := newAPI(auth, base, hc)
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return Updated{}, fmt.Errorf("linear: an issue identifier is required (ENG-42)")
	}
	input := map[string]any{}
	if strings.TrimSpace(title) != "" {
		input["title"] = title
	}
	if strings.TrimSpace(description) != "" {
		input["description"] = description
	}
	if len(input) == 0 {
		return Updated{}, fmt.Errorf("linear: an update names a title or a description")
	}
	id, err := a.named(ctx, identifier)
	if err != nil {
		return Updated{}, err
	}
	var r struct {
		IssueUpdate *struct {
			Success bool `json:"success"`
			Issue   struct {
				Identifier string `json:"identifier"`
				URL        string `json:"url"`
			} `json:"issue"`
		} `json:"issueUpdate"`
	}
	const m = `mutation($id: String!, $input: IssueUpdateInput!) {
	  issueUpdate(id: $id, input: $input) { success issue { identifier url } }
	}`
	if err := a.query(ctx, m, map[string]any{"id": id, "input": input}, &r); err != nil {
		return Updated{}, err
	}
	if r.IssueUpdate == nil || !r.IssueUpdate.Success {
		return Updated{}, fmt.Errorf("linear: %s was not updated", identifier)
	}
	return Updated{Identifier: r.IssueUpdate.Issue.Identifier, URL: r.IssueUpdate.Issue.URL}, nil
}
