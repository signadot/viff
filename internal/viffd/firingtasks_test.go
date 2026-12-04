package viffd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/bind"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// firingWorld is a server's store with the queue's and the reconciler's places, real rules
// (bind.Rules), the server's own runner behind the reconciler's Tasks, and its docket behind the
// reconciler's Asks.
type firingWorld struct {
	t      *testing.T
	srv    *Server
	system entity.Store
	q      *queue.Queue
}

func newFiringWorld(t *testing.T) *firingWorld {
	t.Helper()
	srv := testServer(t)
	srv.firings.halt() // the test takes the reconciler's steps itself, one at a time
	system := entity.As(srv.Store, entity.SystemDefault)
	if err := entity.Track(t.Context(), system); err != nil {
		t.Fatal(err)
	}
	if err := queue.Init(system); err != nil {
		t.Fatal(err)
	}
	if err := obligation.Init(system); err != nil {
		t.Fatal(err)
	}
	return &firingWorld{t: t, srv: srv, system: system, q: &queue.Queue{System: system}}
}

// engine is a reconciler that has kept nothing, with tasks that have kept nothing: what a
// start is, but for the runs this process still follows.
func (w *firingWorld) engine() *obligation.Engine {
	rules := &bind.Rules{System: w.system}
	asks := &firingAsks{s: w.srv, store: w.system, rules: rules}
	rules.Denied, rules.Passed = asks.Denied, asks.Passed
	return &obligation.Engine{System: w.system, Rules: rules,
		// A cancel is given an hour here, so that a task asked to cancel ends by its runner alone.
		Tasks: &firingTasks{s: w.srv, store: w.system, rules: rules, cancelWithin: time.Hour},
		Asks:  asks}
}

func (w *firingWorld) apply(at string, rules map[string]string) int64 {
	w.t.Helper()
	defs := map[string]entity.Payload{}
	for name, src := range rules {
		n, err := codec.ParseNode([]byte("name: "+name+"\n"+src), codec.Tony)
		if err != nil {
			w.t.Fatalf("rule %s: %v", name, err)
		}
		defs[name] = n
	}
	n, err := queue.Add(w.system, "user:"+tester, queue.Request{Kind: queue.Apply, At: at, Charters: map[string]queue.Charter{at: {Rules: defs}}})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, did, _, err := w.q.Step(); err != nil || !did {
		w.t.Fatalf("applying: did=%v err=%v", did, err)
	}
	return n
}

func (w *firingWorld) subject(at string) map[string]any {
	w.t.Helper()
	e, ok, err := w.system.Get(entity.RefAt(strings.Split(at, ".")...))
	if err != nil || !ok {
		w.t.Fatalf("reading %s: there=%v err=%v", at, ok, err)
	}
	o := entity.ToObj(e.Payload)
	delete(o, "@sys")
	return o
}

// until runs rounds of the reconciler, a new one each round where fresh says so, until done
// says the world is as wanted.
func (w *firingWorld) until(fresh bool, limit int, what string, done func() bool) {
	w.t.Helper()
	e := w.engine()
	for deadline := time.Now().Add(60 * time.Second); ; {
		if fresh {
			e = w.engine()
		}
		did, err := e.Once(limit)
		if err != nil {
			w.t.Fatalf("a round of the reconciler: %v", err)
		}
		if done() {
			return
		}
		if time.Now().After(deadline) {
			recs, _ := obligation.Records(w.system)
			var at []string
			for _, r := range recs {
				at = append(at, fmt.Sprintf("%s at %q pending=%v outside=%v why=%q", r.ID(), r.At, r.Pending, r.Outside, r.Why))
			}
			w.t.Fatalf("waiting for %s; the records standing: %s", what, strings.Join(at, "; "))
		}
		if did == 0 && !e.Stale() {
			time.Sleep(20 * time.Millisecond)
		}
	}
}

