package slack_test

import (
	"fmt"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
)

// How a message about a question reads once it settles (scratchpad/slack-question-format.md): the
// question stays, what became of it is a line of its own under it, and the id, which nobody
// answering needs, is in a footer and in the text.

// A SETTLED QUESTION KEEPS WHAT IT ASKED, and its id is in the footer, not in its line.
func TestASettledMessageKeepsItsQuestion(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Release payments v2.14?",
		"options": []any{map[string]any{"id": "proceed"}, map[string]any{"id": "deny"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if got := footerOf(t, r.fake.posted[0]); got != "`q~1`" {
		t.Errorf("footer %q while pending, want the id", got)
	}
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Release payments v2.14?",
		"verdict": "proceed", "by": "user:ana@example.com"})
	r.pass(t)
	if len(r.fake.updates) != 1 {
		t.Fatalf("updated %d times, want the message redrawn", len(r.fake.updates))
	}
	want := "the review is waiting\n> Release payments v2.14?\nAnswered *proceed* by `ana@example.com`\n`q~1`"
	if said := shown(t, r.fake.updates[0]); said != want {
		t.Errorf("redrawn as\n%s\nwant\n%s", said, want)
	}
	bs := drawnBlocks(t, r.fake.updates[0])
	var kinds []string
	for _, b := range bs {
		kinds = append(kinds, b.Type)
	}
	if got := strings.Join(kinds, " "); got != "section section context" {
		t.Fatalf("blocks %s, want the text, the question with its outcome, and the footer", got)
	}
	if got := bs[1].Text.Text; got != "> Release payments v2.14?\nAnswered *proceed* by `ana@example.com`" || strings.Contains(got, "q~1") {
		t.Errorf("the question's section %q, want the question and its outcome, and no id", got)
	}
	if got := footerOf(t, r.fake.updates[0]); got != "`q~1`" {
		t.Errorf("footer %q once settled, want the id", got)
	}
}

// WHAT BECAME OF IT STAYS WHOLE in the text, where the question before it is too long to fit.
func TestTheTextKeepsTheOutcomeOfALongQuestion(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "pose": strings.Repeat("why ", 1500),
		"verdict": "proceed", "by": "user:ana@example.com", "via": "via:mirror.resolvers.desk"})
	r.askAbout(t, "q~1")
	r.pass(t)
	text := shown(t, r.fake.posted[0])
	if n := utf16Escaped(text); n > 4000 {
		t.Errorf("the text is %d long as Slack keeps it", n)
	}
	if want := "…\nAnswered *proceed* by `ana@example.com` via `mirror.resolvers.desk`\n`q~1`"; !strings.HasSuffix(text, want) {
		t.Errorf("the text ends %q, want the question cut and its outcome whole, %q", text[len(text)-120:], want)
	}
}

// WITH NO BLOCKS, THE TEXT CARRIES THE IDS, before the line on how to answer.
func TestATextWithNoBlocksCarriesTheIDs(t *testing.T) {
	r := newOutRig(t)
	r.sink.Clicks = false
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
		"options": []any{map[string]any{"id": "proceed"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if said := shown(t, r.fake.posted[0]); !strings.HasSuffix(said, "> Ship it?\n`q~1`\nAnswer in this thread: `proceed`") {
		t.Errorf("said %q, want the ids before how to answer", said)
	}
}

// MORE IDS THAN THE TEXT HOLDS are cut between ids, in a message too big for blocks, which is
// drawn as text alone; how to answer stays.
func TestIDsTooManyForTheTextAreCutBetweenIDs(t *testing.T) {
	r := newOutRig(t)
	var asks []any
	for i := range 60 {
		id := fmt.Sprintf("lab.buttons:mirror.trigger.a-rule-with-a-long-name.approve~%08d", i)
		r.pose(t, id, entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
			"options": []any{map[string]any{"id": "proceed"}}})
		asks = append(asks, id)
	}
	r.ask(t, "C999", "review", entity.Obj{"text": "sixty at once", "asks": asks})
	r.pass(t)
	if len(r.fake.posted) != 1 {
		t.Fatalf("posted %v: %v", r.fake.posted, r.status(t, "review"))
	}
	if r.fake.posted[0]["blocks"] != nil {
		t.Fatalf("drew blocks for %d questions, more than Slack holds", len(asks))
	}
	text := shown(t, r.fake.posted[0])
	if n := utf16Escaped(text); n > 4000 {
		t.Errorf("the text is %d long as Slack keeps it", n)
	}
	if !strings.HasSuffix(text, "`, …\nAnswer in this thread: `proceed`") {
		t.Errorf("the text ends %q, want the ids cut between ids, and how to answer", text[len(text)-100:])
	}
}

// A FOOTER TOO LONG FOR ONE ELEMENT goes over several, every id whole.
func TestAFooterGoesOverSeveralElements(t *testing.T) {
	r := newOutRig(t)
	var asks []any
	for i := range 45 {
		id := fmt.Sprintf("lab.buttons:mirror.trigger.a-rule-with-a-long-name.approve~%08d", i)
		r.pose(t, id, entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?",
			"verdict": "proceed", "by": "user:ana@example.com"})
		asks = append(asks, id)
	}
	r.ask(t, "C999", "review", entity.Obj{"text": "all of them", "asks": asks})
	r.pass(t)
	bs := drawnBlocks(t, r.fake.posted[0])
	last := bs[len(bs)-1]
	if last.Type != "context" || len(last.Elements) < 2 {
		t.Fatalf("the last block is %s with %d elements, want a footer over several", last.Type, len(last.Elements))
	}
	for _, e := range last.Elements {
		if n := len([]rune(e.Text.Text)); n > 3000 {
			t.Errorf("a footer element of %d characters", n)
		}
	}
	footer := footerOf(t, r.fake.posted[0])
	for _, id := range asks {
		if !strings.Contains(footer, "`"+id.(string)+"`") {
			t.Errorf("the footer lost %s", id)
		}
	}
}

