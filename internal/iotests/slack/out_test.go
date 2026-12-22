package slack_test

import (
	"context"
	"encoding/json"
	"go.viff.dev/viff/internal/viffd/viffdtest"
	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"
	"net/http/httptest"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/client"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/io/slack"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// outRig is a real viff over a real store, a fake Slack, and the out half between them, reading
// and writing the viff instance over HTTP as its own principal.
type outRig struct {
	store entity.Store
	fake  *fakeSlack
	sink  *slack.Sink
	out   *viffio.Out
}

func newOutRig(t *testing.T) *outRig {
	t.Helper()
	store := entitytest.Store(t)
	ts := httptest.NewServer(viffdtest.Server(t, runnerdtest.Scripted, store).Handler())
	t.Cleanup(ts.Close)
	f := newFake()
	src := newSource(t, f, slack.Config{})
	viff := client.New(strings.TrimPrefix(ts.URL, "http://"), "agent:slack-iod")
	sink := src.Sink(viff)
	sink.Clicks = true // as cmd/iod sets it where the socket runs
	return &outRig{store: store, fake: f, sink: sink,
		out: viffio.NewOut(sink, src.OutRef(), viff, nil)}
}

// ask writes an input, as a person or a charter would: whom it is for is a field, and where it
// stands is whatever the writer chose.
func (r *outRig) ask(t *testing.T, to, name string, input entity.Obj) {
	t.Helper()
	input["to"] = to
	entitytest.Set(t, r.store, entity.RefAt("slack", "Acme", "out", name), input.Payload())
}

// status reads what the out half wrote back, or nil.
func (r *outRig) status(t *testing.T, name string) entity.Obj {
	t.Helper()
	e, ok, err := r.store.Get(entity.RefAt("slack", "Acme", "out", name+viffio.StatusSuffix))
	if err != nil {
		t.Fatalf("reading the status: %v", err)
	}
	if !ok {
		return nil
	}
	return entity.ToObj(e.Payload)
}

func (r *outRig) pass(t *testing.T) {
	t.Helper()
	if err := r.out.Pass(context.Background()); err != nil {
		t.Fatalf("pass: %v", err)
	}
}

// A person is a DM: the out half opens it, says the text there, and writes where it landed.
func TestOutSaysAnInputToAPersonAndWritesItsStatus(t *testing.T) {
	r := newOutRig(t)
	r.ask(t, "U123", "hello", entity.Obj{"text": "the review is waiting on you"})
	r.pass(t)

	if r.fake.opened["U123"] != 1 || len(r.fake.posted) != 1 {
		t.Fatalf("opened %v, posted %v: want one DM opened and one message said", r.fake.opened, r.fake.posted)
	}
	if p := r.fake.posted[0]; p["channel"] != "DU123" || p["text"] != "the review is waiting on you" {
		t.Errorf("said %v, want the text in the person's DM", p)
	}
	st := r.status(t, "hello")
	if st["channel"] != "DU123" || st["ts"] != r.fake.posted[0]["ts"] || st["posted"] == nil {
		t.Errorf("status %v, want where it landed, the message's ts and the fingerprint said", st)
	}
	if st["error"] != nil {
		t.Errorf("a post that worked carries an error: %v", st["error"])
	}
	if link, _ := st["permalink"].(string); !strings.Contains(link, "DU123") {
		t.Errorf("permalink %q", link)
	}
}

// The next pass finds the input in step and says nothing: a restart resumes rather than repeats,
// because the status is the whole of what is remembered.
func TestOutIsInStepOnTheNextPass(t *testing.T) {
	r := newOutRig(t)
	r.ask(t, "U123", "hello", entity.Obj{"text": "hi"})
	r.pass(t)
	r.pass(t)
	if len(r.fake.posted) != 1 || len(r.fake.updates) != 0 {
		t.Errorf("posted %d, updated %d: a pass over an input already said said it again",
			len(r.fake.posted), len(r.fake.updates))
	}
}

// A changed input is an update of the message it already is, not a second message.
func TestOutUpdatesTheMessageWhenTheInputChanges(t *testing.T) {
	r := newOutRig(t)
	r.ask(t, "U123", "hello", entity.Obj{"text": "hi"})
	r.pass(t)
	first := r.status(t, "hello")

	r.ask(t, "U123", "hello", entity.Obj{"text": "hi, again"})
	r.pass(t)
	if len(r.fake.posted) != 1 || len(r.fake.updates) != 1 {
		t.Fatalf("posted %d, updated %d: want the one message updated", len(r.fake.posted), len(r.fake.updates))
	}
	if u := r.fake.updates[0]; u["ts"] != first["ts"] || u["text"] != "hi, again" {
		t.Errorf("updated %v, want the message at %v", u, first["ts"])
	}
	if st := r.status(t, "hello"); st["posted"] == first["posted"] {
		t.Error("the fingerprint did not move with the input")
	}
}

// A MESSAGE DELETED IN SLACK is said again when the input changes, not refused for good as an edit
// of what is not there (git-issue ne9fce9dh12ks1q4qsn0).
func TestOutSaysADeletedMessageAgain(t *testing.T) {
	r := newOutRig(t)
	r.ask(t, "C999", "hello", entity.Obj{"text": "hi"})
	r.pass(t)
	first := r.status(t, "hello")
	r.fake.fail["chat.update"] = "message_not_found" // deleted in Slack

	r.ask(t, "C999", "hello", entity.Obj{"text": "hi, again"})
	r.pass(t)
	st := r.status(t, "hello")
	if len(r.fake.posted) != 2 || st["ts"] == first["ts"] || st["error"] != nil {
		t.Fatalf("posted %d, status %v, want it said again as a new message", len(r.fake.posted), st)
	}
}

// A person may be named as viff knows them, which is what lets a charter address the people a
// question waits on: what it reads off the record is a principal, not a Slack id.
func TestOutSaysToSomebodyViffKnows(t *testing.T) {
	for _, target := range []string{"user:ana@example.com", "ana@example.com"} {
		t.Run(target, func(t *testing.T) {
			r := newOutRig(t)
			r.fake.users = []map[string]any{
				{"id": "U9", "name": "ana", "profile": map[string]any{"email": "ana@example.com"}},
			}
			r.ask(t, target, "hello", entity.Obj{"text": "the review is waiting on you"})
			r.pass(t)

			if r.fake.opened["U9"] != 1 || len(r.fake.posted) != 1 {
				t.Fatalf("opened %v, posted %v: want her DM opened and the message said in it",
					r.fake.opened, r.fake.posted)
			}
			if st := r.status(t, "hello"); st["channel"] != "DU9" {
				t.Errorf("status %v, want the DM it landed in written down, so the lookup is paid once", st)
			}
		})
	}
}

// Somebody this workspace has never heard of is a failure on the status, in Slack's words.
func TestOutRefusesSomebodySlackDoesNotKnow(t *testing.T) {
	r := newOutRig(t)
	r.ask(t, "user:nobody@example.com", "hello", entity.Obj{"text": "hi"})
	r.pass(t)
	if len(r.fake.posted) != 0 {
		t.Errorf("said %v, want nothing said", r.fake.posted)
	}
	if st := r.status(t, "hello"); !strings.Contains(entityStr(st, "error"), "nobody@example.com") {
		t.Errorf("status %v, want the address named", st)
	}
}

// A channel is said in as it is; no DM is opened.
func TestOutSaysInAChannelDirectly(t *testing.T) {
	r := newOutRig(t)
	r.ask(t, "C999", "release", entity.Obj{"text": "staging.3 is out"})
	r.pass(t)
	if len(r.fake.opened) != 0 || len(r.fake.posted) != 1 || r.fake.posted[0]["channel"] != "C999" {
		t.Errorf("opened %v, posted %v: want the channel said in directly", r.fake.opened, r.fake.posted)
	}
}

// A refusal is written on the status, in Slack's words, as permanent: asked the same way, Slack
// says the same thing, so it is not asked again (git-issue na9fce9dh12krdydqsn0). Editing the
// input asks again — after the bot is invited, say — and once that works, the error is gone.
func TestOutRecordsARefusalAndAsksAgainOnlyWhenEdited(t *testing.T) {
	r := newOutRig(t)
	r.fake.fail["chat.postMessage"] = "not_in_channel"
	r.ask(t, "C999", "release", entity.Obj{"text": "staging.3 is out"})
	r.pass(t)
	if st := r.status(t, "release"); !strings.Contains(st["error"].(string), "not_in_channel") ||
		st["failed"] != viffio.PermanentFailure {
		t.Fatalf("status %v, want Slack's refusal, as permanent", st)
	}

	delete(r.fake.fail, "chat.postMessage") // the bot is invited
	r.pass(t)
	if len(r.fake.posted) != 0 {
		t.Fatalf("posted %v, want a refused input not asked again until it is edited", r.fake.posted)
	}

	r.ask(t, "C999", "release", entity.Obj{"text": "staging.3 is out."})
	r.pass(t)
	st := r.status(t, "release")
	if st["ts"] == nil || st["error"] != nil || st["failed"] != nil {
		t.Errorf("status %v, want the edit posted and the refusal gone", st)
	}
}

// A refusal Slack says fixes itself is asked again on the next pass.
func TestOutAsksAgainAfterATransientRefusal(t *testing.T) {
	r := newOutRig(t)
	r.fake.fail["chat.postMessage"] = "service_unavailable"
	r.ask(t, "C999", "release", entity.Obj{"text": "staging.3 is out"})
	r.pass(t)
	if st := r.status(t, "release"); st["failed"] != nil || !strings.Contains(st["error"].(string), "service_unavailable") {
		t.Fatalf("status %v, want the failure, not permanent", st)
	}
	delete(r.fake.fail, "chat.postMessage")
	r.pass(t)
	if st := r.status(t, "release"); st["ts"] == nil || st["error"] != nil {
		t.Errorf("status %v, want the retry posted and the error gone", st)
	}
}

// What cannot be said is said on the status, and a name ending in the status suffix is never an
// input: a status whose input is gone is left alone.
func TestOutRefusesWhatItCannotSay(t *testing.T) {
	r := newOutRig(t)
	r.ask(t, "U123", "empty", entity.Obj{"title": "no text"})
	r.ask(t, "X1", "nowhere", entity.Obj{"text": "hi"})
	r.ask(t, "U123", "gone"+viffio.StatusSuffix, entity.Obj{"ts": "1.1"})
	r.pass(t)

	if len(r.fake.posted) != 0 {
		t.Errorf("said %v, want nothing said", r.fake.posted)
	}
	if st := r.status(t, "empty"); !strings.Contains(st["error"].(string), "text") {
		t.Errorf("status %v, want the missing text named", st)
	}
	if st := r.status(t, "nowhere"); !strings.Contains(st["error"].(string), "neither a Slack id") {
		t.Errorf("status %v, want the target refused", st)
	}
}

// pose stands a question's record where the mirror keeps it, saying what a test needs it to.
func (r *outRig) pose(t *testing.T, id string, record entity.Obj) {
	t.Helper()
	entitytest.Set(t, r.store, mirror.QuestionRef(id), record.Payload())
}

// unpose removes a question's record, as a settle that cleans up after itself would, so what a
// message says about a question that is no longer there can be asked.
func (r *outRig) unpose(t *testing.T, id string) {
	t.Helper()
	at := entity.ViffRef(mirror.AskSystem)
	if _, _, err := r.store.Write(entity.Write{
		At: at.At(), Value: entity.Obj{id: entity.Removed()}.Payload(),
	}); err != nil {
		t.Fatalf("removing the question record: %v", err)
	}
}

// askAbout writes an input about the question q.
func (r *outRig) askAbout(t *testing.T, q string) {
	t.Helper()
	r.ask(t, "C999", "review", entity.Obj{"text": "the review is waiting", "asks": q})
}

// shown is what a message says, the writer's line and this program's lines.
func shown(t *testing.T, m map[string]any) string {
	t.Helper()
	said, _ := m["text"].(string)
	return said
}

// An input names the questions it is about, and the message says what each one says now, and how
// to answer it: in its text, by a reply in the thread, which renders wherever Slack does; and in
// its blocks, by a button for each option after the question and the line saying where it stands.
func TestOutSaysWhatEachQuestionAsks(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending,
		mirror.WaitingOnField: []any{"user:walter@example.com", "user:ana@example.com"},
		"options":             []any{map[string]any{"id": "proceed"}, map[string]any{"id": "deny"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if len(r.fake.posted) != 1 {
		t.Fatalf("posted %v, want one message", r.fake.posted)
	}
	want := "the review is waiting\n" +
		"`q~1`\nWaiting on `walter@example.com`, `ana@example.com`\n" +
		"`q~1`\n" +
		"Answer in this thread: `proceed`, `deny`"
	if said := shown(t, r.fake.posted[0]); said != want {
		t.Errorf("said\n%s\nwant\n%s", said, want)
	}
	blocks := drawnBlocks(t, r.fake.posted[0])
	if got := kinds(blocks); got != "header section section context section section context actions context divider" {
		t.Fatalf("blocks %s, want where it stands, the text, the question's title, id and text, no answer yet and where it stands, its buttons, how to answer, and an end", got)
	}
	if blocks[0].Text.Text != "❓ Waiting for an answer" {
		t.Errorf("header %q, want it waiting", blocks[0].Text.Text)
	}
	if got := idsOf(t, r.fake.posted[0]); got != "`q~1`" {
		t.Errorf("ids %q, want the question's id", got)
	}
	if blocks[1].Text.Text != "the review is waiting" || blocks[5].Text.Text != "*Not answered yet*" ||
		blocks[6].Elements[0].Text.Text != "Waiting on `walter@example.com`, `ana@example.com`" {
		t.Errorf("sections %q, %q and %q, want the writer's text, and that it is not answered and where it stands",
			blocks[1].Text.Text, blocks[5].Text.Text, blocks[6].Elements[0].Text.Text)
	}
	// A question that wrote no words is asked by its id, shown whole.
	if blocks[2].Text.Text != "*The question*" || blocks[4].Text.Text != "`q~1`" || !blocks[4].Expand {
		t.Errorf("the question %q, %q, want its title, and it whole, asked by its id", blocks[2].Text.Text, blocks[4].Text.Text)
	}
	var ids []string
	for _, e := range blocks[7].Elements {
		ids = append(ids, e.ActionID+"="+e.Text.Text)
		var v map[string]any
		if err := json.Unmarshal([]byte(e.Value), &v); err != nil || v["q"] != "q~1" || v["o"] != e.ActionID {
			t.Errorf("the button %s carries %q, want its question and option", e.ActionID, e.Value)
		}
	}
	if got := strings.Join(ids, " "); got != "proceed=proceed deny=deny" {
		t.Errorf("buttons %s, want one per option, labelled with its id", got)
	}
	// How to answer, small and grey.
	if h := blocks[8].Elements[0].Text.Text; !strings.Contains(h, "Press a button") || !strings.Contains(h, "`proceed`, `deny`") {
		t.Errorf("how to answer: %q", h)
	}
}

// A question a task raised has its words in `reason` and no pose: the message asks it in those
// words, and a pose, where a gate wrote one, is what it asks instead.
func TestOutAsksATasksQuestionInItsOwnWords(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "run-1~d1", entity.Obj{"status": mirror.QuestionPending, "task": "run-1",
		"reason": "Rebase onto main, or merge main in?"})
	r.pose(t, "q~2", entity.Obj{"status": mirror.QuestionPending,
		"pose": "Merge this?", "reason": "trigger review gate approval on demo.pr.1"})
	r.ask(t, "C999", "asked", entity.Obj{"text": "the run is waiting", "asks": "run-1~d1"})
	r.ask(t, "C999", "gated", entity.Obj{"text": "the review is waiting", "asks": "q~2"})
	r.pass(t)
	if len(r.fake.posted) != 2 {
		t.Fatalf("posted %v, want two messages", r.fake.posted)
	}
	said := shown(t, r.fake.posted[0]) + "\n" + shown(t, r.fake.posted[1])
	if !strings.Contains(said, "\nRebase onto main, or merge main in?\n") {
		t.Errorf("said %q, want the task's question in its words", said)
	}
	if strings.Contains(said, "\n`run-1~d1`\n`run-1~d1`") {
		t.Errorf("said %q, which asks by id a question that has words", said)
	}
	if !strings.Contains(said, "\nMerge this?\n") || strings.Contains(said, "trigger review gate") {
		t.Errorf("said %q, want the pose where a gate wrote one", said)
	}
}

// What the question is about — its subject's own line, copied onto the question at posing — is
// said beneath what it asks.
func TestOutSaysWhatTheQuestionIsAbout(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending,
		"pose": "Merge this?", "about": "bump go-tony to v0.0.234"})
	r.askAbout(t, "q~1")
	r.pass(t)
	if said := shown(t, r.fake.posted[0]); !strings.Contains(said, "\nMerge this?\n_bump go-tony to v0.0.234_\n") {
		t.Errorf("said %q, want what it asks and what it is about", said)
	}
}