const spawningRules = `condition:
  subject: {path: "demo.pr.*", value: {stage: open, run: %s}}
action:
  patch: {stage: started}
  spawn: %s
  onDone:
    patch: {stage: built, how: .[status]}
  onFailed:
    patch: {stage: broken, how: .[status], why: .[err]}
`

// Real rules whose actions spawn, walked by the reconciler over the server's store, its routing
// and its runner, which runs the scripts: each subject ends where its rule's hooks put it, and
// each task's record says what was run, where, and how it ended.
func TestARealRulesTaskIsStartedFollowedAndItsHookRun(t *testing.T) {
	for _, mode := range []struct {
		name  string
		fresh bool
		limit int
	}{
		{"one engine", false, 0},
		{"a new engine and new tasks before every step", true, 1},
	} {
		t.Run(mode.name, func(t *testing.T) {
			w := newFiringWorld(t)
			for i, run := range []string{"ok", "fails", "nowhere"} {
				if _, _, err := entity.As(w.system, "user:"+tester).Write(entity.Write{At: entity.RefAt("demo", "pr", fmt.Sprint(i+1)).At(),
					Value: entity.Obj{"stage": "open", "run": run}.Payload()}); err != nil {
					t.Fatal(err)
				}
			}
			n := w.apply("demo", map[string]string{
				"ok":    fmt.Sprintf(spawningRules, "ok", `{script: "true"}`),
				"fails": fmt.Sprintf(spawningRules, "fails", `{script: "exit 3"}`),
				// No runner here runs an agent: the task fails without starting.
				"nowhere": fmt.Sprintf(spawningRules, "nowhere", `{agent: {name: nobody}, prompt: "work"}`),
			})
			ended := func(at, stage string) bool { return w.subject(at)["stage"] == stage }
			w.until(mode.fresh, mode.limit, "every subject at its end", func() bool {
				recs, err := obligation.Records(w.system)
				return err == nil && len(recs) == 0 && ended("demo.pr.1", "built") && ended("demo.pr.2", "broken") && ended("demo.pr.3", "broken")
			})
			for at, want := range map[string]string{"demo.pr.1": "done", "demo.pr.2": "failed", "demo.pr.3": "failed"} {
				if got := w.subject(at)["how"]; got != want {
					t.Errorf("%s: its hook read the task as %v, want %s", at, got, want)
				}
			}
			if why := fmt.Sprint(w.subject("demo.pr.3")["why"]); !strings.Contains(why, "runner") && !strings.Contains(why, "agent") {
				t.Errorf("demo.pr.3 failed without starting, saying %q; want why no runner took it", why)
			}
			// The tasks' records: one for each task that was started, named by the firing, saying
			// its chain, its subject and the runner that ran it. What was refused has one too,
			// failed, and on no runner (decided 2026-12-03: a refusal is on record).
			tasks := entity.Below(w.system, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System)
			got := map[string]string{}
			for _, e := range tasks {
				p := e.Payload
				if !e.Ref.Under(entity.ViffRoot, mirror.System, mirror.InstanceKind) {
					continue
				}
				got[entity.Str(p, "chain")] = fmt.Sprintf("%s %s runner=%v", entity.Str(p, "status"), entity.Str(p, "flow"), entity.Str(p, "runner") != "")
				if !strings.Contains(e.Ref.Name(), fmt.Sprintf("@%d.", n)) {
					t.Errorf("task %s is not named by its rule's revision %d", e.Ref.Name(), n)
				}
			}
			want := map[string]string{
				"ok":      string(task.Done) + ` demo.pr."1" runner=true`,
				"fails":   string(task.Failed) + ` demo.pr."2" runner=true`,
				"nowhere": string(task.Failed) + ` demo.pr."3" runner=false`,
			}
			for chain, w := range want {
				if got[chain] != w {
					t.Errorf("the task of %s: %q, want %q", chain, got[chain], w)
				}
			}
			if len(got) != len(want) {
				t.Errorf("%d tasks' records, want %d: %v", len(got), len(want), got)
			}
		})
	}
}

