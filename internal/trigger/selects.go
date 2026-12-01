package trigger

// Whether a rule's subject predicate picks an entity out of the viff instance as it stands: asked of a
// gate's subject before its firing is resumed, and of a firing about to happen.

// Knows reports whether this engine's charter carries a rule by this name. It is knowsTrigger
// under a name another package can say, for the callers that ask an engine about a rule it
// may not hold: viffd, over the engines it runs.
func (e *Engine) Knows(name string) bool { return e.knowsTrigger(name) }

// knowsTrigger reports whether the charter still carries a rule by this name — installed, or
// HELD for a stratum that has not arrived. A held rule installs the moment its stratum does.
func (e *Engine) knowsTrigger(name string) bool {
	e.trigMu.Lock()
	defer e.trigMu.Unlock()
	for _, t := range e.triggers {
		if t.Name == name {
			return true
		}
	}
	for _, t := range e.pending {
		if t.Name == name {
			return true
		}
	}
	return false
}
