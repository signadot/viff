package bind

import (
	"fmt"
	"sort"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/send"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/runner"
)

// Checks is what the check of a charter request asks of the server it runs in.
type Checks struct {
	// Vet is today's vetting of a charter's rules, all of one owner, against its levels: it
	// refuses with an error, and says of each rule it would hold what that rule waits for. It
	// is vet.Held with the runners checked, given here because nothing below the
	// engine's package imports it.
	Vet func(store entity.Store, confine match.Subtree, reads []match.Subtree, as string, levels []strata.Stratum,
		rules []rules.Trigger, offer func(runner.Launch) error) (held map[string]string, err error)
	// Offer says whether a runner offers a launch; nil asks nobody.
	Offer func(runner.Launch) error
	// Sends says whether a place a charter declares it sends to is an io's out place; nil
	// refuses every send.
	Sends func(to string) bool
}

// Check is the check the queue puts a request through before it applies it (queue.Queue.Check):
// the checks a charter change is put through today, made of the charters as the request would
// leave them. Every charter the request changes is checked whole: its declaration, its levels,
// and every rule that would stand in it, each as whoever its revision is sealed for.
//
// A rule that would be held is rejected, with what it waits for: a request is whole and
// ordered, so there is nothing to wait for the arrival of (docs/platform/engine.md, "The queue").
func (c Checks) Check(k queue.Checking) error {
	var changed []string
	for at, after := range k.After {
		if before, stood := k.Heads[at]; !stood || !sameHead(before, after) {
			changed = append(changed, at)
		}
	}
	sort.Strings(changed)
	for _, at := range changed {
		// A head that holds nothing is no charter: a refused first install leaves one, to say
		// what went wrong, and the address is still nobody's until an install takes it.
		if before, stood := k.Heads[at]; stood && !emptyHead(before) {
			if err := mayChange(k, at, before, k.After[at]); err != nil {
				return err
			}
		}
	}
	for _, at := range changed {
		if err := c.charter(k, at, k.After[at]); err != nil {
			if at == "" {
				return err
			}
			return fmt.Errorf("the charter at %s: %w", at, err)
		}
	}
	return nil
}

// mayChange is whether whoever asked may make the request's changes to what stands at a
// charter: a rule revision is replaced or removed by its owner, as a rule is today (owner
// level on the revision, which is sealed for whoever installed it); a level and the declaration
// are added, changed or removed by whoever owns the charter's address. They have no node of
// their own as a rule revision has: they are part of the charter at its address, and an address
// has one owner. A rule a request adds needs nothing. The system may change anything.
func mayChange(k queue.Checking, at string, before, after queue.Head) error {
	if k.By == "" || entity.IsSystem(k.By) {
		return nil
	}
	for _, name := range sorted(before.Rules) {
		n := before.Rules[name]
		if after.Rules[name] == n {
			continue
		}
		rev := queue.Rev{At: at, Rule: name, N: n}
		if err := entity.Check(k.Store, k.By, entity.OwnerLevel, rev.Ref(), "replacing or removing it"); err != nil {
			return fmt.Errorf("rule %s: %w", rev, err)
		}
	}
	place, err := entity.ParseAddr(at)
	if at == "" {
		place, err = entity.Ref{}, nil
	}
	if err != nil {
		return err
	}
	for _, name := range levelNames(before, after) {
		if samePayload(after.Levels[name], before.Levels[name]) {
			continue
		}
		if err := entity.Check(k.Store, k.By, entity.OwnerLevel, place, "changing a level of the charter there"); err != nil {
			return fmt.Errorf("level %s: %w", name, err)
		}
	}
	if !samePayload(before.Declare, after.Declare) {
		if err := entity.Check(k.Store, k.By, entity.OwnerLevel, place, "changing what the charter there declares"); err != nil {
			return fmt.Errorf("the declaration: %w", err)
		}
	}
	return nil
}

