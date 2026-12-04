package bind

import (
	"errors"
	"fmt"
	"strings"

	tony "github.com/signadot/tony-format/go-tony"
	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/apply"
	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/writes"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// Chain is the chain of the action at a position, as a task's id and a derived entity's address
// spell it: the rule's name, then the position, an element as `.seq[i]`.
func Chain(rule string, at obligation.Pos) string {
	return rule + strings.ReplaceAll(string(at), "[", "."+"seq"+"[")
}

// inDenied reports whether the position is in the rule's onDenied.
func inDenied(at obligation.Pos) bool { return strings.HasPrefix(string(at), "."+rules.DeniedField) }

// Work is the writes of the record's position, worked out now and not made: the patch as what
// is merged at the subject to make it what the patch says, conditional on the subject as it was
// read; and what the position derives.
//
// What they are worked out from depends on the position (docs/platform/engine.md, "The walk"). The
// rule's own action and its elements read the state at the commit the firing matched at. A hook
// reads the subject as it stands, and the record of the task whose end brought the firing there;
// onDenied reads the subject as it stands, and the refusal. All of it is read as the revision
// reads, which is as whoever it is sealed for.
//
// A patch or a derive that cannot be worked out, or that the charter may not make where it would
// land, is trouble: the position's writes are skipped. A store that does not answer is an
// error, and the question is asked again.
func (r *Rules) Work(rec obligation.Record) (obligation.Work, error) {
	var none obligation.Work
	rd, trouble, err := r.reading(rec)
	if err != nil {
		return none, err
	}
	if trouble != "" {
		return obligation.Work{Trouble: trouble}, nil
	}
	act, store, subj := rd.act, rd.store, rec.Subject
	_, patch, derived, err := rd.applier().Resolve(*act, rd.chain, rd.oc, subj, rd.src)
	if err != nil {
		return obligation.Work{Trouble: err.Error()}, nil
	}

	var w obligation.Work
	may, err := r.mayWrite(rec.Rev)
	if err != nil {
		return none, err
	}
	for _, d := range derived {
		if why := may(d.Ref); why != "" {
			return obligation.Work{Trouble: "derive into " + d.Ref.String() + ": " + why}, nil
		}
		w.Derives = append(w.Derives, obligation.Derived{At: d.Ref, Value: d.Payload})
	}
	if act.Patch == nil {
		return w, nil
	}
	if why := may(subj); why != "" {
		return obligation.Work{Trouble: why}, nil
	}
	// The patch is applied to the subject as the rule reads it, and what is written makes that
	// the whole of the subject, on the condition that nothing changed in between: what
	// entity.Modify does, as one write the mark can ride on.
	cur, exists, err := store.Get(subj)
	if err != nil {
		return none, err
	}
	base, asRead := ir.Null(), entity.Require{Absent: true}
	if exists {
		base, asRead = cur.Payload, entity.Require{Pattern: entity.Unchanged(cur.Payload)}
	}
	if err := entity.PatchLands(base, patch); err != nil {
		return obligation.Work{Trouble: err.Error()}, nil
	}
	next, err := tony.Patch(base, patch)
	if err != nil {
		return obligation.Work{Trouble: err.Error()}, nil
	}
	w.When = []entity.Require{asRead}
	switch {
	case next != nil && next.Type != ir.NullType:
		w.Patch = entity.Replacing(next, cur.Payload)
	case exists:
		w.Removes = true
	}
	return w, nil
}

// mayWrite is the check every write a charter's rule makes passes at the moment it is made, as
// writes.Writer makes it today: inside the address the charter is installed at, and not in
// viff's own half unless the revision is the system's. It answers why not, "" where it may.
func (r *Rules) mayWrite(rev queue.Rev) (func(entity.Ref) string, error) {
	confine, err := match.ParseAt(rev.At)
	if err != nil {
		return nil, err
	}
	_, owner, ok, err := queue.Content(r.System, rev)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("rule %s has no content on record", rev)
	}
	return func(ref entity.Ref) string {
		if confine.Confined() && !confine.Covers(ref) {
			return fmt.Sprintf("%s is outside %s: this charter may only write inside the address it was installed at", ref, confine)
		}
		if ref.Reserved() && !entity.IsSystem(owner) {
			return fmt.Sprintf("%s: %v", ref, writes.ErrReservedWrite)
		}
		return ""
	}, nil
}

// reading is what a position's expressions are read from: the action there, and the occasion
// the old engine's resolution is handed.
type reading struct {
	act   *action.Action
	chain string
	store entity.Store // the store as the revision reads it
	oc    firing.Occasion
	src   refs.RefSource
}

func (rd reading) applier() *apply.Applier {
	return &apply.Applier{Store: rd.store, Trace: func(string, ...any) {}}
}

