package slack

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	viffapi "go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/client"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// The out half: what the viff instance asks to be said in Slack, said, and what became of it written back.
//
// Somebody (a person, a charter) writes an INPUT at `slack.<ws>.out.<target>.<name>`:
//
//	text: "the review of demo.pr.1 is waiting on you"
//	asks: "review@demo.pr.1~d3"   # optional: the question(s) this message is about
//	ui: {root: …, elements: …}    # optional: a json-render card, shown in place of the text (cards.go)
//
// and this answers with its STATUS at the sibling `slack.<ws>.out.<target>.<name>~status`:
//
//	channel: D0EXAMPLE000      # where it landed: the DM for a person, the channel itself otherwise
//	ts: "1790086509.181649"   # the message, which is what an update needs
//	permalink: https://…
//	postedAt / updatedAt
//	posted: 3f2a…             # the fingerprint of the message as it now shows
//	settled: [review@demo.pr.1~d3]   # the questions the message has shown settled (Deliver)
//	postedBare: 77b0…         # that of the message without its card, where it has one
//	postedCard: 0c4e…         # the digest of the ui that the card shown was drawn of
//	cardError: …            # why the card is not shown as drawn, where it is not
//	error: …                # the last failure, retried on the next pass; absent once it works
//
// `<target>` is a Slack id: `U…` is a person, whose DM is opened; `C…`, `G…` and `D…` are said in
// as they are. `<name>` is the writer's.
//
// A SIBLING, NOT A CHILD. An input is the writer's document and grows structure (blocks, buttons);
// a status inside it would one day collide with a field of the same name. `~` is viff's mark for
// a name derived from another (a question id is `<task>~<gate>`), and a name ending in `~status` is
// never an input.
//
// The status is this program's alone by the permissions model rather than by convention: it holds
// `child-owner` on the out place, so a status it creates is its own and carries an owner record,
// and that record stops the requesters' grants from above. Everyone may read it.
//
// A PASS IS LEVEL-TRIGGERED, the source's law run backwards: it reads what is asked, lays out the
// message it asks for, compares that with what its status says was posted, and does the
// difference. Nothing is remembered between passes but what the status holds, so a restart resumes
// rather than repeats: a message whose fingerprint the status holds is in step, one whose
// fingerprint moved is an update, and one with no ts yet is a post. The fingerprint is of the
// message rather than the input, because a message about asks also says what became of them
// (see layout), and a question settling is an update nobody wrote. This program never
// writes an input, so its own writes are never new requests.
//
// Removing an input leaves its status, so the ts survives for whoever later decides what a
// removal should do to the message; for now the message stays as it is.
type Sink struct {
	s    *Slack
	viff *client.Client
	now  func() time.Time
	// As reads an ask as the person a message is for, where the input names one (9ce3bva0): an
	// ask is read by whom it asks, and this program only ever shows it to them. The person is
	// named with their Slack account, so a viff instance that verifies people admits the read through
	// its binding. Nil reads as this program, which reads what a rule's gate holds out and
	// nothing a person's ask does not.
	As func(principal, account string) *client.Client

	mu sync.Mutex
	// accounts is who each person is in Slack, by email, once looked up — or that they are
	// nobody there: the account a read as them is made with, and the one Slack lookup per person.
	accounts map[string]lookedUp
	// (channel, where replies land) → input → the questions its message is asking. Where replies
	// land is the message's own ts, or the thread it was posted into: several inputs can speak in
	// one thread, and a reply there is about all of their questions.
	asked map[string]map[string][]Asked
	// tooBig is the messages, by what they ask, already logged as too many blocks to draw.
	tooBig map[string]bool

	// Clicks says something hears a click on a button: the socket runs (Socket Mode, the app
	// token), and the app has interactivity on. Without it a message is text alone, as it was
	// before there were buttons, rather than buttons nothing answers. Interactivity is the
	// app's setting, which this program cannot read; whoever sets Clicks vouches for it.
	Clicks bool

	// Cards draws an input's `ui` (cards.go). Nil draws none, and the input is said as its text.
	Cards *Cards
}

// Sink is this workspace's out half: what it says in Slack, and what it remembers of its own
// messages. The pass that drives it, the status it writes and the failures it records are the io
// framework's (viffio.Out); what is here is Slack.
func (s *Slack) Sink(viff *client.Client) *Sink {
	return &Sink{s: s, viff: viff, now: time.Now}
}

// OutRef is the place inputs are written under.
func (s *Slack) OutRef() entity.Ref { return entity.RefAt(s.place("out")...) }

