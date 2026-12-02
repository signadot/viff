package viffd

import (
	"strings"
	"sync"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/client"
	"go.viff.dev/viff/pkg/task"
)

// The rows of TASK-RECORDS.md's tables that are about a launch: each test is one row, and its
// answer is known beforehand. The rows about the record alone are the mirror's
// (pkg/mirror/record_test.go).

// fedHandle is a task whose frames the test sends.
type fedHandle struct{ ch chan task.Event }

func newFed() *fedHandle                                              { return &fedHandle{ch: make(chan task.Event, 16)} }
func (f *fedHandle) Subscribe() (<-chan task.Event, func())           { return f.ch, func() {} }
func (f *fedHandle) SubscribeSince(int64) (<-chan task.Event, func()) { return f.ch, func() {} }
func (f *fedHandle) Pause(string) error                               { return nil }
func (f *fedHandle) Resume(string) error                              { return nil }
func (f *fedHandle) Cancel(string, string) error                      { return nil }
func (f *fedHandle) Steer(string, string, string) error               { return nil }
func (f *fedHandle) SetAutonomy(task.Autonomy, string) error          { return nil }
func (f *fedHandle) Result() string                                   { return "" }
func (f *fedHandle) Err() string                                      { return "" }
func (*fedHandle) Refused() map[string]int                            { return nil }
func (*fedHandle) Agent() (string, map[string]string)                 { return "", nil }
func (f *fedHandle) say(kind, text string)                            { f.ch <- task.Event{Kind: kind, Text: text} }

// countingRunner is a runner that counts what it is asked, and at each launch reads the
// task's record as it stands at that moment.
type countingRunner struct {
	ref    string
	store  entity.Store
	refuse string // a launch is refused with this
	mu     sync.Mutex
	asked  []map[string]any // the record at each launch
	handed []*fedHandle
}

func (r *countingRunner) Ref() string { return r.ref }
func (r *countingRunner) Attach(string) task.Handle {
	panic("attach on a runner that is only launched on")
}
func (r *countingRunner) Launch(l runner.Launch) task.Handle {
	e, _, _ := r.store.Get(mirror.Ref(l.ID))
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, entity.ToObj(e.Payload))
	if r.refuse != "" {
		return task.FailedHandle(r.refuse)
	}
	h := newFed()
	r.handed = append(r.handed, h)
	return h
}
func (r *countingRunner) launches() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.asked)
}

var _ client.Launcher = (*countingRunner)(nil)

func recordAt(t *testing.T, srv *Server, id string) map[string]any {
	t.Helper()
	e, ok, err := srv.Store.Get(mirror.Ref(id))
	if err != nil || !ok {
		t.Fatalf("record of %s: there=%v err=%v", id, ok, err)
	}
	return entity.ToObj(e.Payload)
}

