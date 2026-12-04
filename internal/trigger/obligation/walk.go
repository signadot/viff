// Package obligation is the firing obligation as one record in the store, and the reconciler
// of those records (docs/platform/engine.md). Every step is one function that makes one
// conditional commit, or one repeatable ask that changes no record; memory decides nothing.
package obligation

import (
	"fmt"
	"strconv"
	"strings"
)

// Action is the shape of one action of a rule: what the walk needs to know of it, and nothing
// of what it says. An action writes to its subject, spawns a task, or carries a sequence of
// elements; and carries hooks, each again an action.
type Action struct {
	Writes                        bool // it patches its subject, or derives
	Spawns                        bool // it starts a task
	Seq                           []*Action
	OnDone, OnFailed, OnCancelled *Action
}

// Shape is a rule revision's shape: its gates, in the rule's order, what a refusal runs, and
// its action.
type Shape struct {
	Gates    []string
	OnDenied *Action
	Action   *Action
}

// Check refuses a shape the walk has no row for.
func (s *Shape) Check() error {
	if s.Action == nil {
		return fmt.Errorf("a rule has an action")
	}
	if err := s.Action.check("the action"); err != nil {
		return err
	}
	if s.OnDenied != nil {
		return s.OnDenied.check("onDenied")
	}
	return nil
}

func (a *Action) check(what string) error {
	if len(a.Seq) > 0 && (a.Writes || a.Spawns) {
		return fmt.Errorf("%s carries a sequence, and so neither writes nor spawns itself: its elements do", what)
	}
	for i, e := range a.Seq {
		el := fmt.Sprintf("%s[%d]", what, i)
		if len(e.Seq) > 0 {
			return fmt.Errorf("%s carries a sequence: an element of a sequence is one action", el)
		}
		if e.OnDone != nil {
			return fmt.Errorf("%s has an onDone: what follows an element is the next one, and after the last the onDone of what carries them", el)
		}
		if err := e.check(el); err != nil {
			return err
		}
	}
	for name, h := range map[string]*Action{"onDone": a.OnDone, "onFailed": a.OnFailed} {
		if h != nil {
			if err := h.check(what + "." + name); err != nil {
				return err
			}
		}
	}
	if c := a.OnCancelled; c != nil && (c.Spawns || len(c.Seq) > 0 || c.OnDone != nil || c.OnFailed != nil || c.OnCancelled != nil) {
		return fmt.Errorf("%s.onCancelled only writes: it may not spawn, carry a sequence, or carry hooks of its own", what)
	}
	return nil
}

// Pos is where a firing is: the gate, or the chain of an action below the rule's name, with
// the element for a sequence. The rule's own action is "", its first element "[0]", its done
// hook ".onDone", that hook's second element ".onDone[1]".
type Pos string

// Gate is the position every firing starts at.
const Gate Pos = "gate"

// Denied is the rule's onDenied, which is not below its action.
const denied = ".onDenied"

// Ended is how things ended where a record is.
type Ended uint8

const (
	Done      Ended = iota // done; or the gate allowed; or the position starts nothing
	Failed                 // failed; or the gate denied
	Cancelled              // a task cancelled
)

// Cancelling reports whether the position is an onCancelled.
func (p Pos) Cancelling() bool { return strings.HasSuffix(string(p), ".onCancelled") }

// Hook reports whether the position is in a hook: below the rule's own action and its elements.
func (p Pos) Hook() bool { return p != Gate && strings.Contains(string(p), ".on") }

// at is the action at a position, and the action that carries it where it is an element.
func (s *Shape) at(p Pos) (act, carrier *Action, idx int, err error) {
	if p == Gate {
		return nil, nil, 0, fmt.Errorf("the gate is not an action")
	}
	act, idx = s.Action, -1
	rest := string(p)
	if strings.HasPrefix(rest, denied) {
		act, rest = s.OnDenied, rest[len(denied):]
	}
	for act != nil && rest != "" {
		switch {
		case rest[0] == '[':
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return nil, nil, 0, fmt.Errorf("%q is not a position", p)
			}
			i, perr := strconv.Atoi(rest[1:end])
			if perr != nil || i < 0 || i >= len(act.Seq) {
				return nil, nil, 0, fmt.Errorf("%q: the rule has no such element", p)
			}
			carrier, idx, act, rest = act, i, act.Seq[i], rest[end+1:]
		case strings.HasPrefix(rest, ".onDone"):
			carrier, idx, act, rest = nil, -1, act.OnDone, rest[len(".onDone"):]
		case strings.HasPrefix(rest, ".onFailed"):
			carrier, idx, act, rest = nil, -1, act.OnFailed, rest[len(".onFailed"):]
		case strings.HasPrefix(rest, ".onCancelled"):
			carrier, idx, act, rest = nil, -1, act.OnCancelled, rest[len(".onCancelled"):]
		default:
			return nil, nil, 0, fmt.Errorf("%q is not a position", p)
		}
	}
	if act == nil {
		return nil, nil, 0, fmt.Errorf("%q: the rule has no such action", p)
	}
	if len(act.Seq) > 0 {
		return nil, nil, 0, fmt.Errorf("%q carries a sequence: a firing is at one of its elements", p)
	}
	return act, carrier, idx, nil
}

// At is the action at a position.
func (s *Shape) At(p Pos) (*Action, error) {
	act, _, _, err := s.at(p)
	return act, err
}

// enter is the position a firing is at when it comes to the action at chain: the action
// itself, or the first element of its sequence.
func enter(chain string, a *Action) Pos {
	if len(a.Seq) > 0 {
		return Pos(chain + "[0]")
	}
	return Pos(chain)
}

// Next is the next position: a function of the rule, where the record is, and how things ended
// there. ok is false where there is none, and the firing obligation is over. It is the only
// place the shape of a rule is looked at (docs/platform/engine.md, "The walk").
func (s *Shape) Next(p Pos, how Ended) (next Pos, ok bool, err error) {
	if p == Gate {
		switch {
		case how == Done:
			return enter("", s.Action), true, nil
		case how == Failed && s.OnDenied != nil:
			return enter(denied, s.OnDenied), true, nil
		}
		return "", false, nil
	}
	act, carrier, idx, err := s.at(p)
	if err != nil {
		return "", false, err
	}
	switch how {
	case Done:
		if carrier == nil {
			// An action with no sequence is a sequence of one element that carries itself.
			if act.OnDone != nil {
				return enter(string(p)+".onDone", act.OnDone), true, nil
			}
			return "", false, nil
		}
		above := string(p)[:strings.LastIndexByte(string(p), '[')]
		if idx+1 < len(carrier.Seq) {
			return Pos(fmt.Sprintf("%s[%d]", above, idx+1)), true, nil
		}
		if carrier.OnDone != nil {
			return enter(above+".onDone", carrier.OnDone), true, nil
		}
	case Failed:
		if act.OnFailed != nil {
			return enter(string(p)+".onFailed", act.OnFailed), true, nil
		}
	case Cancelled:
		if act.OnCancelled != nil {
			return Pos(string(p) + ".onCancelled"), true, nil
		}
	}
	return "", false, nil
}