// Deliver says one input in Slack, or updates what it already said, and answers what to record.
//
// WHETHER ANYTHING IS DUE is decided here rather than by the framework, because only this half
// knows what a message shows: the fingerprint is of the drawn message, not of the input, so a
// question settling is an update nobody wrote and a field the writer added that changes nothing
// visible is not. Every pass re-reads the questions and re-remembers what this message is asking,
// including the passes that say nothing to Slack, which is how a reply in a thread is matched to
// the question that thread is about (socket.go).
func (k *Sink) Deliver(ctx context.Context, in viffio.Input) (entity.Obj, error) {
	text := entity.Str(in.Value, "text")
	if text == "" {
		return nil, viffio.Permanent(fmt.Errorf("an input carries {text}, and this one has none"))
	}
	shown := viffio.Strs(entity.Get(in.Status, settledField))
	body, asked, settled, err := k.body(ctx, text, in.Value, in.To, shown)
	if err != nil {
		return nil, err
	}
	fp := fingerprint(body)
	bare := ""
	if body.without != nil {
		bare = fingerprint(body.bare())
	}
	// put sets a field of the status where it changes, and takes it off where there is nothing to say.
	put := func(st entity.Obj, field, v string) {
		switch was := entity.Str(in.Status, field); {
		case v == was:
		case v == "":
			st[field] = entity.Removed()
		default:
			st[field] = v
		}
	}
	channel, ts := entity.Str(in.Status, "channel"), entity.Str(in.Status, "ts")
	// A THREAD, when the input names one: the message is a reply there, and a reply to it lands in
	// that thread rather than under the message itself.
	thread := entity.Str(in.Value, "thread")
	replies := func(ts string) string {
		if thread != "" {
			return thread
		}
		return ts
	}

	// NEVER CREATE A MESSAGE ABOUT A QUESTION THAT DOES NOT STAND.
	//
	// A message whose every question is unreadable says only that: "This question no longer stands",
	// sent to a person who can do nothing with it and did not ask. That is what an orphaned
	// question produces today — the charter selects it as the system, which can read it, and
	// this program cannot — and one message per person per pass is how it arrives.
	//
	// A REDRAW is the opposite case and keeps the line. There the message exists, somebody was
	// asked, and what became of the question is the news; saying nothing would leave them
	// waiting on a question that is gone. So the rule is about creating, not about saying.
	//
	// The refusal lands on the status and the next pass tries again, which is also right for the
	// race it covers: an input derived a moment before its question became readable here.
	if ts == "" && len(asked) > 0 && !anyStanding(asked) {
		return nil, fmt.Errorf("nothing to say: this asks about %s, and no such question stands "+
			"here — a message about a question nobody can read tells its reader nothing",
			strings.Join(askedIDs(asked), ", "))
	}
	// A QUESTION WHOSE RECORD IS GONE, after the message showed it settled, leaves the message as
	// it is. viffd removes a settled ask after its keep (internal/viffd/askttl.go), a week by
	// default, while the input that asked about it stands for good, as a derived entity does. A
	// redraw then would take the question and its answer out of the message, which is what
	// somebody scrolling back reads to learn what was decided. So the status keeps the ids of
	// the questions the message has shown settled (settledField), and where every question it
	// asks about is one of them and gone, nothing is drawn. Ids only: the status is everyone's
	// to read, and a person's ask only theirs, so the status cannot keep what was asked or
	// decided.
	//
	// A record that is there is drawn as it says, always: a settled question may be asked again
	// under the same id (a suspension lifting, mirror.clearPriorAnswer), and its message then
	// gets its buttons back.
	if ts != "" && allKept(asked) {
		k.remember(channel, replies(ts), in.At.String(), asked)
		return nil, nil
	}
	// A CARD SERVICE THAT IS DOWN UNDRAWS NOTHING. What it drew is kept while this program runs, and
	// not over a restart, so a message that says the same but for its card is left as it stands. One
	// that does not is drawn without its card: what became of a question is not to wait.
	posted, down := entity.Str(in.Status, "posted"), body.cardErr != nil && body.cardErr.down
	stands := down && entity.Str(in.Status, bareField) == fp
	// NOBODY DECIDES BY AN EARLIER CARD. Where the `ui` has changed since, what stands is not what the
	// input shows: the status says so, and a message that asks is drawn without it.
	digest, was := "", entity.Str(in.Status, cardField)
	if body.without != nil || was != "" {
		digest = digestOf(in.Value)
	}
	old := stands && was != "" && was != digest
	if old && len(asked) > 0 {
		stands = false
	}
	// card is what the status says of the card that a message now shows.
	card := func(d drawn) string {
		if d.without == nil {
			return ""
		}
		return digest
	}
	// REMEMBERED ONCE SLACK SHOWS IT, and not before: what is remembered includes the edit each ask
	// stands at, which is what a reply here is taken to answer, so remembering a rewording the
	// message does not show yet would count a reply to the old words against the new ones.
	if ts != "" && (posted == fp || stands) {
		k.remember(channel, replies(ts), in.At.String(), asked)
		st := entity.Obj{}
		maps.Copy(st, settledFields(shown, settled))
		switch {
		case old:
			put(st, cardErrorField, earlier+body.cardErr.why)
		case stands: // the card is there
			if strings.HasPrefix(entity.Str(in.Status, cardErrorField), earlier) {
				put(st, cardErrorField, "")
			}
		case body.cardErr != nil:
			put(st, cardErrorField, body.cardErr.why)
		case entity.Str(in.Status, cardErrorField) != refusedOne.why: // which is of this very drawing
			put(st, cardErrorField, "")
		}
		if !down && was != "" { // another ui, and the same card
			put(st, cardField, card(body))
		}
		if len(st) == 0 {
			return nil, nil // in step: the message shows this input
		}
		return st, nil
	}
	now := k.now().UTC().Format(time.RFC3339)

	if ts != "" {
		body, err = body.send(k.s.log, func(d drawn) error { return k.s.api.updateMessage(ctx, channel, ts, d.text, d.blocks) })
		if err == nil {
			k.remember(channel, replies(ts), in.At.String(), asked)
			st := entity.Obj{"updatedAt": now, "posted": fp}
			put(st, bareField, bare)
			put(st, cardErrorField, body.cardErr.String())
			put(st, cardField, card(body))
			maps.Copy(st, settledFields(shown, settled))
			return st, nil
		}
		// GONE: somebody deleted the message. The input still asks for one showing this, so it is
		// said again, rather than an edit of what is not there refused for good
		// (git-issue ne9fce9dh12ks1q4qsn0). A reply under the old one has nowhere to land.
		if !strings.Contains(err.Error(), "message_not_found") {
			return nil, err
		}
		if thread == "" {
			k.remember(channel, ts, in.At.String(), nil)
		}
	}

	if channel == "" {
		if channel, err = k.channelFor(ctx, in.To); err != nil {
			return nil, err
		}
	}
	var landed string
	body, err = body.send(k.s.log, func(d drawn) (err error) {
		landed, ts, err = k.s.api.postMessage(ctx, channel, thread, d.text, d.blocks)
		return err
	})
	if err != nil {
		return nil, err
	}
	st := entity.Obj{"channel": landed, "ts": ts, "postedAt": now, "updatedAt": now, "posted": fp}
	put(st, bareField, bare)
	put(st, cardErrorField, body.cardErr.String())
	put(st, cardField, card(body))
	maps.Copy(st, settledFields(shown, settled))
	if thread != "" {
		st["thread"] = thread
	}
	// A permalink is for a reader and not for this program, so failing to get one does not undo
	// a post that happened.
	if link, err := k.s.api.permalink(ctx, landed, ts); err == nil && link != "" {
		st["permalink"] = link
	}
	k.remember(landed, replies(ts), in.At.String(), asked)
	return st, nil
}