// reading builds what the record's position reads (see Work). trouble is why it cannot be read
// at all, which is the position's and not the store's: the commit it reads at is no longer
// kept, or the record of the task that ended is gone.
func (r *Rules) reading(rec obligation.Record) (rd reading, trouble string, err error) {
	t, err := r.Trigger(rec.Rev)
	if err != nil {
		return rd, "", err
	}
	rd.chain = Chain(t.Name, rec.At)
	act, ok := rules.Navigate(t, rd.chain)
	if !ok {
		return rd, "", fmt.Errorf("rule %s has no action at %q", rec.Rev, rec.At)
	}
	rd.act, rd.store, rd.src = act, r.as(rec.Rev), refs.FromSubject
	subj := rec.Subject
	rd.oc = firing.Occasion{Commit: entity.Commit{Rev: rec.Matched}, Snap: &firing.SnapCache{}, Within: rules.FiringWithin(t), Reader: rd.store}
	if rec.At.Hook() {
		rd.oc.Commit.Rev = r.head()
	}
	if act.Spawn != nil {
		rd.oc.Task = rec.TaskID() // what `subject.task` reads in the patch beside the spawn
	}
	// The reads a store may fail to answer are made here, so that what fails later is the
	// rule's own: a reference that names nothing, a patch that does not land.
	if _, err := rd.oc.Snapshot(rd.store); errors.Is(err, entity.ErrReplayTooOld) {
		return rd, fmt.Sprintf("the store no longer keeps commit %d, which this firing reads at", rd.oc.Commit.Rev), nil
	} else if err != nil {
		return rd, "", err
	}
	if rec.At.Hook() && !inDenied(rec.At) {
		rd.src = refs.FromCause
		if rec.Ended != "" {
			e, ok, err := r.System.Get(mirror.Ref(rec.Ended))
			if err != nil {
				return rd, "", err
			}
			if !ok {
				return rd, fmt.Sprintf("the record of the task that ended, %s, is not there to read", rec.Ended), nil
			}
			rd.oc.Event = entity.Event{Ref: mirror.Ref(rec.Ended), To: e.Payload}
		} else if rec.Why != "" {
			// THE POSITION WAS NOT STARTED: what it would start was refused, so no task has a
			// record, and the hook reads the end the firing's record carries: failed, with the
			// reason, under the id the task would have had.
			was := rec
			was.At = obligation.Pos(strings.TrimSuffix(string(rec.At), string(rec.At)[strings.LastIndex(string(rec.At), ".on"):]))
			id := was.TaskID()
			rd.oc.Event = entity.Event{Ref: mirror.Ref(id), To: entity.Obj{
				"status": string(task.Failed), "err": fmt.Sprintf("spawn %s: %s", id, rec.Why)}.Payload()}
		}
		return rd, "", nil
	}
	if inDenied(rec.At) && r.Denied != nil {
		if rd.oc.Denied, err = r.Denied(rec); err != nil {
			return rd, "", err
		}
	}
	value, err := firing.SubjectValueAt(rd.store, rd.oc, subj)
	if err != nil {
		return rd, "", err
	}
	rd.oc.Event = entity.Event{Ref: subj, To: value}
	return rd, "", nil
}

// Spawn is what the record's position starts, bound and not started: the launch its rule wrote,
// its expressions read as the position's writes are (Work), about the subject, at the
// position's chain, with the commit the firing matched at as its occurrence. The rule's own
// action carries the gates the firing passed.
//
// refused is why it cannot be bound: an expression that names nothing, a subject with no owner
// to act for. The task fails without starting.
func (r *Rules) Spawn(rec obligation.Record) (spec launch.Spec, refused string, err error) {
	rd, trouble, err := r.reading(rec)
	if err != nil {
		return spec, "", err
	}
	if rd.act.Spawn == nil {
		return spec, "", fmt.Errorf("rule %s starts nothing at %q", rec.Rev, rec.At)
	}
	spec.Subject, spec.Chain, spec.Occurrence = rec.Subject.String(), rd.chain, rec.Matched
	if trouble != "" {
		return spec, trouble, nil
	}
	ap := rd.applier()
	root := firing.RefPayload(rd.store, rd.oc.Event, rec.Subject, rd.src)
	b, err := ap.SpawnBinding(rd.chain, rd.oc, rec.Subject, root, rd.src)
	if err != nil {
		return spec, err.Error(), nil
	}
	var passed []launch.Passed
	if rec.At == "" && r.Passed != nil {
		if passed, err = r.Passed(rec); err != nil {
			return spec, "", err
		}
	}
	bound, notBound, err := ap.Spec(*rd.act, rd.chain, rec.Subject, b, rec.Matched, passed)
	if err != nil {
		return spec, err.Error(), nil
	}
	if notBound != nil {
		return bound, notBound.Error(), nil
	}
	return bound, "", nil
}
