package runnerd

import (
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/task"
)

// A task's stream that drops, and then a subscribe the client reports as a failed frame, both
// while the task's process runs, are neither of them the task ending: the runner resumes from the
// last cursor, and remembers the end the task really reached.
func TestAStreamThatDropsIsResumed(t *testing.T) {
	defer func(s time.Duration) { settleTimeout = s }(settleTimeout)
	defer SetLingerAfterEnd(0)()
	settleTimeout = 50 * time.Millisecond

	running := task.Event{Kind: task.EventStatus, Text: string(task.Running)}
	f := &fakeProcess{streams: [][]task.Event{
		{withCursor(running, 3)}, // and the connection drops
		{{Kind: task.EventStatus, Text: string(task.Failed), Err: "subscribe t1: 502 Bad Gateway"}},
		{withCursor(running, 4), withCursor(task.Event{Kind: task.EventStatus, Text: string(task.Done)}, 5)},
	}}
	p := &proc{id: "t1", rt: f, ready: make(chan struct{}), gone: make(chan struct{})}
	(&SubprocessHandler{SubprocessConfig: SubprocessConfig{Log: io.Discard}}).supervise(p)

	final, ok := p.snapshot()
	if !ok || final.Status != task.Done || final.Result != "the answer" {
		t.Fatalf("remembered %+v, want the task's own end", final)
	}
	if want := []int64{0, 3, 3}; !slices.Equal(f.since, want) {
		t.Fatalf("subscribed since %v, want %v", f.since, want)
	}
}

func withCursor(f task.Event, c int64) task.Event { f.Cursor = c; return f }

// fakeProcess is a task's process as the runner reaches it: each subscribe is handed the next of
// streams, and the snapshot says the task runs until the last one is handed out.
type fakeProcess struct {
	mu      sync.Mutex
	streams [][]task.Event
	since   []int64
}

func (f *fakeProcess) Attach(string) task.Handle { return fakeHandle{f: f} }
func (f *fakeProcess) Ref() string               { return "fake" }
func (f *fakeProcess) ListTasks() ([]task.Snapshot, error) {
	return nil, nil
}

func (f *fakeProcess) TaskSnapshot(id string) (task.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.streams) == 0 {
		return task.Snapshot{ID: id, Status: task.Done, Result: "the answer"}, nil
	}
	return task.Snapshot{ID: id, Status: task.Running}, nil
}

type fakeHandle struct {
	task.Handle
	f *fakeProcess
}

func (h fakeHandle) SubscribeSince(since int64) (<-chan task.Event, func()) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	h.f.since = append(h.f.since, since)
	out := make(chan task.Event, 8)
	if len(h.f.streams) > 0 {
		for _, fr := range h.f.streams[0] {
			out <- fr
		}
		h.f.streams = h.f.streams[1:]
	}
	close(out)
	return out, func() {}
}

// A TASK THAT TAKES LONGER TO CLOSE THAN THE RUNNER WAITS IS STILL ENDED: its stream says its end
// once, its process agrees only later (it is closing what the task held), and the runner, which
// had gone back to following it, asks the process and stops it. It used to follow such a task
// for as long as its process lived, and so never stopped the process.
func TestATaskSlowToCloseIsStillEnded(t *testing.T) {
	defer func(s time.Duration) { settleTimeout = s }(settleTimeout)
	defer SetLingerAfterEnd(0)()
	settleTimeout = 50 * time.Millisecond

	f := &fakeProcess{streams: [][]task.Event{
		{withCursor(task.Event{Kind: task.EventStatus, Text: string(task.Cancelled)}, 7)},
	}}
	slow := &slowToClose{fakeProcess: f, closed: time.Now().Add(4 * settleTimeout)}
	p := &proc{id: "t1", rt: slow, ready: make(chan struct{}), gone: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&SubprocessHandler{SubprocessConfig: SubprocessConfig{Log: io.Discard}}).supervise(p)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the runner is still following a task that ended")
	}
	if final, ok := p.snapshot(); !ok || final.Status != task.Cancelled {
		t.Fatalf("remembered %+v, want the task's own end", final)
	}
}

// slowToClose is a process whose task has ended on its stream and says so itself only at closed.
type slowToClose struct {
	*fakeProcess
	closed time.Time
}

func (s *slowToClose) TaskSnapshot(id string) (task.Snapshot, error) {
	if time.Now().Before(s.closed) {
		return task.Snapshot{ID: id, Status: task.Running}, nil
	}
	return task.Snapshot{ID: id, Status: task.Cancelled}, nil
}