// body is the message an input asks for: its text, and beneath it a line of this program's own for
// each question the input is about, and how to answer the ones still pending. It answers the
// questions still open too, which is what the out half remembers of its own messages (Asked).
//
// Those lines are not the writer's to word. They say what each question's record says NOW — who it
// waits on while it is pending, the verdict and who gave it once answered, why it was withdrawn —
// so a question settling redraws a message nobody wrote to, and everyone who can see it is told,
// not only whoever answered. An input that asks about nothing is its text and no more, with no
// blocks.
//
// A MESSAGE THAT ASKS IS DRAWN TWICE where something hears a click (Clicks), as text and as
// blocks (blocks.go). The blocks carry a row of
// buttons after each pending question's line, one per option, and a click opens a dialog where
// words may go with the answer (click.go). The text is for whatever draws no blocks, and says how
// to answer by typing: a reply in the thread, the option's word alone. Every drawing of such a
// message sends its blocks, a settled one's too, which has its sections and no buttons: an update
// with text alone would take the sections away with the buttons.
func (k *Sink) body(ctx context.Context, text string, input *ir.Node, to string, shown []string) (drawn, []Asked, []string, error) {
	asks := viffio.Strs(entity.Get(input, "asks"))
	card, problem := k.Cards.draw(ctx, input, k.s.log)
	if len(asks) == 0 {
		return card.over(drawn{text: text}, problem, func(head []block) drawn { return drawn{text: text, blocks: head} }), nil, nil, nil
	}
	var qs []posed
	var asked []Asked
	var settled []string
	reader, whom := k.readerFor(ctx, to)
	for _, id := range asks {
		q, err := k.question(reader, whom, id)
		if err != nil {
			return drawn{}, nil, nil, err
		}
		qs = append(qs, q)
		// SHOWN SETTLED, for the status (Deliver): whatever is not pending, a held question
		// included, and a question whose record is gone where the message showed it settled
		// before. Its id comes off when its record is pending again.
		kept := !q.standing && slices.Contains(shown, id)
		if kept || (q.standing && !q.pending()) {
			settled = append(settled, id)
		}
		// Settled ones stay in what this message is asking, with no options on them: a thread
		// outlives its decision, and what people say there afterwards — why it went that way,
		// what it cost — is worth keeping on the question rather than dropping on the floor.
		asked = append(asked, Asked{ID: id, Options: optionIDs(q.opts), Settled: !q.pending(),
			Standing: q.standing, Kept: kept, Held: q.held && !q.pending(), First: firstLine(q.pose), Outcome: q.told(),
			Edit: q.edit, Served: q.servedBy})
	}
	d := layout(text, nil, qs, k.Clicks)
	if n := len(d.blocks); n > blocksMax {
		// More than a message holds, which takes a writer's text of a hundred thousand
		// characters, or seven pending questions (title, id, text, heading, line, buttons and
		// a divider each) or nine settled ones: drawn as text alone, which answers by a reply as before there were buttons,
		// and whose lines say nothing of buttons. Said once, and not on every pass.
		key := strings.Join(asks, ",")
		k.mu.Lock()
		said := k.tooBig[key]
		if k.tooBig == nil {
			k.tooBig = map[string]bool{}
		}
		k.tooBig[key] = true
		k.mu.Unlock()
		if !said {
			k.s.log("slack out: a message about %s is %d blocks, more than Slack's %d; drawn as text alone",
				key, n, blocksMax)
		}
		d = layout(text, nil, qs, false)
	}
	d = card.over(d, problem, func(head []block) drawn { return layout(text, head, qs, k.Clicks) })
	return d, asked, settled, nil
}

// settledField is the status's list of the questions a message has shown settled (Deliver).
const settledField = "settled"

// settledFields is what the status is to say of the questions shown settled, where that changed:
// the list, or its removal once nothing is.
func settledFields(was, now []string) entity.Obj {
	switch {
	case slices.Equal(was, now):
		return nil
	case len(now) == 0:
		return entity.Obj{settledField: entity.Removed()}
	}
	return entity.Obj{settledField: now}
}

// allKept says whether every question a message asks about is gone after it showed it settled,
// which leaves the message as it is (Deliver).
func allKept(asked []Asked) bool {
	for _, a := range asked {
		if !a.Kept {
			return false
		}
	}
	return len(asked) > 0
}

