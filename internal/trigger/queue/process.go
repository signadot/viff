package queue

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/match"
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
	// Beside is what else the commit that applies a request writes: what a charter arranges
	// outside the heads, which is to stand exactly while the charter does (its schedules'
	// records, what its outboxes hold out). It is asked once the check has passed, and what
	// it answers lands with the request's commit or not at all. An error rejects the request,
	// as a check's does. It writes nothing under the queue's own places. Nil writes nothing.
	Beside func(Checking) (Beside, error)
	// Pace is the engine's side of pacing: how far it has looked and how much it has to do. An
	// apply waits on it (wait). It is read and decides nothing: it is no condition of any
	// commit, and nothing of it is kept. Nil is an engine nothing waits for.
	Pace func() Pace
	// Unit is how long an apply waits for each firing the engine could step, and Cap the
	// longest it waits for them: DefaultUnit and DefaultCap where zero.
	Unit, Cap time.Duration
	// Now is the clock: time.Now if nil.
	Now func() time.Time

	mu    sync.Mutex
	last  int64     // the commit the engine is to have looked at: the last apply's, or the head when this processor began
	lastN int64     // the request whose firings an apply waits for: the last apply's, or the one before the front when this processor began
	front int64     // the request at the front of the queue when last asked about
	since time.Time // since when it has been
}

// Beside is what a request's commit writes besides the heads.
type Beside struct {
	// Write is a tree from the root, merged into the commit's one write.
	Write entity.Obj
	// When are conditions of the commit, besides its own: what Write was worked out from.
	// One that does not hold is a commit that does not land, and the request is decided
	// again.
	When []entity.Require
	// Landed is called once the commit has landed, by the processor that made it. It is for
	// what is kept in memory only: a crash before it loses nothing a start does not rebuild.
	Landed func()
	// Pruned is what Write removes because a pruning request leaves it out, by the address it
	// stood at, each named with its kind ("schedule often"). It is said in the request's
	// answer beside what the queue itself pruned.
	Pruned map[string][]string
}

// Pruned is what a pruning request took out at one address: what it Removed from a charter the
// request still gives, or the whole charter, Uninstalled.
type Pruned struct {
	At          string
	Removed     []string // each with its kind: "rule extra", "level spare"
	Uninstalled bool
}

// Pace is what the engine says of itself, as of the end of its last round.
type Pace struct {
	// Looked is the commit up to which it has looked for matches.
	Looked int64
	// Steppable is how many firings it could step: those that took a step in its last round,
	// those the round did not reach, and the rules yet to look after a gap in history. A
	// firing waiting on something named (a task, an answer, a lift, a write refused) is none.
	Steppable int
	// Of is how many of those are firings of the revisions request n made stand. An apply
	// waits for these of the last apply and for no others: firings of rules that stood
	// before it are not what it set off, and a source that keeps them coming would hold
	// every charter request.
	Of func(n int64) int
}

// How long an apply waits for each firing the engine could step, and at most.
const (
	DefaultUnit = 10 * time.Millisecond
	DefaultCap  = 30 * time.Second
)

