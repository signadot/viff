package trigger

import (
	"fmt"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
)

// SetReads declares the subtrees this engine's charter may read outside its own confinement.
//
// Set before the rules are installed, like the confinement itself. Re-setting REPLACES the
// declared set rather than accumulating into it, so an operator narrows a package by setting a
// smaller list; it does not itself check what is already installed against the new set —
// checkReads does that, at install.
func (e *Engine) SetReads(in []match.Subtree) {
	e.readsMu.Lock()
	e.reads = append([]match.Subtree(nil), in...)
	e.readsMu.Unlock()
	// A rule held for reading what was not declared yet is armed by the next pass; and a
	// narrowing is RecheckReads's to refuse, not this.
	e.kick()
}

// Imports is what this engine declares it reads beyond its own address.
func (e *Engine) Reads() []match.Subtree {
	e.readsMu.Lock()
	defer e.readsMu.Unlock()
	return append([]match.Subtree(nil), e.reads...)
}

// readable is everything this engine may read: its own address, and what it declares it reads.
//
// Its own address is always readable and is never written down — a package reading what it
// wrote is not a dependency on anybody, and requiring it to be declared would make every
// charter carry a line that says nothing.
func (e *Engine) readable() match.Matches {
	out := match.Matches{e.confine.Match()}
	for _, im := range e.Reads() {
		out = append(out, im.Match())
	}
	return out
}

// checkReads refuses a rule that reads outside what its package declares.
//
// Unconfined engines are unchecked: baseline has no address to be outside of, and a charter that
// may write anywhere has nothing a reads graph would tell anybody.
func (e *Engine) checkReads(t rules.Trigger) error {
	if !e.confine.Confined() {
		return nil
	}
	allowed := e.readable()
	for _, st := range t.OutsideReads() {
		if allowed.Contains(st.Match()) {
			continue
		}
		return fmt.Errorf("rule %q reads %s, which %s does not declare: a charter installed at an "+
			"address reads inside it and what it declares, so that the graph over packages can be "+
			"checked for a cycle. Add it: `reads: [%s]`%s",
			t.Name, st.ReadText(), e.confine, st.Stamp(), match.ReadsHint(e.Reads()))
	}
	return nil
}

// RecheckReads asks the reads check of every rule already installed, which is what an operator
// narrowing a declaration needs: a rule that was allowed under the old declaration and is not under
// the new one must refuse the CHANGE rather than be quietly left standing outside it.
func (e *Engine) RecheckReads() error {
	for _, t := range e.Triggers() {
		if err := e.checkReads(t); err != nil {
			return fmt.Errorf("%w — it is installed, so widen the declaration or remove the rule "+
				"first", err)
		}
	}
	return nil
}