// layout draws a message about the questions qs: its text, and its blocks where buttons is set,
// which is where something hears a click (Sink.Clicks).
//
// EACH QUESTION IS TWO HALVES, the same for every one. The question: a bold title, its id small and
// grey, and what it asks, whole, as its author wrote it. The answer: a bold heading that says it,
// or that there is none yet (answerHead), a small grey line of the rest, and the words somebody
// said with it, as they said them; then its buttons while it is pending. A divider between
// questions, and one that ends the message.
//
// SMALL AND GREY IS VIFF, ordinary text is people: the id, who answered and where, who it waits
// on, against the question and the words. Bold is what each half is.
//
// ALL AT THE TOP LEVEL: Slack's search reads a message's blocks there and nowhere else, not its
// text and not what a container holds; Unthread, which mirrors a thread, shows no container
// either (both tried). So no container, and no attachment, which folds a long question with its
// buttons and draws a quote in it with two bars (tried).
//
// NOT QUOTED: a question may quote text itself, a draft somebody is to send, and a quote in a
// quote shows its marks.
//
// A HEADER FIRST says where the message stands (state): Slack draws a bot's messages one under the
// other, and large bold text is what says where one starts.
//
// UNDER A CARD, which stands in for the writer's text and brings a title of its own, that header is
// left out: the card says what the message is about, and the answer's heading where it stands. A
// question that is the only one has no title there either, and its id stands last. A card is drawn
// without buttons too, where nothing hears a click, and then nothing says how to answer.
func layout(text string, card []block, qs []posed, buttons bool) drawn {
	var said []textQ // each question's, as the text says it
	var options []task.Option
	ids := make([]string, 0, len(qs))
	var qblocks []block
	alone := len(card) > 0 && len(qs) == 1
	for i, q := range qs {
		ids = append(ids, q.id)
		t := textQ{head: q.outcome()}
		_, words := q.said()
		switch {
		case !q.standing:
			// A QUESTION WHOSE RECORD IS GONE has nothing left to say what it asked, and in a
			// message about several, "no longer stands" alone does not say which one went: its
			// id does.
			if len(qs) > 1 {
				t.lead = "`" + q.id + "`"
			}
		case q.pending():
			t.lead, t.tail = q.asks(), q.standsAt(buttons)
		default:
			// In the text, words after the outcome; the ballots' alone, a list, under it.
			t.lead = q.asks()
			switch {
			case words == "":
			case q.verdict != "" && len(q.say) == 0:
				t.tail = "\n" + words
			default:
				t.tail = ": " + words
			}
		}
		said = append(said, t)
		if i > 0 {
			qblocks = append(qblocks, block{Type: "divider"})
		}
		name := "The question"
		if len(qs) > 1 {
			name = fmt.Sprintf("Question %d of %d", i+1, len(qs))
		}
		if !alone {
			qblocks = append(qblocks, block{Type: "section", Text: mrkdwn("*" + name + "*")}, idLine(q.id))
		}
		if q.standing {
			qblocks = append(qblocks, shown(q.asks())...)
		}
		heading, line := q.answerHead(buttons)
		qblocks = append(qblocks, block{Type: "section", Text: mrkdwn(heading)})
		if line != "" {
			qblocks = append(qblocks, small(line))
		}
		if words != "" {
			qblocks = append(qblocks, shown(words)...)
		}
		if !q.pending() {
			continue
		}
		var row []element
		for _, opt := range q.opts {
			row = append(row, button(pressed{Q: q.id, O: opt.ID, E: q.edit, S: opt.Says}))
			if !slices.Contains(optionIDs(options), opt.ID) {
				options = append(options, opt)
			}
		}
		if len(row) > 0 && buttons {
			qblocks = append(qblocks, block{Type: "actions", Elements: row})
		}
	}
	// How to answer, in the words the question itself takes. For the text, a reply in the thread,
	// which is all a reader with no buttons has; in the blocks, the buttons first, and the reply
	// beside them, with what each way carries.
	answer, answerIDs, howto := "", "", ""
	if len(options) > 0 {
		answer = "Answer in this thread: " + choices(options)
		answerIDs = "Answer in this thread: " + code(optionIDs(options))
		howto = "Press a button to answer; it opens a box for any words to go with your answer. " +
			"Or reply in this thread with an option's word alone: " + choices(options)
	}
	d := drawn{text: fitText(text, said, ids, answer, answerIDs)}
	switch {
	case len(card) > 0:
		d.blocks = append(slices.Clone(card), block{Type: "divider"})
	case !buttons:
		return d
	default:
		d.blocks = append(d.blocks, header(state(qs)))
		for _, s := range sections(text) {
			d.blocks = append(d.blocks, block{Type: "section", Text: mrkdwn(s)})
		}
	}
	d.blocks = append(d.blocks, qblocks...)
	if howto != "" && buttons {
		d.blocks = append(d.blocks, small(howto))
	}
	if alone {
		d.blocks = append(d.blocks, idLine(qs[0].id))
	}
	// A DIVIDER ENDS IT: the next message from this bot is drawn right under it.
	d.blocks = append(d.blocks, block{Type: "divider"})
	return d
}

// state is where a message about the questions qs stands, as its header says it: waiting, while any
// question is; held, while any is held, since it will be asked again; and otherwise what became of
// them, where all went the same way, or settled.
func state(qs []posed) string {
	kinds := map[string]bool{}
	for _, q := range qs {
		kinds[q.kind()] = true
	}
	switch {
	case kinds[kindPending]:
		return kindPending
	case kinds[kindHeld]:
		return kindHeld
	case len(kinds) == 1:
		for k := range kinds {
			return k
		}
	}
	return "✅ Settled"
}

// What a question has come to, as a message's header says it (state).
const (
	kindPending   = "❓ Waiting for an answer"
	kindAnswered  = "✅ Answered"
	kindDeadline  = "⏰ Closed by its deadline"
	kindHeld      = "⏸️ Held"
	kindWithdrawn = "🚫 Withdrawn"
	kindGone      = "🚫 No longer stands"
)

// kind is what the question has come to, as a message's header says it.
func (q posed) kind() string {
	switch {
	case !q.standing:
		return kindGone
	case q.pending():
		return kindPending
	case q.verdict != "" && q.by == task.ByDeadline:
		return kindDeadline
	case q.verdict != "":
		return kindAnswered
	case q.status == mirror.QuestionOrphaned && q.held:
		return kindHeld
	case q.status == mirror.QuestionOrphaned:
		return kindWithdrawn
	}
	return "Is " + q.status
}

// Asked is one question a posted message is about, and what it takes to answer it: what the out
// half remembers of its own messages, so a reply in a thread can be matched to the question that
// thread is asking (socket.go).
type Asked struct {
	ID      string
	Options []string
	// Standing says the question could be read at all. A question record carries the grants
	// viffd wrote at posing, so one that has outlived them is invisible to this program while
	// the docket — which reads as the system — goes on listing it.
	Standing bool
	// Settled says the question takes no more answers. It stays in the index anyway, because a
	// thread goes on after its decision and what is said there belongs on the question.
	Settled bool
	// Kept says its record is gone after the message showed it settled, which leaves the message
	// as it is (Deliver): settled, not standing, and with nothing left to say what was decided.
	Kept bool
	// Held says a suspension withdrew it, to be asked again when it lifts: settled for now, and
	// not over.
	Held bool
	// First is the first line of what it asks, which names it in a thread about several.
	First string
	// Outcome is what the message says became of it, once settled, for telling somebody who
	// answers too late.
	Outcome string
	// Edit is the edit of the ask the message shows, which a reply answers: one to words since
	// changed is refused (api.Resolve.Edit).
	Edit int
	// Served names the resolver serving the ask for whom the message is for, where one does:
	// answering it yourself then takes `force` (9ce3bva0, stage 5).
	Served string
}

