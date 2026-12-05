package mirror

import (
	"errors"
	"sync"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/task"
)

// The tests of the tables of the task record's design (docs/platform/engine.md, "The task record") that are about the record alone: each is one row, and
// its answer is known beforehand. The rows about a launch are viffd's (launch_test.go).

func statusOf(t *testing.T, store entity.Store, id string) string {
	t.Helper()
	return entity.Str(mustGet(t, store, id), "status")
}

func mustOpen(t *testing.T, store entity.Store, id string) Run {
	t.Helper()
	run, opened, err := Open(store, id, Meta{Prompt: "work"})
	if err != nil || !opened {
		t.Fatalf("open %s: opened=%v err=%v", id, opened, err)
	}
	return run
}

func done(result string) entity.Payload {
	return entity.Obj{"status": string(task.Done), "result": result, "ended": nowStamp()}.Payload()
}

// Open: a record is created `created`, naming no runner, where nothing stands.
func TestOpenCreatesTheRecord(t *testing.T) {
	store := entitytest.Store(t)
	run := mustOpen(t, store, "p")
	got := entity.ToObj(mustGet(t, store, "p"))
	if got["status"] != string(task.Created) || got["runner"] != nil || got["startedAt"] != string(run) {
		t.Fatalf("record = %v, want it created, naming no runner, of the run answered", got)
	}
	if !task.Created.IsLive() || task.Created.Terminal() {
		t.Fatal("created is live and is not an end")
	}
}

// Step 2: a launch of an id whose record is live writes nothing.
func TestOpenLeavesALiveRecordAsItIs(t *testing.T) {
	for _, status := range []task.Status{task.Created, task.Running} {
		store := entitytest.Store(t)
		run := mustOpen(t, store, "p")
		if status == task.Running {
			entitytest.Set(t, store, Ref("p"), entity.Obj{"status": string(task.Running), "say": "mine"}.Payload())
		}
		before := store.Rev()
		got, opened, err := Open(store, "p", Meta{Prompt: "another"})
		if err != nil || opened || got != run {
			t.Fatalf("%s: open over a live record: run=%q opened=%v err=%v, want the run standing and nothing opened", status, got, opened, err)
		}
		if after := store.Rev(); after != before {
			t.Fatalf("%s: open over a live record wrote: revision %d, then %d", status, before, after)
		}
		if p := entity.Str(mustGet(t, store, "p"), "prompt"); p != "work" {
			t.Fatalf("%s: prompt = %q, want the standing run's", status, p)
		}
	}
}

// Step 2: a launch of an id whose record has an end is a new run, and its record replaces the
// old one whole.
func TestOpenReplacesARecordThatHasAnEnd(t *testing.T) {
	store := entitytest.Store(t)
	first := mustOpen(t, store, "p")
	if _, landed, err := WriteEnd(store, "p", first, done("the first run's")); err != nil || !landed {
		t.Fatalf("end: %v %v", landed, err)
	}
	time.Sleep(time.Millisecond)
	second, opened, err := Open(store, "p", Meta{Prompt: "again"})
	if err != nil || !opened || second == first {
		t.Fatalf("open after an end: run=%q (first %q) opened=%v err=%v, want a new run", second, first, opened, err)
	}
	got := entity.ToObj(mustGet(t, store, "p"))
	if got["status"] != string(task.Created) || got["result"] != nil || got["ended"] != nil || got["prompt"] != "again" {
		t.Fatalf("record = %v, want the new run's alone", got)
	}
}

// Place: the runner is written once, on a created record of this run that names none.
func TestPlaceIsMadeOnce(t *testing.T) {
	store := entitytest.Store(t)
	run := mustOpen(t, store, "p")
	if ok, err := Place(store, "p", "another run", "http://a", "", ""); err != nil || ok {
		t.Fatalf("place for another run: %v %v, want it refused", ok, err)
	}
	if ok, err := Place(store, "p", run, "http://a", "mirror.runners.a", "sub"); err != nil || !ok {
		t.Fatalf("place: %v %v", ok, err)
	}
	if ok, err := Place(store, "p", run, "http://b", "", ""); err != nil || ok {
		t.Fatalf("a second place: %v %v, want it refused", ok, err)
	}
	got := entity.ToObj(mustGet(t, store, "p"))
	if got["runner"] != "http://a" || got["runnerName"] != "mirror.runners.a" || got["runnerSubject"] != "sub" || got["status"] != string(task.Created) {
		t.Fatalf("record = %v, want the first runner, and still created", got)
	}
	// Not on a record a runner has taken, nor on one that has an end.
	for _, status := range []task.Status{task.Running, task.Failed} {
		s2 := entitytest.Store(t)
		r2 := mustOpen(t, s2, "p")
		entitytest.Set(t, s2, Ref("p"), entity.Obj{"status": string(status)}.Payload())
		if ok, err := Place(s2, "p", r2, "http://a", "", ""); err != nil || ok {
			t.Fatalf("place on a %s record: %v %v, want it refused", status, ok, err)
		}
	}
}

