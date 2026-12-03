package queue

import (
	"context"
	"fmt"
	"sort"
	"time"

	"go.viff.dev/viff/pkg/entity"
)

// Queue is the processor: the system's, one request at a time, in order.
type Queue struct {
	System entity.Store
	// Check is everything a charter change is checked for besides its shape, whether its
	// caller may make it included: a function of the request, the heads as they stand and as
	// the request would leave them, and what the store says. An error rejects the request,
	// with the error as the reason, whatever the error is: a check that fails the same way
	// every time must not hold the queue. Nil checks nothing.
	Check func(Checking) error
	// Behind is the engine's side of pacing: whether the engine is behind, and how far, in
	// words. An apply is not taken up while it is. It is read and decides nothing: it is no
	// condition of any commit. Nil is an engine that is never behind.
	Behind func() (behind bool, how string)
}

// Checking is what a check is given.
type Checking struct {
	N       int64
	By      string // who asked
	Request Request
	Heads   map[string]Head // as they stand
	After   map[string]Head // as the request would leave them: those it changes, and the rest
	Store   entity.Store    // the system's
}

// Step processes the next request, if there is one and it need not wait, in one commit. did
// says a request was answered, and n which; waiting says why the next one was not taken up.
// A commit that does not land was another processor's to make and is made: nothing is done,
// and the next Step reads how far the queue has got.
func (q *Queue) Step() (n int64, did bool, waiting string, err error) {
	done, err := Processed(q.System)
	if err != nil {
		return 0, false, "", err
	}
	n = done + 1
	req, answer, ok, err := request(q.System, n)
	if err != nil || !ok {
		return n, false, "", err
	}
	if answer != nil {
		// Answered since `processed` was read, by another processor: one commit writes both,
		// and the next Step reads both again.
		return n, false, "", nil
	}
	if req.Kind == Apply && q.Behind != nil {
		if behind, how := q.Behind(); behind {
			return n, false, "waiting for the engine: " + how, nil
		}
	}
	c, err := q.decide(n, req)
	if err != nil {
		return n, false, "", err
	}
	committed, _, err := q.System.Write(c.write(n, done))
	return n, committed && err == nil, "", err
}

// commit is the one commit that answers a request: the heads it changes, the marks it places,
// its answer, and the conditions besides `processed`.
type commit struct {
	answer Answer
	at     string // the request's address, where a rejection is said
	heads  map[string]entity.Obj
	marks  []Rev
	when   []entity.Require
}

