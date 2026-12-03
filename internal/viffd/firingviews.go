package viffd

import (
	"sort"

	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/entity"
)

// The flow views of a server that runs rules as records, read from the firing obligation
// records and the suspensions as they stand. Nothing here is kept: each answer is worked out
// from the store.

// covering is those of the suspensions in force that cover a firing, by id, in order: its
// charter covers the firing's rule and its subject the firing's subject, as the reconciler
// reads them (obligation's cover).
func covering(all []suspend.Suspension, r obligation.Record) []string {
	at, _ := entity.PathSegs(r.Rev.At)
	var out []string
	for _, sus := range all {
		if sus.CoversCharter(at, r.Rev.Rule) && sus.CoversSubject(r.Subject) {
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
			rows = append(rows, api.FlowRow{Kind: api.FlowRowTask, Task: id, Subject: r.Subject.String(),
				Charter: r.Rev.At + ids.AtSep + r.Rev.Rule, HeldBy: covering(all, r)})
		}
	}
	return rows, nil
}

// firingHolds is what a suspension holds among the firings: the tasks of those it covers, the
// firings it covers at their gates, whose asks it withdrew, and those it covers that have yet
// to start their work. covers says whether it names a rule that stands.
func (s *Server) firingHolds(sus suspend.Suspension) (tasks, questions, launches int, covers bool, err error) {
	recs, err := obligation.Records(s.firings.system)
	if err != nil {
		return 0, 0, 0, false, err
	}
	one := []suspend.Suspension{sus}
	for _, r := range recs {
		if len(covering(one, r)) == 0 {
			continue
		}
		switch {
		case r.At == obligation.Gate:
			questions++
		case len(r.Outside) > 0:
			tasks += len(r.Outside)
		default:
			launches++
		}
	}
	heads, err := queue.Heads(s.firings.system)
	if err != nil {
		return 0, 0, 0, false, err
	}
	for at, h := range heads {
		segs, _ := entity.PathSegs(at)
		for rule := range h.Rules {
			covers = covers || sus.CoversCharter(segs, rule)
		}
	}
	return tasks, questions, launches, covers, nil
}
