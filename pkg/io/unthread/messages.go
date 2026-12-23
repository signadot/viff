package unthread

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// What the list of conversations does not say of a ticket is in its messages: that one was
// deleted, and who wrote the newest that was not. Reading them is a call per ticket, so it is made
// for a ticket that is not closed, and only where there is reason to (messageCache).

// message is a row of a conversation's messages, and the whole of what is kept of one. `text` is
// not asked for; `htmlContent` and `resolvedContent` come unasked, and are dropped by not being
// here.
type message struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversationId"` // read to check the row
	Timestamp      string `json:"timestamp"`
	DeletedAt      string `json:"deletedAt"`
	IsExternal     *bool  `json:"isExternal"`
	IsPrivateNote  bool   `json:"isPrivateNote"`
}

var selectedOfMessage = []string{
	"id", "conversationId", "timestamp", "deletedAt", "isExternal", "isPrivateNote",
}

// messageFacts is what a ticket's messages come to. The times are Unthread's own strings, so a
// pass that reads the same messages again says the same thing.
type messageFacts struct {
	// DeletedAt is when the newest deletion was made, "" for none.
	DeletedAt string
	// StandingAt is when the newest message that is not deleted was written, "" where none is
	// left, and StandingExternal what Unthread marks that message, nil where it does not say.
	StandingAt       string
	StandingExternal *bool
}

// factsOf reads the messages, in any order. A private note is staff talking among themselves: it
// is neither an answer nor, deleted, something the customer took back.
func factsOf(ms []message) messageFacts {
	var f messageFacts
	var standing *message
	for i := range ms {
		m := &ms[i]
		switch {
		case m.IsPrivateNote:
		case m.DeletedAt != "":
			if f.DeletedAt == "" || later(m.DeletedAt, f.DeletedAt) {
				f.DeletedAt = m.DeletedAt
			}
		case standing == nil || later(m.Timestamp, standing.Timestamp) ||
			!later(standing.Timestamp, m.Timestamp) && m.ID > standing.ID: // a tie, settled alike each pass
			standing = m
		}
	}
	if standing != nil {
		f.StandingAt, f.StandingExternal = standing.Timestamp, standing.IsExternal
	}
	return f
}

// later compares two times that have been checked to be times.
func later(a, b string) bool {
	at, _ := time.Parse(time.RFC3339, a)
	bt, _ := time.Parse(time.RFC3339, b)
	return at.After(bt)
}

