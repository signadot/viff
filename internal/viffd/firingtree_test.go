package viffd

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.viff.dev/viff/internal/trigger/flowtree"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

func trees(t *testing.T, ts *httptest.Server, query string) []flowtree.Tree {
	t.Helper()
	code, body := get(t, ts, "/flow/tree?format=tony&"+query)
	var out []flowtree.Tree
	if err := codec.Unmarshal([]byte(body), &out, codec.Tony); code != http.StatusOK || err != nil {
		t.Fatalf("flow tree %s = %d %s (%v)", query, code, body, err)
	}
	return out
}

// shape is a tree's nodes as "chain kind status" with whether a task stands there, nested by
// indentation: what the tree says, without the ids.
func shape(nodes []flowtree.Node, indent string) (out []string) {
	for _, n := range nodes {
		line := indent + n.Chain + " " + n.Kind + " " + n.Status
		if n.ID != "" {
			line += " task"
		}
		out = append(out, line)
		out = append(out, shape(n.Children, indent+"  ")...)
	}
	return out
}

func sameLines(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// tasksAt is the ids of the tasks on record whose chain is the one given.
func tasksAt(t *testing.T, system entity.Store, chain string) (ids []string) {
	t.Helper()
	for _, e := range entity.Below(system, mirror.IsTask, 1, entity.ViffRoot, mirror.System, mirror.InstanceKind) {
		if entity.Str(e.Payload, "chain") == chain {
			ids = append(ids, e.Ref.Name())
		}
	}
	return ids
}

func setStage(t *testing.T, system entity.Store, pr, stage string) {
	t.Helper()
	if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: entity.RefAt("demo", "pr", pr).At(),
		Value: entity.Obj{"stage": stage}.Payload()}); err != nil {
		t.Fatal(err)
	}
}

// buildRule is a rule that starts a task about an open demo.pr, and another when that is done.
func buildRule(script string) string {
	return `name: build
condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
action:
  patch: {stage: started}
  spawn: {script: "` + script + `"}
  onDone:
    patch: {stage: built}
    spawn: {script: "true"}
  onFailed:
    patch: {stage: broken}
`
}

// THE FLOW TREE OF A SERVER THAT RUNS RULES AS RECORDS draws a subject's work from the charters'
// heads and the firings' records: the rule's shape under the task its firing started, a hook's
// task under it, the branch not taken as skipped. A second firing of the rule about the
// subject is the one drawn, and nothing of the first: not its task, and not the task of a hook
// the second has not reached.
func TestTheFlowTreeOfAFiring(t *testing.T) {
	_, ts, system := recordsServer(t)
	if code, body := install(t, ts, "?at=demo", buildRule("true")); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	eventually(t, "the first firing over", func() bool {
		recs, err := obligation.Records(system)
		return err == nil && len(recs) == 0 && len(tasksAt(t, system, "build.onDone")) == 1
	})
	first := tasksAt(t, system, "build")
	if len(first) != 1 {
		t.Fatalf("the first firing's tasks: %v, want one", first)
	}
	want := []string{"build root done task", "  build.onDone onDone done task", "  build.onFailed onFailed skipped"}
	got := trees(t, ts, "subject=demo.pr.1")
	if len(got) != 1 || got[0].Subject != `demo.pr."1"` || got[0].Active || len(got[0].Suspended) != 0 ||
		!sameLines(shape(got[0].Roots, ""), want) || got[0].Roots[0].ID != first[0] {
		t.Fatalf("the tree after the first firing: %+v\nshape %q\nwant %q with task %s", got, shape(got[0].Roots, ""), want, first[0])
	}

	// The rule is installed again with a task that goes on running, and the subject opened
	// again: it fires a second time, and its task is another.
	if code, body := install(t, ts, "?at=demo", buildRule("sleep 300")); code != http.StatusCreated {
		t.Fatalf("the second install = %d %s", code, body)
	}
	setStage(t, system, "1", "open")
	var second string
	eventually(t, "the second firing's task running", func() bool {
		for _, id := range tasksAt(t, system, "build") {
			if id != first[0] && entity.Str(mustGet(t, system, mirror.Ref(id)), "status") == string(task.Running) {
				second = id
			}
		}
		return second != ""
	})
	want = []string{"build root running task", "  build.onDone onDone pending", "  build.onFailed onFailed pending"}
	got = trees(t, ts, "subject=demo.pr.1")
	if len(got) != 1 || !got[0].Active || !sameLines(shape(got[0].Roots, ""), want) || got[0].Roots[0].ID != second {
		t.Fatalf("the tree with the second firing's task running: shape %q with task %s\nwant %q with task %s (the first was %s)",
			shape(got[0].Roots, ""), got[0].Roots[0].ID, want, second, first[0])
	}
	// A subject the address does not select has no tree, though a task is in hand; it is one
	// nothing worked on and nothing holds.
	setStage(t, system, "7", "closed")
	if got := trees(t, ts, "subject=demo.pr.7"); len(got) != 0 {
		t.Errorf("the tree of a subject with no work: %+v, want none", got)
	}
}