// A question the clock will settle says so while it can still be answered: silence decides it,
// and somebody reading it needs to know that before the silence does.
func TestOutSaysWhenTheClockDecides(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
		"deadline": map[string]any{"within": "2m", "default": "deny",
			"at": "2026-09-22T23:15:26.936740Z"}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if said := shown(t, r.fake.posted[0]); !strings.Contains(said, "`deny` at <!date^1790118926^{time}|23:15Z> unless answered") {
		t.Errorf("said %q, want when the clock settles it and what it settles on", said)
	}
}

// A deadline with no default settles on nothing — a refusal nobody made — and the message says
// that rather than naming an option that does not exist.
func TestOutSaysWhenADeadlineDecidesNothing(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
		"deadline": map[string]any{"within": "2m", "at": "2026-09-22T23:15:26.936740Z"}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if said := shown(t, r.fake.posted[0]); !strings.Contains(said, "Closes at <!date^1790118926^{time}|23:15Z>, decided by nobody") {
		t.Errorf("said %q, want it to say nobody decides it", said)
	}
}

// An option may say what choosing it means, and the footer says it: three ids in a row is a
// question answered by guessing.
func TestOutSaysWhatEachOptionMeans(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "options": []any{
		map[string]any{"id": "proceed", "says": "deploy it"},
		map[string]any{"id": "careful", "says": "deploy, but hold the migration"},
		map[string]any{"id": "deny"},
	}})
	r.askAbout(t, "q~1")
	r.pass(t)
	want := "Answer in this thread: `proceed` — deploy it, `careful` — deploy, but hold the migration, `deny`"
	if said := shown(t, r.fake.posted[0]); !strings.Contains(said, want) {
		t.Errorf("said %q, want it to carry %q", said, want)
	}
}