// wait says why request n, the next, is not taken up yet, or "". Only an apply waits, since
// only an apply can make a rule stand and set off a storm of firings:
//
//   - until the engine has looked at the last apply's commit, so what that one set off is
//     counted. An engine looks at every commit in the end, so this does not last;
//   - and then until the request has been at the front of the queue for Unit for each firing
//     of the last apply's revisions the engine could step now, at most Cap. That is asked again each time, so it shortens
//     as the engine works through them; and it is finite whatever the engine does, so rules
//     that set each other off for ever hold the queue for no longer than they are many.
func (q *Queue) wait(n int64, req Request) string {
	if req.Kind != Apply || q.Pace == nil {
		return ""
	}
	now := time.Now
	if q.Now != nil {
		now = q.Now
	}
	unit, most := q.Unit, q.Cap
	if unit == 0 {
		unit = DefaultUnit
	}
	if most == 0 {
		most = DefaultCap
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.last == 0 {
		q.last = q.System.(interface{ Rev() int64 }).Rev()
	}
	if q.front != n {
		q.front, q.since = n, now()
	}
	if q.lastN == 0 {
		q.lastN = n - 1
	}
	p := q.Pace()
	if p.Looked < q.last {
		return fmt.Sprintf("waiting for the engine: it has looked up to commit %d of %d", p.Looked, q.last)
	}
	set := 0
	if p.Of != nil {
		set = p.Of(q.lastN)
	}
	if rest := min(most, unit*time.Duration(set)) - now().Sub(q.since); rest > 0 {
		return fmt.Sprintf("waiting for the engine: %d firings of the last charter applied that it could step now; taken up in %s at most", set, rest.Round(time.Millisecond))
	}
	return ""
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
	if why := q.wait(n, req); why != "" {
		return n, false, why, nil
	}
	c, err := q.decide(n, req)
	if err != nil {
		return n, false, "", err
	}
	committed, rev, err := q.System.Write(c.write(n, done))
	if committed && err == nil && req.Kind == Apply {
		q.mu.Lock()
		q.last = max(q.last, rev)
		if c.answer.Outcome == Applied {
			q.lastN = n // a request rejected made no revision stand, and set nothing off
		}
		q.mu.Unlock()
	}
	if committed && err == nil && c.beside != nil && c.beside.Landed != nil && c.answer.Outcome == Applied {
		c.beside.Landed()
	}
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
	beside *Beside // what else an applied request writes, or nil
	// pruned is what a pruning request takes out, by address: written in the answer.
	pruned map[string]*Pruned
}

func (c *commit) prunes(at string) *Pruned {
	if c.pruned == nil {
		c.pruned = map[string]*Pruned{}
	}
	if c.pruned[at] == nil {
		c.pruned[at] = &Pruned{At: at}
	}
	return c.pruned[at]
}

// merge puts src's tree into dst's: an object into the object that stands at its name, and
// anything else in its place.
func merge(dst, src entity.Obj) {
	for k, v := range src {
		sub, ok := v.(entity.Obj)
		if d, stands := dst[k].(entity.Obj); ok && stands {
			merge(d, sub)
			continue
		}
		if ok {
			d := entity.Obj{}
			merge(d, sub)
			v = d
		}
		dst[k] = v
	}
}

// decide reads what stands and works out request n's commit. An error is the store not
// answering, and the request is asked about again; a request that fails is a commit.
func (q *Queue) decide(n int64, req Request) (*commit, error) {
	by, err := entity.OwnerOf(q.System, requestRef(n))
	if err != nil {
		return nil, err
	}
	c, _, _, err := q.decideFor(n, by, req, q.Check)
	return c, err
}

// sameValue reports whether two documents say the same thing: compared as the store keeps a
// document, with an object's keys in one order and without comments or the tags that only
// record how a value was laid out. Two documents read back from the store are the same by
// this exactly when they are equal as read; and a document as its author wrote it is the
// same as the one the store would give back for it, which is what lets a request be tried
// (Try) before it is ever written.
func sameValue(a, b entity.Payload) bool {
	return match.Canonical(ir.StripComments(a)).DeepEqual(match.Canonical(ir.StripComments(b)))
}

// Trial is what a request would come to, were it the next one: how it would be answered, the
// heads as they stand and as it would leave them, and the number its new rule revisions
// would have.
type Trial struct {
	N      int64
	Answer Answer
	Heads  map[string]Head
	After  map[string]Head
}

// Try works out what the queue would do with a request from by, were it added now and
// processed next, and writes nothing. It asks what Step asks: the same reading of what
// stands, the same check, or the one given in its place, and the same Beside. What it cannot
// say is what stands by the time a request really is processed.
func (q *Queue) Try(by string, req Request, check func(Checking) error) (Trial, error) {
	if by == "" {
		return Trial{}, errors.New("a charter request names who asks: its rules act as them")
	}
	if _, err := req.payload(); err != nil {
		return Trial{}, err
	}
	n, err := Processed(q.System)
	if err != nil {
		return Trial{}, err
	}
	// The number it would be given: the first after every request that stands.
	for n++; ; n++ {
		if _, ok, err := q.System.Get(requestRef(n)); err != nil {
			return Trial{}, err
		} else if !ok {
			break
		}
	}
	if check == nil {
		check = q.Check
	}
	c, hs, after, err := q.decideFor(n, by, req, check)
	if err != nil {
		return Trial{}, err
	}
	return Trial{N: n, Answer: c.answer, Heads: hs, After: after}, nil
}

// decideFor is decide for a request numbered n from by, put through check; it also answers
// the heads as read and as the request would leave them.
func (q *Queue) decideFor(n int64, by string, req Request, check func(Checking) error) (c *commit, hs, after map[string]Head, err error) {
	c, err = q.decideInto(n, by, req, check, &hs, &after)
	return c, hs, after, err
}

func (q *Queue) decideInto(n int64, by string, req Request, check func(Checking) error, heads, afters *map[string]Head) (*commit, error) {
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
	*heads, *afters = hs, after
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
					// Unchanged is the same content, the same owner and the same task's
					// stamp, and a cancelled revision does not count as there.
					if !read(was) {
						old, owner, ok, err := Content(q.System, was)
						if err != nil {
							return nil, err
						}
						task, within, err := InstalledBy(q.System, was)
						if err != nil {
							return nil, err
						}
						stamped := task == req.Task && (within == nil) == (req.Within == nil) &&
							(within == nil || sameValue(within, req.Within))
						keep = ok && owner == by && sameValue(old, content) && stamped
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
					c.prunes(at).Removed = append(c.prunes(at).Removed, "rule "+name)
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
					c.prunes(at).Removed = append(c.prunes(at).Removed, "level "+name)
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
				// A charter the request leaves out is uninstalled, and with Cancel every rule
				// revision that stood there is cancelled, as an uninstall's are.
				if req.Cancel {
					for name, r := range h.Rules {
						if rev := (Rev{At: at, Rule: name, N: r}); !read(rev) {
							c.marks = append(c.marks, rev)
						}
					}
				}
				if len(h.Rules) > 0 || len(h.Levels) > 0 || h.Declare != nil {
					c.prunes(at).Uninstalled = true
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
			if !under(at, req.At) || (req.Only && at != req.At) {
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
	if check != nil {
		if err := check(Checking{N: n, By: by, Request: req, Heads: hs, After: after, Store: q.System}); err != nil {
			return reject(err)
		}
	}
	if q.Beside != nil {
		b, err := q.Beside(Checking{N: n, By: by, Request: req, Heads: hs, After: after, Store: q.System})
		if err != nil {
			return reject(err)
		}
		c.beside = &b
		c.when = append(c.when, b.When...)
		for at, names := range b.Pruned {
			if pr := c.prunes(at); !pr.Uninstalled {
				pr.Removed = append(pr.Removed, names...)
			}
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
	if c.answer.Outcome == Applied && len(c.pruned) > 0 {
		pruned := entity.Obj{}
		for at, pr := range c.pruned {
			one, removed := entity.Obj{}, entity.Obj{}
			for _, name := range pr.Removed {
				removed[name] = true
			}
			if len(removed) > 0 {
				one["removed"] = removed
			}
			if pr.Uninstalled {
				one["uninstalled"] = true
			}
			pruned[key(at)] = one
		}
		answer["pruned"] = pruned
	}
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
	root := entity.Obj{}
	if c.beside != nil && c.answer.Outcome == Applied {
		merge(root, c.beside.Write)
	}
	merge(root, entity.Obj{entity.ViffRoot: entity.Obj{"trigger": trigger}})
	return entity.Write{At: entity.Path{}, Value: root.Payload(), When: when}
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
		if n == done+1 {
			out.Waiting = q.wait(n, req)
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