// THE RECORD GONE AFTER THE MESSAGE SHOWED IT SETTLED leaves the message as it is, and a record
// that stands again, pending, gives it its buttons back.
func TestAMessageKeepsItsAnswerAfterTheRecordGoes(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?",
		"verdict": "proceed", "by": "user:ana@example.com"})
	r.askAbout(t, "q~1")
	r.pass(t)
	if st := r.status(t, "review"); fmt.Sprint(st["settled"]) != "[q~1]" {
		t.Fatalf("status %v, want it to say the message showed q~1 settled", st)
	}

	r.unpose(t, "q~1") // the keep ran out
	r.pass(t)
	r.pass(t)
	if len(r.fake.updates) != 0 {
		t.Fatalf("redrawn as %q, want the message left as it is", shown(t, r.fake.updates[0]))
	}

	// Asked again under the same id.
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
		"options": []any{map[string]any{"id": "proceed"}}})
	r.pass(t)
	if len(r.fake.updates) != 1 {
		t.Fatalf("updated %d times, want the message drawn with its buttons again", len(r.fake.updates))
	}
	if buttonValue(t, r.fake.updates[0], "q~1", "proceed") == "" {
		t.Error("no button")
	}
	if st := r.status(t, "review"); st["settled"] != nil {
		t.Errorf("status %v, want nothing shown settled", st)
	}
}

// THE THREAD'S LINE SAYS NO ID, and "That is settled" says what became of the question.
func TestTheThreadSaysNoID(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	r.reply(t, "e1", "U7", "proceed")
	if said := r.heard(t, "thread"); said != "Answered *proceed*, by <@U7>." {
		t.Errorf("the thread was told %q, want the answer and no id", said)
	}
	<-r.kicked
	r.pass(t)

	r.event(t, "e2", map[string]any{"type": "app_mention", "channel": "C999", "user": "U8",
		"text": "<@U0> approve", "ts": "1790000099.000200", "thread_ts": r.ts})
	said := r.heard(t, "U8")
	if !strings.HasPrefix(said, "That is settled: Answered *proceed* by `walter@example.com`. Nothing left to answer.") ||
		strings.Contains(said, askedQuestion) {
		t.Errorf("said %q, want what became of it, and no id", said)
	}
}

// A THREAD ABOUT SEVERAL QUESTIONS names each by the first line of what it asks.
func TestAThreadAboutSeveralNamesEach(t *testing.T) {
	r := newSocketRig(t)
	r.raise(t)
	r.pose(t, "q~2", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Release payments v2.14 to prod?\nThe notes are long.",
		"verdict": "deny", "by": "user:peggy@example.com"})
	r.ask(t, "C999", "review", entity.Obj{"text": "two", "asks": []any{askedQuestion, "q~2"}})
	r.pass(t)
	r.ts, _ = r.fake.posted[0]["ts"].(string)

	r.reply(t, "e1", "U7", "proceed")
	said := r.heard(t, "thread")
	// The gate raised here wrote no pose and no reason, so its id is all there is to name it by.
	if want := "`" + askedQuestion + "`: answered *proceed*, by <@U7>."; said != want {
		t.Errorf("the thread was told %q, want %q", said, want)
	}
	<-r.kicked
	r.pass(t)

	r.event(t, "e2", map[string]any{"type": "app_mention", "channel": "C999", "user": "U8",
		"text": "<@U0> approve", "ts": "1790000099.000200", "thread_ts": r.ts})
	said = r.heard(t, "U8")
	if !strings.Contains(said, "\n• “Release payments v2.14 to prod?”: Answered *deny* by `peggy@example.com`\n") {
		t.Errorf("said %q, want each question named with what became of it", said)
	}
}