// Step 1, row 1: two ends written at once for one run. Exactly one stands, and the other
// writer is answered with it.
func TestOfTwoEndsAtOnceOneStands(t *testing.T) {
	for round := 0; round < 20; round++ {
		store := entitytest.Store(t)
		run := mustOpen(t, store, "p")
		ends := []entity.Payload{done("a"), Orphaned(OrphanedNoAccount).Payload()}
		type answer struct {
			stands entity.Payload
			landed bool
			err    error
		}
		out := make([]answer, 2)
		var wg sync.WaitGroup
		for i := range ends {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out[i].stands, out[i].landed, out[i].err = WriteEnd(store, "p", run, ends[i])
			}()
		}
		wg.Wait()
		if out[0].err != nil || out[1].err != nil {
			t.Fatalf("ends: %v, %v", out[0].err, out[1].err)
		}
		if out[0].landed == out[1].landed {
			t.Fatalf("landed: %v and %v, want exactly one", out[0].landed, out[1].landed)
		}
		won := 0
		if out[1].landed {
			won = 1
		}
		got := mustGet(t, store, "p")
		if entity.Str(got, "status") != entity.Str(ends[won], "status") {
			t.Fatalf("record says %s, and the end that landed says %s", entity.Str(got, "status"), entity.Str(ends[won], "status"))
		}
		if lost := out[1-won].stands; lost == nil || entity.Str(lost, "status") != entity.Str(ends[won], "status") {
			t.Fatalf("the other writer was answered %v, want the end that stands", entity.ToObj(lost))
		}
		if (entity.Get(got, OrphanedField) != nil) != (won == 1) {
			t.Fatalf("record = %v: fields of the end that lost are on it", entity.ToObj(got))
		}
	}
}

// reflected starts a mirror on a handle the test feeds, and answers the handle and a channel
// closed when the mirror says the run is over for it.
func reflected(t *testing.T, store entity.Store, id string, m Meta) (*fakeHandle, <-chan struct{}) {
	t.Helper()
	h := &fakeHandle{ch: make(chan task.Event, 16)}
	ended := make(chan struct{})
	m.Ended = func() { close(ended) }
	Reflect(store, id, h, m)
	return h, ended
}

func within(t *testing.T, why string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", why)
	}
}

// Step 1, row 2: the system ends a task orphaned; the runner then reports it done. The record
// says orphaned, and the mirror stops.
func TestAnEndTheSystemWroteIsNotReplacedByTheRunners(t *testing.T) {
	store := entitytest.Store(t)
	h, ended := reflected(t, store, "p", Meta{})
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Running)}
	waitFor(t, "the record to say running", func() bool { return statusOf(t, store, "p") == string(task.Running) })
	run := RunOf(mustGet(t, store, "p"))
	if _, landed, err := WriteEnd(store, "p", run, Orphaned(OrphanedNoAccount).Payload()); err != nil || !landed {
		t.Fatalf("orphaning: %v %v", landed, err)
	}
	orphaned := mustGet(t, store, "p")
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Done)}
	within(t, "the mirror to stop", ended)
	got := mustGet(t, store, "p")
	if !entity.Equal(got, orphaned) {
		t.Fatalf("record = %v, want it as the system ended it: %v", entity.ToObj(got), entity.ToObj(orphaned))
	}
	// And the run's own record does not say done either.
	if e, ok, _ := store.Get(RunRef("p", OccurrenceOf(got))); ok && entity.Str(e.Payload, "status") == string(task.Done) {
		t.Fatalf("the run's record says done: %v", entity.ToObj(e.Payload))
	}
}