// anyStanding says whether any of the questions an input asks about could be read.
func anyStanding(asked []Asked) bool {
	for _, a := range asked {
		if a.Standing {
			return true
		}
	}
	return false
}

// askedIDs are the questions an input names, for a refusal that says which.
func askedIDs(asked []Asked) []string {
	out := make([]string, 0, len(asked))
	for _, a := range asked {
		out = append(out, a.ID)
	}
	return out
}

// Asked is the questions a reply at (channel, ts) is about — ts the thread it lands in — as the
// last pass read them, each saying whether it still takes an answer: those of the message posted
// there and of every input posted into that thread, by the inputs' addresses.
// Nothing, for a thread this program asked nothing in.
func (k *Sink) Asked(channel, ts string) []Asked {
	k.mu.Lock()
	defer k.mu.Unlock()
	by := k.asked[channel+"/"+ts]
	names := make([]string, 0, len(by))
	for name := range by {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []Asked
	for _, name := range names {
		out = append(out, by[name]...)
	}
	return out
}

// OpenIn says whether a message posted in channel asks a question that still takes an answer, as
// the last pass read it: in a DM, what tells somebody typing at the top level where an answer
// goes, and lets a stray message there pass in silence where nothing is open.
func (k *Sink) OpenIn(channel string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	for key, by := range k.asked {
		if !strings.HasPrefix(key, channel+"/") {
			continue
		}
		for _, asked := range by {
			if len(pending(asked)) > 0 {
				return true
			}
		}
	}
	return false
}

// remember indexes what one input's message asks, by where a reply to it lands, for Asked.
func (k *Sink) remember(channel, replies, input string, asked []Asked) {
	if channel == "" || replies == "" {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	key := channel + "/" + replies
	if len(asked) == 0 {
		delete(k.asked[key], input)
		if len(k.asked[key]) == 0 {
			delete(k.asked, key)
		}
		return
	}
	if k.asked == nil {
		k.asked = map[string]map[string][]Asked{}
	}
	if k.asked[key] == nil {
		k.asked[key] = map[string][]Asked{}
	}
	k.asked[key][input] = asked
}

// code is a list as Slack renders code: `proceed`, `deny`.
func code(words []string) string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = "`" + w + "`"
	}
	return strings.Join(out, ", ")
}

// choices is what a question takes, each word with what choosing it means when the gate said:
// three ids in a row is a question answered by guessing.
func choices(opts []task.Option) string {
	out := make([]string, len(opts))
	for i, o := range opts {
		out[i] = "`" + o.ID + "`"
		if o.Says != "" {
			out[i] += " — " + o.Says
		}
	}
	return strings.Join(out, ", ")
}

// optionIDs is what those options are answered with.
func optionIDs(opts []task.Option) []string {
	out := make([]string, len(opts))
	for i, o := range opts {
		out[i] = o.ID
	}
	return out
}

// posed is what a message says of a question it is about, as its record says it.
type posed struct {
	id       string
	pose     string // what it asks, in the words of whoever asked: a gate's pose, a task's reason
	about    string // what its subject says about itself
	standing bool   // a record stands at the question's place
	status   string
	verdict  string
	by       string
	why      string
	say      []string
	waiting  []string
	due      time.Time // when the clock settles it, and what it settles on
	settles  string
	opts     []task.Option // what it takes to answer, in the order the gate wrote them
	ballots  []string      // "<who> <choice>", and what they said with it, in name order
	votes    []string      // "<who> <choice>" alone, in name order
	spoke    []string      // "<who> (<choice>): <what they said>", for the ballots that said something
	edit     int           // the edit of the ask this shows
	asker    string        // who asked, for a person's ask
	on       []string      // what each row of its `on` runs, in words, in order
	via      string        // the resolver an answer came through
	servedBy string        // the resolver serving it for whom this message is for
	held     bool          // withdrawn by a suspension, to be asked again when it lifts
}

// readerFor is who reads the asks a message is about: the person it is for, where the input names
// one viff instance knows, and this program otherwise. A person is read as with their Slack account, found
// by their email once and kept: the account is what a viff instance that verifies people admits the read
// through. A person Slack does not know is read as this program, which is what the message to
// them would have failed on anyway.
func (k *Sink) readerFor(ctx context.Context, to string) (*client.Client, string) {
	if k.As == nil {
		return k.viff, ""
	}
	g, err := entity.ParsePrincipal(to)
	if err != nil || (g.Kind != entity.UserKind && g.Kind != entity.AgentKind) {
		return k.viff, ""
	}
	acct := ""
	if g.Kind == entity.UserKind {
		if acct, err = k.accountOf(ctx, g.ID); err != nil {
			k.s.log("slack out: who %s is in Slack: %v", g.ID, err)
			return k.viff, ""
		}
	}
	return k.As(g.String(), acct), g.String()
}

// accountOf is the Slack account of the member with this email, `slack:<user id>`, asked of Slack
// once per person and kept, the failure included: a person Slack does not know is asked about once
// and not on every pass of every input that names them, which with a few such inputs is Slack's
// rate limit. A person who joins the workspace later is found after a restart.
func (k *Sink) accountOf(ctx context.Context, email string) (string, error) {
	k.mu.Lock()
	known, ok := k.accounts[email]
	k.mu.Unlock()
	if ok {
		return known.acct, known.err
	}
	id, err := k.s.api.lookupByEmail(ctx, email)
	known = lookedUp{err: err}
	if err == nil {
		known.acct = account(id)
	}
	k.mu.Lock()
	if k.accounts == nil {
		k.accounts = map[string]lookedUp{}
	}
	k.accounts[email] = known
	k.mu.Unlock()
	return known.acct, known.err
}

// lookedUp is what Slack said of an email, once: the account, or why there is none.
type lookedUp struct {
	acct string
	err  error
}

