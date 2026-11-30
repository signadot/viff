package trigger

import (
	"fmt"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/exprs"
	"go.viff.dev/viff/pkg/mirror"
)

// advise returns the notes a charter earns without being wrong: shapes that install and run,
// and that an author may not have meant.
//
// They are warnings rather than refusals because each is a legitimate thing to write. What
// they have in common is that the charter reads as one sentence and means another, and the
// difference only shows up in production — which is the definition of the thing worth saying
// at install.
func advise(t rules.Trigger) []string {
	var out []string
	if w := adviseSampling(t); w != "" {
		out = append(out, w)
	}
	out = append(out, adviseDenyLatch(t)...)
	out = append(out, adviseHookFlatRef(t)...)
	return out
}

// adviseHookFlatRef names the name a completion hook cannot resolve, at install rather than at
// the firing nobody is watching.
//
// A HOOK'S NAMES RESOLVE AGAINST THE TASK, not against the subject. That is right — a hook is
// woken by a task finishing and is handed its record — and it is the opposite of what the rule
// beside it reads like, because in the ACTION two lines above, the names ARE the subject's:
//
//	action:
//	  patch: {stage: claimed, covering: !get-path {…}}   # covering here is the subject's
//	  onDone:
//	    patch: {sha: .[covering]}                        # …and here it is nothing at all
//
// What that costs is the whole firing. The name does not resolve, the patch is refused, and the
// record stays exactly where it was — a cursor stuck in `claimed` with a completed task beside it
// (git-issue 91jktrr3h12ksa8fgsn0). It IS written down, onto the task's own record under `hook`,
// which is where an operator who already suspects a hook goes looking; this is for the operator
// who does not yet.
//
// `subject` is the one name that still means the subject inside a hook, so the note says to
// spell it `subject.value.<name>`.
//
// ADVICE, NOT A REFUSAL, and the reason is mirror.RecordFields: it is a list maintained beside
// the writes, so a field added to a task record and not added there would make a correct hook
// refuse to install. A note that is occasionally unnecessary is the right failure for a list
// that can be a name short.
func adviseHookFlatRef(t rules.Trigger) []string {
	var out []string
	for _, h := range hooksOf(&t.Action) {
		for _, name := range flatRefs(h.act.Patch) {
			if mirror.RecordFields[name] {
				continue
			}
			out = append(out, fmt.Sprintf(
				"%s reads %s, which a task record does not carry — a hook's names are the "+
					"TASK's (%s), where the action above it has the subject's. If %s is a field "+
					"of the subject, spell it subject.value.%s; the firing writes nothing at all "+
					"as it stands",
				h.chain, name, "status, result, data, err, flow, chain, …", name, name))
		}
	}
	return out
}

// hookHere is one completion hook and the chain that names it, for a message that says WHICH.
type hookHere struct {
	chain string
	act   *action.Action
}

// hooksOf collects the completion hooks under an action, including those of a sequence's
// elements — a `seq` element carries its own off-ramps, and they deref the same way.
func hooksOf(a *action.Action) []hookHere {
	if a == nil {
		return nil
	}
	var out []hookHere
	for _, h := range []struct {
		name string
		act  *action.Action
	}{
		{"onDone", a.OnDone}, {"onFailed", a.OnFailed},
		{"onCancelled", a.OnCancelled},
	} {
		if h.act != nil {
			out = append(out, hookHere{chain: h.name, act: h.act})
		}
	}
	for i := range a.Seq {
		for _, h := range hooksOf(&a.Seq[i]) {
			out = append(out, hookHere{chain: fmt.Sprintf("seq[%d].%s", i, h.chain), act: h.act})
		}
	}
	return out
}