const longRule = `condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
action:
  patch: {stage: started}
  spawn: {script: "sleep 300"}
  onDone:
    patch: {stage: built}
  onCancelled:
    patch: {stage: stopped}
`

// started is a world in which one rule's task is running on the server's runner; it answers
// the task's id.
func started(t *testing.T, w *firingWorld, fresh bool) string {
	t.Helper()
	if _, _, err := entity.As(w.system, "user:"+tester).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
		Value: entity.Obj{"stage": "open"}.Payload()}); err != nil {
		t.Fatal(err)
	}
	w.apply("demo", map[string]string{"long": longRule})
	var id string
	w.until(fresh, 0, "the task running", func() bool {
		for _, e := range entity.Below(w.system, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System) {
			if e.Ref.Under(entity.ViffRoot, mirror.System, mirror.InstanceKind) && entity.Str(e.Payload, "status") == string(task.Running) {
				id = e.Ref.Name()
			}
		}
		return id != ""
	})
	return id
}

// A rule revision cancelled while its task runs: the runner is asked to cancel the task, the
// task's record ends cancelled, the rule's onCancelled is run, and the firing's record goes.
// With a new engine and new tasks every round, which remember no cancel asked, it ends the same.
func TestACancelledRevisionsRunningTaskIsCancelledOnItsRunner(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("a new engine every round: %v", fresh), func(t *testing.T) {
			w := newFiringWorld(t)
			id := started(t, w, fresh)
			if _, err := queue.Add(w.system, "user:"+tester, queue.Request{Kind: queue.Uninstall, At: "demo", Cancel: true}); err != nil {
				t.Fatal(err)
			}
			if _, did, _, err := w.q.Step(); err != nil || !did {
				t.Fatalf("uninstalling: did=%v err=%v", did, err)
			}
			w.until(fresh, 0, "the firing gone", func() bool {
				recs, err := obligation.Records(w.system)
				return err == nil && len(recs) == 0
			})
			if got := recordAt(t, w.srv, id)["status"]; got != string(task.Cancelled) {
				t.Errorf("the task ended %v, want cancelled", got)
			}
			if got := w.subject("demo.pr.1")["stage"]; got != "stopped" {
				t.Errorf("the subject is at %v, want stopped by onCancelled", got)
			}
		})
	}
}

// What the tasks say is lost: a task whose record says it is being worked, on no runner that
// outlives this process, which this process does not follow. And what is not: one this process
// follows, one a runner elsewhere has, one not yet asked of a runner, and one that ended.
func TestWhichTasksAreLost(t *testing.T) {
	w := newFiringWorld(t)
	ft := &firingTasks{s: w.srv, store: w.system}
	id := started(t, w, false)
	put := func(id, status, runner string) {
		t.Helper()
		if _, _, err := w.system.Write(entity.Write{At: mirror.Ref(id).At(),
			Value: entity.Raw(entity.Obj{"status": status, "runner": runner, "startedAt": "2026-12-03T00:00:00Z"}.Payload())}); err != nil {
			t.Fatal(err)
		}
	}
	put("gone", string(task.Running), "")
	put("gone-local", string(task.Running), "local")
	put("elsewhere", string(task.Running), "http://runner.invalid")
	put("unasked", string(task.Created), "")
	put("over", string(task.Done), "")
	// One on no runner that this process follows all the same.
	put("here", string(task.Running), "")
	here, _, err := w.system.Get(mirror.Ref("here"))
	if err != nil {
		t.Fatal(err)
	}
	w.srv.runs.follow("here", mirror.RunOf(here.Payload), newFed())
	for _, c := range []struct {
		id   string
		want bool
	}{{id, false}, {"gone", true}, {"gone-local", true}, {"elsewhere", false}, {"unasked", false}, {"over", false}, {"here", false}, {"never-was", false}} {
		if got, err := ft.Lost(c.id); err != nil || got != c.want {
			t.Errorf("Lost(%s) = %v, %v; want %v", c.id, got, err, c.want)
		}
	}
}

