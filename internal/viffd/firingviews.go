package viffd

import (
	"fmt"
	"net/http"
	"slices"
	"sort"

	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
)

// The flow views of a server that runs rules as records, read from the firing obligation
// records and the suspensions as they stand. Nothing here is kept: each answer is worked out
// from the store.

// covering is those of the suspensions in force that cover a firing, by id, in order: some
// holder's hold is on the firing's rule, and its subject names the firing's subject, as the
// reconciler reads them (obligation's cover).
func covering(all []suspend.Suspension, r obligation.Record) []string {
	var out []string
	for _, sus := range all {
		if sus.Lists(r.Rev.At, r.Rev.Rule) && sus.CoversSubject(r.Subject) {
			out = append(out, sus.ID())
		}
	}
	sort.Strings(out)
	return out
}

// firingFlows is the tasks the firings have in hand, as rows of the flow listing: the one
// named, or those of the firings the selection covers.
func (s *Server) firingFlows(sel suspend.Suspension, task string) ([]api.FlowRow, error) {
	recs, err := obligation.Records(s.firings.system)
	if err != nil {
		return nil, err
	}
	all := s.susp.List()
	var rows []api.FlowRow
	for _, r := range recs {
		if r.At == obligation.Gate {
			continue // what a firing is owed at its gate is asks
		}
		at, _ := entity.PathSegs(r.Rev.At)
		if task == "" && !(sel.CoversCharter(at, r.Rev.Rule) && sel.CoversSubject(r.Subject)) {
			continue
		}
		for _, id := range r.Outside {
			if task != "" && id != task {
				continue
			}
			held, err := s.firingTaskHeldBy(all, r, id)
			if err != nil {
				return nil, err
			}
			rows = append(rows, api.FlowRow{Kind: api.FlowRowTask, Task: id, Subject: r.Subject.String(),
				Charter: r.Rev.At + ids.AtSep + r.Rev.Rule, HeldBy: held})
		}
	}
	return rows, nil
}

// recordFlows is the tasks in hand where rules run as records, as rows of the flow listing: the
// firings' and those no rule started, the one named or those the selection names.
func (s *Server) recordFlows(sel suspend.Suspension, task string) ([]api.FlowRow, error) {
	rows, err := s.firingFlows(sel, task)
	if err != nil {
		return nil, err
	}
	bare, err := s.bareFlows(sel, task)
	return append(rows, bare...), err
}

// firingHolds is what a suspension holds among the firings: the tasks of those it covers, the
// firings it covers at their gates, whose asks it withdrew, and those it covers that have yet
// to start their work. covers says whether a rule some holder's hold is on still stands.
func (s *Server) firingHolds(sus suspend.Suspension) (tasks, questions, launches int, covers bool, err error) {
	tasks, questions, launches, _, err = s.heldAmongFirings([]suspend.Suspension{sus})
	if err != nil {
		return 0, 0, 0, false, err
	}
	heads, err := queue.Heads(s.firings.system)
	if err != nil {
		return 0, 0, 0, false, err
	}
	// One of every rule of every charter names the work no rule started too, now or later.
	covers = sus.EveryCharter() && sus.Rule == suspend.Every
	for at, h := range heads {
		for rule := range h.Rules {
			covers = covers || sus.Lists(at, rule)
		}
	}
	return tasks, questions, launches, covers, nil
}

// heldAmongFirings is what the suspensions hold among the firings, each firing counted once
// however many of them cover it: its tasks, or at its gate its withdrawn asks as one question,
// or the start it has yet to make; and the tasks no rule started that they hold. With them,
// the subject of each firing or task whose tasks are held, which two may share.
func (s *Server) heldAmongFirings(by []suspend.Suspension) (tasks, questions, launches int, subjects []string, err error) {
	recs, err := obligation.Records(s.firings.system)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	for _, r := range recs {
		if len(covering(by, r)) == 0 {
			continue
		}
		switch {
		case r.At == obligation.Gate:
			questions++
		case len(r.Outside) > 0:
			tasks += len(r.Outside)
			subjects = append(subjects, r.Subject.String())
		default:
			launches++
		}
	}
	// And the tasks no rule started that they hold.
	bare, err := s.bareTasks()
	if err != nil {
		return 0, 0, 0, nil, err
	}
	for _, t := range bare {
		held, err := s.bareHeldBy(by, t)
		if err != nil {
			return 0, 0, 0, nil, err
		}
		if slices.ContainsFunc(held, func(who string) bool { return who != flow.HeldByOperator }) {
			tasks++
			subjects = append(subjects, t.subject)
		}
	}
	return tasks, questions, launches, subjects, nil
}