// A ballot's words are half of what somebody decided, so the message carries them: while the
// question is open, and afterwards where more than one voice settled it.
func TestOutSaysWhatEachBallotSaid(t *testing.T) {
	r := newOutRig(t)
	ballots := map[string]any{
		"user:ana@example.com":    map[string]any{"choice": "proceed", "say": []any{"fine by me, but not on friday"}},
		"user:walter@example.com": map[string]any{"choice": "proceed"},
	}
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
		"options": []any{map[string]any{"id": "proceed", "need": 2}}, "ballots": ballots})
	r.askAbout(t, "q~1")
	r.pass(t)
	want := "So far: `ana@example.com` proceed — fine by me, but not on friday, `walter@example.com` proceed"
	if said := shown(t, r.fake.posted[0]); !strings.Contains(said, want) {
		t.Errorf("said %q, want it to carry %q", said, want)
	}

	// And once it settles, the ballots stay in front of the channel, since two voices decided it:
	// who voted how on the line under the answer, and what they said, whole, under it.
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "verdict": "proceed",
		"by": "user:walter@example.com", "ballots": ballots})
	r.pass(t)
	said := shown(t, r.fake.updates[0])
	if !strings.Contains(said, "\nShip it?\nAnswered *proceed* by `walter@example.com` · ballots: `ana@example.com` proceed, `walter@example.com` proceed\n• `ana@example.com` (proceed): fine by me, but not on friday\n") {
		t.Errorf("redrawn as %q, want the verdict and who voted how", said)
	}
	if want := "*The answer: proceed*\nby `walter@example.com` · ballots: `ana@example.com` proceed, `walter@example.com` proceed\n• `ana@example.com` (proceed): fine by me, but not on friday"; !strings.Contains(drawnText(t, r.fake.updates[0]), want) {
		t.Errorf("drawn %q, want the answer, the ballots, and their words under it, %q", drawnText(t, r.fake.updates[0]), want)
	}
}

