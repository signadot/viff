package viffd

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
)

// Suspensions (docs/control.md): one record per thing suspended, keyed by what it covers,
// holding who holds it and why. The records are the durable half and the table — one per scope,
// baseline's on the server and a scope's beside its engine — is what every engine asks. Only the
// functions here write either, under one lock and in the same order, so the table never learns
// of a suspension by observing the store.

// errSuspensionsLoading refuses a suspension written or lifted while its table has not loaded:
// the record the write would change is one the table does not yet know.
var errSuspensionsLoading = errors.New("the suspensions are still being restored; ask again")

// errNoSuspension is a lift of a suspension nobody holds.
var errNoSuspension = errors.New("no such suspension")

// readSuspensions reads a scope's records. A scoped store reads baseline's through the overlay,
// so a record is the scope's only when its stamp says so, as a rule record is. A read that did
// not happen is reported as one, so whatever loads the table asks again.
func readSuspensions(store entity.Store, scope string) ([]suspend.Suspension, error) {
	ents, err := entity.BelowErr(store, suspend.Is, 1, entity.ViffRoot, charter.System, charter.SuspensionKind)
	if err != nil {
		return nil, entity.Unread(fmt.Errorf("the suspensions could not be read, so everything stays held: %w", err))
	}
	var out []suspend.Suspension
	for _, ent := range ents {
		if entity.Str(ent.Payload, "scope") != scope {
			continue
		}
		sus, err := suspend.Of(ent.Payload)
		if err != nil {
			// Not dropped silently, and not fatal: the rest are still suspensions somebody made.
			fmt.Fprintf(os.Stderr, "viff: suspension %s: %v\n", ent.Ref, err)
			continue
		}
		if sus.ID() != ent.Ref.Name() {
			fmt.Fprintf(os.Stderr, "viff: suspension %s reads as %s; it is kept under its record's id\n",
				ent.Ref, sus.ID())
		}
		out = append(out, sus)
	}
	return out, nil
}

// restoreSuspensions loads baseline's table, the first phase of Start: nothing is re-attached or
// restored until it has, and until then the table holds everything.
func (s *Server) restoreSuspensions() error {
	recs, err := readSuspensions(s.Store, "")
	if err != nil {
		return err
	}
	s.susp.Load(recs)
	return nil
}

// hold makes by a holder of the suspension in scope, writing its record and then its table under
// the one lock. The record is the system's; who holds it is what `held` says. Engine code holding
// a suspension of its own calls this with a system principal.
func (s *Server) hold(sus suspend.Suspension, by, why string, rules []string) (suspend.Suspension, error) {
	s.suspMu.Lock()
	defer s.suspMu.Unlock()
	tbl := s.susp
	if tbl == nil || !tbl.Loaded() {
		return suspend.Suspension{}, errSuspensionsLoading
	}
	store := s.Store
	ref := suspend.Ref(sus.ID())
	h := suspend.Holder{Why: why, Since: s.now().UTC().Format(time.RFC3339), Rules: rules}
	held := map[string]suspend.Holder{}
	cur, standing := tbl.Get(sus.ID())
	for who, was := range cur.Held {
		held[who] = was
	}
	w := entity.Write{At: ref.At("held", by), Value: suspend.HolderPayload(h)}
	if !standing {
		sus.Held = map[string]suspend.Holder{by: h}
		w = entity.Write{At: ref.At(), Value: sus.Payload()}
	}
	_, rev, err := store.Write(w)
	if err != nil {
		return suspend.Suspension{}, err
	}
	// The revision the hold landed at, which the write has just told us: what the listing
	// measures movement under the cover from.
	h.Occurrence = rev
	if _, _, err := store.Write(entity.Write{At: ref.At("held", by, "occurrence"), Value: entity.Val(rev)}); err != nil {
		fmt.Fprintf(os.Stderr, "viff: suspension %s: recording where %s's hold landed: %v\n", sus.ID(), by, err)
	}
	held[by] = h
	sus.Held = held
	tbl.Put(sus)
	return sus, nil
}

// release is a resume of the suspension by id in scope, by by. A person's resume lifts it,
// whoever held it; the system's removes only the system's own hold, so an automatic suspension
// lifting itself never lifts a person's. lifted says which happened; rest is the suspension as it
// stands after a hold was removed.
func (s *Server) release(id, by string) (rest suspend.Suspension, lifted bool, err error) {
	s.suspMu.Lock()
	defer s.suspMu.Unlock()
	tbl := s.susp
	if tbl == nil || !tbl.Loaded() {
		return suspend.Suspension{}, false, errSuspensionsLoading
	}
	cur, ok := tbl.Get(id)
	if !ok {
		return suspend.Suspension{}, false, errNoSuspension
	}
	store := s.Store
	ref := suspend.Ref(id)
	if entity.IsSystem(by) && len(cur.Held) > 1 {
		if _, holds := cur.Held[by]; !holds {
			return cur, false, nil
		}
		if _, _, err := store.Write(entity.Write{At: ref.At("held", by), Value: nil}); err != nil {
			return suspend.Suspension{}, false, err
		}
		held := map[string]suspend.Holder{}
		for who, h := range cur.Held {
			if who != by {
				held[who] = h
			}
		}
		cur.Held = held
		tbl.Put(cur)
		return cur, false, nil
	}
	if entity.IsSystem(by) {
		if _, holds := cur.Held[by]; !holds {
			return cur, false, nil
		}
	}
	if _, _, err := store.Write(entity.Write{At: ref.At(), Value: nil}); err != nil {
		return suspend.Suspension{}, false, err
	}
	tbl.Lift(id)
	return cur, true, nil
}

