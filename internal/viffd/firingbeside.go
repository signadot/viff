package viffd

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/send"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/schedule"
)

// What a charter arranges outside its head, where rules run as records: the records of the schedules it declares, and what each outbox it declares holds
// out to the io that reads it. They are written, owned and removed in
// the commit that applies the request (queue.Queue.Beside), so they stand exactly while the
// charter does, whatever stops in between. What is kept in memory, a schedule's timer, is
// set once the commit has landed, and at a start from the records (armSchedules).

// besides is a request's side commit as it is put together.
type besides struct {
	store  entity.Store // the system's
	write  entity.Obj
	when   []entity.Require
	landed []func()
	pruned map[string][]string // what a pruning request removes here, by address
}

// under reports whether address a is b or beneath it; the root's address is "".
func addressUnder(a, b string) bool {
	return b == "" || a == b || strings.HasPrefix(a, b+".")
}

// put writes v at ref.
func (b *besides) put(ref entity.Ref, v any) {
	segs := ref.Segs()
	at := b.write
	for _, seg := range segs[:len(segs)-1] {
		next, _ := at[seg].(entity.Obj)
		if next == nil {
			next = entity.Obj{}
			at[seg] = next
		}
		at = next
	}
	at[segs[len(segs)-1]] = v
}

// perms carries a change to a perms record, said to have landed when the commit has.
func (b *besides) perms(e entity.PermsEdit) {
	b.put(e.At.Ref, e.Value)
	b.when = append(b.when, e.When)
	b.landed = append(b.landed, func() { e.Landed(b.store) })
}

// beside is the queue's hook: what request c writes besides the heads.
func (s *Server) beside(c queue.Checking) (queue.Beside, error) {
	b := &besides{store: c.Store, write: entity.Obj{}}
	if err := s.besideSchedules(b, c); err != nil {
		return queue.Beside{}, err
	}
	if err := s.besideSends(b, c); err != nil {
		return queue.Beside{}, err
	}
	if err := s.besideExpiries(b, c); err != nil {
		return queue.Beside{}, err
	}
	return queue.Beside{Write: b.write, When: b.when, Pruned: b.pruned, Landed: func() {
		for _, f := range b.landed {
			f()
		}
	}}, nil
}

// besideSchedules is the schedules' part: each schedule an apply declares is written on its
// record, which is its installer's from that commit on; a pruning apply removes those standing
// at an address it says that it does not declare, and every one at an address under it that it
// leaves out; and an uninstall removes every one at or under its address. A schedule is its
// owner's to change and to remove, as its record is.
func (s *Server) besideSchedules(b *besides, c queue.Checking) error {
	ents, err := entity.BelowErr(c.Store, schedule.IsRecord, 1, entity.ViffRoot, schedule.System)
	if err != nil {
		return fmt.Errorf("the schedules could not be read: %w", err)
	}
	standing := map[string]entity.Entity{}
	for _, ent := range ents {
		standing[ent.Ref.Name()] = ent
	}
	remove := func(ent entity.Entity) error {
		id := ent.Ref.Name()
		if err := entity.Check(c.Store, c.By, entity.OwnerLevel, ent.Ref, "removing it"); err != nil {
			return fmt.Errorf("schedule %s: %w", id, err)
		}
		edits, err := entity.ForgetEdits(c.Store, ent.Ref)
		if err != nil {
			return err
		}
		b.put(ent.Ref, entity.Removed())
		b.when = append(b.when, entity.Require{At: ent.Ref.At(), Pattern: entity.Present()})
		for _, e := range edits {
			b.perms(e)
		}
		b.landed = append(b.landed, func() { s.dropClock(id) })
		return nil
	}
	req := c.Request
	switch req.Kind {
	case queue.Apply:
		said := map[string]bool{}
		for at, ch := range req.Charters {
			for name, def := range ch.Schedules {
				var decl schedule.Schedule
				if err := codec.FromNode(def, &decl); err != nil {
					return fmt.Errorf("schedule %q: %w", name, err)
				}
				if decl.Name != name {
					return fmt.Errorf("the request carries the schedule %q under the name %q", decl.Name, name)
				}
				if err := decl.Validate(); err != nil {
					return err
				}
				id := schedule.RecordID(at, name)
				ref := schedule.Ref(id)
				said[id] = true
				old, had := standing[id]
				when := entity.Require{At: ref.At(), Absent: true}
				if had {
					when = entity.Require{At: ref.At(), Pattern: entity.Exactly(old.Payload)}
				}
				rec, err := s.scheduleRecord(at, decl, old.Payload)
				if err != nil {
					return fmt.Errorf("schedule %q: %w", name, err)
				}
				owner, takes, err := entity.OwnerEdit(c.Store, ref, c.By)
				if err != nil {
					return fmt.Errorf("schedule %q: %w", name, err)
				}
				if takes {
					b.perms(owner)
				} else if err := entity.Check(c.Store, c.By, entity.ReadWrite, ref, "declaring it"); err != nil {
					return fmt.Errorf("schedule %q: %w", name, err)
				}
				b.put(ref, rec)
				b.when = append(b.when, when)
				b.landed = append(b.landed, func() { s.armSchedule(id) })
			}
		}
		if !req.Prune {
			return nil
		}
		for id, ent := range standing {
			at := entity.Str(ent.Payload, schedule.AtField)
			if said[id] || !addressUnder(at, req.At) {
				continue
			}
			if err := remove(ent); err != nil {
				return err
			}
			if b.pruned == nil {
				b.pruned = map[string][]string{}
			}
			b.pruned[at] = append(b.pruned[at], "schedule "+schedule.NameOf(id))
		}
	case queue.Uninstall:
		for _, ent := range standing {
			at := entity.Str(ent.Payload, schedule.AtField)
			if !addressUnder(at, req.At) || (req.Only && at != req.At) {
				continue
			}
			if err := remove(ent); err != nil {
				return err
			}
		}
	}
	return nil
}