// A question that settles redraws the message, which nobody asked for by writing: the buttons go,
// and everyone who can see it is told the verdict, who gave it and what they said with it.
func TestOutRedrawsTheMessageWhenItsQuestionSettles(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending})
	r.askAbout(t, "q~1")
	r.pass(t)

	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "verdict": "deny",
		"by": "user:peggy@example.com", "say": []any{"not on friday"}})
	r.pass(t)
	if len(r.fake.posted) != 1 || len(r.fake.updates) != 1 {
		t.Fatalf("posted %d, updated %d: want the one message redrawn", len(r.fake.posted), len(r.fake.updates))
	}
	said := shown(t, r.fake.updates[0])
	if strings.Contains(said, "Answer in this thread") {
		t.Errorf("said %q: a settled question still says how to answer it", said)
	}
	if want := "\n`q~1`\nAnswered *deny* by `peggy@example.com`: not on friday\n"; !strings.Contains(said, want) {
		t.Errorf("said %q, want it to carry %q", said, want)
	}
	r.pass(t)
	if len(r.fake.updates) != 1 {
		t.Errorf("updated %d times: a settled message was redrawn again", len(r.fake.updates))
	}
}

// What a message says of its question, in each state its record can be in. A verdict is written
// only by the settle, so a record carrying one is answered even while a pending status that
// reached it after says otherwise.
func TestOutSaysWhatBecameOfTheQuestion(t *testing.T) {
	for _, c := range []struct {
		name      string
		record    entity.Obj // nil: no record stands
		openStill bool
		says      string
	}{
		{"a ballot so far", entity.Obj{"status": mirror.QuestionPending,
			"options": []any{map[string]any{"id": "proceed"}},
			"ballots": map[string]any{"user:peggy@example.com": map[string]any{"choice": "proceed"}}},
			true, "\n`q~1`\nSo far: `peggy@example.com` proceed\n"},
		{"answered", entity.Obj{"status": mirror.QuestionAnswered, "verdict": "proceed", "pose": "Ship it?",
			"by": "user:walter@example.com"}, false, "\nShip it?\nAnswered *proceed* by `walter@example.com`\n"},
		{"a verdict under a pending status", entity.Obj{"status": mirror.QuestionPending,
			"verdict": "proceed", "by": "user:walter@example.com"}, false, "\n`q~1`\nAnswered *proceed* by `walter@example.com`\n"},
		{"closed by its deadline", entity.Obj{"status": mirror.QuestionAnswered, "verdict": "deny", "pose": "Ship it?",
			"by": task.ByDeadline}, false, "\nShip it?\nClosed by its deadline: *deny*\n"},
		{"closed by its deadline on nothing", entity.Obj{"status": mirror.QuestionAnswered, "verdict": task.NoOption,
			"pose": "Ship it?", "by": task.ByDeadline}, false, "\nShip it?\nClosed by its deadline, with nothing decided\n"},
		{"withdrawn", entity.Obj{"status": mirror.QuestionOrphaned, "why": "the rule stopped selecting it", "pose": "Ship it?"},
			false, "\nShip it?\nWithdrawn unanswered: the rule stopped selecting it\n"},
		{"held", entity.Obj{"status": mirror.QuestionOrphaned, "why": "the charter is suspended", "pose": "Ship it?",
			mirror.SuspendedField: true}, false, "\nShip it?\nHeld: the charter is suspended\n"},
		{"a long why", entity.Obj{"status": mirror.QuestionOrphaned, "why": strings.Repeat("why ", 50) + "\nand more",
			"pose": "Ship it?"}, false, "\nWithdrawn unanswered: " + strings.Repeat("why ", 50) + "\nand more\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newOutRig(t)
			if c.record != nil {
				r.pose(t, "q~1", c.record)
			}
			r.askAbout(t, "q~1")
			r.pass(t)
			if len(r.fake.posted) != 1 {
				t.Fatalf("posted %v, want one message", r.fake.posted)
			}
			said := shown(t, r.fake.posted[0])
			if !strings.Contains(said, c.says) {
				t.Errorf("said %q, want it to carry %q", said, c.says)
			}
			if open := strings.Contains(said, "Answer in this thread"); open != c.openStill {
				t.Errorf("said %q, want it to say how to answer: %v", said, c.openStill)
			}
		})
	}
}