// A sequence is drawn from where its firing's record stands: the elements before it over, one
// that only wrote as applied, the carrier running; and once the firing is gone, the carrier as
// its sequence ended. A task in hand makes the tree active, and what holds it is said on its
// node and on the tree, as it is on a subject with no work that a suspension would hold.
func TestTheFlowTreeOfASequenceAndWhatHoldsIt(t *testing.T) {
	_, ts, system := recordsServer(t)
	if code, body := install(t, ts, "?at=demo", `name: steps
condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
action:
  seq:
  - patch: {stage: one}
    spawn: {script: "true"}
  - patch: {two: yes}
  - spawn: {script: "sleep 300"}
  onDone:
    patch: {stage: finished}
  onCancelled:
    patch: {stage: stopped}
`); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	var long string
	eventually(t, "the third element's task running", func() bool {
		ids := tasksAt(t, system, "steps.seq[2]")
		if len(ids) != 1 {
			return false
		}
		long = ids[0]
		return entity.Str(mustGet(t, system, mirror.Ref(long)), "status") == string(task.Running)
	})
	got := trees(t, ts, "subject=demo.pr.1")
	want := []string{"steps root running", "  steps.seq[0] seq done task", "  steps.seq[1] seq applied", "  steps.seq[2] seq running task",
		"  steps.onDone onDone pending", "  steps.onCancelled onCancelled pending"}
	if len(got) != 1 || !got[0].Active || !sameLines(shape(got[0].Roots, ""), want) {
		t.Fatalf("the tree with the sequence at its third element: %+v\nshape %q\nwant %q, active", got, shape(got[0].Roots, ""), want)
	}

	// A suspension of the rule: on the task's node, on the tree, and on the tree of a subject
	// the rule could select that has no work. Only the one with a task in hand is active.
	setStage(t, system, "8", "closed")
	code, body := flowDo(t, ts, "suspend", `{charter: "demo:steps", why: a test}`)
	var sus api.FlowRow
	if err := codec.Unmarshal([]byte(body), &sus, codec.Tony); code != http.StatusOK || err != nil {
		t.Fatalf("the suspension answered %d: %s (%v)", code, body, err)
	}
	got = trees(t, ts, "subject=demo.pr.*")
	if len(got) != 2 || got[0].Subject != `demo.pr."1"` || got[1].Subject != `demo.pr."8"` {
		t.Fatalf("the trees under the suspension: %+v, want demo.pr.1's and demo.pr.8's", got)
	}
	held := got[0].Roots[0].Children[2]
	if len(held.HeldBy) != 1 || held.HeldBy[0] != sus.ID || len(got[0].Suspended) != 1 || got[0].Suspended[0] != sus.ID ||
		len(got[0].Roots[0].Children[0].HeldBy) != 0 {
		t.Errorf("under the suspension %s: the running task held by %v, the tree suspended by %v, the done task held by %v",
			sus.ID, held.HeldBy, got[0].Suspended, got[0].Roots[0].Children[0].HeldBy)
	}
	if len(got[1].Roots) != 0 || len(got[1].Suspended) != 1 || got[1].Suspended[0] != sus.ID || got[1].Active {
		t.Errorf("the tree of the subject with no work: %+v, want no roots and suspended by %s", got[1], sus.ID)
	}
	if active := trees(t, ts, "subject=demo.pr.*&active=true"); len(active) != 1 || active[0].Subject != `demo.pr."1"` {
		t.Errorf("the active trees: %+v, want demo.pr.1's alone", active)
	}
	if idle := trees(t, ts, "subject=demo.pr.*&active=false"); len(idle) != 1 || idle[0].Subject != `demo.pr."8"` {
		t.Errorf("the trees that are not active: %+v, want demo.pr.8's alone", idle)
	}
	// A subject the rule could not select is not held by its suspension, and has no tree.
	if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: entity.RefAt("demo", "other", "1").At(),
		Value: entity.Obj{"stage": "closed"}.Payload()}); err != nil {
		t.Fatal(err)
	}
	if got := trees(t, ts, "subject=demo.other.*"); len(got) != 0 {
		t.Errorf("the tree of a subject the suspended rule cannot select: %+v, want none", got)
	}
	if code, body := flowDo(t, ts, "resume", `{charter: "demo:steps"}`); code != http.StatusOK {
		t.Fatalf("the lift answered %d: %s", code, body)
	}

	// The task is cancelled: the sequence stops there, and the firing runs its onCancelled and goes.
	if code, body := flowDo(t, ts, "cancel", `{task: "`+long+`"}`); code != http.StatusOK {
		t.Fatalf("the cancel answered %d: %s", code, body)
	}
	eventually(t, "the firing over", func() bool {
		recs, err := obligation.Records(system)
		return err == nil && len(recs) == 0
	})
	got = trees(t, ts, "subject=demo.pr.1")
	want = []string{"steps root cancelled", "  steps.seq[0] seq done task", "  steps.seq[1] seq applied", "  steps.seq[2] seq cancelled task",
		"  steps.onDone onDone skipped", "  steps.onCancelled onCancelled applied"}
	if len(got) != 1 || got[0].Active || !sameLines(shape(got[0].Roots, ""), want) {
		t.Fatalf("the tree after the cancel: %+v\nshape %q\nwant %q, not active", got, shape(got[0].Roots, ""), want)
	}

	// A second firing that a suspension holds before it has started anything: its record
	// stands, and the tree is still the first firing's, whose sequence is over.
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:steps", why: a test}`); code != http.StatusOK {
		t.Fatalf("the second suspension answered %d: %s", code, body)
	}
	setStage(t, system, "1", "open")
	eventually(t, "the second firing's record standing, held", func() bool {
		recs, err := obligation.Records(system)
		return err == nil && len(recs) == 1 && len(recs[0].Outside) == 0
	})
	got = trees(t, ts, "subject=demo.pr.1")
	if len(got) != 1 || got[0].Active || !sameLines(shape(got[0].Roots, ""), want) {
		t.Fatalf("the tree with a second firing held: %+v\nshape %q\nwant %q still", got, shape(got[0].Roots, ""), want)
	}
}

