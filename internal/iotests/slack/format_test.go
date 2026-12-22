package slack_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// How a message about a question reads (scratchpad/slack-question-format.md,
// scratchpad/slack-question-container.md): a header saying where the message stands; each
// question in a container, open always; its id, which nobody answering needs, small under it;
// what became of it on a line under that; and words in a container of their own.

// A SETTLED QUESTION KEEPS WHAT IT ASKED, and its id is in the footer, not in its line.
func TestASettledMessageKeepsItsQuestion(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Release payments v2.14?",
		"options": []any{map[string]any{"id": "proceed"}, map[string]any{"id": "deny"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if got := idsOf(t, r.fake.posted[0]); got != "`q~1`" {
		t.Errorf("footer %q while pending, want the id", got)
	}
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Release payments v2.14?",
		"verdict": "proceed", "by": "user:ana@example.com"})
	r.pass(t)
	if len(r.fake.updates) != 1 {
		t.Fatalf("updated %d times, want the message redrawn", len(r.fake.updates))
	}
	want := "the review is waiting\nRelease payments v2.14?\nAnswered *proceed* by `ana@example.com`\n`q~1`"
	if said := shown(t, r.fake.updates[0]); said != want {
		t.Errorf("redrawn as\n%s\nwant\n%s", said, want)
	}
	bs := drawnBlocks(t, r.fake.updates[0])
	if got := kinds(bs); got != "header section section context section section context divider" {
		t.Fatalf("blocks %s, want where it stands, the text, the question's title, id and text, its answer and who gave it, and an end", got)
	}
	if bs[0].Text.Text != "✅ Answered" {
		t.Errorf("header %q, want it answered", bs[0].Text.Text)
	}
	if bs[2].Text.Text != "*The question*" || bs[4].Text.Text != "Release payments v2.14?" || !bs[4].Expand {
		t.Errorf("the question %q, %q, want its title, and it whole", bs[2].Text.Text, bs[4].Text.Text)
	}
	if got := bs[5].Text.Text + " / " + bs[6].Elements[0].Text.Text; got != "*The answer: proceed* / by `ana@example.com`" {
		t.Errorf("the answer %q, want it as the heading, and who gave it small under it", got)
	}
	if got := idsOf(t, r.fake.updates[0]); got != "`q~1`" {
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
	if said := shown(t, r.fake.posted[0]); !strings.HasSuffix(said, "\nShip it?\n`q~1`\nAnswer in this thread: `proceed`") {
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

// THE HEADER SAYS WHERE A MESSAGE STANDS: waiting while any question is, held while any is held,
// what became of them where all went one way, and settled otherwise.
func TestTheHeaderSaysWhereAMessageStands(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "ans", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?", "verdict": "proceed", "by": "user:ana@example.com"})
	r.pose(t, "ans2", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?", "verdict": "deny", "by": "user:ana@example.com"})
	r.pose(t, "late", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?", "verdict": "deny", "by": task.ByDeadline})
	r.pose(t, "gone", entity.Obj{"status": mirror.QuestionOrphaned, "pose": "Ship it?", "why": "moot"})
	r.pose(t, "held", entity.Obj{"status": mirror.QuestionOrphaned, "pose": "Ship it?", mirror.SuspendedField: true})
	r.pose(t, "open", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?", "options": []any{map[string]any{"id": "proceed"}}})
	for _, c := range []struct {
		asks []any
		want string
	}{
		{[]any{"ans", "ans2"}, "✅ Answered"},
		{[]any{"late"}, "⏰ Closed by its deadline"},
		{[]any{"gone"}, "🚫 Withdrawn"},
		{[]any{"ans", "late"}, "✅ Settled"},
		{[]any{"ans", "held"}, "⏸️ Held"},
		{[]any{"held", "open"}, "❓ Waiting for an answer"},
	} {
		name := fmt.Sprint(c.asks...)
		r.ask(t, "C999", name, entity.Obj{"text": "x", "asks": c.asks})
		r.pass(t)
		var ids []string
		for _, a := range c.asks {
			ids = append(ids, "`"+a.(string)+"`")
		}
		got := "(not posted)"
		for _, m := range r.fake.posted {
			if idsOf(t, m) == strings.Join(ids, ", ") {
				got = drawnBlocks(t, m)[0].Text.Text
			}
		}
		if got != c.want {
			t.Errorf("%v: header %q, want %q", c.asks, got, c.want)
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
	if said := shown(t, r.fake.updates[0]); !strings.Contains(said, "\n`q~2`\nThis question no longer stands\n") {
		t.Errorf("redrawn as %q, want the gone question named by its id", said)
	}
	bs := drawnBlocks(t, r.fake.updates[0])
	if got := kinds(bs); got != "header section section context section section context divider section context section divider" {
		t.Fatalf("blocks %s, want the gone question its title, id and that it no longer stands", got)
	}
	if bs[0].Text.Text != "✅ Settled" || bs[9].Elements[0].Text.Text != "ID: `q~2`" || bs[10].Text.Text != "*No longer stands*" {
		t.Errorf("drawn %q, %q, %q, want it settled, and the gone question's id and that it no longer stands",
			bs[0].Text.Text, bs[9].Elements[0].Text.Text, bs[10].Text.Text)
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

// WHILE PENDING, A BALLOT'S WORDS ARE WHOLE, on the line under the question.
func TestAPendingBallotsWordsAreWhole(t *testing.T) {
	r := newOutRig(t)
	words := strings.Repeat("fine by me ", 30) + "end"
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
		"options": []any{map[string]any{"id": "proceed", "need": 2}},
		"ballots": map[string]any{"user:ana@example.com": map[string]any{"choice": "proceed", "say": []any{words}}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if said := shown(t, r.fake.posted[0]); !strings.Contains(said, "So far: `ana@example.com` proceed — "+words) {
		t.Errorf("said %q, want the ballot's words whole", said)
	}
}

// SEVERAL QUESTIONS ARE NUMBERED, a divider between them, each with its own line and buttons.
func TestSeveralQuestionsAreNumbered(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?",
		"verdict": "proceed", "by": "user:ana@example.com"})
	r.pose(t, "q~2", entity.Obj{"status": mirror.QuestionPending, "pose": "And the docs?",
		"options": []any{map[string]any{"id": "proceed"}}})
	r.ask(t, "C999", "review", entity.Obj{"text": "two", "asks": []any{"q~1", "q~2"}})
	r.pass(t)
	bs := drawnBlocks(t, r.fake.posted[0])
	if got := kinds(bs); got != "header section section context section section context divider section context section section actions context divider" {
		t.Fatalf("blocks %s, want each question, a divider between them", got)
	}
	// The second has no line under its heading: nothing says where it stands but its buttons.
	if bs[2].Text.Text != "*Question 1 of 2*" || bs[8].Text.Text != "*Question 2 of 2*" || bs[11].Text.Text != "*Not answered yet*" {
		t.Errorf("titled %q and %q, the second %q, want them numbered, and the second not answered", bs[2].Text.Text, bs[8].Text.Text, bs[11].Text.Text)
	}
	if bs[0].Text.Text != "❓ Waiting for an answer" || idsOf(t, r.fake.posted[0]) != "`q~1`, `q~2`" {
		t.Errorf("header %q and ids %q, want it waiting while one is, and each id under its question", bs[0].Text.Text, idsOf(t, r.fake.posted[0]))
	}
}

// A LONG QUESTION IS CUT BETWEEN PARAGRAPHS, each section shown whole, a list's hyphens bullets,
// and a code block, blank lines and all, never cut.
func TestALongQuestionIsCutBetweenParagraphs(t *testing.T) {
	para := strings.TrimSpace(strings.Repeat("a sentence of the draft. ", 40))
	code := "```\nstep one\n\nstep two\n- not a list\n```"
	pose := "Draft answer for ticket #1\n\n" + para + "\n\n- a list\n* and more\n\n" + para + "\n" + code + "\n\n" + para + "\n\n" + para
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": pose,
		"options": []any{map[string]any{"id": "proceed"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	got := expanded(t, r.fake.posted[0])
	if len(got) < 2 {
		t.Fatalf("sections %q, want the question cut into several", got)
	}
	for _, sec := range got {
		if utf8.RuneCountInString(sec) > 3000 {
			t.Errorf("a section of %d, want it within a section", utf8.RuneCountInString(sec))
		}
		if strings.Count(sec, "```")%2 != 0 {
			t.Errorf("a section cuts the code block: %q", sec)
		}
		if !strings.HasSuffix(sec, para) && !strings.HasSuffix(sec, "```") {
			t.Errorf("a section ends %q, want it to end a paragraph", sec[len(sec)-20:])
		}
	}
	whole := strings.Join(got, "\n\n")
	if !strings.Contains(whole, "\n• a list\n• and more\n") || !strings.Contains(whole, "\n- not a list\n") {
		t.Errorf("the question reads %q, want its list as bullets and its code as written", whole)
	}
}

// A QUESTION LONGER THAN TEN SECTIONS is cut at its tenth, ending `…`.
func TestAQuestionLongerThanTenSectionsIsCut(t *testing.T) {
	para := strings.TrimSpace(strings.Repeat("words ", 450))
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": strings.TrimSpace(strings.Repeat(para+"\n\n", 12)),
		"options": []any{map[string]any{"id": "proceed"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	cut := expanded(t, r.fake.posted[0])
	if len(cut) != 10 {
		t.Fatalf("sections %d, want ten", len(cut))
	}
	last := cut[9]
	if !strings.HasSuffix(last, "…") || utf8.RuneCountInString(last) > 3000 {
		t.Errorf("the last section ends %q (%d), want it cut", last[len(last)-10:], utf8.RuneCountInString(last))
	}
}

// A MESSAGE OF MORE THAN FIFTY BLOCKS is text alone: nine settled questions are fifty-six.
func TestAMessageOfMoreThanFiftyBlocksIsText(t *testing.T) {
	r := newOutRig(t)
	var asks []any
	for i := range 9 {
		id := fmt.Sprintf("q~%d", i)
		r.pose(t, id, entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?",
			"verdict": "proceed", "by": "user:ana@example.com"})
		asks = append(asks, id)
	}
	r.ask(t, "C999", "review", entity.Obj{"text": "thirteen", "asks": asks})
	r.pass(t)
	if r.fake.posted[0]["blocks"] != nil {
		t.Errorf("drew blocks for %d questions, more than Slack holds", len(asks))
	}
}

// WHY A QUESTION WAS HELD is under the heading saying it is held.
func TestWhyAQuestionIsHeldIsUnderIt(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionOrphaned, "why": "the charter is suspended", "pose": "Ship it?",
		mirror.SuspendedField: true})
	r.askAbout(t, "q~1")
	r.pass(t)
	bs := drawnBlocks(t, r.fake.posted[0])
	if got := kinds(bs); got != "header section section context section section context section divider" {
		t.Fatalf("blocks %s, want the question, held, and why", got)
	}
	if bs[0].Text.Text != "⏸️ Held" || bs[5].Text.Text != "*Held*" || bs[7].Text.Text != "the charter is suspended" {
		t.Errorf("drawn %q, %q, then %q, want it held and why", bs[0].Text.Text, bs[5].Text.Text, bs[7].Text.Text)
	}
}

// A QUESTION CLOSED BY ITS DEADLINE keeps who voted before it closed, one voice too.
func TestADeadlineCloseKeepsTheBallots(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "verdict": task.NoOption, "pose": "Ship it?",
		"by": task.ByDeadline, "ballots": map[string]any{"user:ana@example.com": map[string]any{"choice": "proceed"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if want := "\nClosed by its deadline, with nothing decided · ballots: `ana@example.com` proceed\n"; !strings.Contains(shown(t, r.fake.posted[0]), want) {
		t.Errorf("said %q, want %q", shown(t, r.fake.posted[0]), want)
	}
	if want := "\n*No answer*\nClosed by its deadline, with nothing decided · ballots: `ana@example.com` proceed"; !strings.Contains(drawnText(t, r.fake.posted[0]), want) {
		t.Errorf("drawn %q, want %q", drawnText(t, r.fake.posted[0]), want)
	}
}

// A POSE OF SPACES ALONE asks by the id, so the question is never empty; a rule is not a list.
func TestABlankPoseAsksByTheID(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": " \n \n",
		"options": []any{map[string]any{"id": "proceed"}}})
	r.pose(t, "q~2", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?\n- - -\n- yes",
		"options": []any{map[string]any{"id": "proceed"}}})
	r.ask(t, "C999", "review", entity.Obj{"text": "two", "asks": []any{"q~1", "q~2"}})
	r.pass(t)
	if got := expanded(t, r.fake.posted[0]); len(got) != 2 || got[0] != "`q~1`" || got[1] != "Ship it?\n- - -\n• yes" {
		t.Errorf("questions %q, want the blank one asked by its id, and the rule kept", got)
	}
}

// WHY A QUESTION WAS WITHDRAWN IS ESCAPED, as an answer's words are: it may be anybody's text.
func TestWhyIsEscaped(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionOrphaned, "why": "<!channel> & gone", "pose": "Ship it?"})
	r.askAbout(t, "q~1")
	r.pass(t)
	if got := expanded(t, r.fake.posted[0]); len(got) != 2 || got[1] != "&lt;!channel&gt; &amp; gone" {
		t.Errorf("shown whole %q, want why escaped", got)
	}
	if strings.Contains(shown(t, r.fake.posted[0]), "<!channel>") {
		t.Errorf("the text %q notifies the channel", shown(t, r.fake.posted[0]))
	}
}

// A SETTLED QUESTION SAYS WHAT ITS ANSWER MEANS, where the option says it: the line on how to answer,
// which said it, goes once the question settles.
func TestASettledQuestionSaysWhatItsAnswerMeans(t *testing.T) {
	r := newOutRig(t)
	opts := []any{map[string]any{"id": "proceed", "says": "deploy it"}, map[string]any{"id": "deny", "says": "hold the migration"}}
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?", "verdict": "deny",
		"by": "user:ana@example.com", "options": opts})
	r.pose(t, "q~2", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?", "verdict": "deny",
		"by": task.ByDeadline, "options": opts})
	r.pose(t, "q~3", entity.Obj{"status": mirror.QuestionAnswered, "pose": "Ship it?", "verdict": "deny",
		"by": "user:ana@example.com", "options": []any{map[string]any{"id": "deny"}}})
	r.ask(t, "C999", "review", entity.Obj{"text": "three", "asks": []any{"q~1", "q~2", "q~3"}})
	r.pass(t)
	said := shown(t, r.fake.posted[0])
	for _, want := range []string{
		"\nAnswered *deny* (hold the migration) by `ana@example.com`\n",
		"\nClosed by its deadline: *deny* (hold the migration)\n",
		"\nAnswered *deny* by `ana@example.com`\n",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("said %q, want it to carry %q", said, want)
		}
	}
	drawn := drawnText(t, r.fake.posted[0])
	for _, want := range []string{
		"\n*The answer: deny* (hold the migration)\nby `ana@example.com`\n",
		"\n*The answer: deny* (hold the migration)\nClosed by its deadline\n",
		"\n*The answer: deny*\nby `ana@example.com`",
	} {
		if !strings.Contains(drawn, want) {
			t.Errorf("drawn %q, want it to carry %q", drawn, want)
		}
	}
}
