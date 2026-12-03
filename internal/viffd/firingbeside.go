package viffd

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/send"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/schedule"
)

// What a charter arranges outside its head, where rules run as records (PLAN.md, stage 5,
// item 5): the records of the schedules it declares, and what each outbox it declares holds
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
	return queue.Beside{Write: b.write, When: b.when, Landed: func() {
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
		}
	case queue.Uninstall:
		for _, ent := range standing {
			if !addressUnder(entity.Str(ent.Payload, schedule.AtField), req.At) {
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
		if entity.Equal(before, after) {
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