// maySuspend is the check a suspension or a resume makes of its principal: control over the
// charter it names or over the subject it names, either. What it covers is decided again each
// time it applies (docs/perms.md#suspending); this refuses a record its writer has no standing for
// at all.
func (s *Server) maySuspend(w http.ResponseWriter, r *http.Request, sus suspend.Suspension, act string) bool {
	store := s.scopedStore(r)
	principal := principalOf(r)
	charter, hasCharter := sus.CharterPlace()
	subject, hasSubject := sus.SubjectPlace()
	if !hasCharter && !hasSubject {
		http.Error(w, fmt.Sprintf("%s names no charter and no subject anybody could hold control over: "+
			"name a charter's address, a rule, or a subject", sus.ID()), http.StatusBadRequest)
		return false
	}
	for _, place := range []struct {
		ref entity.Ref
		ok  bool
	}{{charter, hasCharter}, {subject, hasSubject}} {
		if !place.ok {
			continue
		}
		held, err := entity.Holds(store, principal, entity.Control, place.ref)
		if unreadable(w, r, err) {
			return false
		}
		if held {
			return true
		}
	}
	at := charter
	if !hasCharter {
		at = subject
	}
	return !refused(w, entity.Check(store, principal, entity.Control, at, act))
}

// suspensionRow is a suspension as the wire carries it: named by the flags that reach it, with
// who holds it and why, and what it holds now across the engines of its scope.
func (s *Server) suspensionRow(sus suspend.Suspension) api.FlowRow {
	out := api.FlowRow{Kind: api.FlowRowSuspension, ID: sus.ID(), Charter: sus.CharterFlag(),
		Recursive: sus.Recursive, Subject: sus.Subject, Scope: sus.Scope, Held: []api.SuspensionHolder{},
		Holding: &api.SuspensionHolding{}}
	covers := false
	// What it holds is read from the firings' records. Unreadable, it is left out of the
	// count, and the listing still answers.
	if tasks, questions, launches, names, err := s.firingHolds(sus); err == nil {
		out.Holding.Tasks, out.Holding.Questions, out.Holding.Launches = tasks, questions, launches
		covers = names
	}
	out.Covers = &covers
	head := s.Store.Head()
	for _, who := range sus.Holders() {
		h := sus.Held[who]
		rec := api.SuspensionHolder{By: who, Why: h.Why, Since: h.Since, Occurrence: h.Occurrence}
		if h.Occurrence != 0 && head > h.Occurrence {
			rec.Moved = head - h.Occurrence
		}
		out.Held = append(out.Held, rec)
	}
	return out
}

// suspensionError answers a hold or a release that did not happen.
func suspensionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errSuspensionsLoading):
		codec.HTTPError(w, r, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, errNoSuspension):
		codec.HTTPError(w, r, http.StatusNotFound, err.Error())
	case errors.Is(err, entity.ErrForbidden):
		codec.HTTPError(w, r, http.StatusForbidden, err.Error())
	default:
		codec.HTTPError(w, r, http.StatusBadGateway, err.Error())
	}
}

// heldBySuspension refuses resuming work a suspension holds, 409, naming the suspensions and the
// verb that lifts them.
func heldBySuspension(w http.ResponseWriter, r *http.Request, what string, by []string) {
	codec.HTTPError(w, r, http.StatusConflict, fmt.Sprintf(
		"%s is held by %s; resuming it would run what that suspends — `viff flow resume` with a "+
			"suspension's flags lifts it, and `viff flow --args` prints them", what, strings.Join(by, ", ")))
}

// suspensionCount is what status says of a scope's suspensions: how many are in force and what
// they hold now across the scope's engines, or nil when none is in force.
func (s *Server) suspensionCount() *api.SuspensionCount {
	tbl := s.susp
	n := len(tbl.List())
	if n == 0 {
		return nil
	}
	out := &api.SuspensionCount{Count: n}
	subjects := map[string]bool{}
	tasks, questions, launches, about, _ := s.heldAmongFirings(tbl.List())
	out.Tasks, out.Questions, out.Launches = tasks, questions, launches
	for _, subj := range about {
		subjects[subj] = true
	}
	out.Subjects = len(subjects)
	return out
}

// dropField takes one field out of an object node.
func dropField(obj *ir.Node, name string) {
	if obj == nil || obj.Type != ir.ObjectType {
		return
	}
	for i, f := range obj.Fields {
		if f.String == name {
			obj.Fields = append(obj.Fields[:i], obj.Fields[i+1:]...)
			obj.Values = append(obj.Values[:i], obj.Values[i+1:]...)
			return
		}
	}
}