// A task asked to cancel is overdue once the cancel's time has passed, counted from the first
// time it was asked; one never asked is not.
func TestWhenACancelIsOverdue(t *testing.T) {
	w := newFiringWorld(t)
	ft := &firingTasks{s: w.srv, store: w.system, cancelWithin: 50 * time.Millisecond}
	if over, _ := ft.Overdue("x"); over {
		t.Fatal("a task never asked to cancel is overdue")
	}
	if err := ft.Cancel("x"); err != nil {
		t.Fatal(err)
	}
	if over, _ := ft.Overdue("x"); over {
		t.Fatal("overdue at once")
	}
	time.Sleep(30 * time.Millisecond)
	_ = ft.Cancel("x") // asked again: the time is counted from the first
	time.Sleep(30 * time.Millisecond)
	if over, _ := ft.Overdue("x"); !over {
		t.Fatal("not overdue 60ms after the first ask, with 50ms given")
	}
}

// A suspension covering a rule whose task runs: the runner is asked to hold the task, whose
// record then says it is paused (a script has no boundary to stop at, so it goes on running,
// held at its end); and once the suspension is gone the runner is asked to go on, and the
// record no longer says so.
func TestASuspendedRulesRunningTaskIsHeldOnItsRunnerAndResumed(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("a new engine every round: %v", fresh), func(t *testing.T) {
			w := newFiringWorld(t)
			id := started(t, w, fresh)
			sus, err := suspend.New("demo", "long", suspend.Every, false)
			if err != nil {
				t.Fatal(err)
			}
			sus.Held = map[string]suspend.Holder{"user:" + tester: {Why: "a test", Rules: []string{suspend.RuleKey("demo", "long")}}}
			entitytest.Set(t, w.system, suspend.Ref(sus.ID()), sus.Payload())
			paused := func(want bool) func() bool {
				return func() bool { return (recordAt(t, w.srv, id)["paused"] == true) == want }
			}
			w.until(fresh, 0, "the task paused", paused(true))
			if _, _, err := w.system.Write(entity.Write{At: suspend.Ref(sus.ID()).At()}); err != nil {
				t.Fatal(err)
			}
			w.until(fresh, 0, "the task going on", paused(false))
		})
	}
}

// A task still on its runner when viff stops: the server that comes after follows nothing, and
// the reconciler's first look asks for the task to be worked, which attaches to the run on the
// runner its record names, launching nothing. The task's end then reaches its record through
// the new server, and the rule's hook is run.
func TestATaskOnItsRunnerIsAttachedToAfterARestart(t *testing.T) {
	w := newFiringWorld(t)
	ctx, stop := context.WithCancel(t.Context())
	w.srv.ctx = ctx
	gate := filepath.Join(t.TempDir(), "go")
	if _, _, err := entity.As(w.system, "user:"+tester).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
		Value: entity.Obj{"stage": "open"}.Payload()}); err != nil {
		t.Fatal(err)
	}
	w.apply("demo", map[string]string{"waits": `condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
action:
  patch: {stage: started}
  spawn: {script: "while [ ! -f ` + gate + ` ]; do sleep 0.05; done"}
  onDone:
    patch: {stage: built}
`})
	var id string
	w.until(false, 0, "the task running", func() bool {
		for _, e := range entity.Below(w.system, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System) {
			if e.Ref.Under(entity.ViffRoot, mirror.System, mirror.InstanceKind) && entity.Str(e.Payload, "status") == string(task.Running) {
				id = e.Ref.Name()
			}
		}
		return id != ""
	})
	// viff stops: what it followed is followed no longer. And another starts on the same store,
	// knowing the same runner.
	stop()
	r := localOf(t, w.srv)
	next := issuing(t, NewWithStore(w.srv.Store))
	t.Cleanup(next.stopAllIOs)
	if err := next.RegisterLocalRunner(r.URL, r.Subject); err != nil {
		t.Fatal(err)
	}
	rec, _, err := w.system.Get(mirror.Ref(id))
	if err != nil {
		t.Fatal(err)
	}
	if _, followed := next.runs.followed(id, mirror.RunOf(rec.Payload)); followed {
		t.Fatal("the new server follows a run it never took up")
	}
	w.srv = next
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.until(false, 0, "the subject built", func() bool { return w.subject("demo.pr.1")["stage"] == "built" })
	if got := recordAt(t, next, id)["status"]; got != string(task.Done) {
		t.Errorf("the task ended %v, want done", got)
	}
}

