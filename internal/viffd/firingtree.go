package viffd

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"go.viff.dev/viff/internal/trigger/bind"
	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/flowtree"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
)

// The flow tree of a server that runs rules as records: one view for each charter that stands,
// the root's first, each answering for the tasks its rules started. Everything a view answers
// is read once, when the tree is asked for: the charters' heads, the firings' records and the
// suspensions.
type firingTree struct {
	s      *Server
	queued map[string]queuedCharter
	recs   []obligation.Record
	all    []suspend.Suspension
	bare   []bareTask // the tasks no rule started, which the root's view draws
}

// firingTreeViews is the views a flow tree is drawn from.
func (s *Server) firingTreeViews() ([]*flowtree.View, error) {
	queued, err := s.queuedCharters()
	if err != nil {
		return nil, err
	}
	recs, err := obligation.Records(s.firings.system)
	if err != nil {
		return nil, err
	}
	bare, err := s.bareTasks()
	if err != nil {
		return nil, err
	}
	ft := &firingTree{s: s, queued: queued, recs: recs, all: s.susp.List(), bare: bare}
	views := []*flowtree.View{ft.view("")}
	for _, at := range sortedKeys(queued) {
		if at != "" {
			views = append(views, ft.view(at))
		}
	}
	return views, nil
}

func (ft *firingTree) view(at string) *flowtree.View {
	q := ft.queued[at]
	// inHand is the firings that have tasks in hand, of whichever charter: what is asked of
	// them is asked by a task's id, which is one firing's, or of all the views together.
	inHand := func(yield func(obligation.Record) bool) {
		for _, r := range ft.recs {
			if r.At != obligation.Gate && !yield(r) {
				return
			}
		}
	}
	holding := func(rule string, subj entity.Ref) []string {
		return covering(ft.all, obligation.Record{Rev: queue.Rev{At: at, Rule: rule}, Subject: subj})
	}
	return &flowtree.View{
		Store:  ft.s.firings.system,
		Logger: slog.Default,
		At:     func() string { return at },
		// A task is claimed by Minted, and not by being in hand or by a prefix of its id.
		Owner: func() string { return "" },
		Live:  func(string) bool { return false },
		MatchFlow: func(m match.Match) (out []flow.Task) {
			for r := range inHand {
				if m.MatchRef(r.Subject) {
					for _, id := range r.Outside {
						out = append(out, flow.Task{ID: id, Subject: r.Subject.String()})
					}
				}
			}
			for _, t := range ft.bare {
				if m.MatchRef(flow.SubjectRef(t.subject)) {
					out = append(out, flow.Task{ID: t.id, Subject: t.subject})
				}
			}
			return out
		},
		HeldBy: func(id string) []string {
			for r := range inHand {
				if slices.Contains(r.Outside, id) {
					held, _ := ft.s.firingTaskHeldBy(ft.all, r, id)
					return held
				}
			}
			for _, t := range ft.bare {
				if t.id == id {
					held, _ := ft.s.bareHeldBy(ft.all, t)
					return held
				}
			}
			return nil
		},
		Holding: holding,
		Covering: func(subj entity.Ref) (out []string) {
			for _, t := range q.rules {
				if t.Condition.Subject.IsEmpty() || !t.Condition.Subject.MatchRef(subj) {
					continue
				}
				for _, id := range holding(t.Name, subj) {
					if !slices.Contains(out, id) {
						out = append(out, id)
					}
				}
			}
			slices.Sort(out)
			return out
		},
		RuleNamed: func(name string) (rules.Trigger, bool) {
			i := slices.IndexFunc(q.rules, func(t rules.Trigger) bool { return t.Name == name })
			if i < 0 {
				return rules.Trigger{}, false
			}
			return q.rules[i], true
		},
		Minted: func(task entity.Entity) bool {
			_, ok := firingOfTask(at, task)
			return ok
		},
		Shown: func(tasks []entity.Entity) []entity.Entity { return latestFirings(at, tasks) },
		Progress: func(subject, rule string, shown []entity.Entity) (step int, done, has bool) {
			i := slices.IndexFunc(q.rules, func(t rules.Trigger) bool { return t.Name == rule })
			if i < 0 || len(q.rules[i].Action.Seq) == 0 {
				return 0, false, false
			}
			return ft.progress(at, rule, len(q.rules[i].Action.Seq), flow.SubjectRef(subject), shown)
		},
		Failed: func(subject string, shown []entity.Entity) map[string]string {
			return ft.failed(at, q, flow.SubjectRef(subject), shown)
		},
	}
}