// A MESSAGE ABOUT A QUESTION THAT DOES NOT STAND IS NOT SENT, and the status says why.
//
// Not a hypothetical: on the first live run a charter derived one input per person for an
// ORPHANED question — a record the system can read and this program cannot, which the docket
// goes on listing — and what arrived in somebody's DMs was "No question `…` stands", once per
// pass. A message a reader can do nothing with is worse than silence, and silence here is not
// even lossy: the input stands, and the moment the question can be read it is sent.
func TestOutSaysNothingAboutAQuestionThatDoesNotStand(t *testing.T) {
	r := newOutRig(t)
	r.askAbout(t, "q~1")
	r.pass(t)
	if len(r.fake.posted) != 0 {
		t.Fatalf("posted %v about a question that does not stand", r.fake.posted)
	}
	if err, _ := r.status(t, "review")["error"].(string); !strings.Contains(err, "q~1") {
		t.Errorf("status %v, want the question it could not read named", r.status(t, "review"))
	}
}

// …and the wait costs nothing: the next pass after it stands is the one that speaks, and it
// POSTS rather than redrawing, because nothing was said before.
func TestOutSaysHowToAnswerOnceTheQuestionStands(t *testing.T) {
	r := newOutRig(t)
	r.askAbout(t, "q~1")
	r.pass(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending,
		"options": []any{map[string]any{"id": "proceed"}, map[string]any{"id": "deny"}}})
	r.pass(t)
	if len(r.fake.posted) != 1 || len(r.fake.updates) != 0 {
		t.Fatalf("posted %d and updated %d, want one post once the question stood",
			len(r.fake.posted), len(r.fake.updates))
	}
	if said := shown(t, r.fake.posted[0]); !strings.Contains(said, "Answer in this thread: `proceed`, `deny`") {
		t.Errorf("said %q, want the options it takes", said)
	}
	// And the failure that stood while it waited is gone with the success that ended it.
	if st := r.status(t, "review"); st["error"] != nil {
		t.Errorf("status %v, want the wait's error cleared by the post", st)
	}
}

