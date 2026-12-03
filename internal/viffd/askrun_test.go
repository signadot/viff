package viffd

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// answerSays answers id as the tester and returns the reply's status and body.
func answerSays(t *testing.T, base, id string) (int, string) {
	t.Helper()
	resp := postTony(t, base+answerPath(id), map[string]any{"choice": "proceed", "by": tester})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// TestAnEarlierRunsPendingQuestionIsRefusedWhileALaterRunIsLive: a question an earlier run of a
// task asked, still pending, is not answered while the task is on a later run — the run that
// would hear it is not the one running — and the live run's question is untouched by the refusal
// and answerable as ever (signadot/viff#22).
func TestAnEarlierRunsPendingQuestionIsRefusedWhileALaterRunIsLive(t *testing.T) {
	g := gateOnRunner(t, "tworuns")
	live := mirror.QualifyID(g.bare, g.run)
	earlier := mirror.QualifyID(g.bare, g.run-1)
	if !mirror.PostFrameQuestion(g.srv.Store, task.Event{Kind: task.EventPending, ID: earlier, Gate: "act"},
		g.id, "", g.run-1, "", nil, nil) {
		t.Fatal("the earlier run's question was not posed")
	}

	status, body := answerSays(t, g.ts.URL, earlier)
	if status != http.StatusConflict || !strings.HasPrefix(body, askedByEarlierRunSays) {
		t.Fatalf("answering the earlier run's question = %d %q, want 409 %q…", status, body, askedByEarlierRunSays)
	}
	for _, id := range []string{earlier, live} {
		if q := questionDoc(t, g.srv, id); q["status"] != mirror.QuestionPending || q["followed"] != nil || q["stale"] != nil {
			t.Fatalf("a refused answer touched %s: %+v", id, q)
		}
	}

	if status, body := answerSays(t, g.ts.URL, live); status != http.StatusNoContent {
		t.Fatalf("answering the live run's question = %d %q, want 204", status, body)
	}
}

// TestABareIdWithNoRecordIsNoSuchQuestionAtOnce: the runner's own spelling of its question, with
// no record standing at it, is no question viff holds. It is not taken for the live run's — a bare
// id does not say which run's prompt it was read from — nor waited on as one still being posed.
func TestABareIdWithNoRecordIsNoSuchQuestionAtOnce(t *testing.T) {
	g := gateOnRunner(t, "bareid")
	if _, found, _ := g.srv.Store.Get(mirror.QuestionRef(g.bare)); found {
		t.Fatalf("a record stands at the runner's bare id %s", g.bare)
	}
	began := time.Now()
	status, body := answerSays(t, g.ts.URL, g.bare)
	if took := time.Since(began); took > 500*time.Millisecond {
		t.Errorf("the answer took %s: a bare id was waited on as a question still being posed", took)
	}
	if status != http.StatusNotFound || !strings.HasPrefix(body, "no such question") {
		t.Fatalf("answering the bare id = %d %q, want 404 no such question", status, body)
	}
	if q := questionDoc(t, g.srv, mirror.QualifyID(g.bare, g.run)); q["status"] != mirror.QuestionPending {
		t.Fatalf("an answer to the bare id settled the live run's question: %+v", q)
	}
}

// TestTheStreamSpellsTheDocketsId: a question frame read off a task's event stream names the
// question as the docket's record of it does, so a client answering from the stream — `viff task
// attach` echoes the frame's id — settles that record.
func TestTheStreamSpellsTheDocketsId(t *testing.T) {
	g := gateOnRunner(t, "streamed")
	req, _ := http.NewRequest(http.MethodGet, g.ts.URL+"/tasks/"+g.id+"/events?since=0", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := g.ts.Client().Do(req.WithContext(ctx))
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("attach = %s", resp.Status)
	}
	f, ok := codec.FormatForMedia(resp.Header.Get("Content-Type"))
	if !ok {
		f = codec.Default()
	}
	var pending string
	frames := codec.NewFrames(resp.Body, 1<<20)
	for pending == "" && frames.Next() {
		var ev task.Event
		if codec.Unmarshal([]byte(frames.Text()), &ev, f) == nil && ev.Kind == task.EventPending {
			pending = ev.ID
		}
	}
	if pending == "" {
		t.Fatalf("the stream carried no pending frame: %v", frames.Err())
	}
	var docket string
	for _, e := range entity.Below(g.srv.Store, mirror.IsAsk, 1, entity.ViffRoot, mirror.AskSystem) {
		if mirror.TaskFrom(e.Payload) == g.id {
			docket = e.Ref.Name()
		}
	}
	if pending != docket || pending != mirror.QualifyID(g.bare, g.run) {
		t.Fatalf("the stream names the question %q, the docket %q; want both %q", pending, docket, mirror.QualifyID(g.bare, g.run))
	}
	if status, body := answerSays(t, g.ts.URL, pending); status != http.StatusNoContent {
		t.Fatalf("answering the stream's id = %d %q, want 204", status, body)
	}
	if q := settledQuestion(t, g.srv, pending); q["status"] != mirror.QuestionAnswered {
		t.Fatalf("the record = %+v, want it answered", q)
	}
}