// firingKey is one firing of a rule's, as a task's id names it: the rule, its revision's number
// and the commit it matched at. Of two firings of one rule the later is the one matched at the
// later commit: one revision of a rule stands at a commit.
type firingKey struct {
	rule       string
	n, matched int64
}

// firingOfTask is the firing that started a mirrored task, where a rule of the charter at the
// address did: the task's chain names the rule and the position, its record the subject, and
// its id is the one a firing of that rule at that position about that subject gives its task
// (obligation.Record.TaskID), which ends in the revision's number and the commit matched at.
// Nothing else starts a task of such an id.
func firingOfTask(at string, task entity.Entity) (k firingKey, ok bool) {
	chain := entity.Str(task.Payload, "chain")
	subj, _ := entity.ParseAddr(entity.Str(task.Payload, "flow")) // a tree's tasks have a subject that parses
	k.rule = mirror.TriggerOf(chain)
	pos := obligation.Pos(strings.ReplaceAll(chain[len(k.rule):], ".seq[", "[")) // bind.Chain, back
	// The id of the task a firing of revision 0 matched at commit 0 would start, less that end.
	stem := strings.TrimSuffix(obligation.Record{Rev: queue.Rev{At: at, Rule: k.rule}, At: pos, Subject: subj}.TaskID(), "0.0")
	end, found := strings.CutPrefix(task.Ref.Name(), stem)
	if !found {
		return k, false
	}
	if _, err := fmt.Sscanf(end, "%d.%d", &k.n, &k.matched); err != nil || end != fmt.Sprintf("%d.%d", k.n, k.matched) {
		return k, false
	}
	return k, true
}

// latestFirings keeps, of a subject's tasks that rules of the charter at the address started,
// those of each rule's latest firing; and every task no rule started.
func latestFirings(at string, tasks []entity.Entity) []entity.Entity {
	latest := map[string]firingKey{}
	for _, t := range tasks {
		if k, ok := firingOfTask(at, t); ok {
			if was, seen := latest[k.rule]; !seen || k.matched > was.matched {
				latest[k.rule] = k
			}
		}
	}
	var out []entity.Entity
	for _, t := range tasks {
		if k, ok := firingOfTask(at, t); !ok || k == latest[k.rule] {
			out = append(out, t)
		}
	}
	return out
}

// shownFiring is the id of the firing of the rule's whose tasks are shown: its record's, while
// it stands.
func shownFiring(at, rule string, subj entity.Ref, shown []entity.Entity) (id string, ok bool) {
	for _, t := range shown {
		if k, ok := firingOfTask(at, t); ok && k.rule == rule {
			return obligation.Record{Rev: queue.Rev{At: at, Rule: rule, N: k.n}, Subject: subj, Matched: k.matched}.ID(), true
		}
	}
	return "", false
}

// progress is how far the shown firing of a rule's sequence has got, read from the firing's
// record: standing at an element, the elements before it are over; standing at a hook of the
// sequence's own, or gone, the sequence is over.
func (ft *firingTree) progress(at, rule string, elements int, subj entity.Ref, shown []entity.Entity) (step int, done, has bool) {
	id, ok := shownFiring(at, rule, subj, shown)
	if !ok {
		return 0, false, false
	}
	for _, r := range ft.recs {
		if r.ID() != id {
			continue
		}
		var i int
		if _, err := fmt.Sscanf(string(r.At), "[%d]", &i); err == nil {
			return i, false, true
		}
		if r.At.Hook() {
			return elements, true, true
		}
		return 0, false, true // at the rule's own writes, before its first element
	}
	return elements, true, true
}

// failed is the positions of the shown firings whose writes were skipped, by chain, with why:
// the last trouble each rule of the charter had about the subject, which stands on the subject
// until the rule next writes there (obligation.TroubleOn), where it is the shown firing's.
func (ft *firingTree) failed(at string, q queuedCharter, subj entity.Ref, shown []entity.Entity) map[string]string {
	ent, _, err := ft.s.firings.system.Get(subj) // a subject that is gone says no trouble
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for i, t := range q.rules {
		pos, why, firing, ok := obligation.TroubleOn(ent.Payload, q.revs[i])
		if !ok {
			continue
		}
		if id, ok := shownFiring(at, t.Name, subj, shown); !ok || firing != id {
			continue
		}
		out[bind.Chain(t.Name, pos)] = why
	}
	return out
}
