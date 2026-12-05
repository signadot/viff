package viffd

import (
	"fmt"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/schedule"
)

// A schedule is declared in a charter's head document beside the strata — `{name, every,
// from}` — and installed as a record at mirror.schedule.<id>, the id carrying the package's
// address as a rule's does. Install is create-or-update on `every` and `from`; `next` is
// stamped once, and stamped again only when the grid it stood on changed, so a re-install or a
// restart arms against the standing instant. The installer takes the record's place, so the
// ticks written as the schedule (entity.Via) carry the installer's grant.

// scheduleRecord is what a declaration writes on its record, over what stands there (nil for
// nothing): its grid and its address, and `next` stamped afresh where the grid moved or there
// was none. Otherwise the standing instant is the one to arm against, as a deadline's stamp is
// (mirror.StampDeadline).
func (s *Server) scheduleRecord(at string, decl schedule.Schedule, standing entity.Payload) (entity.Obj, error) {
	had, old := standing != nil, entity.Entity{Payload: standing}
	rec := entity.Obj{
		schedule.EveryField: decl.Every,
		schedule.FromField:  entity.Removed(),
	}
	if decl.From != "" {
		rec[schedule.FromField] = decl.From
	}
	if at != "" {
		rec[schedule.AtField] = at
	}
	// The grid moved, or there was none: stamp `next` afresh. Otherwise the standing instant is
	// the one to arm against, as a deadline's stamp is (mirror.StampDeadline).
	sameGrid := had && entity.Str(old.Payload, schedule.EveryField) == decl.Every &&
		entity.Str(old.Payload, schedule.FromField) == decl.From
	if !sameGrid || entity.Str(old.Payload, schedule.NextField) == "" {
		every, err := decl.Period()
		if err != nil {
			return nil, err
		}
		from, err := decl.Phase(s.zone())
		if err != nil {
			return nil, err
		}
		rec[schedule.NextField] = schedule.Key(schedule.Next(from, every, s.now()))
	}
	return rec, nil
}

// removeSchedule removes a schedule's record and then drops its timer, in that order: the delete
// is the requester's and is checked, the timer is this process's and is not, so dropped first a
// refused removal would leave the schedule standing and stopped — `minutely`, and with it the
// calendar, by anybody who asked. A timer that fires in between writes nothing: its tick is
// conditional on the `next` it read.
func (s *Server) removeSchedule(store entity.Store, id string) error {
	if _, _, err := store.Write(entity.Write{At: schedule.Ref(id).At()}); err != nil {
		return fmt.Errorf("removing schedule %s: %w", id, err)
	}
	s.dropClock(id)
	return nil
}

// removeScheduleNamed removes one schedule by its declared name in a charter, for the charter's
// own remove-by-name. False when no such schedule stands there.
func (s *Server) removeScheduleNamed(store entity.Store, at, name string) (bool, error) {
	id := schedule.RecordID(at, name)
	if _, ok, err := s.Store.Get(schedule.Ref(id)); err != nil || !ok {
		return false, err
	}
	return true, s.removeSchedule(store, id)
}