// Step 1, row 3: the system ends a task orphaned; the mirror then sends an update. The record
// is unchanged, and the mirror stops.
func TestAnUpdateDoesNotLandOnARecordThatHasAnEnd(t *testing.T) {
	store := entitytest.Store(t)
	h, ended := reflected(t, store, "p", Meta{})
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Running)}
	waitFor(t, "the record to say running", func() bool { return statusOf(t, store, "p") == string(task.Running) })
	run := RunOf(mustGet(t, store, "p"))
	if _, landed, err := WriteEnd(store, "p", run, Orphaned(OrphanedNoAccount).Payload()); err != nil || !landed {
		t.Fatalf("orphaning: %v %v", landed, err)
	}
	orphaned := mustGet(t, store, "p")
	h.ch <- task.Event{Kind: task.EventSay, Text: "still at it"}
	within(t, "the mirror to stop", ended)
	if got := mustGet(t, store, "p"); !entity.Equal(got, orphaned) {
		t.Fatalf("record = %v, want it unchanged: %v", entity.ToObj(got), entity.ToObj(orphaned))
	}
}

// Step 1, row 4: an older run's end arrives after a new run has started. The new run's record
// is unchanged, whether the end comes from the old run's mirror or from another writer.
func TestAnOlderRunsEndDoesNotLandOnANewRun(t *testing.T) {
	store := entitytest.Store(t)
	h, ended := reflected(t, store, "p", Meta{})
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Running)}
	waitFor(t, "the record to say running", func() bool { return statusOf(t, store, "p") == string(task.Running) })
	old := RunOf(mustGet(t, store, "p"))
	if _, landed, err := WriteEnd(store, "p", old, Orphaned(OrphanedNoAccount).Payload()); err != nil || !landed {
		t.Fatalf("orphaning: %v %v", landed, err)
	}
	time.Sleep(time.Millisecond)
	next, opened, err := Open(store, "p", Meta{Prompt: "the new run"})
	if err != nil || !opened {
		t.Fatalf("the new run: %v %v", opened, err)
	}
	standing := mustGet(t, store, "p")

	stands, landed, err := WriteEnd(store, "p", old, done("the old run's"))
	if err != nil || landed || RunOf(stands) != next {
		t.Fatalf("the old run's end: stands=%v landed=%v err=%v, want it refused and answered with the new run's record", entity.ToObj(stands), landed, err)
	}
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Done)}
	within(t, "the old run's mirror to stop", ended)
	if got := mustGet(t, store, "p"); !entity.Equal(got, standing) {
		t.Fatalf("record = %v, want the new run's, unchanged: %v", entity.ToObj(got), entity.ToObj(standing))
	}
}

// refusingStore refuses every write at a task's record while it is told to, and counts the
// writes it let through there.
type refusingStore struct {
	entity.Store
	mu      sync.Mutex
	refuse  bool
	refused int
	wrote   int
}

func (s *refusingStore) Write(w entity.Write) (bool, int64, error) {
	if w.At.Ref.String() == Ref("p").String() {
		s.mu.Lock()
		if s.refuse {
			s.refused++
			s.mu.Unlock()
			return false, 0, errors.New("the store is not answering")
		}
		s.wrote++
		s.mu.Unlock()
	}
	return s.Store.Write(w)
}

// Step 1, row 5: the store refuses the end for a while. It lands once, later, and nothing else
// is written meanwhile.
func TestAnEndTheStoreRefusesLandsOnceLater(t *testing.T) {
	store := &refusingStore{Store: entitytest.Store(t)}
	h, ended := reflected(t, store, "p", Meta{})
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Running)}
	waitFor(t, "the record to say running", func() bool { return statusOf(t, store, "p") == string(task.Running) })
	store.mu.Lock()
	store.refuse, store.wrote = true, 0
	store.mu.Unlock()
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Done)}
	waitFor(t, "the end to be refused twice", func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return store.refused >= 2
	})
	if got := statusOf(t, store, "p"); got != string(task.Running) {
		t.Fatalf("status = %q while the store refuses, want it still running", got)
	}
	store.mu.Lock()
	store.refuse = false
	store.mu.Unlock()
	within(t, "the end to land", ended)
	if got := statusOf(t, store, "p"); got != string(task.Done) {
		t.Fatalf("status = %q, want done", got)
	}
	store.mu.Lock()
	wrote := store.wrote
	store.mu.Unlock()
	if wrote != 1 {
		t.Fatalf("%d writes of the record from the refusal on, want the end alone", wrote)
	}
}

