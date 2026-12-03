package bind

import (
	"fmt"

	"go.viff.dev/viff/internal/trigger/asking"
	"go.viff.dev/viff/internal/trigger/firing"
	"go.viff.dev/viff/internal/trigger/gate"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/trouble"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/task"
)

// gateOf is the rule's gate of that name, among those that ask.
func gateOf(t rules.Trigger, name string) (gate.Gate, bool) {
	for _, g := range t.AllGates() {
		if m, err := g.ModeOf(); err == nil && m.Blocks() && g.NameIn(t.Name) == name {
			return g, true
		}
	}
	return gate.Gate{}, false
}

// AskBase is the id the asks of a firing's gate are numbered from: the rule's charter, the
// rule, the gate and the subject, as today (ids.GateID). The first ask goes under it, and each
// one after the last has settled under the next number (ids.AskingName).
func (r *Rules) AskBase(rec obligation.Record, gate string) (string, error) {
	at, err := entity.PathSegs(rec.Rev.At)
	if err != nil {
		return "", err
	}
	return ids.GateID(ids.Owner("", at), rec.Rev.Rule, gate, []entity.Ref{rec.Subject}), nil
}

// Question is the question the record's firing asks at a gate, under id: built as the old
// engine builds it (asking.Asker.Question), from the subject as it stood at the commit the
// firing matched at. unasked is why nobody can be asked it: who it asks or its clock could not
// be settled from the subject.
func (r *Rules) Question(rec obligation.Record, gate, id string) (q task.GateQuestion, unasked string, err error) {
	t, err := r.Trigger(rec.Rev)
	if err != nil {
		return q, "", err
	}
	g, ok := gateOf(t, gate)
	if !ok {
		return q, "", fmt.Errorf("rule %s has no gate %q that asks", rec.Rev, gate)
	}
	// What a gate reads is what the rule's own action reads: the state at the firing.
	at := rec
	at.At = ""
	rd, trouble, err := r.reading(at)
	if err != nil || trouble != "" {
		return q, trouble, err
	}
	spawns := ""
	if t.Action.Spawn != nil {
		action := rec
		action.At = ""
		spawns = action.TaskID()
	}
	q, qerr := r.asker(rec, rd).Question(t, g, id, spawns, rd.oc, rec.Subject)
	if qerr != nil {
		return q, qerr.Error(), nil
	}
	return q, "", nil
}

// asker is the old engine's asker with what building a question reads of it, and nothing that
// waits.
func (r *Rules) asker(rec obligation.Record, rd reading) *asking.Asker {
	return &asking.Asker{
		Store: rd.store, Troubles: &trouble.Log{}, Trace: func(string, ...any) {},
		Scope: func() string { return "" }, At: func() string { return rec.Rev.At },
		CheckAnswerers: func(answerers []string, need int, options []task.Option) error {
			return asking.CheckAnswerers(r.System, answerers, need, options)
		},
	}
}

// Settled is how a firing's asks came out, read from the asks' records by whoever keeps them:
// for the gate of that name, the id of the firing's ask and the answer that settled it, ok
// false where it has none.
type Settled func(gate string) (id string, res task.Resolution, ok bool, err error)

// PassedOf is the gates a firing passed, in the rule's order, as its rule's own spawn carries
// them: a gate that does not block as passed without asking, and one that asked by the answer
// that let it through.
func (r *Rules) PassedOf(rec obligation.Record, settled Settled) ([]launch.Passed, error) {
	t, err := r.Trigger(rec.Rev)
	if err != nil {
		return nil, err
	}
	var out []launch.Passed
	for _, g := range t.AllGates() {
		name := g.NameIn(t.Name)
		if m, err := g.ModeOf(); err == nil && !m.Blocks() {
			out = append(out, launch.Passed{Gate: name, How: launch.PassedAuto})
			continue
		}
		id, res, ok, err := settled(name)
		if err != nil {
			return nil, err
		}
		if ok && res.Proceed {
			out = append(out, asking.PassedBy(name, id, res))
		}
	}
	return out, nil
}

// DeniedOf is the refusal a firing's onDenied is told of: the first gate in the rule's order
// that was answered otherwise than proceed, whichever answered first. nil where none was.
func (r *Rules) DeniedOf(rec obligation.Record, settled Settled) (map[string]any, error) {
	t, err := r.Trigger(rec.Rev)
	if err != nil {
		return nil, err
	}
	for _, g := range t.AllGates() {
		name := g.NameIn(t.Name)
		if m, err := g.ModeOf(); err == nil && !m.Blocks() {
			continue
		}
		_, res, ok, err := settled(name)
		if err != nil {
			return nil, err
		}
		if ok && !res.Proceed {
			return firing.DeniedRecord(name, res), nil
		}
	}
	return nil, nil
}