// question reads the record of the question with this id, where the mirror keeps it.
func (k *Sink) question(reader *client.Client, whom, id string) (posed, error) {
	q := posed{id: id}
	doc, err := viffio.ReadAt(reader, mirror.QuestionRef(id).KPath())
	if err != nil {
		return q, fmt.Errorf("reading question %s: %w", id, err)
	}
	if doc == nil {
		return q, nil
	}
	q.standing = true
	q.pose, q.about = entity.Str(doc, "pose"), entity.Str(doc, "about")
	// A QUESTION THAT WROTE NO POSE IS ASKED IN ITS REASON. A task or a worker raising a
	// question says it there (task.GateQuestion), so without this somebody asked by a task
	// reads an id and two options. A rule's gate that wrote no pose has the rule, the gate and
	// the subject there, which says what is asked about where the id does not.
	if q.pose == "" {
		q.pose = entity.Str(doc, "reason")
	}
	if _, dflt, at := mirror.DeadlineOf(doc); at != "" {
		q.due, _ = time.Parse(time.RFC3339Nano, at)
		q.settles = dflt
	}
	q.status, q.verdict = entity.Str(doc, "status"), entity.Str(doc, "verdict")
	q.by, q.why = entity.Str(doc, "by"), entity.Str(doc, "why")
	q.edit, q.asker, q.via = mirror.EditOf(doc), mirror.PrincipalFrom(doc), entity.Str(doc, "via")
	q.on = onWords(entity.Get(doc, "on"))
	if whom != "" && q.status == mirror.QuestionPending {
		q.servedBy = servedFor(reader, id)
	}
	if h := ir.Uncomment(entity.Get(doc, mirror.SuspendedField)); h != nil && h.Type == ir.BoolType && h.Bool {
		q.held = true
	}
	q.say = viffio.Strs(entity.Get(doc, "say"))
	q.waiting = viffio.Strs(entity.Get(doc, mirror.WaitingOnField))
	if ir.Uncomment(entity.Get(doc, "options")) != nil {
		q.opts = mirror.OptionsOf(doc)
	}
	ballots := entity.Get(doc, "ballots")
	for _, who := range viffio.Fields(ballots) {
		b := entity.Get(ballots, who)
		choice := entity.Str(b, "choice")
		cast := person(who) + " " + choice
		q.votes = append(q.votes, cast)
		// What somebody said with their ballot is half of what they decided, and a channel that
		// shows the count and drops the words shows the lesser half: whole, pending or settled.
		if said := strings.Join(viffio.Strs(entity.Get(b, "say")), "; "); said != "" {
			cast += " — " + escape(said)
			q.spoke = append(q.spoke, person(who)+" ("+choice+"): "+escape(said))
		}
		q.ballots = append(q.ballots, cast)
	}
	return q, nil
}

// pending reports whether the question still takes an answer. A verdict is written only by the
// settle, in the same write as the answered status, so a record carrying one is answered even
// when another writer's pending status reached it after.
func (q posed) pending() bool {
	return q.standing && q.status == mirror.QuestionPending && q.verdict == ""
}

// asks is what the question asks, as its message shows it: its pose as its
// author wrote it, a markdown list's hyphens as Slack's bullets (bullets), and under it what its
// subject says about itself. A question that wrote no pose and no reason has its id there, all
// there is to say what it asks.
func (q posed) asks() string {
	text := "`" + q.id + "`"
	if strings.TrimSpace(q.pose) != "" {
		text = bullets(strings.Trim(q.pose, "\n"))
	}
	if q.about != "" {
		text += "\n_" + q.about + "_"
	}
	return text
}

// standsAt is where a pending question stands, on the line under what it asks: who asked, what an
// answer runs, who it waits on, the ballots so far, the deadline, and the resolver serving it.
// Nothing for a question with none of these. buttons says the message has buttons, which answer a
// question a resolver serves without `force`.
func (q posed) standsAt(buttons bool) string {
	var parts []string
	if q.asker != "" {
		parts = append(parts, "Asked by "+person(q.asker))
	}
	// WHAT AN ANSWER RUNS, shown as it stands at this edit: the answer is consent to it, and
	// a change to it is a new asking that redraws this message and refuses a reply to the old.
	parts = append(parts, q.on...)
	if len(q.waiting) > 0 {
		parts = append(parts, "Waiting on "+people(q.waiting))
	}
	if len(q.ballots) > 0 {
		parts = append(parts, "So far: "+strings.Join(q.ballots, ", "))
	}
	if !q.due.IsZero() {
		// Silence decides this one, so the message says so while it can still be answered.
		// The instant is Slack's own date token, which every reader sees in their own
		// timezone; the fallback is what a client that cannot render it shows.
		when := fmt.Sprintf("<!date^%d^{time}|%s>", q.due.Unix(), q.due.UTC().Format("15:04Z"))
		if q.settles == "" {
			parts = append(parts, "Closes at "+when+", decided by nobody")
		} else {
			parts = append(parts, "`"+q.settles+"` at "+when+" unless answered")
		}
	}
	// A RESOLVER ANSWERS THIS FOR YOU: shown, since you chose it, and answerable yourself by
	// saying so (9ce3bva0, stage 5).
	// A button answers it yourself, since the dialog it opens is no accident (click.go); a
	// word typed alone is what an accident looks like, and still needs `force`.
	switch {
	case q.servedBy != "" && buttons:
		parts = append(parts, "Served for you by `"+q.servedBy+"`: a button answers it yourself, "+
			"and a typed reply needs `force <option>`")
	case q.servedBy != "":
		parts = append(parts, "Served for you by `"+q.servedBy+"`: reply `force <option>` to answer it yourself")
	}
	return strings.Join(parts, " · ")
}

