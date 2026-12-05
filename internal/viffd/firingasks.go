package viffd

import (
	"fmt"
	"time"

	"go.viff.dev/viff/internal/trigger/bind"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// firingAsks is the asks of rules' gates, as the reconciler asks about them (obligation.Asks).
// An ask is the record every ask is (pkg/mirror, question.go), on the docket, written as a
// gate's question is written today. Nothing waits on it in memory: its record says which
// firing poses it (mirror.FiringField), an answer settles it in one conditional write
// (Server.settle), and the reconciler reads the answer off the record.
//
// It keeps nothing. A clock armed here is a timer of the server's, which a start arms again
// from the records as it does today.
type firingAsks struct {
	s     *Server
	store entity.Store // the system's
	rules *bind.Rules
}

var _ obligation.Asks = (*firingAsks)(nil)

func (fa *firingAsks) docket() entity.Store { return entity.As(fa.store, entity.SystemDocket) }

// Name is the id the firing's ask at a gate goes under. The asks of one rule, gate and subject
// are numbered (ids.AskingName): the last is joined where it is still open, pending or
// withdrawn by a suspension to be put again; where it has settled or was withdrawn for good,
// the ask is a new one under the next number.
func (fa *firingAsks) Name(r obligation.Record, gate string) (string, error) {
	base, err := fa.rules.AskBase(r, gate)
	if err != nil {
		return "", err
	}
	ents, err := entity.BelowErr(fa.docket(), func(ref entity.Ref) bool {
		_, ok := ids.AskingOrdinal(base, ref.Name())
		return ok
	}, 1, entity.ViffRoot, mirror.AskSystem)
	if err != nil {
		return "", err
	}
	top, open := 0, false
	for _, ent := range ents {
		if n, _ := ids.AskingOrdinal(base, ent.Ref.Name()); n > top {
			top, open = n, !stateOf(ent.Payload).ended()
		}
	}
	if top == 0 || open {
		return ids.AskingName(base, max(top, 1)), nil
	}
	return ids.AskingName(base, top+1), nil
}

// askOut is how an ask's record stands, as the walk reads it.
type askOut struct {
	out obligation.Out
}

func (a askOut) ended() bool {
	return a.out == obligation.EndedDone || a.out == obligation.EndedFailed || a.out == obligation.EndedCancelled
}

// stateOf reads an ask's record: settled is a claim standing (`followed`), and the verdict is
// what it says; withdrawn is `orphaned` with no claim, to be put again where a suspension
// withdrew it and over otherwise; anything else is in hand.
func stateOf(p entity.Payload) askOut {
	if res, claimed := mirror.ClaimOf(p); claimed {
		if res.Proceed {
			return askOut{obligation.EndedDone}
		}
		return askOut{obligation.EndedFailed}
	}
	switch entity.Str(p, "status") {
	case mirror.QuestionOrphaned:
		if entity.Get(p, mirror.SuspendedField) != nil {
			return askOut{obligation.Held}
		}
		return askOut{obligation.EndedCancelled}
	case mirror.QuestionAnswered:
		// Answered with no claim: settled by something older than the claim. Read as its
		// verdict says.
		if entity.Str(p, "verdict") == task.Proceed {
			return askOut{obligation.EndedDone}
		}
		return askOut{obligation.EndedFailed}
	}
	return askOut{obligation.InHand}
}

// State is how the ask stands, with the condition that it is as it was read.
func (fa *firingAsks) State(id string) (obligation.State, error) {
	ref := mirror.AskRef(id)
	e, ok, err := fa.docket().Get(ref)
	if err != nil {
		return obligation.State{}, err
	}
	if !ok {
		return obligation.State{Out: obligation.Owed, AsRead: entity.Require{At: ref.At(), Absent: true}}, nil
	}
	return obligation.State{Out: stateOf(e.Payload).out, AsRead: entity.Require{At: ref.At(), Pattern: entity.Unchanged(e.Payload)}}, nil
}

// post writes the ask as a gate's question is written today (mirror.PostQuestion), and on it
// the firing that poses it. Where nobody can be asked it, the ask is written withdrawn for
// good, with the reason: the gate then comes to no yes and no refusal.
func (fa *firingAsks) post(r obligation.Record, gate, id string) (q task.GateQuestion, err error) {
	q, unasked, err := fa.rules.Question(r, gate, id)
	if err != nil {
		return q, err
	}
	docket := fa.docket()
	if unasked == "" {
		if aerr := checkAudience(docket, q); aerr != nil {
			unasked = aerr.Error()
		}
	}
	ref := mirror.AskRef(id)
	if unasked != "" {
		_, _, err := docket.Write(entity.Write{At: ref.At(), Value: entity.Obj{
			"id": id, "gate": gate, "status": mirror.QuestionOrphaned, "why": "nobody could be asked: " + unasked,
			"orphanedAt": fa.s.now().UTC().Format(time.RFC3339Nano), "subject": r.Subject.String(),
			mirror.FromField: mirror.FromRule(r.Rev.Rule, r.Rev.At), mirror.FiringField: r.ID(),
			mirror.SuspendedField: entity.Removed(),
		}.Payload()})
		return q, err
	}
	if !mirror.PostFiringQuestion(docket, task.Pending{Question: q, Tool: "viff:trigger:" + r.Rev.Rule}, r.ID()) {
		return q, fmt.Errorf("ask %s could not be posed: who may answer it was not written", id)
	}
	// The ask is also under the rule's revision, which stands in the request that carried it
	// and is whoever asked for that's: who installed the rule co-owns what it asks, and may
	// answer it unnamed.
	if err := entity.SetUnder(fa.store, ref, r.Rev.Ref()); err != nil {
		return q, err
	}
	return q, fa.own(r, id)
}

// own says on the ask which firing poses it. It is repeatable.
func (fa *firingAsks) own(r obligation.Record, id string) error {
	ref := mirror.AskRef(id)
	_, _, err := fa.docket().Write(entity.Write{At: ref.At(mirror.FiringField), Value: entity.Val(r.ID()),
		When: []entity.Require{{At: ref.At(), Pattern: entity.Present()}}})
	return err
}

// Create makes the ask's record where it is absent. It is the docket's, as every question is,
// and not the rule's.
func (fa *firingAsks) Create(_ entity.Store, r obligation.Record, gate, id string) (bool, error) {
	if _, there, err := fa.docket().Get(mirror.AskRef(id)); err != nil || there {
		return false, err
	}
	_, err := fa.post(r, gate, id)
	return err == nil, err
}

// gateOf is the gate an ask's record says it is of.
func (fa *firingAsks) gateOf(id string) (gate string, pending bool, err error) {
	e, ok, err := fa.docket().Get(mirror.AskRef(id))
	if err != nil || !ok {
		return "", false, err
	}
	return entity.Str(e.Payload, "gate"), entity.Str(e.Payload, "status") == mirror.QuestionPending, nil
}

// Put puts the ask to whoever answers it: it is on the docket from its creation, so what is
// left is that it says whose it is, and that its clock runs. Repeatable.
func (fa *firingAsks) Put(r obligation.Record, id string) error {
	gate, pending, err := fa.gateOf(id)
	if err != nil || !pending {
		return err
	}
	if err := fa.own(r, id); err != nil {
		return err
	}
	q, unasked, err := fa.rules.Question(r, gate, id)
	if err != nil || unasked != "" {
		return err
	}
	if q.Deadline != nil {
		fa.s.armQuestion(fa.docket(), q)
	}
	return nil
}

// Withdraw is the write that withdraws an open ask, as mirror.DropQuestion and HoldQuestion
// write it: orphaned, saying why, and marked the suspension's where it is to be put again.
func (fa *firingAsks) Withdraw(id string, suspension bool) (entity.Path, any) {
	rec := entity.Obj{
		"status":              mirror.QuestionOrphaned,
		"orphanedAt":          fa.s.now().UTC().Format(time.RFC3339Nano),
		"why":                 "the rule no longer selects its subject, so the question it asked is moot",
		mirror.WaitingOnField: entity.Removed(),
		// For good: an ask a suspension had withdrawn is no longer to be put again.
		mirror.SuspendedField: entity.Removed(),
	}
	if suspension {
		rec["why"] = "its rule is suspended: it is asked again when the suspension is lifted"
		rec[mirror.SuspendedField] = true
	}
	return mirror.AskRef(id).At(), rec
}

// Repose puts again an ask a suspension withdrew, under the same id: with the time it had left
// on its clock, and the ballots already cast.
func (fa *firingAsks) Repose(_ entity.Store, r obligation.Record, id string) (bool, error) {
	gate, _, err := fa.gateOf(id)
	if err != nil {
		return false, err
	}
	if err := mirror.ResumeDeadline(fa.docket(), id, fa.s.now()); err != nil {
		return false, err
	}
	q, err := fa.post(r, gate, id)
	if err != nil {
		return false, err
	}
	if q.Deadline != nil {
		fa.s.armQuestion(fa.docket(), q)
	}
	return true, nil
}

// settled is how the firing's asks came out, for the rule side to read (bind.Settled): the
// ask of each gate that says this firing poses it, and the answer its claim holds.
func (fa *firingAsks) settled(r obligation.Record) bind.Settled {
	return func(gate string) (string, task.Resolution, bool, error) {
		base, err := fa.rules.AskBase(r, gate)
		if err != nil {
			return "", task.Resolution{}, false, err
		}
		ents, err := entity.BelowErr(fa.docket(), func(ref entity.Ref) bool {
			_, ok := ids.AskingOrdinal(base, ref.Name())
			return ok
		}, 1, entity.ViffRoot, mirror.AskSystem)
		if err != nil {
			return "", task.Resolution{}, false, err
		}
		for _, ent := range ents {
			if entity.Str(ent.Payload, mirror.FiringField) != r.ID() {
				continue
			}
			if res, claimed := mirror.ClaimOf(ent.Payload); claimed {
				return ent.Ref.Name(), res, true, nil
			}
		}
		return "", task.Resolution{}, false, nil
	}
}

// Passed and Denied are what bind.Rules reads of a firing's gates.
func (fa *firingAsks) Passed(r obligation.Record) ([]launch.Passed, error) {
	return fa.rules.PassedOf(r, fa.settled(r))
}

func (fa *firingAsks) Denied(r obligation.Record) (map[string]any, error) {
	return fa.rules.DeniedOf(r, fa.settled(r))
}

// settleFiringAsk settles the ask a firing obligation record poses, where id is one: nobody
// waits on it in memory, so the answer is the one conditional write (mirror.SettleFiringAsk).
// mine is false where the ask is not a firing's, and the settle goes on as it does today.
func (s *Server) settleFiringAsk(store entity.Store, id string, res task.Resolution) (mine bool, err error) {
	docket := entity.As(store, entity.SystemDocket)
	e, ok, err := docket.Get(mirror.AskRef(id))
	if err != nil || !ok || entity.Str(e.Payload, mirror.FiringField) == "" {
		return false, err
	}
	landed, err := mirror.SettleFiringAsk(docket, id, res, s.now())
	if err != nil || landed {
		return true, err
	}
	standing, ok, err := standingClaim(store, id)
	if err != nil {
		return true, err
	}
	switch {
	case !ok || standing.By == "":
		return true, task.ErrNoSuchDecision // withdrawn: nothing is left to decide
	case standing.of(res):
		return true, nil
	}
	return true, &settlingErr{By: standing.By}
}