// Step 2: a task that failed before any runner took it goes from created to its end, and one a
// runner says anything else of is running from then.
func TestCreatedBecomesRunningWhenARunnerHasIt(t *testing.T) {
	store := entitytest.Store(t)
	h, ended := reflected(t, store, "p", Meta{})
	if got := statusOf(t, store, "p"); got != string(task.Created) {
		t.Fatalf("status = %q before the runner says anything, want created", got)
	}
	h.ch <- task.Event{Kind: task.EventSay, Text: "on it"}
	waitFor(t, "the record to say running", func() bool { return statusOf(t, store, "p") == string(task.Running) })
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Done)}
	within(t, "the end", ended)

	h2, ended2 := reflected(t, store, "q", Meta{})
	h2.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Failed), Err: "refused"}
	within(t, "the end", ended2)
	got := entity.ToObj(mustGet(t, store, "q"))
	if got["status"] != string(task.Failed) || got["err"] != "refused" {
		t.Fatalf("record = %v, want it failed with the refusal", got)
	}
}

// Step 3: a mirror told which run it follows writes nothing where that run is over, and
// attaches where it is live: the record is not replaced, and `started` is unchanged.
func TestReflectOfANamedRunAttachesOrFollowsNothing(t *testing.T) {
	store := entitytest.Store(t)
	run := mustOpen(t, store, "p")
	if ok, err := Place(store, "p", run, "http://a", "", ""); err != nil || !ok {
		t.Fatalf("place: %v %v", ok, err)
	}
	opened := mustGet(t, store, "p")
	before := store.Rev()
	h, ended := reflected(t, store, "p", Meta{Run: run, Prompt: "work", Runner: "http://a"})
	if after := store.Rev(); after != before {
		t.Fatalf("attaching wrote the record: revision %d, then %d", before, after)
	}
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Running)}
	waitFor(t, "the record to say running", func() bool { return statusOf(t, store, "p") == string(task.Running) })
	got := mustGet(t, store, "p")
	for _, k := range []string{"started", "startedAt", "runner", "prompt"} {
		if entity.Str(got, k) != entity.Str(opened, k) {
			t.Fatalf("%s = %q after the attach, was %q", k, entity.Str(got, k), entity.Str(opened, k))
		}
	}
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Done)}
	within(t, "the end", ended)

	// The run is over: a mirror of it follows nothing and writes nothing.
	ended1 := mustGet(t, store, "p")
	_, over := reflected(t, store, "p", Meta{Run: run})
	within(t, "the mirror of a run that is over to say so", over)
	if got := mustGet(t, store, "p"); !entity.Equal(got, ended1) {
		t.Fatalf("record = %v, want it unchanged: %v", entity.ToObj(got), entity.ToObj(ended1))
	}
}

// Step 2, row 4: a runner took the run, and has lost it. Attached to at a restart, the runner
// accepts no subscribe; the record ends failed and orphaned, of the same run, and nothing is
// started.
func TestARunItsRunnerHasLostEndsOrphaned(t *testing.T) {
	was := waitMargin
	waitMargin = 100 * time.Millisecond
	t.Cleanup(func() { waitMargin = was })

	store := entitytest.Store(t)
	run := mustOpen(t, store, "p")
	if ok, err := Place(store, "p", run, "http://runner.invalid", "", ""); err != nil || !ok {
		t.Fatalf("place: %v %v", ok, err)
	}
	entitytest.Set(t, store, Ref("p"), entity.Obj{"status": string(task.Running), "lease": "200ms"}.Payload())

	h := &leasedHandle{refuse: true}
	ended := make(chan struct{})
	Reflect(store, "p", h, Meta{Run: run, Runner: "http://runner.invalid", Lease: "200ms", Ended: func() { close(ended) }})
	within(t, "the mirror to stop waiting", ended)
	got := entity.ToObj(mustGet(t, store, "p"))
	if got["status"] != string(task.Failed) || got[OrphanedField] != true || got["err"] != OrphanedUnanswered || got["startedAt"] != string(run) {
		t.Fatalf("record = %v, want the run failed and orphaned, its runner not having answered", got)
	}
}

