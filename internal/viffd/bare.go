package viffd

import (
	"net/http"
	"sort"

	"go.viff.dev/viff/internal/trigger/flow"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// TASKS NO RULE STARTED, where rules run as records: a task run by hand (`POST /tasks`) and the
// task an ask's `then` starts. No firing waits on one, and the reconciler knows nothing of it.
//
// What the server says of them and does to them is read from their records each time: a task
// is one of these while its record stands live and names no chain. Nothing is kept, so nothing
// is rebuilt at a start. They are listed among the flows and counted, an operator's hold on one
// is the mark a firing's task is held by, and a suspension holds one as it does today: one of
// every rule of every charter, about the task's subject, held by somebody who may hold work
// about that subject now.

// bareTask is one of them: its id and what it is about, its own id where it is about nothing.
type bareTask struct{ id, subject string }

// bareTasks is the tasks no rule started that are live, in the order of their ids.
func (s *Server) bareTasks() ([]bareTask, error) {
	ents, err := entity.BelowErr(s.firings.system, mirror.IsTask, 1, entity.ViffRoot, mirror.System, mirror.InstanceKind)
	if err != nil {
		return nil, err
	}
	var out []bareTask
	for _, e := range ents {
		if entity.Str(e.Payload, "chain") != "" || !task.Status(entity.Str(e.Payload, "status")).IsLive() {
			continue
		}
		t := bareTask{id: e.Ref.Name(), subject: entity.Str(e.Payload, "flow")}
		if t.subject == "" {
			t.subject = t.id
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out, nil
}

// selects reports whether a selection names the task: one of every rule of every charter, about
// its subject. It is what a suspension in the same words covers.
func (t bareTask) selects(sel suspend.Suspension) bool {
	return sel.CoversCharter(nil, "") && sel.CoversSubject(flow.SubjectRef(t.subject))
}

// bareHeldBy is who holds the task: the operator, where their hold stands on it, and the
// suspensions that cover it, each held by somebody who may hold work about its subject now:
// anybody where the store attributes nothing, or one who holds control at the subject, as the
// system does everywhere.
// A check that cannot be answered covers, as it does today: the work stays held.
func (s *Server) bareHeldBy(all []suspend.Suspension, t bareTask) ([]string, error) {
	var held []string
	if _, yes, err := obligation.TaskHeld(s.firings.system, t.id); err != nil {
		return nil, err
	} else if yes {
		held = append(held, flow.HeldByOperator)
	}
	subj := flow.SubjectRef(t.subject)
	may := func(holder string) bool {
		if entity.PolicyOf(s.Store) == nil {
			return true
		}
		ok, err := entity.Holds(s.Store, holder, entity.Control, subj)
		return err != nil || ok
	}
	var by []string
	for _, sus := range all {
		if !t.selects(sus) {
			continue
		}
		for _, holder := range sus.Holders() {
			if may(holder) {
				by = append(by, sus.ID())
				break
			}
		}
	}
	sort.Strings(by)
	return append(held, by...), nil
}

// bareFlows is the tasks no rule started as rows of the flow listing: the one named, or those
// the selection names.
func (s *Server) bareFlows(sel suspend.Suspension, id string) ([]api.FlowRow, error) {
	tasks, err := s.bareTasks()
	if err != nil {
		return nil, err
	}
	all := s.susp.List()
	var rows []api.FlowRow
	for _, t := range tasks {
		if id != "" && t.id != id || id == "" && !t.selects(sel) {
			continue
		}
		held, err := s.bareHeldBy(all, t)
		if err != nil {
			return nil, err
		}
		rows = append(rows, api.FlowRow{Kind: api.FlowRowTask, Task: t.id, Subject: t.subject, HeldBy: held})
	}
	return rows, nil
}

// bareTaskHeldBy is bareHeldBy for a task by its id, nil where it is not one of them.
func (s *Server) bareTaskHeldBy(id string) []string {
	rows, err := s.bareFlows(suspend.Suspension{}, id)
	if err != nil || len(rows) == 0 {
		return nil
	}
	return rows[0].HeldBy
}

// settleBareTasks asks the runner of each task no rule started to hold it where something holds
// it, and to go on with it where nothing does: after a suspension is placed or lifted, and
// after an operator's hold is. A task not yet running has nobody to ask; it is held as it is
// started (startBare).
func (s *Server) settleBareTasks() error {
	tasks, err := s.bareTasks()
	if err != nil {
		return err
	}
	all := s.susp.List()
	for _, t := range tasks {
		held, err := s.bareHeldBy(all, t)
		if err != nil {
			return err
		}
		if len(held) > 0 {
			err = s.firings.tasks.Hold(t.id)
		} else {
			err = s.firings.tasks.Resume(t.id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// startBare holds a task no rule started as it is started, where something holds work about its
// subject already. Its record stands by now (launch).
func (s *Server) startBare(id string, h task.Handle) {
	if len(s.bareTaskHeldBy(id)) > 0 {
		h.Pause(flow.Actor)
	}
}

// holdBareTask takes or lifts the operator's hold on a task no rule started: the mark a
// firing's task is held by, and the runner asked. Lifting it while a suspension covers the
// task is refused naming the suspension. mine is false where the id is not such a task's.
func (s *Server) holdBareTask(w http.ResponseWriter, r *http.Request, id string, hold bool) (row api.FlowRow, mine, ok bool) {
	rows, err := s.bareFlows(suspend.Suspension{}, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return row, true, false
	}
	if len(rows) == 0 {
		return row, false, false
	}
	var by []string
	for _, who := range rows[0].HeldBy {
		if who != flow.HeldByOperator {
			by = append(by, who)
		}
	}
	if !hold && len(by) > 0 {
		heldBySuspension(w, r, "task "+id, by)
		return row, true, false
	}
	if hold {
		err = obligation.HoldTask(s.firings.system, id, principalOf(r))
	} else {
		err = obligation.ReleaseTask(s.firings.system, id)
	}
	if err == nil {
		err = s.settleBareTasks()
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return row, true, false
	}
	row = rows[0]
	row.HeldBy = s.bareTaskHeldBy(id)
	return row, true, true
}
