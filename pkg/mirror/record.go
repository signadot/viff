package mirror

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/task"
)

// THE WRITES OF A TASK'S RECORD, one function each, and one commit each (docs/platform/engine.md).
//
//	Open     a new run's record, `created`: nothing stands at the id, or what stands has an end
//	Place    the runner about to be asked: the record is this run's, `created`, and names none
//	update   the run as it now stands: the record is this run's and has no end
//	WriteEnd the run's end: the record is this run's and has no end
//
// So a live record is never replaced by another run's, and an end, once written, is not
// written again by anybody: every write after the first names the run it is of, and none
// lands on a record that has an end.

// Run names one run of an id: the instant its record says it began (`startedAt`), which the
// run's record carries from its first write to its last, a re-attach carries with it, and
// another run of the same id does not share.
type Run string

// RunOf is the run a record read back is of.
func RunOf(p entity.Payload) Run { return Run(entity.Str(p, "startedAt")) }

// live is the condition every write of a run's record after its first carries: the record at
// id is this run's, and has no end. A record that says no `startedAt`, which none the mirror
// opened is, is of the run named by nothing: the condition is then that it still says none.
func (r Run) live(id string) []entity.Require {
	when := []entity.Require{{Pattern: entity.Obj{"startedAt": string(r)}.Payload()}}
	if r == "" {
		when = []entity.Require{{At: Ref(id).At("startedAt"), Absent: true}, {Pattern: entity.Present()}}
	}
	for _, s := range []task.Status{task.Done, task.Failed, task.Cancelled} {
		when = append(when, notStatus(string(s)))
	}
	return when
}

// Open makes the record of a new run of id stand, with the status `created` and naming no
// runner, and answers the run. It is one conditional write: nothing stands at the id, or what
// stands is a record that has an end, which the new run's replaces whole.
//
// Where a live record stands, nothing is written, and the answer is that record's run with
// opened false: the id is being worked, and what the caller has is an attach.
func Open(store entity.Store, id string, m Meta) (run Run, opened bool, err error) {
	m.Runner, m.RunnerName, m.RunnerSubject = "", "", ""
	st := opening(m)
	stands, opened, rev, err := open(store, id, st)
	if err != nil {
		return "", false, err
	}
	if !opened {
		return RunOf(stands), false, nil
	}
	run = Run(st["startedAt"].(string))
	// WHICH RUN it is about, where the caller did not say: the commit the record was opened at.
	// Nothing knows that until the opening write returns, so it is written after it.
	if m.Occurrence == 0 && rev > 0 {
		st["occurrence"] = rev
		_, _, _ = store.Write(entity.Write{At: Ref(id).At(), Value: entity.Obj{"occurrence": rev}.Payload(), When: run.live(id)})
	}
	finishOpen(store, id, st, m)
	return run, true, nil
}

// Create makes the record of a run of id stand where NOTHING stands at the id, `created` and
// naming no runner, and reports whether it did. It is Open for an id that names one run and no
// other, as a firing's task's does: a record that stands there, live or ended, is that run's,
// and is left as it is.
func Create(store entity.Store, id string, m Meta) (bool, error) {
	m.Runner, m.RunnerName, m.RunnerSubject = "", "", ""
	st := opening(m)
	committed, rev, err := store.Write(entity.Write{At: Ref(id).At(), Value: entity.Raw(st.Payload()), When: []entity.Require{entity.Created()}})
	if err != nil || !committed {
		return false, err
	}
	if m.Occurrence == 0 && rev > 0 {
		st["occurrence"] = rev
		_, _, _ = store.Write(entity.Write{At: Ref(id).At(), Value: entity.Obj{"occurrence": rev}.Payload(), When: Run(st["startedAt"].(string)).live(id)})
	}
	finishOpen(store, id, st, m)
	return true, nil
}

// name gives a live record that says no `startedAt` the one given, so that its run has a name:
// a record nothing the mirror opened would lack one. It reports whether the record is now that
// run's.
func name(store entity.Store, id string, run Run) (bool, error) {
	committed, _, err := store.Write(entity.Write{At: Ref(id).At(), Value: entity.Obj{"startedAt": string(run)}.Payload(), When: Run("").live(id)})
	return committed, err
}