// outcome is what became of a settled question, on the line under what it asked, and nothing for
// a pending one: the verdict, who gave it and the resolver, and the ballots where more than one
// voice settled it, on one line: the text's, and a late reply's (told). The blocks say it as a
// heading and a line (answerHead). What was said with it is not here (said).
func (q posed) outcome() string {
	switch {
	case !q.standing:
		return "This question no longer stands"
	case q.pending():
		return ""
	case q.verdict != "" && q.by == task.ByDeadline:
		// The clock settled it, on its default or on nothing (task.NoOption). Whoever voted
		// before it did is worth keeping in front of the channel, one voice too: the clock
		// settled it, not they, and "nothing decided" after a split vote says why.
		line := "Closed by its deadline: *" + q.verdict + "*" + q.means(q.verdict)
		if q.verdict == task.NoOption {
			line = "Closed by its deadline, with nothing decided"
		}
		if len(q.votes) > 0 {
			line += " · ballots: " + strings.Join(q.votes, ", ")
		}
		return line
	case q.verdict != "":
		line := "Answered *" + q.verdict + "*" + q.means(q.verdict)
		if q.by != "" {
			line += " by " + person(q.by)
		}
		if q.via != "" {
			line += " via `" + strings.TrimPrefix(q.via, "via:") + "`"
		}
		// Who else voted: worth keeping in front of the channel where more than one voice
		// settled it, and noise where the line says it all.
		if len(q.votes) > 1 {
			line += " · ballots: " + strings.Join(q.votes, ", ")
		}
		return line
	case q.status == mirror.QuestionOrphaned:
		// A HELD QUESTION IS NOT A WITHDRAWN ONE: a suspension withdraws it to ask it again when
		// it lifts (mirror.HoldQuestion), and "withdrawn" would tell whoever was asked it is over.
		if q.held {
			return "Held"
		}
		return "Withdrawn unanswered"
	}
	return "Is `" + q.status + "`"
}

// answerHead is a question's answer as its message says it: a bold heading that is the answer, or
// what stands in its place, and a small grey line of the rest. Answered, by a person or by its
// deadline: "The answer: <option>", what the option means, and who gave it, where, and the
// ballots. Pending: "Not answered yet", and where it stands (standsAt). Otherwise what became of
// it, with nothing decided.
//
// THE ANSWER IS THE HEADING, not a line of grey: it is what anybody scrolling back looks for. The
// rest, who and how, is viff's, and grey.
func (q posed) answerHead(buttons bool) (heading, line string) {
	ballots := ""
	if len(q.votes) > 0 {
		ballots = "ballots: " + strings.Join(q.votes, ", ")
	}
	join := func(parts ...string) string {
		var out []string
		for _, p := range parts {
			if p != "" {
				out = append(out, p)
			}
		}
		return strings.Join(out, " · ")
	}
	switch {
	case !q.standing:
		return "*No longer stands*", ""
	case q.pending():
		return "*Not answered yet*", q.standsAt(buttons)
	case q.verdict == task.NoOption && q.by == task.ByDeadline:
		return "*No answer*", join("Closed by its deadline, with nothing decided", ballots)
	case q.verdict != "" && q.by == task.ByDeadline:
		// The clock settled it, on its default. Whoever voted before it did is worth keeping in
		// front of the channel, one voice too: the clock settled it, not they.
		return "*The answer: " + q.verdict + "*" + q.means(q.verdict), join("Closed by its deadline", ballots)
	case q.verdict != "":
		by := ""
		if q.by != "" {
			by = "by " + person(q.by)
		}
		if q.via != "" {
			by = strings.TrimSpace(by + " via `" + strings.TrimPrefix(q.via, "via:") + "`")
		}
		// Who else voted: worth keeping where more than one voice settled it, and noise where
		// the line says it all.
		if len(q.votes) < 2 {
			ballots = ""
		}
		return "*The answer: " + q.verdict + "*" + q.means(q.verdict), join(by, ballots)
	case q.status == mirror.QuestionOrphaned && q.held:
		// A HELD QUESTION IS NOT A WITHDRAWN ONE: a suspension withdraws it to ask it again when
		// it lifts (mirror.HoldQuestion).
		return "*Held*", "Asked again when its suspension lifts"
	case q.status == mirror.QuestionOrphaned:
		return "*Withdrawn, unanswered*", ""
	}
	return "*Is `" + q.status + "`*", ""
}

// meansMax is how much of an option's `says` the line under a settled question shows.
const meansMax = 150

// means is what choosing the option means, as its gate's `says` puts it, in brackets after it on
// the line under a settled question; nothing where the gate wrote none. Once a question settles,
// the line on how to answer goes, and with it what its options mean, so "Answered *deny*" would
// otherwise leave a reader to guess what deny did.
func (q posed) means(option string) string {
	for _, o := range q.opts {
		if o.ID == option && strings.TrimSpace(o.Says) != "" {
			return " (" + cutRunes(firstLine(o.Says), meansMax) + ")"
		}
	}
	return ""
}

// told is what became of a settled question as a thread tells somebody who answers it too late:
// its outcome, and why where it was withdrawn or held, on one line. Not the answer's words, which
// the message shows above.
func (q posed) told() string {
	line := q.outcome()
	// Cut before it is escaped, so the cut never falls inside an entity such as `&lt;`.
	if title, _ := q.said(); title == "Why" {
		line += ": " + escape(cutRunes(firstLine(strings.TrimSpace(q.why)), nameMax))
	}
	return line
}

// said is what was said with what became of a settled question, whole, under its answer: its
// title (which a late reply tests for "Why"), and the words. An answer's words, and the ballots' where
// they are not the answer's own (more than one voice, or the answer carrying none); or why it was
// withdrawn or held. Nothing where nothing was said.
//
// WHOLE, NOT CUT: the dialog takes 3000 characters, and words are half of what somebody decided.
func (q posed) said() (title, words string) {
	switch {
	case !q.standing || q.pending():
		return "", ""
	case q.verdict != "":
		var parts []string
		for _, s := range q.say {
			// Words somebody typed, shown as text: escaped, so that `<!channel>` in them notifies
			// nobody (blocks.go, escape).
			if s = strings.TrimSpace(s); s != "" {
				parts = append(parts, escape(s))
			}
		}
		if len(q.spoke) > 0 && (len(q.votes) > 1 || len(parts) == 0) {
			parts = append(parts, "• "+strings.Join(q.spoke, "\n• "))
		}
		if len(parts) == 0 {
			return "", ""
		}
		return "Words with the answer", strings.Join(parts, "\n\n")
	case q.status == mirror.QuestionOrphaned && strings.TrimSpace(q.why) != "":
		// An agent's words, or a person's: escaped as an answer's are.
		return "Why", escape(strings.TrimSpace(q.why))
	}
	return "", ""
}