// readMessages reads every message of one conversation, each row checked as a conversation's is.
func (a *api) readMessages(ctx context.Context, conversation string) ([]message, error) {
	q := listRequest{
		Limit: a.pageSize, Select: selectedOfMessage, Order: []string{"timestamp", "id"},
	}
	var rows []message
	seen := map[string]bool{}
	total := 0
	for first := true; ; first = false {
		page, err := list[message](ctx, a, "/conversations/"+url.PathEscape(conversation)+"/messages/list", q)
		if err != nil {
			return nil, err
		}
		if first {
			total = *page.TotalCount
		}
		for _, m := range page.Data {
			switch {
			case m.ID == "":
				return nil, errors.New("a message has no id")
			case !strings.EqualFold(m.ConversationID, conversation):
				return nil, errors.New("a message is of another conversation")
			case seen[m.ID]:
				return nil, errors.New("a message was answered twice: the set changed under the paging")
			case !isTime(m.Timestamp):
				return nil, errors.New("a message has a timestamp that is no time")
			case m.DeletedAt != "" && !isTime(m.DeletedAt):
				return nil, errors.New("a message has a deletedAt that is no time")
			}
			seen[m.ID] = true
			rows = append(rows, m)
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
		return nil, fmt.Errorf("read %d messages of %d: the set changed under the paging", len(rows), total)
	}
	return rows, nil
}

// How the messages are read: this many tickets at once; a pass gives up at this many that got no
// answer; a ticket whose failures reach this many costs only itself; and one whose messages are not
// to be had is asked about again after this long.
const (
	messageReads     = 4
	messageFailures  = 5
	ticketFailures   = 3
	messageRetryWait = 10 * time.Minute
)

// messageCache is what was last read of each open ticket's messages, and what says it still holds.
//
// A TICKET IS READ AGAIN WHEN ITS `updatedAt` MOVED, which Unthread moves when a message is
// written or deleted. It was seen NOT to move it when one is edited, so nobody has promised that it
// moves for everything: a ticket is read again after `reread` too, and a deletion that moved
// nothing is late rather than never seen.
//
// It is memory and no more. A restart reads every open ticket once and says the same, since the
// facts are Unthread's and not a comparison with what was here before.
type messageCache struct {
	reread time.Duration
	mu     sync.Mutex
	read   map[string]map[string]*cachedFacts // by project, then by conversation id
}

type cachedFacts struct {
	updatedAt, latest string // the conversation's, as the list had them
	until             time.Time
	facts             messageFacts

	kept     bool // it was read whole once
	failures int  // the reads that failed, and were the ticket's own, since one did not
	behind   bool // the last read did not reach the list's latest message
}

func newMessageCache(reread time.Duration) *messageCache {
	return &messageCache{reread: reread, read: map[string]map[string]*cachedFacts{}}
}

func (e *cachedFacts) isOf(c conversation) bool {
	return c.UpdatedAt != "" && e.updatedAt == c.UpdatedAt && e.latest == c.LatestMessage.Timestamp
}

// entry is a ticket's, made where there is none. The caller holds mu.
func (mc *messageCache) entry(project, id string) *cachedFacts {
	of := mc.read[project]
	if of == nil {
		of = map[string]*cachedFacts{}
		mc.read[project] = of
	}
	if of[id] == nil {
		of[id] = &cachedFacts{}
	}
	return of[id]
}

// hold keeps facts for a ticket as the list has it now. The caller holds mu.
func (e *cachedFacts) hold(c conversation, f messageFacts, keep time.Duration) {
	e.updatedAt, e.latest, e.facts = c.UpdatedAt, c.LatestMessage.Timestamp, f
	e.until = time.Now().Add(keep)
}

func (mc *messageCache) get(project string, c conversation) (messageFacts, bool) {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	e := mc.read[project][c.ID]
	if e == nil || !e.isOf(c) || !time.Now().Before(e.until) {
		return messageFacts{}, false
	}
	return e.facts, true
}

// put keeps what was read, for `reread`. The first read of a ticket is kept for some part of it, so
// that the tickets read together at a start are not read together ever after.
func (mc *messageCache) put(project string, c conversation, f messageFacts) {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	e := mc.entry(project, c.ID)
	keep := mc.reread
	if !e.kept {
		keep = 1 + rand.N(mc.reread)
	}
	e.hold(c, f, keep)
	e.kept, e.failures, e.behind = true, 0, false
}

// putBehind is put for messages that do not reach the list's latest. That is read again on the next
// pass, which is when a message that was on its way is there. One that is still missing then may
// never come, so the ticket is asked about no more often than the wait, and the log says so.
func (mc *messageCache) putBehind(project string, c conversation, f messageFacts) {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	e := mc.entry(project, c.ID)
	keep := time.Duration(0)
	if e.behind && e.isOf(c) {
		keep = mc.wait()
		log.Printf("unthread: the messages of conversation %d do not hold the one the list calls "+
			"the latest: who wrote it is left out, and they are read again in %s", c.Number, keep)
	}
	e.hold(c, f, keep)
	e.failures, e.behind = 0, true
}

// readable picks one of the tickets given whose messages were read when last asked for, if any was.
// Any one, so that a pass after this does not lean on the same ticket.
func (mc *messageCache) readable(project string, of []conversation) (conversation, bool) {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	for _, i := range rand.Perm(len(of)) {
		if e := mc.read[project][of[i].ID]; e != nil && e.kept && e.failures == 0 {
			return of[i], true
		}
	}
	return conversation{}, false
}

// givenUp says whether a ticket's node already goes without what its messages say.
func (mc *messageCache) givenUp(project string, c conversation) bool {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	e := mc.read[project][c.ID]
	return e != nil && e.failures >= ticketFailures
}

// failed counts a failure that is the ticket's own, and says whether that is now the ticket's to
// bear: its node goes without what they say, and the pass without waiting for it.
func (mc *messageCache) failed(project string, c conversation, err error) bool {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	e := mc.entry(project, c.ID)
	e.failures++
	if e.failures < ticketFailures {
		return false
	}
	keep := mc.wait()
	e.hold(c, messageFacts{}, keep)
	log.Printf("unthread: the messages of conversation %d could not be read, %d times now: what they "+
		"say is left out of its node, and they are read again in %s: %v", c.Number, e.failures, keep, err)
	return true
}

func (mc *messageCache) wait() time.Duration { return min(messageRetryWait, mc.reread) }

// keepOnly forgets the tickets of a project that are no longer open.
func (mc *messageCache) keepOnly(project string, open []conversation) {
	still := make(map[string]bool, len(open))
	for _, c := range open {
		still[c.ID] = true
	}
	mc.mu.Lock()
	defer mc.mu.Unlock()
	for id := range mc.read[project] {
		if !still[id] {
			delete(mc.read[project], id)
		}
	}
}

// addFacts puts on each open ticket what its messages come to, reading those the cache does not
// answer for.
//
// A TICKET THAT CANNOT BE READ FAILS THE PASS, TWICE, AND THEN COSTS ONLY ITSELF. Most failures are
// gone a minute later, and a pass that waits for them writes nothing it would take back. But one
// ticket whose messages are never to be had must not hold every other's news for as long as it is
// open.
//
// AN OUTAGE COSTS NO TICKET ANYTHING, however long it is: the passes fail, and the nodes stand as
// they were. So no answer (outage) is counted against a ticket only where another's messages are
// answered in the same pass, and a refusal of the key or its rate (everyTickets) never is. An
// answer that is wrong in itself is about the ticket, whoever else has one.
//
// The rest are read all the same, until messageFailures got no answer, and what was read is kept:
// the next pass asks only for what this one did not get. That is what brings a large project in
// after a start.
func (u *Unthread) addFacts(ctx context.Context, project string, open []conversation) error {
	u.messages.keepOnly(project, open)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	type failure struct {
		of  *conversation
		err error
	}
	var (
		wg         sync.WaitGroup
		mu         sync.Mutex
		failures   []failure
		unanswered int
		answered   bool // for one ticket at least
		remembered []conversation
	)
	slots := make(chan struct{}, messageReads)
	for i := range open {
		c := &open[i]
		if f, ok := u.messages.get(project, *c); ok {
			c.facts = f
			remembered = append(remembered, *c)
			continue
		}
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			ms, err := u.api.readMessages(ctx, c.ID)
			if err == nil {
				u.learn(project, c, ms)
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				answered = true
			case ctx.Err() != nil: // called off, which says nothing of this ticket
			case everyTickets(err):
				cancel(messagesOf(c, err))
			default:
				failures = append(failures, failure{c, err})
				if outage(err) && !u.messages.givenUp(project, *c) {
					if unanswered++; unanswered >= messageFailures {
						cancel(messagesOf(c, err))
					}
				}
			}
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if unanswered > 0 && !answered {
		// Nothing read in this pass was answered, and the rest came from memory. One of THOSE,
		// asked for again, tells a ticket that cannot be read from an outage. One that failed
		// just now would only say so again.
		if c, ok := u.messages.readable(project, remembered); ok {
			_, err := u.api.readMessages(ctx, c.ID)
			answered = err == nil
		}
	}
	var held error
	for _, f := range failures {
		own := !outage(f.err) || answered || u.messages.givenUp(project, *f.of)
		if !(own && u.messages.failed(project, *f.of, f.err)) && held == nil {
			held = messagesOf(f.of, f.err)
		}
	}
	return held
}

func messagesOf(c *conversation, err error) error {
	return fmt.Errorf("the messages of conversation %d: %w", c.Number, err)
}

// learn puts on a ticket what its messages come to, and keeps it.
func (u *Unthread) learn(project string, c *conversation, ms []message) {
	c.facts = factsOf(ms)
	if holdsLatest(ms, c.LatestMessage.Timestamp) {
		u.messages.put(project, *c, c.facts)
		return
	}
	// The two are separate calls, so a message can be in the list's answer and not yet in this
	// one. It stands, and its writer is not known.
	c.facts.StandingAt, c.facts.StandingExternal = c.LatestMessage.Timestamp, nil
	u.messages.putBehind(project, *c, c.facts)
}

// outage says whether an error is Unthread not answering, rather than what it answered.
func outage(err error) bool {
	var r refusal
	if errors.As(err, &r) {
		return r >= 500 || r == http.StatusRequestTimeout
	}
	var n noAnswer
	return errors.As(err, &n)
}

// everyTickets says whether a refusal is of the key or of its rate, and so of every ticket alike.
func everyTickets(err error) bool {
	var r refusal
	return errors.As(err, &r) && (r == http.StatusTooManyRequests ||
		r == http.StatusUnauthorized || r == http.StatusForbidden)
}

// holdsLatest says whether the messages reach as far as the one the list calls the latest.
func holdsLatest(ms []message, latest string) bool {
	if latest == "" {
		return true
	}
	for _, m := range ms {
		if !later(latest, m.Timestamp) {
			return true
		}
	}
	return false
}