// open is Open's write, of the record st. It answers the live record that stands where one
// does, and the commit the write landed at where it landed.
func open(store entity.Store, id string, st entity.Obj) (stands entity.Payload, opened bool, rev int64, err error) {
	at := Ref(id)
	for {
		ent, ok, err := store.Get(at)
		if err != nil {
			return nil, false, 0, err
		}
		var when entity.Require
		switch {
		case !ok:
			when = entity.Created()
		case task.LiveStatus(entity.Str(ent.Payload, "status")):
			return ent.Payload, false, 0, nil
		default:
			// A record with an end, replaced as it was read: a run that opened meanwhile has
			// changed it, and is found on the next read.
			when = entity.Require{Pattern: entity.Unchanged(ent.Payload)}
		}
		committed, rev, err := store.Write(entity.Write{At: at.At(), Value: entity.Raw(st.Payload()), When: []entity.Require{when}})
		if err != nil {
			return nil, false, 0, err
		}
		if committed {
			return nil, true, rev, nil
		}
	}
}

// finishOpen is what follows a record's opening write: the run's record at its own address, and
// the owner record of a task the system's rule spawned.
func finishOpen(store entity.Store, id string, st entity.Obj, m Meta) {
	writeRun(store, id, occurrenceOf(st), st)
	// A TASK THE SYSTEM'S RULE SPAWNED CARRIES THE SYSTEM'S RECORD. A person's task is theirs by
	// the opening write; the system's write records no owner, and the row above holds
	// `child-owner` beneath it out to everyone at any depth — so with no record of its own that
	// line reaches inside the task, and whatever somebody adds beneath it is theirs
	// (entity.OwnedForSystem).
	if p := entity.PrincipalOf(store); p != "" {
		made := []entity.Ref{Ref(id)}
		if occ := occurrenceOf(st); occ != 0 {
			made = append(made, RunRef(id, occ))
		}
		for _, ref := range made {
			if err := entity.OwnedForSystem(store, ref, p); err != nil {
				fmt.Fprintf(os.Stderr, "viff: task %s: %s has no record of its own: %v\n", id, ref, err)
			}
		}
	}
}

// Place writes on a run's record the runner that is about to be asked for it, before it is
// asked, and reports whether it did. It is one conditional write: the record is this run's, its
// status is `created`, and it names no runner. Where it does not land, the record is not this
// run's, has been taken or ended, or names a runner already, and the caller reads which.
func Place(store entity.Store, id string, run Run, runner, name, subject string) (bool, error) {
	at := Ref(id)
	v := entity.Obj{"runner": runner}
	if name != "" {
		v["runnerName"] = name
	}
	if subject != "" {
		v["runnerSubject"] = subject
	}
	committed, _, err := store.Write(entity.Write{At: at.At(), Value: v.Payload(), When: []entity.Require{
		{Pattern: entity.Obj{"startedAt": string(run), "status": string(task.Created)}.Payload()},
		{At: at.At("runner"), Absent: true},
	}})
	return committed, err
}

// update writes a live run's record as it now stands, where the record is still this run's and
// has no end, and reports whether it is, and whether st is what now stands there. False is a
// record that has an end, or is another run's: this run writes nothing more on it.
//
// A write the store did not answer is DROPPED, deliberately: the mirror runs on the task's own
// events with nobody to return to, and a task must not stall because its index could not be
// updated. The next write carries the whole record. A record that somebody removed while its
// run is live is written again.
func update(store entity.Store, id string, run Run, st entity.Obj, m Meta) (mine, landed bool) {
	held(st, m)
	at := Ref(id)
	committed, _, err := store.Write(entity.Write{At: at.At(), Value: entity.Raw(st.Payload()), When: run.live(id)})
	if err != nil || committed {
		return true, committed
	}
	ent, ok, err := store.Get(at)
	switch {
	case err != nil:
		return true, false
	case !ok:
		committed, _, _ = store.Write(entity.Write{At: at.At(), Value: entity.Raw(st.Payload()), When: []entity.Require{entity.Created()}})
		return true, committed
	}
	return RunOf(ent.Payload) == run && !task.TerminalStatus(entity.Str(ent.Payload, "status")), false
}

// sansCursor is the record st writes, but for where the task's stream has reached (`cursor`):
// what a write has to change for it to be worth a commit (record).
func sansCursor(st entity.Obj) entity.Payload {
	o := make(entity.Obj, len(st))
	for k, v := range st {
		if k != "cursor" {
			o[k] = v
		}
	}
	return entity.Raw(o.Payload())
}

