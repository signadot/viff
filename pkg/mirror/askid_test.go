package mirror

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/task"
)

// askOf waits until the question at id satisfies ok, and returns its record.
func askOf(t *testing.T, store entity.Store, id string, ok func(map[string]any) bool) map[string]any {
	t.Helper()
	var got map[string]any
	waitFor(t, "question "+id, func() bool {
		e, found, _ := store.Get(QuestionRef(id))
		if !found {
			return false
		}
		got = entity.ToObj(e.Payload)
		return ok(got)
	})
	return got
}

func statusIs(want string) func(map[string]any) bool {
	return func(p map[string]any) bool { return p["status"] == want }
}

// TestAFrameQuestionIsPostedUnderItsRun: every frame that names a question names it with the run
// the task's record stands at — the record, the task's `pending`, the deadline it arms, the Posed
// callback, the withdrawal and the decision — and nothing stands at the runner's bare id
// (signadot/viff#22).
func TestAFrameQuestionIsPostedUnderItsRun(t *testing.T) {
	store := entitytest.Store(t)
	h := &fakeHandle{ch: make(chan task.Event)}
	var mu sync.Mutex
	var armed, posed []string
	Reflect(store, "t", h, Meta{Runner: "local", Occurrence: 7,
		Arm:   func(id, _ string) { mu.Lock(); armed = append(armed, id); mu.Unlock() },
		Posed: func(id string) { mu.Lock(); posed = append(posed, id); mu.Unlock() },
	})

	h.ch <- task.Event{Kind: task.EventPending, ID: "t~1", Gate: "question-ask", Tool: "question-ask",
		Deadline: &task.Deadline{Within: "1h"}}
	q := askOf(t, store, "t~r7.1", statusIs(QuestionPending))
	e, _, _ := store.Get(QuestionRef("t~r7.1"))
	if TaskFrom(e.Payload) != "t" || RunFrom(e.Payload) != 7 {
		t.Fatalf("the question's from = %v, want {task: t, run: 7}", q[FromField])
	}
	recordOf(t, store, "t", func(r map[string]any) bool { return r["pending"] == QuestionRef("t~r7.1").String() })
	waitFor(t, "Arm and Posed", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(armed) > 0 && len(posed) > 0
	})
	mu.Lock()
	if !slices.Equal(armed, []string{"t~r7.1"}) || !slices.Equal(posed, []string{"t~r7.1"}) {
		t.Errorf("armed %v and posed %v, want each [t~r7.1]", armed, posed)
	}
	mu.Unlock()

	h.ch <- task.Event{Kind: task.EventWithdrawn, ID: "t~1", Text: "redirected"}
	askOf(t, store, "t~r7.1", statusIs(QuestionOrphaned))

	h.ch <- task.Event{Kind: task.EventPending, ID: "t~2", Gate: "question-ask", Tool: "question-ask"}
	askOf(t, store, "t~r7.2", statusIs(QuestionPending))
	h.ch <- task.Event{Kind: task.EventDecision, ID: "t~2", Choice: task.Proceed, Proceed: true, Tool: "question-ask"}
	askOf(t, store, "t~r7.2", statusIs(QuestionAnswered))

	for _, bare := range []string{"t~1", "t~2"} {
		if _, found, _ := store.Get(QuestionRef(bare)); found {
			t.Errorf("a question stands at the runner's bare id %s", bare)
		}
	}
}

// TestAnEarlierRunsLateEndLeavesTheLiveRunsQuestion: the task was launched again under its id
// while an earlier run's runner was lost; that run's end, arriving late, orphans its own question
// and leaves the live run's `~1` standing.
func TestAnEarlierRunsLateEndLeavesTheLiveRunsQuestion(t *testing.T) {
	store := entitytest.Store(t)
	a := &fakeHandle{ch: make(chan task.Event)}
	Reflect(store, "t", a, Meta{Runner: "local", Occurrence: 3})
	a.ch <- task.Event{Kind: task.EventPending, ID: "t~1", Gate: "question-ask", Tool: "question-ask"}
	askOf(t, store, "t~r3.1", statusIs(QuestionPending))

	b := &fakeHandle{ch: make(chan task.Event)}
	Reflect(store, "t", b, Meta{Runner: "local", Occurrence: 5})
	b.ch <- task.Event{Kind: task.EventPending, ID: "t~1", Gate: "question-ask", Tool: "question-ask"}
	askOf(t, store, "t~r5.1", statusIs(QuestionPending))

	a.ch <- task.Event{Kind: task.EventStatus, Text: string(task.Failed), Err: "the runner was lost"}
	askOf(t, store, "t~r3.1", statusIs(QuestionOrphaned))
	e, _, _ := store.Get(QuestionRef("t~r5.1"))
	if got := entity.Str(e.Payload, "status"); got != QuestionPending {
		t.Fatalf("the live run's question is %s after the earlier run's late end, want it pending", got)
	}
}

// refusingStore refuses its first n writes, as a store under load refuses one now and then.
type refusingStore struct {
	entity.Store
	mu sync.Mutex
	n  int
}

func (s *refusingStore) Write(w entity.Write) (bool, int64, error) {
	s.mu.Lock()
	refuse := s.n > 0
	s.n--
	s.mu.Unlock()
	if refuse {
		return false, 0, errors.New("refused")
	}
	return s.Store.Write(w)
}

// TestAQuestionFrameWaitsForTheRecordsFirstWrite: a run that does not know its number — launched
// with none, and its record's first write refused — holds a question frame until a write lands
// and says it, and then posts it under that run. Never under the bare id.
func TestAQuestionFrameWaitsForTheRecordsFirstWrite(t *testing.T) {
	raw := entitytest.Store(t)
	store := &refusingStore{Store: raw, n: 3}
	h := &fakeHandle{ch: make(chan task.Event)}
	Reflect(store, "t", h, Meta{Runner: "local"})

	sent := make(chan struct{})
	go func() {
		h.ch <- task.Event{Kind: task.EventPending, ID: "t~1", Gate: "question-ask", Tool: "question-ask"}
		close(sent)
	}()
	var occ int64
	deadline := time.Now().Add(10 * time.Second)
	for occ == 0 {
		if _, found, _ := raw.Get(QuestionRef("t~1")); found {
			t.Fatal("the question was posted under the runner's bare id")
		}
		if e, ok, _ := raw.Get(Ref("t")); ok {
			occ = OccurrenceOf(e.Payload)
		}
		if time.Now().After(deadline) {
			t.Fatal("no write of the task's record ever landed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	<-sent
	id := QualifyID("t~1", occ)
	askOf(t, raw, id, statusIs(QuestionPending))
	e, _, _ := raw.Get(QuestionRef(id))
	if RunFrom(e.Payload) != occ {
		t.Fatalf("the question says run %d, want the record's %d", RunFrom(e.Payload), occ)
	}
	if _, found, _ := raw.Get(QuestionRef("t~1")); found {
		t.Fatal("the question was posted under the runner's bare id")
	}
}