// A sequence whose firing stands at a hook of the sequence's own is over: the carrier is done,
// and the hook's task is the one in hand.
func TestTheFlowTreeOfASequenceAtItsOwnHook(t *testing.T) {
	_, ts, system := recordsServer(t)
	if code, body := install(t, ts, "?at=demo", `name: steps
condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
action:
  seq:
  - patch: {stage: one}
    spawn: {script: "true"}
  - patch: {two: yes}
  onDone:
    patch: {stage: finished}
    spawn: {script: "sleep 300"}
`); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	eventually(t, "the hook's task running", func() bool {
		ids := tasksAt(t, system, "steps.onDone")
		return len(ids) == 1 && entity.Str(mustGet(t, system, mirror.Ref(ids[0])), "status") == string(task.Running)
	})
	want := []string{"steps root done", "  steps.seq[0] seq done task", "  steps.seq[1] seq applied", "  steps.onDone onDone running task"}
	if got := trees(t, ts, "subject=demo.pr.1"); len(got) != 1 || !got[0].Active || !sameLines(shape(got[0].Roots, ""), want) {
		t.Fatalf("the tree with the sequence at its onDone: %+v\nwant %q, active", got, want)
	}
}

// A hook whose patch cannot be worked out is drawn failed, with why, and not as applied.
func TestTheFlowTreeSaysAHookThatFailed(t *testing.T) {
	_, ts, system := recordsServer(t)
	if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
		Value: entity.Obj{"stage": "open", "first": "todo", "list": []any{1, 2}}.Payload()}); err != nil {
		t.Fatal(err)
	}
	// Another rule's firing about the subject, earlier and with nothing wrong: its task is
	// drawn first, and the failure is said of the hook it is the failure of.
	if code, body := install(t, ts, "?at=demo", `name: before
condition:
  subject: {path: "demo.pr.*", value: {first: todo}}
action:
  spawn: {script: "true"}
  onDone:
    patch: {first: done}
`); code != http.StatusCreated {
		t.Fatalf("the first rule's install = %d %s", code, body)
	}
	eventually(t, "the first rule's firing over", func() bool {
		return entity.Str(mustGet(t, system, entity.RefAt("demo", "pr", "1")), "first") == "done"
	})
	if code, body := install(t, ts, "?at=demo", `name: build
condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
action:
  spawn: {script: "true"}
  onDone:
    patch: {stage: built, list: {first: 1}}
`); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	eventually(t, "the firing over", func() bool {
		recs, err := obligation.Records(system)
		_, _, _, said := obligation.TroubleOn(mustGet(t, system, entity.RefAt("demo", "pr", "1")), queue.Rev{At: "demo", Rule: "build"})
		return err == nil && len(recs) == 0 && said
	})
	got := trees(t, ts, "subject=demo.pr.1")
	want := []string{"before root done task", "  before.onDone onDone applied", "build root done task", "  build.onDone onDone failed"}
	if len(got) != 1 || !sameLines(shape(got[0].Roots, ""), want) {
		t.Fatalf("the tree: %+v\nshape %q\nwant %q", got, shape(got[0].Roots, ""), want)
	}
	_, why, _, _ := obligation.TroubleOn(mustGet(t, system, entity.RefAt("demo", "pr", "1")), queue.Rev{At: "demo", Rule: "build"})
	if hook := got[0].Roots[1].Children[0]; why == "" || hook.Err != why || got[0].Roots[0].Children[0].Err != "" {
		t.Errorf("the failed hook says %q, the other rule's %q, and the subject says %q", hook.Err, got[0].Roots[0].Children[0].Err, why)
	}
}