// flatRefs is every name a payload's expressions read from the environment (exprs.Reads), once
// each, in the order first read: `.[covering]` and `.[covering.sha]` both read `covering`.
// `subject` and `$env` are not task fields and are not this function's business.
func flatRefs(p entity.Payload) []string {
	seen := map[string]bool{}
	var out []string
	refs.EachText(p, func(s string) {
		reads, err := exprs.ReadsIn(s)
		if err != nil {
			return
		}
		for _, r := range reads {
			if name := r[0]; name != refs.RefSubject && name != exprs.Env && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	})
	return out
}

// adviseDenyLatch names the half of a gated rule nobody writes: what a NO means.
//
// A denied firing writes nothing at all — deliberately, so that a firing which did not happen
// leaves no trace of having happened. The consequence is that the subject is left in the exact
// state that asked the question. Any later commit that touches it re-selects it, the rule
// fires again, and the gate asks again — a new question, to somebody who already answered the
// last one.
//
// The latch a well-formed rule carries cannot help: it lives in the ACTION, and on a deny the
// action never runs. So this is not a defect an author can fix by writing the rule better —
// which is why it earns a note rather than a refusal, and why the note has to say what to
// write instead of only what is wrong.
//
// A warning rather than an error for the other reason too: re-asking is a legitimate thing to
// want. "Ask again next time somebody touches it" is a real autonomy, and a rule that means it
// is indistinguishable from one that forgot.
func adviseDenyLatch(t rules.Trigger) []string {
	pred := t.Condition.Subject.Predicate()
	if pred == nil {
		// No payload predicate: the subject is selected by system/kind alone, so nothing a
		// deny could write would deselect it. A different note, and not this one.
		return nil
	}
	// The rule's refusal, however it was written; one that cannot be read is vet's to refuse.
	var denied action.Action
	if d := t.DeniedAction(); d != nil {
		denied = *d
	}
	// The same relation the refusal uses, and the same tolerance: a note is earned by a
	// refusal the check can SEE leaves the subject where it was, never by one it merely
	// cannot decide. Advice that is wrong is worse than silence for whoever reads it.
	if rules.Latches(pred, denied) {
		return nil
	}
	var out []string
	for _, g := range t.AllGates() {
		m, err := g.ModeOf()
		if err != nil || !m.Blocks() {
			continue // auto passes without asking anybody; nothing to refuse
		}
		out = append(out, fmt.Sprintf("gate %q blocks, and its refusal does not advance the "+
			"subject past its own predicate (%s): a denied firing writes nothing at all, so "+
			"the subject stays in the state that asked and the next commit to touch it re-poses "+
			"this question over the answer it already has. Say what a no means — "+
			"`onDenied: {patch: {…}}` on the rule, beside `action`, writing one of those paths a "+
			"value the predicate refuses", g.NameIn(t.Name), rules.PathList(rules.ReadPaths(pred))))
	}
	return out
}

// adviseSampling names the difference between the two sentences a narrow `on` can be read as.
//
// A trigger with an `on` fires ONCE, at the edge, over the subject set as it stood at that
// commit. If the subject or the condition reads a subtree the cause does not cover, a member
// arriving afterwards is not acted on — until the cause falls and rises again. That is
// deterministic and often exactly right, and it is not what "ship every reviewed PR when CI is
// green" sounds like:
//
//	on:      { path: "ci.status.*", value: { state: green } }
//	subject: { path: "demo.pr.*",   value: { stage: reviewed } }
//
// says *ship everything reviewed AT THE MOMENT CI went green*, not *while CI is green*. The
// second is what you get by dropping the `on` and keeping the condition as a `when`: then
// every commit re-evaluates, and a PR arriving later is picked up.
func adviseSampling(t rules.Trigger) string {
	if t.Condition.On == nil {
		return "" // no cause named: every commit re-evaluates, so nothing is sampled
	}
	covered := map[match.Subtree]bool{}
	for _, st := range t.Condition.On.Subtrees() {
		covered[st] = true
	}
	var missed []match.Subtree
	for _, st := range append(t.Condition.When.Subtrees(), match.MatchWhen(t.Condition.Subject).Subtrees()...) {
		if !covered[st] && !covered[st.Parent()] {
			missed = append(missed, st)
		}
	}
	if len(missed) == 0 {
		return ""
	}
	return fmt.Sprintf("`on` does not cover %s, which this rule also reads. It fires at the "+
		"edge over whatever stood there THEN — an entity arriving afterwards waits for the "+
		"cause to fall and rise again. If you meant \"whenever this holds\" rather than \"at "+
		"the moment it became true\", drop the `on` and let the condition be a `when`",
		subtreeList(missed))
}

// subtreeList renders (system, kind) pairs for a diagnostic.
func subtreeList(sts []match.Subtree) string {
	out := ""
	for i, st := range sts {
		if i > 0 {
			out += ", "
		}
		out += entity.JoinSegs(st.Path())
	}
	return out
}

// adviseDeriveClobber names the field one rule DERIVES and another rule PATCHES at the same
// address — the shape that quietly resets a flow every time the charter is installed.
//
// AN INSTALL IS A RE-FIRE. Installing a charter evaluates its rules against what is already
// there, which is what makes an install act on the world rather than only on what happens next,
// and is correct. A derive is a tony patch merged at depth, so it overwrites exactly the fields
// it names and leaves the rest — which means a derive naming a field ANOTHER rule owns rewrites
// that field on every install, over whatever the flow had reached:
//
//	after installing the record rule and landing 131      131 records, reviewed: pending
//	after setting every record to reviewed: baseline      131 baseline
//	after installing the FULL charter (rule 1 unchanged)  1 baseline, 85 pending, 46 gathered
//
// Nothing failed there; the derive simply wrote `reviewed: pending` over `reviewed: baseline` at
// every address, and `reviewed` was the flow's latch (git-issue 2c6z0ahwh12kraxbgnn0). Any
// charter edit — adding a rule, fixing a prompt — goes through the same path.
//
// IT IS A STATIC QUESTION, which is that issue's own conclusion: the derive's address and the
// other rule's subject are both known at install, and so are the field names on each side. What
// it cannot know is which of the two the author meant, so it is a note.
//
// THE REMEDY THE NOTE POINTS AT is not "stop deriving": it is for the derive to state only the
// facts it owns and for the flow to start on an ABSENCE — `!not.has-path reviewed` rather than a
// written `pending`. An absence is nobody's to overwrite, and it survives a restart where
// `!not {x: null}` would not.
func (e *Engine) adviseDeriveClobber(t rules.Trigger) []string {
	var out []string
	installed := e.Triggers()
	// Both directions, because either rule may be the one arriving: this rule's derive over an
	// installed rule's patch, and an installed rule's derive over this one's patch.
	out = append(out, clobberNotes(t, installed)...)
	for _, other := range installed {
		if other.Name == t.Name {
			continue
		}
		out = append(out, clobberNotes(other, []rules.Trigger{t})...)
	}
	return out
}

// clobberNotes is one direction: the fields deriver's derives write that any of writers' patches
// also write, at an address the derive covers.
func clobberNotes(deriver rules.Trigger, writers []rules.Trigger) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range deriver.Action.AllDerives() {
		derived := refs.PayloadPaths(derivePayload(d))
		if len(derived) == 0 {
			continue
		}
		cover := match.Matches{d.Match()}
		for _, w := range writers {
			if w.Name == deriver.Name {
				continue
			}
			if !cover.Contains(w.Condition.Subject) {
				continue
			}
			for path := range refs.PayloadPaths(w.Action.Patch) {
				if _, both := derived[path]; !both {
					continue
				}
				key := deriver.Name + "/" + w.Name + "/" + path
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, fmt.Sprintf(
					"%q derives %s at %s, and %q patches the same field on the same address. An "+
						"install RE-FIRES every rule over everything it selects, so re-applying "+
						"this charter rewrites %s wherever %q had moved it — silently, and "+
						"whatever the edit was. If %s is the flow's own state, derive the facts "+
						"this rule owns and let %q start from its ABSENCE (`!not.has-path %s`) "+
						"rather than from a value something else writes",
					deriver.Name, path, d.Addr(), w.Name, path, w.Name, path, w.Name, path))
			}
		}
	}
	return out
}

// derivePayload is a derive's content whichever form it was written in — a plain value, or a
// fan-out's per-element one.
func derivePayload(d action.DeriveTarget) entity.Payload {
	if d.Each != nil {
		return d.Each.Value
	}
	return d.Payload
}