// besideSends is the outboxes' part: wherever a request changes what a charter declares it
// sends, each outbox it now declares is held out to the io that reads the place it sends to,
// in place of whatever it held out to an io before, and each it no longer declares takes back
// what it held out. An outbox newly declared is its installer's place where it is nobody's
// yet, as today (takePlace). What an io's own coming and going does to the outboxes declared
// for it is the io's (grantOutboxesTo, releaseOutboxesTo), which read the same declarations.
//
// A CHARTER INSTALLED AGAIN AS IT STANDS IS HELD OUT AGAIN. The grant is a record at the
// outbox, and a record can go while the declaration stays: removing the outbox's place takes
// its perms record with it. So every charter an apply names has its outboxes looked at,
// changed or not: a grant that stands is nothing to write, one that is missing is written,
// and an outbox sending to a place no io reads is refused as it is at a first install. A
// charter the request does not name is left alone where its declaration is unchanged: its
// outboxes are not this installer's to take.
func (s *Server) besideSends(b *besides, c queue.Checking) error {
	ats := map[string]bool{}
	for at := range c.Heads {
		ats[at] = true
	}
	for at := range c.After {
		ats[at] = true
	}
	for _, at := range sortedKeys(ats) {
		before, after := c.Heads[at].Declare, c.After[at].Declare
		if _, named := c.Request.Charters[at]; entity.Equal(before, after) && !(c.Request.Kind == queue.Apply && named) {
			continue
		}
		was, _ := send.FromNode(before, at) // what stood was checked when it was applied
		now, err := send.FromNode(after, at)
		if err != nil {
			return err
		}
		// By outbox: who it was held out to, and who it is to be.
		type change struct{ from, to string }
		boxes := map[string]*change{}
		box := func(from string) *change {
			if boxes[from] == nil {
				boxes[from] = &change{}
			}
			return boxes[from]
		}
		for _, old := range was {
			if e, ok := ioFor(s.Store, old.To); ok {
				box(old.From).from = e.Out.As
			}
		}
		for _, cur := range now {
			e, ok := ioFor(s.Store, cur.To)
			if !ok {
				return fmt.Errorf("sends: %s is no io's out place — an outbox sends to a place a "+
					"registered io reads (`viff iod` lists them, with their `out.places`)", cur.To)
			}
			box(cur.From).to = e.Out.As
		}
		for _, from := range sortedKeys(boxes) {
			ch := boxes[from]
			ref, err := entity.ParseAddr(from)
			if err != nil {
				return err
			}
			take, give := entity.Levels{}, []entity.Grant(nil)
			for _, as := range []string{ch.from, ch.to} {
				if as == "" {
					continue
				}
				for level, names := range outboxLevels(as) {
					take[level] = append(take[level], names...)
				}
			}
			if ch.to != "" {
				give = []entity.Grant{{At: entity.SegsOf(ref), Below: true, To: outboxLevels(ch.to)}}
			}
			var edit entity.PermsEdit
			var changes bool
			if ch.to != "" && !entity.IsSystem(c.By) {
				edit, changes, err = entity.OwnerGrantEdit(c.Store, ref, c.By, take, give)
				if errors.Is(err, entity.ErrForbidden) {
					// Not the installer's to take: held out all the same, as today.
					fmt.Fprintf(os.Stderr, "viff: outbox: taking %s for %s: %v\n", ref, c.By, err)
					edit, changes, err = entity.GrantEdit(c.Store, ref, take, give)
				}
			} else {
				edit, changes, err = entity.GrantEdit(c.Store, ref, take, give)
			}
			if err != nil {
				return fmt.Errorf("sends: %s: %w", from, err)
			}
			if changes {
				b.perms(edit)
			}
		}
	}
	return nil
}