// What a later firing that started no task left on the subject is not said of the firing
// drawn. The rule's first revision starts a task and then writes; its second only writes, and
// its second write cannot be worked out. The tree is the first firing's still, and its second
// element is applied, as it was.
func TestTheFlowTreeDoesNotSayAnotherFiringsFailure(t *testing.T) {
	_, ts, system := recordsServer(t)
	open := func(stage string) {
		t.Helper()
		if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
			Value: entity.Obj{"stage": stage, "list": []any{1, 2}}.Payload()}); err != nil {
			t.Fatal(err)
		}
	}
	over := func(what string, tasks int) {
		t.Helper()
		eventually(t, what, func() bool {
			recs, err := obligation.Records(system)
			return err == nil && len(recs) == 0 && len(tasksAt(t, system, "build.seq[0]")) == tasks
		})
	}
	open("open")
	if code, body := install(t, ts, "?at=demo", `name: build
condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
action:
  seq:
  - patch: {stage: started}
    spawn: {script: "true"}
  - patch: {two: yes}
`); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	over("the first firing over", 1)
	eventually(t, "the first firing's second write", func() bool {
		return entity.Get(mustGet(t, system, entity.RefAt("demo", "pr", "1")), "two") != nil
	})
	want := []string{"build root done", "  build.seq[0] seq done task", "  build.seq[1] seq applied"}
	if got := trees(t, ts, "subject=demo.pr.1"); len(got) != 1 || !sameLines(shape(got[0].Roots, ""), want) {
		t.Fatalf("the tree after the first firing: %+v\nwant %q", got, want)
	}
	if code, body := install(t, ts, "?at=demo", `name: build
condition:
  subject: {path: "demo.pr.*", value: {stage: again}}
action:
  seq:
  - patch: {stage: seen}
  - patch: {list: {first: 1}}
`); code != http.StatusCreated {
		t.Fatalf("the second install = %d %s", code, body)
	}
	open("again")
	var at obligation.Pos
	eventually(t, "the second firing's trouble on the subject", func() bool {
		var ok bool
		at, _, _, ok = obligation.TroubleOn(mustGet(t, system, entity.RefAt("demo", "pr", "1")), queue.Rev{At: "demo", Rule: "build"})
		return ok
	})
	over("the second firing over", 1)
	if at != "[1]" {
		t.Fatalf("the second firing's trouble is at %q, want its second element", at)
	}
	if got := trees(t, ts, "subject=demo.pr.1"); len(got) != 1 || !sameLines(shape(got[0].Roots, ""), want) || got[0].Roots[0].Children[1].Err != "" {
		t.Fatalf("the tree after the second firing: shape %q, want %q still and no failure said", shape(got[0].Roots, ""), want)
	}
}