// decide reads what stands and works out request n's commit. An error is the store not
// answering, and the request is asked about again; a request that fails is a commit.
func (q *Queue) decide(n int64, req Request) (*commit, error) {
	by, err := entity.OwnerOf(q.System, requestRef(n))
	if err != nil {
		return nil, err
	}
	hs, err := Heads(q.System)
	if err != nil {
		return nil, err
	}
	gone, err := cancelled(q.System)
	if err != nil {
		return nil, err
	}
	c := &commit{at: req.At, heads: map[string]entity.Obj{}}
	after := map[string]Head{}
	for at, h := range hs {
		after[at] = h
	}
	reject := func(err error) (*commit, error) {
		return &commit{at: req.At, answer: Answer{Outcome: Rejected, Why: err.Error()}}, nil
	}
	// read is the cancel mark of a revision a head names, as a condition of the commit: what
	// the request does about the rule depends on it.
	read := func(rev Rev) bool {
		c.when = append(c.when, entity.Require{At: rev.mark().At(), Absent: !gone[rev], Pattern: present(gone[rev])})
		return gone[rev]
	}
	switch req.Kind {
	case Apply:
		for at, ch := range req.Charters {
			h := hs[at]
			rules, levels := entity.Obj{}, entity.Obj{}
			next := Head{Rules: map[string]int64{}, Levels: map[string]entity.Payload{}, Declare: h.Declare, Revision: n,
				LastError: h.LastError, LastErrorRevision: h.LastErrorRevision}
			for name, content := range ch.Rules {
				keep := false
				if r, stands := h.Rules[name]; stands {
					was := Rev{At: at, Rule: name, N: r}
					// Unchanged is the same content and the same owner, and a cancelled
					// revision does not count as there.
					if !read(was) {
						old, owner, ok, err := Content(q.System, was)
						if err != nil {
							return nil, err
						}
						keep = ok && owner == by && entity.Equal(old, content)
					}
					if keep {
						next.Rules[name] = r
					}
				}
				if !keep {
					rules[name], next.Rules[name] = n, n
				}
			}
			for name, content := range ch.Levels {
				levels[name], next.Levels[name] = entity.Raw(content), content
			}
			for name, r := range h.Rules {
				if _, said := ch.Rules[name]; said {
					continue
				}
				if req.Prune {
					rules[name] = entity.Removed()
				} else {
					next.Rules[name] = r
				}
			}
			for name, l := range h.Levels {
				if _, said := ch.Levels[name]; said {
					continue
				}
				if req.Prune {
					levels[name] = entity.Removed()
				} else {
					next.Levels[name] = l
				}
			}
			head := entity.Obj{"rules": rules, "levels": levels, "revision": n}
			if ch.Declare != nil {
				head["declare"], next.Declare = entity.Raw(ch.Declare), ch.Declare
			}
			c.heads[at], after[at] = head, next
		}
		if req.Prune {
			for at, h := range hs {
				if _, said := req.Charters[at]; said || !under(at, req.At) {
					continue
				}
				c.heads[at], after[at] = emptied(h, n), Head{Revision: n, LastError: h.LastError, LastErrorRevision: h.LastErrorRevision}
			}
		}
	case Remove:
		h, ok := hs[req.At]
		_, rule := h.Rules[req.Rule]
		_, level := h.Levels[req.Level]
		switch {
		case !ok:
			return reject(fmt.Errorf("no charter is installed at %q", req.At))
		case req.Rule != "" && !rule:
			return reject(fmt.Errorf("the charter at %q has no rule %q", req.At, req.Rule))
		case req.Level != "" && !level:
			return reject(fmt.Errorf("the charter at %q has no level %q", req.At, req.Level))
		}
		next := h
		next.Revision = n
		next.Rules, next.Levels = map[string]int64{}, map[string]entity.Payload{}
		for name, r := range h.Rules {
			if name != req.Rule {
				next.Rules[name] = r
			}
		}
		for name, l := range h.Levels {
			if name != req.Level {
				next.Levels[name] = l
			}
		}
		head := entity.Obj{"revision": n}
		if req.Rule != "" {
			head["rules"] = entity.Obj{req.Rule: entity.Removed()}
		} else {
			head["levels"] = entity.Obj{req.Level: entity.Removed()}
		}
		c.heads[req.At], after[req.At] = head, next
	case Uninstall:
		for at, h := range hs {
			if !under(at, req.At) {
				continue
			}
			if req.Cancel {
				for name, r := range h.Rules {
					// Every revision that stood there: one cancelled already stays so, and is
					// read as it is, so that the marks placed are the ones this commit found
					// missing.
					if rev := (Rev{At: at, Rule: name, N: r}); !read(rev) {
						c.marks = append(c.marks, rev)
					}
				}
			}
			c.heads[at], after[at] = emptied(h, n), Head{Revision: n, LastError: h.LastError, LastErrorRevision: h.LastErrorRevision}
		}
	default:
		return reject(fmt.Errorf("%q is not a kind of charter request", req.Kind))
	}
	if q.Check != nil {
		if err := q.Check(Checking{N: n, By: by, Request: req, Heads: hs, After: after, Store: q.System}); err != nil {
			return reject(err)
		}
	}
	c.answer = Answer{Outcome: Applied}
	return c, nil
}

func present(is bool) entity.Payload {
	if is {
		return entity.Present()
	}
	return nil
}

// emptied is a head with nothing in it, as an uninstall or a prune leaves it.
func emptied(h Head, n int64) entity.Obj {
	rules, levels := entity.Obj{}, entity.Obj{}
	for name := range h.Rules {
		rules[name] = entity.Removed()
	}
	for name := range h.Levels {
		levels[name] = entity.Removed()
	}
	return entity.Obj{"rules": rules, "levels": levels, "declare": entity.Removed(), "revision": n}
}

