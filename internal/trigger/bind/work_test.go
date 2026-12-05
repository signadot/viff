package bind

import (
	"fmt"
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
)

// unasked stands where the runners and the asks will: a rule that only writes asks neither.
type unasked struct {
	obligation.Tasks
	obligation.Asks
}

// applyAs applies rules at an address for whoever asks.
func (w *charterWorld) applyAs(by, at string, rules map[string]string) int64 {
	w.t.Helper()
	defs := map[string]entity.Payload{}
	for name, src := range rules {
		defs[name] = node(w.t, "name: "+name+"\n"+src)
	}
	n, err := queue.Add(w.system, by, queue.Request{Kind: queue.Apply, At: at, Charters: map[string]queue.Charter{at: {Rules: defs}}})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, did, _, err := w.q.Step(); err != nil || !did {
		w.t.Fatalf("applying: did=%v err=%v", did, err)
	}
	return n
}

// merge is one commit by who that merges a value into what stands at an address.
func (w *charterWorld) merge(who, at, src string) int64 {
	w.t.Helper()
	_, rev, err := entity.As(w.system, who).Write(entity.Write{At: entity.RefAt(strings.Split(at, ".")...).At(), Value: node(w.t, src)})
	if err != nil {
		w.t.Fatalf("merging into %s as %s: %v", at, who, err)
	}
	return rev
}

// settle runs the reconciler until a round does nothing, and answers how many steps it took.
func (w *charterWorld) settle(e *obligation.Engine) int {
	w.t.Helper()
	steps := 0
	for i := 0; i < 200; i++ {
		did, err := e.Once(0)
		if err != nil {
			w.t.Fatalf("a round of the reconciler: %v", err)
		}
		if did == 0 && !e.Stale() {
			return steps
		}
		steps += did
	}
	w.t.Fatal("the reconciler did not come to rest")
	return 0
}

// text is what stands at an address, without the rules' bookkeeping, as one line; "absent"
// where nothing does.
func (w *charterWorld) text(at string) string {
	w.t.Helper()
	e, ok, err := w.system.Get(entity.RefAt(strings.Split(at, ".")...))
	if err != nil {
		w.t.Fatal(err)
	}
	if !ok {
		return "absent"
	}
	o := entity.ToObj(e.Payload)
	delete(o, "@sys")
	return line(o.Payload())
}

