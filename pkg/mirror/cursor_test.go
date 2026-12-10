package mirror

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/task"
)

// ringHandle is a task on a runner that keeps every frame it said: a subscribe is accepted,
// replays the frames after its cursor, and then streams live, as a runner's does.
type ringHandle struct {
	fakeHandle
	mu    sync.Mutex
	ring  []task.Event
	live  map[int]chan task.Event
	next  int
	asked []int64
}

func (h *ringHandle) emit(evs ...task.Event) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ev := range evs {
		ev.Cursor = int64(len(h.ring) + 1)
		h.ring = append(h.ring, ev)
		for _, ch := range h.live {
			ch <- ev
		}
	}
	return int64(len(h.ring))
}

func (h *ringHandle) SubscribeAccepted(since int64, _ time.Duration) (<-chan task.Event, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, since)
	ch := make(chan task.Event, 1024)
	ch <- task.Event{Kind: task.EventAccepted}
	for _, ev := range h.ring {
		if ev.Cursor > since {
			ch <- ev
		}
	}
	if h.live == nil {
		h.live = map[int]chan task.Event{}
	}
	i := h.next
	h.next++
	h.live[i] = ch
	return ch, func() {
		h.mu.Lock()
		delete(h.live, i)
		h.mu.Unlock()
	}
}

func (h *ringHandle) listening() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.live)
}

func (h *ringHandle) subscribes() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]int64(nil), h.asked...)
}

// countingStore counts the writes that land on one task's record.
type countingStore struct {
	entity.Store
	at string
	mu sync.Mutex
	n  int
}

func (c *countingStore) Write(w entity.Write) (bool, int64, error) {
	// Held across the write, so a reader who has seen the write land counts it.
	c.mu.Lock()
	defer c.mu.Unlock()
	ok, rev, err := c.Store.Write(w)
	if ok && fmt.Sprint(w.At) == c.at {
		c.n++
	}
	return ok, rev, err
}

func (c *countingStore) writes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// waiting is a task that has started and asked a question, and now waits on its answer.
var waiting = []task.Event{
	{Kind: task.EventStatus, Text: string(task.Running)},
	{Kind: task.EventPending, ID: "q1", Tool: "question-ask", Text: "which?", Options: []task.Option{{ID: "a"}, {ID: "b"}}},
}

// idle is frames that say nothing a record shows: a boundary, a word said TO the task (its own
// words are the preview, not these), and the status it already has.
func idle(n int) []task.Event {
	kinds := []task.Event{
		{Kind: task.EventBoundary},
		{Kind: task.EventSay, By: "user:ana", Text: "still there?"},
		{Kind: task.EventStatus, Text: string(task.Running)},
	}
	out := make([]task.Event, 0, n)
	for i := range n {
		out = append(out, kinds[i%len(kinds)])
	}
	return out
}

func fieldsOf(t *testing.T, store entity.Store, id string) entity.Obj {
	t.Helper()
	e, ok, err := store.Get(Ref(id))
	if err != nil || !ok {
		return nil
	}
	return entity.ToObj(e.Payload)
}

// A WAITING TASK COSTS NO COMMIT PER FRAME: frames that move only the cursor are not written,
// however many there are, and the next frame that changes the record carries the cursor as it
// then stands.
func TestFramesThatMoveOnlyTheCursorAreNotWritten(t *testing.T) {
	store := &countingStore{Store: entitytest.Store(t), at: fmt.Sprint(Ref("w").At())}
	h := &ringHandle{}
	h.emit(waiting...)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	Reflect(store, "w", h, Meta{Runner: "http://runner.invalid", Lease: "4m", Done: done})
	waitFor(t, "the record to say the task waits", func() bool {
		r := fieldsOf(t, store, "w")
		return r["pending"] == QuestionRef("q1").String() && r["cursor"] == int64(2)
	})
	before := store.writes()

	// One at a time, so each is a frame the record loop takes alone: without the skip, each is
	// a commit of its own.
	for _, ev := range idle(60) {
		h.emit(ev)
		time.Sleep(time.Millisecond)
	}
	last := h.emit(task.Event{Kind: task.EventSay, Text: "still waiting on ana"})
	waitFor(t, "the task's own words on the record", func() bool { return fieldsOf(t, store, "w")["say"] == "still waiting on ana" })

	if got := store.writes() - before; got != 1 {
		t.Fatalf("%d writes for 60 frames that move only the cursor and one that says something, want 1", got)
	}
	if r := fieldsOf(t, store, "w"); r["cursor"] != last || r["pending"] != QuestionRef("q1").String() {
		t.Fatalf("record = %v, want cursor %d with the question still pending", r, last)
	}
}

// A MIRROR THAT STOPS WITH A CURSOR BEHIND THE STREAM IS FOLLOWED AGAIN TO WHERE THE TASK IS:
// the cursor a skipped frame did not write lags, and lagging only replays frames already applied.
// Whatever happened while no mirror was following is on the record once one is again, and the
// task's end lands with the cursor of its last frame.
func TestAMirrorStartedAgainConvergesFromAStaleCursor(t *testing.T) {
	store := entitytest.Store(t)
	run := mustOpen(t, store, "w")
	h := &ringHandle{}
	h.emit(waiting...)

	done := make(chan struct{})
	Reflect(store, "w", h, Meta{Run: run, Runner: "http://runner.invalid", Lease: "4m", Done: done})
	waitFor(t, "the record to say the task waits", func() bool {
		return fieldsOf(t, store, "w")["pending"] == QuestionRef("q1").String()
	})
	reached := h.emit(idle(30)...)
	time.Sleep(50 * time.Millisecond) // for the first mirror to take them, and write nothing
	stored, _ := fieldsOf(t, store, "w")["cursor"].(int64)
	if stored <= 0 || stored >= reached {
		t.Fatalf("stored cursor = %d, want it behind the stream at %d: the idle frames were not written", stored, reached)
	}

	// viff stops: its mirror goes, and the task goes on without one.
	close(done)
	waitFor(t, "the first mirror to stop listening", func() bool { return h.listening() == 0 })
	h.emit(
		task.Event{Kind: task.EventDecision, ID: "q1", Tool: "question-ask", Choice: "a", Proceed: true, By: "user:ana"},
		task.Event{Kind: task.EventSay, Text: "ana chose a"},
	)
	h.emit(idle(5)...)
	end := h.emit(task.Event{Kind: task.EventStatus, Text: string(task.Done)})

	// viff starts again and follows the run from its record.
	ended := make(chan struct{})
	Reflect(store, "w", h, Meta{Run: run, Runner: "http://runner.invalid", Lease: "4m", Ended: func() { close(ended) }})
	within(t, "the second mirror to follow the run to its end", ended)

	asked := h.subscribes()
	if again := asked[len(asked)-1]; again > stored {
		t.Fatalf("followed again from cursor %d, past the %d on the record: frames after it were never applied", again, stored)
	}
	r := fieldsOf(t, store, "w")
	if r["status"] != string(task.Done) || r["say"] != "ana chose a" || r["lastAction"] != "question-ask" ||
		r["cursor"] != end || r["startedAt"] != string(run) {
		t.Fatalf("record = %v, want the run done, with what was said while nobody followed it, at cursor %d", r, end)
	}
	if _, ok := r["pending"]; ok {
		t.Fatalf("record = %v, want the answered question off it", r)
	}
}