// A THREAD WHOSE RECORD IS GONE is told so, and the words are noted nowhere.
func TestAThreadWhoseRecordIsGone(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	r.reply(t, "e1", "U7", "proceed")
	r.heard(t, "thread")
	<-r.kicked
	r.pass(t)
	r.unpose(t, askedQuestion)
	r.pass(t)
	if len(r.fake.updates) != 1 {
		t.Fatalf("updated %d times, want the one redraw when it settled", len(r.fake.updates))
	}

	r.event(t, "e2", map[string]any{"type": "app_mention", "channel": "C999", "user": "U8",
		"text": "<@U0> approve", "ts": "1790000099.000200", "thread_ts": r.ts})
	if said := r.heard(t, "U8"); said != "That is settled, and its record is no longer kept. Nothing left to answer." {
		t.Errorf("said %q, want it settled and gone, and nothing noted", said)
	}
}

// THE LIST OF QUESTIONS SHOWN SETTLED is replaced as a whole on the status, not merged: one asked
// again comes off it, and the other stays.
func TestTheSettledListLosesAQuestionAskedAgain(t *testing.T) {
	r := newOutRig(t)
	for _, id := range []string{"q~1", "q~2"} {
		r.pose(t, id, entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?",
			"verdict": "proceed", "by": "user:ana@example.com"})
	}
	r.ask(t, "C999", "review", entity.Obj{"text": "two", "asks": []any{"q~1", "q~2"}})
	r.pass(t)
	if st := r.status(t, "review"); fmt.Sprint(st["settled"]) != "[q~1 q~2]" {
		t.Fatalf("status %v, want both shown settled", st)
	}
	r.unpose(t, "q~1") // a record is written whole when asked again; pose merges
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
		"options": []any{map[string]any{"id": "proceed"}}})
	r.pass(t)
	if st := r.status(t, "review"); fmt.Sprint(st["settled"]) != "[q~2]" {
		t.Errorf("status %v, want q~2 alone shown settled", st)
	}
}

// A GONE QUESTION IN A MESSAGE ABOUT SEVERAL is named by its id, since nothing else says which
// one went.
func TestAGoneQuestionAmongSeveralIsNamedByItsID(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?",
		"verdict": "proceed", "by": "user:ana@example.com"})
	r.pose(t, "q~2", entity.Obj{"status": mirror.QuestionPending, "pose": "And the docs?",
		"options": []any{map[string]any{"id": "proceed"}}})
	r.ask(t, "C999", "review", entity.Obj{"text": "two", "asks": []any{"q~1", "q~2"}})
	r.pass(t)
	r.unpose(t, "q~2") // withdrawn while pending: never shown settled
	r.pass(t)
	if len(r.fake.updates) != 1 {
		t.Fatalf("updated %d times, want the message redrawn", len(r.fake.updates))
	}
	if said := shown(t, r.fake.updates[0]); !strings.Contains(said, "\n> `q~2`\nThis question no longer stands\n") {
		t.Errorf("redrawn as %q, want the gone question named by its id", said)
	}
}

// A HELD QUESTION IS NOT OVER, and its thread is told so.
func TestAHeldQuestionsThreadIsToldItWillBeAskedAgain(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	mirror.HoldQuestion(r.store, askedQuestion, "the charter is suspended")
	r.pass(t)
	r.event(t, "e1", map[string]any{"type": "app_mention", "channel": "C999", "user": "U8",
		"text": "<@U0> approve", "ts": "1790000099.000200", "thread_ts": r.ts})
	said := r.heard(t, "U8")
	if !strings.HasPrefix(said, "That is held: the charter is suspended. It will be asked again.") {
		t.Errorf("said %q, want it held, and to be asked again", said)
	}
}

// WHILE PENDING, A BALLOT'S WORDS ARE WHOLE: only a settled message cuts them.
func TestAPendingBallotsWordsAreWhole(t *testing.T) {
	r := newOutRig(t)
	words := strings.Repeat("fine by me ", 30) + "end"
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
		"options": []any{map[string]any{"id": "proceed", "need": 2}},
		"ballots": map[string]any{"user:ana@example.com": map[string]any{"choice": "proceed", "say": []any{words}}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if said := shown(t, r.fake.posted[0]); !strings.Contains(said, "so far: `ana@example.com` proceed — "+words) || strings.Contains(said, "(cut;") {
		t.Errorf("said %q, want the ballot's words whole", said)
	}
}