// A task is its charter's where its id is the one a firing of a rule of that charter gives
// its task at the position its chain names, about its subject; and of no other charter's,
// though the other's address or a rule of its is spelled the same way as far as it goes.
func TestWhichChartersFiringStartedATask(t *testing.T) {
	subj := entity.RefAt("demo", "pr", "1")
	mk := func(at, rule string, pos obligation.Pos, n, matched int64, chain string) entity.Entity {
		id := obligation.Record{Rev: queue.Rev{At: at, Rule: rule, N: n}, At: pos, Subject: subj, Matched: matched}.TaskID()
		return entity.Entity{Ref: mirror.Ref(id), Payload: entity.Obj{"chain": chain, "flow": subj.String()}.Payload()}
	}
	for _, c := range []struct {
		name  string
		task  entity.Entity
		at    string
		want  firingKey
		wants bool
	}{
		{"a rule's own task, at its charter", mk("demo", "build", "", 2, 52, "build"), "demo", firingKey{"build", 2, 52}, true},
		{"asked of the root", mk("demo", "build", "", 2, 52, "build"), "", firingKey{}, false},
		{"asked of a charter beneath", mk("demo", "build", "", 2, 52, "build"), "demo.sub", firingKey{}, false},
		{"a hook's task", mk("demo", "build", ".onDone", 3, 7, "build.onDone"), "demo", firingKey{"build", 3, 7}, true},
		{"an element's hook's task", mk("demo", "build", "[1].onFailed", 3, 7, "build.seq[1].onFailed"), "demo", firingKey{"build", 3, 7}, true},
		{"a root rule called as an address is, at a hook", mk("", "demo", ".onDone", 2, 9, "demo.onDone"), "", firingKey{"demo", 2, 9}, true},
		{"and asked of the charter at that address", mk("", "demo", ".onDone", 2, 9, "demo.onDone"), "demo", firingKey{}, false},
		{"a task with no chain", mk("demo", "build", "", 2, 52, ""), "demo", firingKey{}, false},
		{"a chain that is another position's", mk("demo", "build", "", 2, 52, "build.onDone"), "demo", firingKey{}, false},
		{"numbers of two digits", mk("demo", "build", "", 12, 340, "build"), "demo", firingKey{"build", 12, 340}, true},
	} {
		if got, ok := firingOfTask(c.at, c.task); ok != c.wants || got != c.want && c.wants {
			t.Errorf("%s: the firing of %s asked of %q = %+v, %v; want %+v, %v", c.name, c.task.Ref.Name(), c.at, got, ok, c.want, c.wants)
		}
	}
	// An id that only begins as a firing's task's does is not one.
	odd := mk("demo", "build", "", 2, 52, "build")
	odd.Ref = mirror.Ref(odd.Ref.Name() + "x")
	if _, ok := firingOfTask("demo", odd); ok {
		t.Errorf("an id with more after the commit was taken for a firing's task")
	}

	// Of two firings' tasks, the later is the one matched at the later commit; a task no
	// rule started is kept beside either.
	a, b := mk("demo", "build", "", 2, 52, "build"), mk("demo", "build", "", 2, 60, "build")
	hook := mk("demo", "build", ".onDone", 2, 52, "build.onDone")
	other := mk("demo", "check", "", 1, 10, "check")
	bare := entity.Entity{Ref: mirror.Ref("by-hand"), Payload: entity.Obj{"flow": subj.String()}.Payload()}
	names := func(es []entity.Entity) (out []string) {
		for _, e := range es {
			out = append(out, e.Ref.Name())
		}
		return out
	}
	if got, want := names(latestFirings("demo", []entity.Entity{a, hook, b, other, bare})), names([]entity.Entity{b, other, bare}); !sameLines(got, want) {
		t.Errorf("the latest firings' tasks: %v, want %v", got, want)
	}
	if got, want := names(latestFirings("demo", []entity.Entity{b, hook, a})), names([]entity.Entity{b}); !sameLines(got, want) {
		t.Errorf("the latest firing's tasks, the later listed first: %v, want %v", got, want)
	}
}