// person is a principal as a reader in Slack would name it: a person by their email, a wildcard as
// the docket it stands for — there is no list of every person to name — and anyone else as viff
// names them.
//
// As code, because Slack turns an email in a message into a mailto link, and a decision that reads
// `answered by <mailto:ana@acme.test|ana@acme.test>` is a decision nobody can scan.
func person(p string) string {
	if strings.HasSuffix(p, "*") {
		return "the docket"
	}
	return "`" + strings.TrimPrefix(p, "user:") + "`"
}

func people(ps []string) string {
	var out []string
	for _, p := range ps {
		if said := person(p); !slices.Contains(out, said) {
			out = append(out, said) // `user:*` and `agent:*` are one docket, said once
		}
	}
	return strings.Join(out, ", ")
}

// Keep remembers what a message refused for good still asks, as a delivery would, where Slack
// shows the input as it stands — an input retargeted after delivery, say: the message stands, and
// a reply in its thread is still matched to the question it is about (socket.go). Nothing is asked
// of Slack but who the person is, once: the answer, found or not, is kept (accountOf).
func (k *Sink) Keep(ctx context.Context, in viffio.Input) {
	channel, ts := entity.Str(in.Status, "channel"), entity.Str(in.Status, "ts")
	if ts == "" {
		return // refused before anything was posted: there is no thread to match
	}
	shown := viffio.Strs(entity.Get(in.Status, settledField))
	body, asked, _, err := k.body(ctx, entity.Str(in.Value, "text"), in.Value, in.To, shown)
	if err != nil {
		return
	}
	// ONLY WHAT SLACK SHOWS, as a delivery remembers (git-issue ny9fce9dh12ks1q9qsn0). What is
	// remembered includes the edit each ask stands at, which a reply here is taken to answer; an
	// input whose edit was refused is words the message does not show, and remembering them would
	// count a reply to the old words against the new. A message left as it is, every question it
	// asks about gone after it showed them settled, answers nothing, so it is remembered as such.
	if entity.Str(in.Status, "posted") != fingerprint(body) && !allKept(asked) {
		return
	}
	replies := ts
	if thread := entity.Str(in.Value, "thread"); thread != "" {
		replies = thread
	}
	k.remember(channel, replies, in.At.String(), asked)
}

// channelFor is where a target is said: a person's DM, opened if need be, or the channel itself.
//
// A PERSON MAY BE NAMED AS VIFF KNOWS THEM — `user:ana@acme.test`, or the bare email — and not
// only as Slack does. That is what lets a charter address the people a question waits on: what it
// reads off the record is a principal, and asking it to carry Slack ids would mean somebody
// maintaining a table mapping one to the other, stale precisely when a gate most needs to reach
// somebody. The lookup is Slack's own (users.lookupByEmail), and the DM it opens is written on the
// status, so it is paid once per request rather than once per pass.
func (k *Sink) channelFor(ctx context.Context, target string) (string, error) {
	if email := strings.TrimPrefix(target, "user:"); strings.Contains(email, "@") {
		acct, err := k.accountOf(ctx, email)
		if err != nil {
			return "", err
		}
		return k.s.api.openDM(ctx, strings.TrimPrefix(acct, "slack:"))
	}
	switch {
	case strings.HasPrefix(target, "U"), strings.HasPrefix(target, "W"):
		return k.s.api.openDM(ctx, target)
	case strings.HasPrefix(target, "C"), strings.HasPrefix(target, "G"), strings.HasPrefix(target, "D"):
		return target, nil
	}
	return "", viffio.Permanent(fmt.Errorf("target %q is neither a Slack id (U… a person, C… or G… "+
		"a channel) nor somebody viff knows (user:<email>)", target))
}

// onWords is what each row of an ask's `on` runs, in words, in its order: the answers it matches
// and what runs as the asker, or that nothing does, since such a row stops the rows after it.
func onWords(on *ir.Node) []string {
	on = ir.Uncomment(on)
	if on == nil || on.Type != ir.ArrayType {
		return nil
	}
	var out []string
	for _, row := range on.Values {
		cond := "on any answer"
		if m := entity.Get(row, "match"); m != nil {
			// A verdict by name alone reads as the word; a tagged one (`!not proceed`) as the
			// pattern it is, since its word is not what it matches.
			if v := ir.Uncomment(entity.Get(m, "verdict")); v != nil && v.Tag == "" && v.Type == ir.StringType && len(viffio.Fields(m)) == 1 {
				cond = "on *" + v.String + "*"
			} else if b, err := codec.NodeBytesWire(m, codec.Tony); err == nil {
				cond = "on `" + string(b) + "`"
			}
		}
		if w := thenWords(entity.Get(row, "then")); w != "" {
			out = append(out, cond+", runs as the asker: "+w)
		} else {
			out = append(out, cond+", nothing runs")
		}
	}
	return out
}

// thenWords is what a row's then runs, in words, "" for nothing.
func thenWords(then *ir.Node) string {
	if then == nil {
		return ""
	}
	if sp := entity.Get(then, "spawn"); sp != nil {
		if prompt := entity.Str(sp, "prompt"); prompt != "" {
			return "“" + prompt + "”"
		}
		if script := entity.Str(sp, "script"); script != "" {
			return "the script `" + script + "`"
		}
		return ""
	}
	// An answer to another ask, or another ask: what it answers, or whom it asks what.
	if a := entity.Get(then, "answer"); a != nil {
		return fmt.Sprintf("answers `%s` *%s*", entity.Str(a, "ask"), entity.Str(a, "choice"))
	}
	if q := entity.Get(then, "ask"); q != nil {
		who := viffio.Strs(entity.Get(q, "to"))
		line := "asks “" + entity.Str(q, "question") + "”"
		if len(who) > 0 {
			line += " of " + people(who)
		}
		return line
	}
	return ""
}

// servedFor is the resolver serving ask id for whom reader acts as, "" where none does or viff
// did not say.
func servedFor(reader *client.Client, id string) string {
	resp, err := reader.Get("/asks/"+url.PathEscape(id)+"/served", nil)
	if err != nil {
		return ""
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return ""
	}
	var out viffapi.AskServed
	if err := client.Decode(resp, &out); err != nil {
		return ""
	}
	return out.Resolver
}