func waitStatus(t *testing.T, srv *Server, id string, want task.Status) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := recordAt(t, srv, id)
		if got["status"] == string(want) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("record of %s = %v, want status %s", id, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func launching(t *testing.T) (*Server, *countingRunner, placed) {
	t.Helper()
	srv := testServer(t)
	r := &countingRunner{ref: "http://runner.invalid", store: srv.Store}
	return srv, r, placed{launcher: r, name: "mirror.runners.r", subject: "sub"}
}

func launchOn(srv *Server, id string, at placed) task.Handle {
	return srv.launch(srv.Store, id, hostedTask{}, at, runner.Launch{ID: id, Script: "true"}, mirror.Meta{Prompt: "work"})
}

// Step 2: the record stands, created and naming its runner, before the runner is asked; and
// what the runner then says of the task makes it running, and ends it.
func TestALaunchWritesTheRecordThenTheRunnerThenAsks(t *testing.T) {
	srv, r, at := launching(t)
	h := launchOn(srv, "p", at)
	if r.launches() != 1 {
		t.Fatalf("%d launches, want 1", r.launches())
	}
	seen := r.asked[0]
	if seen["status"] != string(task.Created) || seen["runner"] != r.ref || seen["runnerName"] != "mirror.runners.r" || seen["runnerSubject"] != "sub" {
		t.Fatalf("the record as the runner was asked = %v, want it created and naming the runner", seen)
	}
	if got := recordAt(t, srv, "p"); got["status"] != string(task.Created) {
		t.Fatalf("status = %v before the runner says anything, want created", got["status"])
	}
	h.(*fedHandle).say(task.EventStatus, string(task.Running))
	running := waitStatus(t, srv, "p", task.Running)
	h.(*fedHandle).say(task.EventStatus, string(task.Done))
	ended := waitStatus(t, srv, "p", task.Done)
	for _, k := range []string{"startedAt", "started", "runner", "prompt"} {
		if seen[k] != running[k] || seen[k] != ended[k] {
			t.Fatalf("%s: %v as asked, %v running, %v ended: one run's record", k, seen[k], running[k], ended[k])
		}
	}
}

// Step 3, row 1: the same launch sent twice is one run, one mirror, and one record.
func TestTheSameLaunchTwiceIsOneRun(t *testing.T) {
	srv, r, at := launching(t)
	h1 := launchOn(srv, "p", at)
	first := recordAt(t, srv, "p")
	h2 := launchOn(srv, "p", at)
	if r.launches() != 1 {
		t.Fatalf("%d launches, want 1", r.launches())
	}
	if h1 != h2 {
		t.Fatal("the second launch answered another handle, want the run's")
	}
	if got := recordAt(t, srv, "p"); got["startedAt"] != first["startedAt"] {
		t.Fatalf("startedAt = %v, was %v: the record was written again", got["startedAt"], first["startedAt"])
	}
	// One mirror: the run's frames are written once each. A second mirror on the one stream
	// would take every other frame, and the two would write over each other.
	f := h1.(*fedHandle)
	f.say(task.EventStatus, string(task.Running))
	waitStatus(t, srv, "p", task.Running)
	f.say(task.EventStatus, string(task.Done))
	waitStatus(t, srv, "p", task.Done)
	// Step 3, row 3: a launch after the run has ended is a new run.
	time.Sleep(time.Millisecond)
	h3 := launchOn(srv, "p", at)
	if r.launches() != 2 || h3 == h1 {
		t.Fatalf("%d launches after the end, want a second, on a handle of its own", r.launches())
	}
	if got := recordAt(t, srv, "p"); got["startedAt"] == first["startedAt"] || got["status"] != string(task.Created) || got["ended"] != nil {
		t.Fatalf("record = %v, want a new run's", got)
	}
}

// Step 2, row 1: a crash after the record, before a runner is named. The launch, made again,
// places it and asks: one run.
func TestALaunchStoppedBeforePlacingCarriesOn(t *testing.T) {
	srv, r, at := launching(t)
	run, opened, err := mirror.Open(srv.Store, "p", mirror.Meta{Prompt: "work"})
	if err != nil || !opened {
		t.Fatalf("open: %v %v", opened, err)
	}
	launchOn(srv, "p", at)
	if r.launches() != 1 {
		t.Fatalf("%d launches, want 1", r.launches())
	}
	got := recordAt(t, srv, "p")
	if got["startedAt"] != string(run) || got["runner"] != r.ref {
		t.Fatalf("record = %v, want the run that was opened, placed on the runner", got)
	}
}

// Step 2, row 2: a crash after the runner is named, before it is asked. The launch, made
// again, asks that runner, whichever the launch would have been routed to now: one run.
func TestALaunchStoppedBeforeAskingAsksTheRunnerNamed(t *testing.T) {
	srv, r, at := launching(t)
	run, _, err := mirror.Open(srv.Store, "p", mirror.Meta{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := mirror.Place(srv.Store, "p", run, r.ref, at.name, at.subject); err != nil || !ok {
		t.Fatalf("place: %v %v", ok, err)
	}
	launchOn(srv, "p", at)
	if r.launches() != 1 {
		t.Fatalf("%d launches, want 1", r.launches())
	}
	if got := recordAt(t, srv, "p"); got["startedAt"] != string(run) || got["runner"] != r.ref {
		t.Fatalf("record = %v, want the run that was opened, on the runner it named", got)
	}
}

// Step 2, row 3: the same two at a restart, for a task nothing waits on. The record ends
// orphaned, and nothing is launched.
func TestARecordNoRunnerTookEndsOrphanedAtRestart(t *testing.T) {
	srv, r, at := launching(t)
	unplaced, _, _ := mirror.Open(srv.Store, "unplaced", mirror.Meta{Prompt: "work"})
	placedRun, _, _ := mirror.Open(srv.Store, "placed", mirror.Meta{Prompt: "work"})
	if ok, err := mirror.Place(srv.Store, "placed", placedRun, r.ref, at.name, at.subject); err != nil || !ok {
		t.Fatalf("place: %v %v", ok, err)
	}
	resumed, err := srv.resumeTasks(srv.Store, "", func(string) bool { return true }, func(string) *trigger.Engine { return nil })
	if err != nil || len(resumed) != 0 {
		t.Fatalf("resume: %d resumed, err %v, want none", len(resumed), err)
	}
	for id, run := range map[string]mirror.Run{"unplaced": unplaced, "placed": placedRun} {
		got := recordAt(t, srv, id)
		if got["status"] != string(task.Failed) || got[mirror.OrphanedField] != true || got["err"] != mirror.OrphanedNotTaken || got["startedAt"] != string(run) {
			t.Fatalf("%s = %v, want it failed and orphaned, no runner having taken it", id, got)
		}
	}
	if r.launches() != 0 {
		t.Fatalf("%d launches at a restart, want none", r.launches())
	}
}

// Step 2, row 7: the runner refuses the launch. The record ends failed, with the refusal.
func TestALaunchTheRunnerRefusesEndsFailed(t *testing.T) {
	srv, r, at := launching(t)
	r.refuse = "launch refused by http://runner.invalid: no such agent"
	launchOn(srv, "p", at)
	got := waitStatus(t, srv, "p", task.Failed)
	if err, _ := got["err"].(string); !strings.Contains(err, "no such agent") {
		t.Fatalf("record = %v, want the refusal as its err", got)
	}
	if got["runner"] != r.ref {
		t.Fatalf("record = %v, want it to name the runner that refused", got)
	}
}

// A launch refused before any runner is asked is a failed run on its record; and where the id
// is being worked, the run that stands is left as it is.
func TestARefusalIsNotWrittenOnARunBeingWorked(t *testing.T) {
	srv, _, at := launching(t)
	srv.refuse(srv.Store, "q", mirror.Meta{Prompt: "work"}, "spawn q: refused")
	if got := waitStatus(t, srv, "q", task.Failed); got["err"] != "spawn q: refused" {
		t.Fatalf("record = %v, want the refusal", got)
	}
	launchOn(srv, "p", at)
	before := recordAt(t, srv, "p")
	rev := srv.Store.Rev()
	srv.refuse(srv.Store, "p", mirror.Meta{Prompt: "another"}, "spawn p: refused")
	time.Sleep(50 * time.Millisecond)
	if after := srv.Store.Rev(); after != rev {
		t.Fatalf("a refusal wrote while the id is being worked: revision %d, then %d", rev, after)
	}
	if got := recordAt(t, srv, "p"); got["status"] != before["status"] || got["startedAt"] != before["startedAt"] {
		t.Fatalf("record = %v, want the run being worked: %v", got, before)
	}
}

// Step 3, row 2: a restart while a run is live, then the same launch. It attaches: no runner
// is launched on, the record is not replaced, and `started` is unchanged.
func TestALaunchOfARunARunnerHasAttaches(t *testing.T) {
	remote := remoteRuntime(t, 30)
	client.HTTP(remote.URL).Launch(runner.Launch{ID: "p", Script: "true"})

	srv, r, at := launching(t)
	run, _, err := mirror.Open(srv.Store, "p", mirror.Meta{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := mirror.Place(srv.Store, "p", run, remote.URL, "", ""); err != nil || !ok {
		t.Fatalf("place: %v %v", ok, err)
	}
	if _, _, err := srv.Store.Write(entity.Write{At: mirror.Ref("p").At(), Value: entity.Obj{"status": string(task.Running)}.Payload()}); err != nil {
		t.Fatal(err)
	}
	before := recordAt(t, srv, "p")

	launchOn(srv, "p", at)
	if r.launches() != 0 {
		t.Fatalf("%d launches of a run a runner has, want none", r.launches())
	}
	got := waitStatus(t, srv, "p", task.Done)
	for _, k := range []string{"started", "startedAt", "runner"} {
		if got[k] != before[k] {
			t.Fatalf("%s = %v after the attach, was %v", k, got[k], before[k])
		}
	}
}