func emptyHead(h queue.Head) bool {
	return len(h.Rules) == 0 && len(h.Levels) == 0 && h.Declare == nil
}

// levelNames is the names of the levels of either head, each once, in order.
func levelNames(a, b queue.Head) []string {
	names := sorted(a.Levels)
	for _, name := range sorted(b.Levels) {
		if _, stood := a.Levels[name]; !stood {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func sameHead(a, b queue.Head) bool {
	if len(a.Rules) != len(b.Rules) || len(a.Levels) != len(b.Levels) || !samePayload(a.Declare, b.Declare) {
		return false
	}
	for name, n := range a.Rules {
		if m, ok := b.Rules[name]; !ok || m != n {
			return false
		}
	}
	for name, l := range a.Levels {
		if m, ok := b.Levels[name]; !ok || !samePayload(l, m) {
			return false
		}
	}
	return true
}

func samePayload(a, b entity.Payload) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return entity.Equal(entity.AsData(a), entity.AsData(b))
}

func (c Checks) charter(k queue.Checking, at string, head queue.Head) error {
	confine, err := match.ParseAt(at)
	if err != nil {
		return err
	}
	var reads []match.Subtree
	for _, def := range declarations(head.Declare) {
		subs, err := match.ReadsFromNode(def)
		if err != nil {
			return err
		}
		reads = append(reads, subs...)
		sends, err := send.FromNode(def, at)
		if err != nil {
			return err
		}
		for _, s := range sends {
			if c.Sends == nil || !c.Sends(s.To) {
				return fmt.Errorf("sends: %s is no io's out place", s.To)
			}
		}
	}
	var levels []strata.Stratum
	for _, name := range sorted(head.Levels) {
		var st strata.Stratum
		if err := codec.FromNode(head.Levels[name], &st); err != nil {
			return fmt.Errorf("level %s: %w", name, err)
		}
		if st.Name != name {
			return fmt.Errorf("the level given as %q says its name is %q", name, st.Name)
		}
		levels = append(levels, st)
	}
	// Each rule is vetted as whoever its revision is sealed for; those of one owner together.
	byOwner := map[string][]rules.Trigger{}
	for _, name := range sorted(head.Rules) {
		n := head.Rules[name]
		var def entity.Payload
		owner := k.By
		if n == k.N {
			def = k.Request.Charters[at].Rules[name]
		} else {
			var ok bool
			if def, owner, ok, err = queue.Content(k.Store, queue.Rev{At: at, Rule: name, N: n}); err != nil {
				return err
			} else if !ok {
				return fmt.Errorf("rule %s@%d has no content on record", name, n)
			}
		}
		if err := rules.CheckFields(def); err != nil {
			return fmt.Errorf("rule %s: %w", name, err)
		}
		var t rules.Trigger
		if err := codec.FromNode(def, &t); err != nil {
			return fmt.Errorf("rule %s: %w", name, err)
		}
		if t.Name != name {
			return fmt.Errorf("the rule given as %q says its name is %q", name, t.Name)
		}
		if _, err := ShapeOf(t); err != nil {
			return err
		}
		byOwner[owner] = append(byOwner[owner], t)
	}
	for _, owner := range sorted(byOwner) {
		if c.Vet == nil {
			return fmt.Errorf("the check of a charter request was given no vetting of rules")
		}
		held, err := c.Vet(k.Store, confine, reads, owner, levels, byOwner[owner], c.Offer)
		if err != nil {
			return err
		}
		for _, name := range sorted(held) {
			return fmt.Errorf("rule %s cannot stand: %s", name, held[name])
		}
	}
	return nil
}

// declarations is a charter's declaration as the documents it was written as: one, or a list.
func declarations(d entity.Payload) []*ir.Node {
	n := ir.Uncomment(d)
	if n == nil {
		return nil
	}
	if n.Type == ir.ArrayType {
		return n.Values
	}
	return []*ir.Node{n}
}

func sorted[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
