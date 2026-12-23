package unthread

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Unthread's API, as much of it as a reflection needs: the list of conversations, and the list of
// one conversation's messages (messages.go).
//
// encoding/json rather than codec, and this file is on scripts/check-json.sh's allowlist for the
// reason Linear's is: it is somebody else's wire format.

// APIBase is the API's root. Overridable so a test can point at an httptest server.
const APIBase = "https://api.unthread.io/api"

type api struct {
	key      string
	base     string
	cl       *http.Client
	pageSize int
}

func newAPI(key, base string, cl *http.Client, pageSize int) *api {
	if base == "" {
		base = APIBase
	}
	c := http.Client{Timeout: 60 * time.Second}
	if cl != nil {
		c = *cl
	}
	// A REDIRECT IS NOT FOLLOWED. Go drops Authorization when one leaves the host and knows
	// nothing of X-Api-Key, so following it would hand the key to wherever it points. Unfollowed
	// it is a status that is not 200, which is an error like any other.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &api{key: key, base: strings.TrimRight(base, "/"), cl: &c, pageSize: pageSize}
}

// ── the shapes, and only the fields a reflection carries ─────────────────────

// conversation is a row of the list, and THE WHOLE OF WHAT IS KEPT OF ONE. Unthread answers with
// fields nobody selected, a title among them; a field that is not here does not get past the
// decoder. Adding one is a decision about what of a ticket the store may hold.
type conversation struct {
	ID               string `json:"id"`
	Number           int    `json:"friendlyId"`
	Status           string `json:"status"`
	Priority         *int   `json:"priority"`
	AssignedToUserID string `json:"assignedToUserId"`
	CustomerID       string `json:"customerId"`
	ProjectID        string `json:"projectId"` // read to check the row, and not reflected
	SourceType       string `json:"sourceType"`
	CreatedAt        string `json:"createdAt"`
	ClosedAt         string `json:"closedAt"`
	RespondedAt      string `json:"respondedAt"`
	StatusUpdatedAt  string `json:"statusUpdatedAt"`
	LatestMessage    struct {
		Timestamp string `json:"timestamp"`
	} `json:"latestMessage"`
	TriageThreads []triageThread `json:"triageThreads"`
	UpdatedAt     string         `json:"updatedAt"` // says when to read the messages again; not reflected

	facts messageFacts // from its messages, for one that is not closed
}

// badTime names a time of the row that is not one, or nothing. They are reflected as Unthread
// writes them, so this is what keeps anything else out of the fields a rule compares.
func (c conversation) badTime() string {
	for _, t := range []struct{ field, value string }{
		{"createdAt", c.CreatedAt}, {"closedAt", c.ClosedAt}, {"respondedAt", c.RespondedAt},
		{"statusUpdatedAt", c.StatusUpdatedAt}, {"latestMessage.timestamp", c.LatestMessage.Timestamp},
	} {
		if t.value == "" {
			continue
		}
		if !isTime(t.value) {
			return t.field
		}
	}
	return ""
}