// A task whose record stands and names its runner, which can no longer be started when the
// runner comes to be asked (here the runner's registration has gone): it is ended failed with
// the reason, nothing is launched, and the rule's onFailed reads that end.
func TestATaskThatCanNoLongerBeStartedEndsFailedWithTheReason(t *testing.T) {
	w := newFiringWorld(t)
	if _, _, err := entity.As(w.system, "user:"+tester).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
		Value: entity.Obj{"stage": "open", "run": "ok"}.Payload()}); err != nil {
		t.Fatal(err)
	}
	w.apply("demo", map[string]string{"ok": fmt.Sprintf(spawningRules, "ok", `{script: "true"}`)})
	// One step at a time, to the moment the record is placed and no runner has been asked.
	var id string
	placedNow := func() bool {
		for _, e := range entity.Below(w.system, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System) {
			if e.Ref.Under(entity.ViffRoot, mirror.System, mirror.InstanceKind) && entity.Str(e.Payload, "runner") != "" {
				if got := entity.Str(e.Payload, "status"); got != string(task.Created) {
					t.Fatalf("the task is %s one step after it was placed, want created", got)
				}
				id = e.Ref.Name()
			}
		}
		return id != ""
	}
	e := w.engine()
	for i := 0; !placedNow(); i++ {
		if _, err := e.Once(1); err != nil || i > 100 {
			t.Fatalf("stepping to the placed record: step %d, %v", i, err)
		}
	}
	if _, _, err := w.system.Write(entity.Write{At: runnerEntityRef(LocalRunnerName).At()}); err != nil {
		t.Fatal(err)
	}
	if _, there := findRunner(w.system, LocalRunnerName); there {
		t.Fatal("the runner's registration still stands")
	}
	w.until(false, 0, "the subject broken", func() bool { return w.subject("demo.pr.1")["stage"] == "broken" })
	got := recordAt(t, w.srv, id)
	if got["status"] != string(task.Failed) || !strings.Contains(fmt.Sprint(got["err"]), "runner") {
		t.Errorf("the task's record is %v, want failed saying no runner takes it", got)
	}
	if why := fmt.Sprint(w.subject("demo.pr.1")["why"]); why != fmt.Sprint(got["err"]) {
		t.Errorf("onFailed read %q, want the task's own reason %q", why, got["err"])
	}
}

// An operator's hold on one task is a record, so an engine that has just started holds the
// task as one that saw the hold placed does, and lets it go on when the hold is lifted.
func TestAnOperatorsHoldOnATaskIsReadByAnEngineThatJustStarted(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("a new engine every round: %v", fresh), func(t *testing.T) {
			w := newFiringWorld(t)
			id := started(t, w, fresh)
			paused := func(want bool) func() bool {
				return func() bool { return (recordAt(t, w.srv, id)["paused"] == true) == want }
			}
			if err := obligation.HoldTask(w.system, id, "user:"+tester); err != nil {
				t.Fatal(err)
			}
			w.until(fresh, 0, "the task paused", paused(true))
			if err := obligation.ReleaseTask(w.system, id); err != nil {
				t.Fatal(err)
			}
			w.until(fresh, 0, "the task going on", paused(false))
		})
	}
}