// A run opened with no occurrence said is about the commit its record was opened at, and its
// record says so before any mirror follows it.
func TestOpenSaysWhichRunItIs(t *testing.T) {
	store := entitytest.Store(t)
	before := store.Rev()
	mustOpen(t, store, "p")
	got := mustGet(t, store, "p")
	if occ := OccurrenceOf(got); occ <= before {
		t.Fatalf("occurrence = %d, want the commit the record was opened at, after %d", occ, before)
	}
	if _, ok, _ := store.Get(RunRef("p", OccurrenceOf(got))); !ok {
		t.Fatal("the run has no record at its own address")
	}
	// One the caller names is kept.
	if _, _, err := Open(store, "q", Meta{Occurrence: 7}); err != nil {
		t.Fatal(err)
	}
	if occ := OccurrenceOf(mustGet(t, store, "q")); occ != 7 {
		t.Fatalf("occurrence = %d, want the 7 the caller said", occ)
	}
}

// A live record that names no run, which nothing the mirror opened is, can be ended, once, and
// can be attached to: its run is named then, and followed under that name.
func TestARecordThatNamesNoRun(t *testing.T) {
	store := entitytest.Store(t)
	entitytest.Set(t, store, Ref("p"), entity.Obj{"status": string(task.Running)}.Payload())
	if _, landed, err := WriteEnd(store, "p", RunOf(mustGet(t, store, "p")), Orphaned(OrphanedNoAccount).Payload()); err != nil || !landed {
		t.Fatalf("end: %v %v", landed, err)
	}
	if _, landed, err := WriteEnd(store, "p", "", done("late")); err != nil || landed {
		t.Fatalf("a second end: %v %v, want it refused", landed, err)
	}

	entitytest.Set(t, store, Ref("q"), entity.Obj{"status": string(task.Running), "prompt": "old"}.Payload())
	h, ended := reflected(t, store, "q", Meta{Prompt: "old"})
	h.ch <- task.Event{Kind: task.EventSay, Text: "on it"}
	waitFor(t, "the record to carry what the task said", func() bool { return entity.Str(mustGet(t, store, "q"), "say") == "on it" })
	run := RunOf(mustGet(t, store, "q"))
	if run == "" {
		t.Fatal("the record still names no run")
	}
	h.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Done)}
	within(t, "the end", ended)
	if got := mustGet(t, store, "q"); RunOf(got) != run || entity.Str(got, "status") != string(task.Done) {
		t.Fatalf("record = %v, want the run named at the attach, done", entity.ToObj(got))
	}
}

// Create is for an id that names one run and no other: the record stands `created`, naming no
// runner whatever the caller said, with its run's record; and where anything stands at the id,
// live or ended, it is left exactly as it is.
func TestCreateMakesARecordOnlyWhereNothingStands(t *testing.T) {
	store := entitytest.Store(t)
	made, err := Create(store, "f", Meta{Prompt: "work", Runner: "http://r", RunnerName: "r1", Occurrence: 9})
	if err != nil || !made {
		t.Fatalf("made=%v err=%v", made, err)
	}
	got := mustGet(t, store, "f")
	if entity.Str(got, "status") != string(task.Created) || entity.Str(got, "runner") != "" || OccurrenceOf(got) != 9 {
		t.Fatalf("the record is %s, naming the runner %q, occurrence %d", entity.Str(got, "status"), entity.Str(got, "runner"), OccurrenceOf(got))
	}
	if _, ok, _ := store.Get(RunRef("f", 9)); !ok {
		t.Fatal("the run has no record at its own address")
	}
	again := func(what string) {
		t.Helper()
		before, rev := mustGet(t, store, "f"), store.Rev()
		if made, err := Create(store, "f", Meta{Prompt: "other"}); err != nil || made {
			t.Fatalf("%s: made=%v err=%v", what, made, err)
		}
		if store.Rev() != rev || entity.Str(mustGet(t, store, "f"), "prompt") != entity.Str(before, "prompt") {
			t.Fatalf("%s: the record was written again", what)
		}
	}
	again("over a live record")
	if _, landed, err := WriteEnd(store, "f", RunOf(got), entity.Obj{"status": string(task.Done)}.Payload()); err != nil || !landed {
		t.Fatalf("ending it: landed=%v err=%v", landed, err)
	}
	again("over an ended record")
}