func isTime(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

type triageThread struct {
	ChannelID string `json:"channelId"`
	TS        string `json:"ts"`
	CreatedAt string `json:"createdAt"`
}

// selected is the fields every request asks for: conversation's, as Unthread spells a path.
// `triageThreads` alone comes back null under `select`, so its fields are named one by one.
var selected = []string{
	"id", "friendlyId", "status", "priority", "assignedToUserId", "customerId",
	"projectId", "sourceType", "createdAt", "closedAt", "respondedAt",
	"statusUpdatedAt", "latestMessage.timestamp", "triageThreads.channelId",
	"triageThreads.ts", "triageThreads.createdAt", "updatedAt",
}

// triage is the thread the ticket is worked in: the earliest of those Unthread made, so a later
// one does not move the node. Nil until there is one.
func (c conversation) triage() *triageThread {
	var first *triageThread
	for i := range c.TriageThreads {
		t := &c.TriageThreads[i]
		if t.ChannelID == "" || t.TS == "" {
			continue
		}
		if first == nil || t.before(first) {
			first = t
		}
	}
	return first
}

// before orders two threads by when they were made; one that does not say sorts last, and the
// thread's own ts settles a tie, so two passes choose alike.
func (t *triageThread) before(o *triageThread) bool {
	a, aerr := time.Parse(time.RFC3339, t.CreatedAt)
	b, berr := time.Parse(time.RFC3339, o.CreatedAt)
	switch {
	case (aerr == nil) != (berr == nil):
		return aerr == nil
	case aerr == nil && !a.Equal(b):
		return a.Before(b)
	}
	return t.TS < o.TS
}

type condition struct {
	Field    string `json:"field"`
	Operator string `json:"operator"`
	Value    string `json:"value"`
}

type listRequest struct {
	Limit      int         `json:"limit"`
	Select     []string    `json:"select"`
	Where      []condition `json:"where,omitempty"`
	Order      []string    `json:"order,omitempty"`
	Descending bool        `json:"descending,omitempty"`
	Cursor     string      `json:"cursor,omitempty"`
}

type listPage[T any] struct {
	Data       []T  `json:"data"`
	TotalCount *int `json:"totalCount"`
	Cursors    struct {
		HasNext bool   `json:"hasNext"`
		Next    string `json:"next"`
	} `json:"cursors"`
}

// refusal is an answer that is not 200, as its status code.
type refusal int

func (r refusal) Error() string {
	if r == http.StatusTooManyRequests {
		return "rate limited (429)"
	}
	return fmt.Sprintf("unthread answered %d %s", int(r), http.StatusText(int(r)))
}

// noAnswer is a call that got no list back: nothing at all, or something that is not one.
type noAnswer struct{ error }

func (n noAnswer) Unwrap() error { return n.error }

// list asks for one page of the list at path.
//
// NO ERROR HERE SAYS WHAT THE ANSWER SAID. A body can hold a ticket's words, and an error is
// logged and recorded on the registration, which is in the store. So a refusal is its status
// code, in this package's words rather than the server's, and an answer that does not decode is
// which field did not.
func list[T any](ctx context.Context, a *api, path string, q listRequest) (listPage[T], error) {
	var none listPage[T]
	body, err := json.Marshal(q)
	if err != nil {
		return none, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+path, bytes.NewReader(body))
	if err != nil {
		return none, err
	}
	req.Header.Set("X-Api-Key", a.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.cl.Do(req)
	if err != nil {
		return none, noAnswer{err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return none, refusal(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return none, noAnswer{fmt.Errorf("reading the answer: %w", err)}
	}
	var page listPage[T]
	if err := json.Unmarshal(raw, &page); err != nil {
		var typ *json.UnmarshalTypeError
		if errors.As(err, &typ) {
			return none, fmt.Errorf("undecodable answer: %q is not a %s", typ.Field, typ.Type)
		}
		return none, noAnswer{errors.New("undecodable answer: not the JSON of a list")}
	}
	if page.TotalCount == nil || page.Data == nil {
		return none, noAnswer{errors.New("the answer is no list: it has no data or no totalCount")}
	}
	return page, nil
}

// readOpen reads every conversation of a project that is not closed, TO EXHAUSTION, and the cap
// is an error rather than a truncation: the answer is covered complete, and a partial list under
// a complete cover tombstones what it merely failed to read.
func (a *api) readOpen(ctx context.Context, project string, max int) ([]conversation, error) {
	return a.read(ctx, project, 0, max, listRequest{
		Limit: a.pageSize,
		Where: []condition{{"projectId", "==", project}, {"status", "!=", closedStatus}},
		// Said, rather than left to Unthread's default: pages are only whole over a fixed order.
		Order: []string{"id"},
	}, func(c conversation) error {
		if c.Status == closedStatus {
			return fmt.Errorf("conversation %d is closed, and those that are not were asked for", c.Number)
		}
		return nil
	})
}

// readClosed reads the `window` most recently closed conversations of a project.
func (a *api) readClosed(ctx context.Context, project string, window int) ([]conversation, error) {
	// The order is checked because Unthread ignores an order it does not know: the window would
	// then be an arbitrary `window` of the closed, and tombstones would come and go every pass.
	// One with no closedAt sorts last, where Unthread puts a null.
	var last *time.Time
	undated := false
	return a.read(ctx, project, window, 0, listRequest{
		Limit:      min(a.pageSize, window),
		Where:      []condition{{"projectId", "==", project}, {"status", "==", closedStatus}},
		Order:      []string{"closedAt", "id"},
		Descending: true,
	}, func(c conversation) error {
		if c.Status != closedStatus {
			return fmt.Errorf("conversation %d is not closed, and the closed were asked for", c.Number)
		}
		if c.ClosedAt == "" {
			undated = true
			return nil
		}
		at, _ := time.Parse(time.RFC3339, c.ClosedAt) // a time: read has checked every row's
		if undated || last != nil && at.After(*last) {
			return fmt.Errorf("conversation %d is out of order: the most recently closed were asked for first", c.Number)
		}
		last = &at
		return nil
	})
}

// read pages through one list: to its end, or to `window` rows where that is set. More than
// `max` in all, where that is set, is an error before the rest is read.
//
// EVERY ROW IS CHECKED, SINCE UNTHREAD IGNORES WHAT IT DOES NOT KNOW: a `where` field it has no
// name for is answered with 200 and every row there is. So a filter that stopped being applied
// shows nowhere but in the rows — another customer's project among them — and one row that
// should not be here fails the read.
func (a *api) read(ctx context.Context, project string, window, max int, q listRequest, check func(conversation) error) ([]conversation, error) {
	q.Select = selected
	var rows []conversation
	seen := map[int]bool{}
	total := 0
	for first := true; ; first = false {
		page, err := list[conversation](ctx, a, "/conversations/list", q)
		if err != nil {
			return nil, err
		}
		if first {
			total = *page.TotalCount
			if max > 0 && total > max {
				return nil, fmt.Errorf("%d conversations, and the most this source reads is %d: "+
					"a source must answer completely for what it covers, so raise the cap (-max-open)", total, max)
			}
		}
		for _, c := range page.Data {
			switch {
			case c.Number <= 0 || c.ID == "" || c.Status == "":
				return nil, errors.New("a row has no number, no id or no status")
			case !strings.EqualFold(c.ProjectID, project):
				return nil, fmt.Errorf("conversation %d is of another project: the filter was not applied", c.Number)
			case seen[c.Number]:
				return nil, fmt.Errorf("conversation %d was answered twice: the set changed under the paging", c.Number)
			}
			if field := c.badTime(); field != "" {
				return nil, fmt.Errorf("conversation %d has a %s that is no time", c.Number, field)
			}
			if err := check(c); err != nil {
				return nil, err
			}
			seen[c.Number] = true
			rows = append(rows, c)
		}
		if window > 0 && len(rows) >= window {
			return rows[:window], nil
		}
		if !page.Cursors.HasNext || len(rows) > total {
			break
		}
		if len(page.Data) == 0 || page.Cursors.Next == "" {
			return nil, errors.New("the answer says there is a next page and does not lead to one")
		}
		q.Cursor = page.Cursors.Next
	}
	if len(rows) != total {
		return nil, fmt.Errorf("read %d conversations of %d: the set changed under the paging", len(rows), total)
	}
	return rows, nil
}