// write is the commit as one write at the root: every head the request changes, the marks,
// the request's answer, and `processed` become n, if `processed` is still done and every
// cancel mark read is as it was read. A rejection changes no head's rules, levels or
// declaration: it says why on the charter at the request's address.
func (c *commit) write(n, done int64) entity.Write {
	answer := entity.Obj{"outcome": string(c.answer.Outcome)}
	hs, marks := entity.Obj{}, entity.Obj{}
	if c.answer.Outcome == Rejected {
		answer["why"] = c.answer.Why
		hs[key(c.at)] = entity.Obj{"lastError": c.answer.Why, "lastErrorRevision": n}
	} else {
		for at, h := range c.heads {
			hs[key(at)] = h
		}
		for _, rev := range c.marks {
			byN, _ := marks[seg(rev.N)].(entity.Obj)
			if byN == nil {
				byN = entity.Obj{}
				marks[seg(rev.N)] = byN
			}
			byAt, _ := byN[key(rev.At)].(entity.Obj)
			if byAt == nil {
				byAt = entity.Obj{}
				byN[key(rev.At)] = byAt
			}
			byAt[rev.Rule] = entity.Obj{"by": "request " + seg(n)}
		}
	}
	trigger := entity.Obj{
		"queue":   entity.Obj{"processed": n},
		"request": entity.Obj{seg(n): entity.Obj{"answer": answer}},
		"head":    hs,
	}
	if len(marks) > 0 {
		trigger["cancel"] = marks
	}
	when := append([]entity.Require{{At: queueRef.At(), Pattern: entity.Obj{"processed": done}.Payload()}}, c.when...)
	return entity.Write{At: entity.Path{}, Value: entity.Obj{entity.ViffRoot: entity.Obj{"trigger": trigger}}.Payload(), When: when}
}

// Run processes the queue until ctx ends: each request as it can be taken up, and then the
// next. After a restart it carries on from `processed`, which is all it keeps.
func (q *Queue) Run(ctx context.Context, idle time.Duration) error {
	if err := Init(q.System); err != nil {
		return err
	}
	for {
		_, did, _, err := q.Step()
		if did && err == nil {
			continue
		}
		// Nothing to do, waiting for the engine, the store not answering, or a commit another
		// processor made: asked again after a pause. The pause decides nothing.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(idle):
		}
	}
}

// Wait holds until request n is answered, and answers what it was.
func Wait(ctx context.Context, s entity.Store, n int64, poll time.Duration) (Answer, error) {
	for {
		a, ok, err := Answered(s, n)
		if err != nil || ok {
			return a, err
		}
		select {
		case <-ctx.Done():
			return Answer{}, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// Pending is a request not processed yet.
type Pending struct {
	N    int64
	Kind Kind
	At   string
	By   string
}

// Report is what `viff c` says of the charter at an address.
type Report struct {
	Head
	// Cancelled is the rules whose revision the head names is cancelled: they do not stand.
	Cancelled []string
	// Pending is the requests not yet processed that name the address or one above it, in
	// order: those that may change this charter when the queue reaches them.
	Pending []Pending
	// Waiting says why the queue's next request is not being taken up, where it is not.
	Waiting string
}

// Report reads what stands for the charter at an address.
func (q *Queue) Report(at string) (Report, error) {
	hs, err := Heads(q.System)
	if err != nil {
		return Report{}, err
	}
	out := Report{Head: hs[at]}
	gone, err := cancelled(q.System)
	if err != nil {
		return Report{}, err
	}
	for rule, n := range out.Rules {
		if gone[Rev{At: at, Rule: rule, N: n}] {
			out.Cancelled = append(out.Cancelled, rule)
		}
	}
	sort.Strings(out.Cancelled)
	done, err := Processed(q.System)
	if err != nil {
		return Report{}, err
	}
	for n := done + 1; ; n++ {
		req, _, ok, err := request(q.System, n)
		if err != nil {
			return Report{}, err
		}
		if !ok {
			break
		}
		if n == done+1 && req.Kind == Apply && q.Behind != nil {
			if behind, how := q.Behind(); behind {
				out.Waiting = "waiting for the engine: " + how
			}
		}
		if !under(at, req.At) {
			continue
		}
		by, err := entity.OwnerOf(q.System, requestRef(n))
		if err != nil {
			return Report{}, err
		}
		out.Pending = append(out.Pending, Pending{N: n, Kind: req.Kind, At: req.At, By: by})
	}
	return out, nil
}