// besideExpiries is the ttls' part. The instant a charter's ttl is over is in its declaration,
// which the head keeps, so there is nothing to write: an uninstall made because an expiry
// passed is refused where the charter no longer declares that expiry, having been installed
// again since; and once the commit has landed the timer of each charter whose declaration
// changed is set to what it now says, or dropped.
func (s *Server) besideExpiries(b *besides, c queue.Checking) error {
	req := c.Request
	if req.Kind == queue.Uninstall && req.Expires != "" {
		if now := entity.Str(c.Heads[req.At].Declare, charterExpiresField); now != req.Expires {
			return fmt.Errorf("the charter at %q was to go at %s, and has been installed again since: it now says %q", req.At, req.Expires, now)
		}
	}
	for at, after := range c.After {
		was, now := entity.Str(c.Heads[at].Declare, charterExpiresField), entity.Str(after.Declare, charterExpiresField)
		if was == now {
			continue
		}
		b.landed = append(b.landed, func() { s.expireQueuedLater(at, now) })
	}
	return nil
}

// expireQueuedLater sets the timer for the charter the queue keeps at an address to the
// instant its declaration says, or drops it where it says none.
func (s *Server) expireQueuedLater(at, expires string) {
	if expires == "" {
		s.charterExpiries.drop(at)
		return
	}
	when, err := time.Parse(time.RFC3339, expires)
	if err != nil {
		fmt.Fprintf(os.Stderr, "viff: charter %s: its expiry %q is not a date, so it stands\n", at, expires)
		return
	}
	s.charterExpiries.set(at, s.at(when, func() { s.expireQueued(at, expires) }))
}

// armQueuedExpiries sets the timers of the charters the queue keeps, at a start: the head holds
// the instant, this process the timer.
func (s *Server) armQueuedExpiries() error {
	heads, err := queue.Heads(s.firings.system)
	if err != nil {
		return entity.Unread(fmt.Errorf("the charters could not be read, so no expiry was armed: %w", err))
	}
	for at, h := range heads {
		if expires := entity.Str(h.Declare, charterExpiresField); expires != "" {
			s.expireQueuedLater(at, expires)
		}
	}
	return nil
}

// expireQueued asks for the uninstall of the charter at an address whose ttl is over: the one
// at the address alone, as the system, its rules cancelled, and only while it still declares
// the expiry that passed.
func (s *Server) expireQueued(at, expires string) {
	n, err := queue.Add(s.firings.system, entity.SystemDefault, queue.Request{Kind: queue.Uninstall, At: at, Cancel: true, Only: true, Expires: expires})
	if err == nil {
		var a queue.Answer
		if a, err = queue.Wait(s.ctxOrBackground(), s.firings.system, n, 10*time.Millisecond); err == nil && a.Outcome != queue.Applied {
			err = errors.New(a.Why)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "viff: charter %s: its ttl is over, and it was not removed: %v\n", at, err)
		return
	}
	fmt.Fprintf(os.Stderr, "viff: charter %s: its ttl is over, and it is removed\n", at)
}