// rulesHeld is the rules a hold on a suspension is on, by key and in order: those standing now
// that the suspension's charter side names and that by may suspend now. That is what today's
// engine asks each time a rule is about to act (its mayHold), asked once:
//
//   - the system may suspend any rule;
//   - nobody else may suspend a rule the system installed;
//   - a rule is its charter's controller's to suspend: control at the charter's address, or
//     for a baseline rule at the rule's own record;
//   - and it is a subject's controller's to suspend about that subject: by holds control at
//     the place the suspension's subjects stand under, and the rule's subjects can be among
//     them.
//
// A store that attributes nothing has nobody to refuse.
func (s *Server) rulesHeld(sus suspend.Suspension, by string) ([]string, error) {
	system := s.firings.system
	heads, err := queue.Heads(system)
	if err != nil {
		return nil, err
	}
	subjects := false
	if place, ok := sus.SubjectPlace(); ok && entity.PolicyOf(s.Store) != nil {
		if subjects, err = entity.Holds(s.Store, by, entity.Control, place); err != nil {
			return nil, err
		}
	}
	out := []string{}
	for at, h := range heads {
		segs, err := entity.PathSegs(at)
		if at != "" && err != nil {
			return nil, err
		}
		for rule, n := range h.Rules {
			if !sus.CoversCharter(segs, rule) {
				continue
			}
			rev := queue.Rev{At: at, Rule: rule, N: n}
			def, owner, ok, err := queue.Content(system, rev)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, fmt.Errorf("rule %s has no content on record", rev)
			}
			may := entity.IsSystem(by)
			switch {
			case may:
			case entity.IsSystem(owner):
			case entity.PolicyOf(s.Store) == nil:
				may = true
			default:
				place := rev.Ref()
				if at != "" {
					place = entity.RefAt(segs...)
				}
				if may, err = entity.Holds(s.Store, by, entity.Control, place); err != nil {
					return nil, err
				}
				if !may && subjects {
					var t rules.Trigger
					if err := codec.FromNode(def, &t); err != nil {
						return nil, fmt.Errorf("rule %s: %w", rev, err)
					}
					may = t.Condition.Subject.Overlaps(sus.SubjectMatch())
				}
			}
			if may {
				out = append(out, suspend.RuleKey(at, rule))
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// firingTaskHeldBy is who holds one task of a firing's: the operator, where their hold stands
// on it, and the suspensions that cover its firing.
func (s *Server) firingTaskHeldBy(all []suspend.Suspension, r obligation.Record, id string) ([]string, error) {
	var held []string
	if _, yes, err := obligation.TaskHeld(s.firings.system, id); err != nil {
		return nil, err
	} else if yes {
		held = append(held, flow.HeldByOperator)
	}
	return append(held, covering(all, r)...), nil
}

// holdFiringTask takes or lifts the operator's hold on one task of a firing's, where rules run
// as records: a mark by the task's id, which the reconciler reads. While it stands the task is
// held on its runner, and a suspension's lift leaves it; lifting it while a suspension covers
// the firing is refused naming the suspension, as a resume is today. mine is false where no
// firing waits on the task, and nothing was written or answered.
func (s *Server) holdFiringTask(w http.ResponseWriter, r *http.Request, id string, hold bool) (row api.FlowRow, mine, ok bool) {
	recs, err := obligation.Records(s.firings.system)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return row, true, false
	}
	for _, rec := range recs {
		if rec.At == obligation.Gate || !slices.Contains(rec.Outside, id) {
			continue
		}
		all := s.susp.List()
		if by := covering(all, rec); !hold && len(by) > 0 {
			heldBySuspension(w, r, "task "+id, by)
			return row, true, false
		}
		if hold {
			err = obligation.HoldTask(s.firings.system, id, principalOf(r))
		} else {
			err = obligation.ReleaseTask(s.firings.system, id)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return row, true, false
		}
		held, err := s.firingTaskHeldBy(all, rec, id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return row, true, false
		}
		return api.FlowRow{Kind: api.FlowRowTask, Task: id, Subject: rec.Subject.String(),
			Charter: rec.Rev.At + ids.AtSep + rec.Rev.Rule, HeldBy: held}, true, true
	}
	return row, false, false
}
