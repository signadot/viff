package firing

import (
	"fmt"

	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
)

// subjectFor resolves the `subject` record for one firing, reading only what the action asked
// for.
//
// The costly part is `value`, and where it comes from is the whole point: the payload AS OF THE
// CAUSING COMMIT. When the event IS about this subject that payload is already in hand (ev.To)
// and costs nothing — which is the common case, one changed entity waking a rule about itself.
// A fan-out is where it matters: the members that did NOT change would otherwise be read at
// whatever the store says now, so a firing about a set would mix one member's state at C with
// another's at some later commit. That is the inconsistency Store.AsOf exists to remove.
func SubjectFor(base entity.Store, oc Occasion, subj entity.Ref, w refs.SubjectWants) (map[string]any, error) {
	var value entity.Payload
	var commit int64
	if w.Value {
		v, err := SubjectValueAt(base, oc, subj)
		if err != nil {
			return nil, err
		}
		value = v
	}
	if w.Commit {
		if oc.Commit.Rev == 0 {
			return nil, fmt.Errorf("%s.%s: this firing has no causing commit, so there is no "+
				"revision to name. A completion hook reads at the head, the viff instance as it is when "+
				"its task ends, and names that", refs.RefSubject, refs.SubjPartCommit)
		}
		commit = oc.Commit.Rev
	}
	rec := refs.SubjectRecord(subj, value, commit)
	if w.Task {
		if oc.Task == "" {
			return nil, fmt.Errorf("%s.%s: nothing here starts a task, so there is no id to name. It is "+
				"read in the patch beside a spawn", refs.RefSubject, refs.SubjPartTask)
		}
		rec[refs.SubjPartTask] = oc.Task
	}
	return rec, nil
}

// subjectValueAt reads the subject's payload at the occasion's commit: the one that caused the
// firing, and for a completion hook the head, the viff instance as it is when the task ends (applyHook).
func SubjectValueAt(base entity.Store, oc Occasion, subj entity.Ref) (entity.Payload, error) {
	// Free when the causing commit changed this subject, which is the ordinary rule about the
	// entity that changed: the payload at C is already in the commit.
	for _, ch := range oc.Commit.Changes {
		if ch.Ref == subj && ch.To != nil {
			return ch.To, nil
		}
	}
	if oc.Commit.Rev == 0 {
		return nil, fmt.Errorf("%s.%s: this firing has no causing commit to read at, so there "+
			"is no revision at which to pin the subject's state. A completion hook reads at "+
			"the head, the viff instance as it is when its task ends", refs.RefSubject, refs.SubjPartValue)
	}
	// A fan-out member the commit did not touch, read at C: one firing about a set would
	// otherwise mix one member's state at C with another's at whatever the store had reached by
	// the time the action ran.
	//
	// THE FIRING'S OWN SNAPSHOT, which is what makes a fan-out affordable. Taken here, it was a
	// snapshot PER MEMBER — twenty members, twenty reads of one world, each one a log replay
	// costing seconds on a store of any age. It is also the same world the rule's other reads
	// see, and as the rule's owner rather than as the engine, which is what a reference is
	// supposed to resolve through.
	snap, err := oc.Snapshot(base)
	if err != nil {
		return nil, fmt.Errorf("%s.%s: reading %s at commit %d: %w",
			refs.RefSubject, refs.SubjPartValue, subj, oc.Commit.Rev, err)
	}
	ent, ok, err := snap.Get(subj)
	if err != nil {
		return nil, fmt.Errorf("%s.%s: reading %s at commit %d: %w",
			refs.RefSubject, refs.SubjPartValue, subj, oc.Commit.Rev, err)
	}
	if !ok {
		// Absent at C is a real state, not a failure: a named subject may be written by the
		// very action about to fire. Null, so `subject.value` resolves and a path into it
		// does not.
		return ir.Null(), nil
	}
	return ent.Payload, nil
}

// refPayload answers whose fields an action's expressions read by name, for one subject.
//
// fromCause hands back the cause's payload — a hook's task, as its record ended.
//
// fromSubject reads the SUBJECT. When the subject IS the entity that changed, the event
// already carries its whole level state as of the dispatching commit, so that is used
// directly: exact, and free. When they differ — a trigger whose cause is a CI status and
// whose subject is a PR — the subject is read from the store. That read is CURRENT rather
// than as-of-the-commit, which is the one place this is looser than the model wants; it
// tightens for free once a firing carries the snapshot it was evaluated against, and doing it
// here would mean a whole-viff read per subject.
func RefPayload(base entity.Store, ev entity.Event, subj entity.Ref, src refs.RefSource) entity.Payload {
	if src == refs.FromCause {
		return ev.To
	}
	if ev.Ref == subj {
		return ev.To
	}
	if ent, ok, err := base.Get(subj); err == nil && ok {
		return ent.Payload
	}
	return nil
}

// resolveRead answers one path read at fire time: expand the references in its address, then
// read from the firing's snapshot.
func ResolveRead(base entity.Store, node *ir.Node, env launch.Binding, oc Occasion) (entity.Payload, error) {
	spec, err := refs.ReadAddress(node, env)
	if err != nil {
		return nil, err
	}
	snap, err := oc.Snapshot(base)
	if err != nil {
		return nil, fmt.Errorf("!%s %s: %w", spec.Kind, spec.Target(), err)
	}
	return spec.Answer(snap)
}

// readerFor binds a firing's occasion into the reader the expander calls.
func ReaderFor(base entity.Store, oc Occasion) refs.ReadFn {
	return func(node *ir.Node, env launch.Binding) (entity.Payload, error) {
		return ResolveRead(base, node, env, oc)
	}
}