// line is a payload as one line, an object's fields in order of name.
func line(p entity.Payload) string {
	n := ir.Uncomment(p)
	if n == nil {
		return "nil"
	}
	switch {
	case n.Type == ir.ObjectType && n.Tag == "":
		var fs []string
		for i, k := range n.Fields {
			fs = append(fs, k.String+": "+line(n.Values[i]))
		}
		return "{" + strings.Join(sortedStrings(fs), ", ") + "}"
	case n.Type == ir.ArrayType && n.Tag == "":
		var vs []string
		for _, v := range n.Values {
			vs = append(vs, line(v))
		}
		return "[" + strings.Join(vs, ", ") + "]"
	}
	b, err := codec.Marshal(n, codec.Tony)
	if err != nil {
		return fmt.Sprint(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// trouble is the last trouble the rule had about a subject, "" where it had none.
func (w *charterWorld) trouble(at string, rev queue.Rev) string {
	w.t.Helper()
	e, ok, err := w.system.Get(entity.RefAt(strings.Split(at, ".")...))
	if err != nil || !ok {
		w.t.Fatalf("reading %s: ok=%v err=%v", at, ok, err)
	}
	_, why, _, _ := obligation.TroubleOn(e.Payload, rev)
	return why
}

func sortedStrings(in []string) []string {
	out := append([]string{}, in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func newEngineWorld(t *testing.T) (*charterWorld, *obligation.Engine, *Rules) {
	w := newCharterWorld(t)
	if err := obligation.Init(w.system); err != nil {
		t.Fatal(err)
	}
	r := &Rules{System: w.system}
	return w, &obligation.Engine{System: w.system, Rules: r, Tasks: unasked{}, Asks: unasked{}}, r
}

// Real rules that only write, walked by the reconciler from the take to the end over a real
// store: what each leaves on its subject and at the addresses it derives, known beforehand.
func TestARealRulesWritesAreMade(t *testing.T) {
	w, e, _ := newEngineWorld(t)
	w.write(ana, "demo.pr.1", "{stage: new, n: 1, tmp: x, deep: {a: 1, b: 2}}")
	w.write(ana, "demo.pr.2", "{stage: new, n: 2, list: [1, 2]}")
	w.write(ana, "demo.pr.3", "{stage: later, n: 3}")
	n := w.applyAs(ana, "demo", map[string]string{
		// A patch with a constant, a value read from the subject at the firing, a nested merge,
		// and a field removed; and one entity derived at an address the charter names.
		"stage": `condition:
  subject: {path: "demo.pr.*", value: {stage: new, n: 1}}
action:
  patch: {stage: seen, was: .[stage], twice: .[subject.value.n], deep: {b: 3}, tmp: !delete null}
  derive:
  - path: "demo.note"
    id: .[subject.name]
    value: {about: .[subject.ref], n: .[subject.value.n]}
`,
		// A patch that would land on a value that is not an object: trouble, and nothing written.
		"under": `condition:
  subject: {path: "demo.pr.*", value: {stage: new, n: 2}}
action:
  patch: {list: {first: 1}}
`,
		// Two ordered writes: the second reads the state at the firing, not what the first left.
		"twice": `condition:
  subject: {path: "demo.pr.*", value: {stage: later}}
action:
  seq:
  - patch: {stage: first}
  - patch: {stage: second, before: .[subject.value.stage]}
`,
		// A derive outside the address the charter is installed at: refused where it is made.
		"out": `condition:
  subject: {path: "demo.pr.*", value: {stage: later}}
action:
  derive:
  - path: "elsewhere.note"
    id: .[subject.name]
    value: {n: 1}
`,
	})
	rev := func(name string) queue.Rev { return queue.Rev{At: "demo", Rule: name, N: n} }
	steps := w.settle(e)
	t.Logf("%d steps", steps)

	for at, want := range map[string]string{
		"demo.pr.1":        "{deep: {a: 1, b: 3}, n: 1, stage: seen, twice: 1, was: new}",
		"demo.pr.2":        "{list: [1, 2], n: 2, stage: new}",
		"demo.pr.3":        "{before: later, n: 3, stage: second}",
		"elsewhere.note.3": "absent",
	} {
		if got := w.text(at); got != want {
			t.Errorf("%s is %q, want %q", at, got, want)
		}
	}
	// What is derived says what the rule said, and which subject it is about.
	if note := w.text("demo.note.1"); !strings.Contains(note, `about: 'demo.pr."1"'`) || !strings.Contains(note, "n: 1") {
		t.Errorf("the derived demo.note.1 is %q, want it about demo.pr.\"1\" with n: 1", note)
	}
	// Every firing came to its end; a position whose writes were skipped says why on the
	// subject, under its rule, and one whose writes were made says nothing.
	if recs, err := obligation.Records(w.system); err != nil || len(recs) != 0 {
		t.Fatalf("%d records stand at rest (%v)", len(recs), err)
	}
	for _, c := range []struct{ at, rule, want string }{
		{"demo.pr.1", "stage", ""},
		{"demo.pr.2", "under", "list"},
		{"demo.pr.3", "twice", ""},
		{"demo.pr.3", "out", "outside demo"},
	} {
		got := w.trouble(c.at, rev(c.rule))
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("the trouble of %s about %s is %q, want %q in it", c.rule, c.at, got, c.want)
		}
	}
	// Nothing fires again at rest: the rules latched, or their subjects did not change.
	if again := w.settle(e); again != 0 {
		t.Errorf("%d more steps at rest", again)
	}
	// The trouble stands until a write of the rule's about the subject is made: with the field
	// an object, the patch lands, and nothing is said any more.
	w.writeAt(ana, entity.RefAt("demo", "pr", "2").At("list"), "{}")
	w.settle(e)
	if got, want := w.text("demo.pr.2"), "{list: {first: 1}, n: 2, stage: new}"; got != want {
		t.Errorf("demo.pr.2 is %q, want %q", got, want)
	}
	if got := w.trouble("demo.pr.2", rev("under")); got != "" {
		t.Errorf("the trouble of under about demo.pr.2 still stands after its write was made: %q", got)
	}
}

// meddling is rules whose subject somebody else writes once, just after a position's writes
// were worked out and before they are made.
type meddling struct {
	*Rules
	once func()
}

func (m *meddling) Work(r obligation.Record) (obligation.Work, error) {
	w, err := m.Rules.Work(r)
	if m.once != nil {
		m.once()
		m.once = nil
	}
	return w, err
}

// A patch is worked out from the subject as it was read and makes the whole of it: where the
// subject changed in between, the write is not made, and is worked out again from what stands.
func TestAWriteWorkedOutFromAStaleSubjectIsNotMade(t *testing.T) {
	w, e, r := newEngineWorld(t)
	w.write(ana, "demo.pr.1", "{stage: new, n: 1}")
	w.applyAs(ana, "demo", map[string]string{
		"stage": "condition:\n  subject: {path: \"demo.pr.*\", value: {stage: new}}\naction:\n  patch: {stage: seen}\n",
	})
	meddled := false
	e.Rules = &meddling{Rules: r, once: func() {
		w.merge(ben, "demo.pr.1", "{n: 99}")
		meddled = true
	}}
	if err := entity.SetLevel(w.system, entity.RefAt("demo"), entity.ReadWrite, []string{ben}); err != nil {
		t.Fatal(err)
	}
	w.settle(e)
	if !meddled {
		t.Fatal("nobody wrote in between")
	}
	if got, want := w.text("demo.pr.1"), "{n: 99, stage: seen}"; got != want {
		t.Errorf("demo.pr.1 is %q, want %q: the other writer's n, and the rule's stage", got, want)
	}
}

// The writes of one position, asked for directly: what is read where, by position.
func TestWhatAPositionReads(t *testing.T) {
	w, _, r := newEngineWorld(t)
	matched := w.write(ana, "demo.pr.1", "{stage: new, round: 1}")
	n := w.applyAs(ana, "demo", map[string]string{
		"review": `condition:
  subject: {path: "demo.pr.*", value: {stage: new}}
gates:
- name: ok
  mode: ask
action:
  spawn:
    script: "true"
  patch: {stage: reviewing, round: .[subject.value.round]}
  onDone:
    patch: {stage: reviewed, said: .[result], round: .[subject.value.round]}
  onFailed:
    patch: {stage: failed, why: .[err]}
onDenied:
  patch: {stage: refused, by: .[denied.by], round: .[subject.value.round]}
`,
	})
	rev := queue.Rev{At: "demo", Rule: "review", N: n}
	subj := entity.RefAt("demo", "pr", "1")
	// The subject moves on after the firing matched.
	w.write(ana, "demo.pr.1", "{stage: new, round: 2}")
	entitytest.Set(t, w.system, mirror.Ref("t1"), node(t, "{status: done, result: fine}"))
	entitytest.Set(t, w.system, mirror.Ref("t2"), node(t, "{status: failed, err: broke}"))
	r.Denied = func(obligation.Record) (map[string]any, error) {
		return map[string]any{"gate": "ok", "option": "deny", "by": ben}, nil
	}
	rec := func(at obligation.Pos, ended string) obligation.Record {
		return obligation.Record{Rev: rev, Subject: subj, Matched: matched, At: at, Pending: true, Ended: ended}
	}
	for _, c := range []struct {
		name    string
		rec     obligation.Record
		want    string // what the write makes the whole of the subject
		trouble string
	}{
		{"the rule's own action reads the state at the firing", rec("", ""), "{round: 1, stage: reviewing}", ""},
		{"a hook reads the subject as it stands, and the task that ended", rec(".onDone", "t1"), "{round: 2, said: fine, stage: reviewed}", ""},
		{"another hook, another task", rec(".onFailed", "t2"), "{round: 2, stage: failed, why: broke}", ""},
		{"a hook whose task's record is gone cannot read it", rec(".onDone", "t9"), "", "t9"},
		{"onDenied reads the subject as it stands, and the refusal", rec(".onDenied", ""), "{by: " + ben + ", round: 2, stage: refused}", ""},
	} {
		work, err := r.Work(c.rec)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.trouble != "" {
			if !strings.Contains(work.Trouble, c.trouble) || work.Patch != nil {
				t.Errorf("%s: trouble %q, patch %v; want trouble naming %q and no patch", c.name, work.Trouble, work.Patch != nil, c.trouble)
			}
			continue
		}
		if work.Trouble != "" {
			t.Errorf("%s: trouble: %s", c.name, work.Trouble)
			continue
		}
		if got := line(work.Patch); got != c.want {
			t.Errorf("%s: writes %q, want %q", c.name, got, c.want)
		}
		if len(work.When) != 1 {
			t.Errorf("%s: %d conditions on the subject as read, want 1", c.name, len(work.When))
		}
	}
	if _, err := r.Work(rec(".onCancelled", "")); err == nil {
		t.Error("a position the rule does not have has writes")
	}
}

// What a position starts, bound: what its expressions read, by position, and why it is refused
// where it cannot be bound.
func TestWhatAPositionStarts(t *testing.T) {
	w, _, r := newEngineWorld(t)
	matched := w.write(ana, "demo.pr.1", "{stage: new, head: aaa}")
	n := w.applyAs(ana, "demo", map[string]string{
		"review": `condition:
  subject: {path: "demo.pr.*", value: {stage: new}}
gates:
- name: ok
  mode: ask
action:
  spawn:
    agent: {name: viff}
    prompt: "review $[subject.ref] at $[subject.value.head]"
    as: subject
  onDone:
    spawn:
      agent: {name: viff}
      prompt: "after $[result] at $[subject.value.head], err: '$[err]'"
  onFailed:
    spawn:
      agent: {name: viff}
      prompt: "about $[subject.value.never]"
`,
	})
	rev := queue.Rev{At: "demo", Rule: "review", N: n}
	subj := entity.RefAt("demo", "pr", "1")
	w.merge(ana, "demo.pr.1", "{head: bbb}") // the subject moves on after the firing matched
	entitytest.Set(t, w.system, mirror.Ref("t1"), node(t, "{status: done, result: fine}"))
	r.Passed = func(obligation.Record) ([]launch.Passed, error) {
		return []launch.Passed{{Gate: "ok", By: ben}}, nil
	}
	rec := func(at obligation.Pos, ended string) obligation.Record {
		return obligation.Record{Rev: rev, Subject: subj, Matched: matched, At: at, Ended: ended}
	}
	for _, c := range []struct {
		name    string
		rec     obligation.Record
		prompt  string
		chain   string
		actsFor string
		passed  int
		refused string
	}{
		{"the rule's own spawn reads the state at the firing, acts for the subject's owner, and carries the gates passed",
			rec("", ""), `review demo.pr."1" at aaa`, "review", ana, 1, ""},
		{"a hook's spawn reads the task that ended, every fact of it whether or not the task said it, and the subject as it stands, and carries no gate",
			rec(".onDone", "t1"), "after fine at bbb, err: ''", "review.onDone", "", 0, ""},
		{"a spawn that reads what is not there is refused",
			rec(".onFailed", "t1"), "", "review.onFailed", "", 0, "never"},
		{"a hook whose task's record is gone is refused",
			rec(".onDone", "t9"), "", "review.onDone", "", 0, "t9"},
	} {
		spec, refused, err := r.Spawn(c.rec)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if spec.Chain != c.chain || spec.Subject != subj.String() || spec.Occurrence != matched {
			t.Errorf("%s: chain %q subject %q occurrence %d; want %q %q %d", c.name, spec.Chain, spec.Subject, spec.Occurrence, c.chain, subj, matched)
		}
		if c.refused != "" {
			if !strings.Contains(refused, c.refused) {
				t.Errorf("%s: refused %q, want %q in it", c.name, refused, c.refused)
			}
			continue
		}
		if refused != "" || spec.Prompt != c.prompt || spec.ActsFor != c.actsFor || len(spec.Passed) != c.passed {
			t.Errorf("%s: refused %q prompt %q acts for %q passed %d; want %q, %q, %d", c.name, refused, spec.Prompt, spec.ActsFor, len(spec.Passed), c.prompt, c.actsFor, c.passed)
		}
	}
	if _, _, err := r.Spawn(rec(".onDenied", "")); err == nil {
		t.Error("a position the rule does not have starts something")
	}
}

// `subject.task` in the patch beside a spawn is the id of the task the firing starts there: the
// one thing about a firing's task a charter cannot spell, since the id includes the firing. A
// position that starts nothing has no such id, and reading it there is the position's trouble.
func TestThePatchBesideASpawnReadsTheIDOfItsTask(t *testing.T) {
	w, _, r := newEngineWorld(t)
	matched := w.write(ana, "demo.pr.1", "{stage: new}")
	n := w.applyAs(ana, "demo", map[string]string{
		"review": `condition:
  subject: {path: "demo.pr.*", value: {stage: new}}
action:
  spawn:
    script: "true"
  patch: {stage: reviewing, asks: "$[subject.task]~2"}
  onDone:
    patch: {stage: reviewed, by: .[subject.task]}
`,
	})
	rev := queue.Rev{At: "demo", Rule: "review", N: n}
	subj := entity.RefAt("demo", "pr", "1")
	entitytest.Set(t, w.system, mirror.Ref("t1"), node(t, "{status: done, result: fine}"))

	own := obligation.Record{Rev: rev, Subject: subj, Matched: matched, Pending: true}
	work, err := r.Work(own)
	if err != nil || work.Trouble != "" {
		t.Fatalf("the rule's own action: %v, trouble %q", err, work.Trouble)
	}
	want := fmt.Sprintf("demo.review@demo.pr.1@%d.%d", n, matched)
	if own.TaskID() != want {
		t.Fatalf("the firing's task is %q, want %q", own.TaskID(), want)
	}
	if got := entity.Str(work.Patch, "asks"); got != want+"~2" {
		t.Errorf("the patch writes asks %q, want %q", got, want+"~2")
	}

	hook := own
	hook.At, hook.Ended = ".onDone", "t1"
	work, err = r.Work(hook)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(work.Trouble, "subject.task") || work.Patch != nil {
		t.Errorf("a hook that starts nothing: trouble %q, patch %v; want trouble naming subject.task and no patch", work.Trouble, work.Patch != nil)
	}
}

// A RULE'S LAST TROUBLE ABOUT A SUBJECT IS TAKEN AWAY BY ITS NEXT WRITE THAT IS MADE, and a write
// says nothing of trouble where none stands: so a firing's mark is a write at the mark alone,
// which no other rule reading the subject has to read the store about.
func TestTheNextWriteThatIsMadeTakesTheTroubleAway(t *testing.T) {
	w, e, _ := newEngineWorld(t)
	w.applyAs(ana, "demo", map[string]string{
		"stage": "condition:\n  subject: {path: \"demo.pr.*\", value: {stage: new}}\naction:\n  patch: {stage: seen, n: .[subject.value.n]}\n",
	})
	rev := queue.Rev{At: "demo", Rule: "stage", N: 1}
	w.write(ana, "demo.pr.1", "{stage: new}")
	w.settle(e)
	if got := w.trouble("demo.pr.1", rev); !strings.Contains(got, "n") {
		t.Fatalf("with no n to read, the rule's trouble is %q", got)
	}
	w.merge(ana, "demo.pr.1", "{n: 3}")
	w.settle(e)
	if got := w.text("demo.pr.1"); !strings.Contains(got, "stage: seen") {
		t.Fatalf("with n to read the write is not made: %s", got)
	}
	if got := w.trouble("demo.pr.1", rev); got != "" {
		t.Errorf("the write was made and the trouble still stands: %q", got)
	}
}

// A trouble placed between the reading of whether one stands and the write is not left
// standing by a write that said nothing of it: the write is on the condition that none stands,
// is not made, and is made again taking the trouble away.
func TestATroublePlacedMeanwhileIsNotLeftStanding(t *testing.T) {
	w, e, r := newEngineWorld(t)
	w.applyAs(ana, "demo", map[string]string{
		"note": "condition:\n  subject: {path: \"demo.pr.*\", value: {stage: new}}\naction:\n  derive:\n  - path: demo.note\n    id: .[subject.name]\n    value: {about: .[subject.ref]}\n",
	})
	rev := queue.Rev{At: "demo", Rule: "note", N: 1}
	w.write(ana, "demo.pr.1", "{stage: new}")
	placed := false
	e.Rules = &meddling{Rules: r, once: func() {
		at := entity.RefAt("demo", "pr", "1")
		if _, _, err := w.system.Write(entity.Write{At: at.At(), Value: node(t, `{"@sys": {charter: {"demo.note": {trouble: {at: ".", why: earlier, firing: f}}}}}`)}); err != nil {
			t.Fatal(err)
		}
		placed = true
	}}
	w.settle(e)
	if !placed {
		t.Fatal("no trouble was placed in between")
	}
	if got := w.text("demo.note.1"); !strings.Contains(got, "about:") {
		t.Fatalf("the derive was not made: %s", got)
	}
	if got := w.trouble("demo.pr.1", rev); got != "" {
		t.Errorf("the rule's write was made and a trouble placed before it still stands: %q", got)
	}
}