// THE OTHER HALF OF THE RULE: a message that ALREADY stands says its question is gone.
//
// Here somebody was asked, the message is in front of them, and what became of the question is
// the news — so the line that would be noise in a new message is the truth in this one. Saying
// nothing would leave them waiting on a question that no longer exists.
func TestOutTellsAMessageThatStandsThatItsQuestionIsGone(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending,
		"options": []any{map[string]any{"id": "proceed"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if len(r.fake.posted) != 1 {
		t.Fatalf("posted %v, want the question announced", r.fake.posted)
	}

	r.unpose(t, "q~1")
	r.pass(t)
	if len(r.fake.updates) != 1 {
		t.Fatalf("updated %d times, want the standing message redrawn", len(r.fake.updates))
	}
	said := shown(t, r.fake.updates[0])
	if !strings.Contains(said, "\nThis question no longer stands\n") || idsOf(t, r.fake.updates[0]) != "`q~1`" {
		t.Errorf("said %q, want it to say the question is gone", said)
	}
	if strings.Contains(said, "Answer in this thread") {
		t.Errorf("said %q, want no way left to answer a question that is gone", said)
	}
}

// An input that is about no question is its text and no more.
func TestOutSaysAPlainInputAsItIs(t *testing.T) {
	r := newOutRig(t)
	r.ask(t, "C999", "notice", entity.Obj{"text": "staging.3 is out"})
	r.pass(t)
	if said := shown(t, r.fake.posted[0]); said != "staging.3 is out" {
		t.Errorf("said %q, want the text as written", said)
	}
}

func entityStr(o entity.Obj, field string) string {
	s, _ := o[field].(string)
	return s
}