// WriteEnd writes the end of a run on its record, once: a whole record, or the fields of one
// that say how it ended (Orphaned). It is one conditional write: the record is this run's and
// has no end. Every writer of an end makes it here.
//
// landed says this end is the one that stands. Where it is not, stands is the record as it
// then stood, nil where none did: another end of this run, which is the end of the run and the
// one to act on, or a later run's record.
func WriteEnd(store entity.Store, id string, run Run, end entity.Payload) (stands entity.Payload, landed bool, err error) {
	at := Ref(id)
	committed, _, err := store.Write(entity.Write{At: at.At(), Value: end, When: run.live(id)})
	if err != nil {
		return nil, false, err
	}
	if committed {
		return nil, true, nil
	}
	ent, ok, err := store.Get(at)
	if err != nil || !ok {
		return nil, false, err
	}
	return ent.Payload, false, nil
}

// landEnd writes the end of the run the mirror follows, and returns when an end of that run
// stands on its record, when the record has become another run's, or when the store has
// closed. It reports whether the end that stands is this one.
//
// THE ONE WRITE THAT IS NOT DROPPED. A task ends when its record says so and only then. Every
// other write of a live record is replaceable, since the next one carries the whole document;
// nothing follows this one, so an end that did not land is a task that never ends.
//
// A store that did not answer is asked again, with the reflect loop's backoff, for as long as
// the store is open. That is said when it begins, again when the reason changes (once a minute
// at most) and every sayAgain while it does not, and once more when the end lands: the log is
// where an operator learns why a task has not ended. A store that REFUSED the writer is asked
// as the mirror itself (system): the record is written as the party working the task, and that
// party's hold on it can be taken away while the task runs, which says nothing about whether
// the task ended. And a document the store's own check will not take (entity.CheckPatchable)
// goes without `data`, the one part of the record that is whatever a task answered: how the
// task ended is owed, and what it said stays readable as `result`.
//
// EVERY ATTEMPT IS OF THIS RUN'S RECORD ONLY (WriteEnd), so one that the store did not answer
// and that landed all the same is found standing by the next, and a record that has become
// another run's is left as it is. A record somebody removed is written again, whole.
func landEnd(store, system entity.Store, id string, run Run, st entity.Obj, m Meta) (landed bool) {
	held(st, m)
	if _, said := st["data"]; said {
		if err := entity.CheckPatchable(entity.Raw(st.Payload())); err != nil {
			fmt.Fprintf(os.Stderr, "viff: task %s: its end is recorded without `data`, which the store will not take: %v\n", id, err)
			delete(st, "data")
		}
	}
	asSystem := false
	said, saidAt := "", time.Time{}
	tried := false // an attempt went unanswered: an end of this run found standing may be it
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			time.Sleep(backoff(attempt - 1))
		}
		stands, landed, err := WriteEnd(store, id, run, entity.Raw(st.Payload()))
		switch {
		case err == nil && landed:
			if said != "" {
				fmt.Fprintf(os.Stderr, "viff: task %s: its end is on its record, after %d attempts\n", id, attempt+1)
			}
			return true
		case errors.Is(err, context.Canceled):
			return false // the store is closed: nothing reads the record from here on
		case err == nil && stands == nil:
			// Nothing stands there: the record was removed under a live run. Its end is owed all
			// the same, on a record made for it.
			if c, _, cerr := store.Write(entity.Write{At: Ref(id).At(), Value: entity.Raw(st.Payload()), When: []entity.Require{entity.Created()}}); cerr == nil && c {
				return true
			}
			continue
		case err == nil && RunOf(stands) != run:
			return false // another run's record
		case err == nil && task.TerminalStatus(entity.Str(stands, "status")):
			if said != "" {
				fmt.Fprintf(os.Stderr, "viff: task %s: its end is on its record\n", id)
			}
			// An end of this run stands. It is this one where an attempt of it went unanswered
			// and it says the same status; it is somebody else's otherwise.
			return tried && entity.Str(stands, "status") == st["status"]
		case err == nil:
			continue // this run's, and live: refused for what stood a moment ago
		}
		tried = true
		if errors.Is(err, entity.ErrForbidden) && !asSystem {
			store, asSystem = system, true
		}
		if since := time.Since(saidAt); said == "" || since >= sayAgain || err.Error() != said && since >= time.Minute {
			said, saidAt = err.Error(), time.Now()
			fmt.Fprintf(os.Stderr, "viff: task %s: its end is not on its record yet, and is being written again (attempt %d): %v\n", id, attempt+1, err)
		}
	}
}

// sayAgain is how often an end that does not land is said again while its reason stays the same.
const sayAgain = 5 * time.Minute
