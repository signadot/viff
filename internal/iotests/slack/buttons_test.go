package slack_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// The buttons and the dialog (scratchpad/slack-answer-buttons.md): a message that asks has a button
// per option, a click opens a dialog, and Submit answers with the words typed there. The envelopes
// are Slack's own, captured from a live app (testdata/envelopes, its README says which is which),
// with their ids made this rig's.

// testBlock is a block as a test reads one back from what the fake was sent.
type testBlock struct {
	Type string `json:"type"`
	Text *struct {
		Text string `json:"text"`
	} `json:"text"`
	Elements []struct {
		Type     string   `json:"type"`
		ActionID string   `json:"action_id"`
		Text     elemText `json:"text"`
		Value    string   `json:"value"`
	} `json:"elements"`
	Expand bool `json:"expand"`
	// A container's.
	Title *struct {
		Text string `json:"text"`
	} `json:"title"`
	Collapsible bool        `json:"is_collapsible"`
	Collapsed   bool        `json:"default_collapsed"`
	Children    []testBlock `json:"child_blocks"`
}

// kinds is the types of blocks, a container's children in brackets after it.
func kinds(bs []testBlock) string {
	var out []string
	for _, b := range bs {
		k := b.Type
		if b.Type == "container" {
			k += "[" + kinds(b.Children) + "]"
		}
		out = append(out, k)
	}
	return strings.Join(out, " ")
}

// within is the text of a container's sections, joined as they read.
func within(b testBlock) string {
	var out []string
	for _, c := range b.Children {
		if c.Text != nil {
			out = append(out, c.Text.Text)
		}
	}
	return strings.Join(out, "\n")
}

// containers is the containers a message was drawn with, in order.
func containers(t *testing.T, m map[string]any) []testBlock {
	t.Helper()
	var out []testBlock
	for _, b := range drawnBlocks(t, m) {
		if b.Type == "container" {
			out = append(out, b)
		}
	}
	return out
}

// elemText is an element's text: a button's label ({text: …}), or a context element's own
// text, which is a string.
type elemText struct{ Text string }

func (e *elemText) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &e.Text)
	}
	var o struct {
		Text string `json:"text"`
	}
	err := json.Unmarshal(b, &o)
	e.Text = o.Text
	return err
}

// idsOf is the ids a drawn message shows, each small and grey under its question ("ID: `…`"),
// joined by ", ".
func idsOf(t *testing.T, m map[string]any) string {
	t.Helper()
	var out []string
	for _, b := range drawnBlocks(t, m) {
		if b.Type == "context" && len(b.Elements) == 1 && strings.HasPrefix(b.Elements[0].Text.Text, "ID: ") {
			out = append(out, strings.TrimPrefix(b.Elements[0].Text.Text, "ID: "))
		}
	}
	return strings.Join(out, ", ")
}

// drawnBlocks is the blocks a message was sent with, nil where it had none.
func drawnBlocks(t *testing.T, m map[string]any) []testBlock {
	t.Helper()
	if m["blocks"] == nil {
		return nil
	}
	b, _ := json.Marshal(m["blocks"])
	var out []testBlock
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("blocks %s: %v", b, err)
	}
	return out
}

// buttonValue is what the button for option on question q carries, in a drawn message.
func buttonValue(t *testing.T, m map[string]any, q, option string) string {
	t.Helper()
	for _, b := range drawnBlocks(t, m) {
		for _, e := range b.Elements {
			var v map[string]any
			_ = json.Unmarshal([]byte(e.Value), &v)
			if e.ActionID == option && v["q"] == q {
				return e.Value
			}
		}
	}
	t.Fatalf("no button for %s on %s in %v", option, q, m["blocks"])
	return ""
}

// envelope is a captured envelope with its placeholders made this rig's: each key of ids is
// replaced by its value, wherever it stands.
func envelope(t *testing.T, name string, ids map[string]string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "envelopes", name))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for from, to := range ids {
		s = strings.ReplaceAll(s, from, to)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(s), &env); err != nil {
		t.Fatal(err)
	}
	return env
}

// interact sends an `interactive` envelope and waits for the socket to acknowledge it.
func (r *socketRig) interact(t *testing.T, id string, env map[string]any) {
	t.Helper()
	env["envelope_id"] = id
	r.sock.send <- env
	select {
	case got := <-r.sock.acks:
		if got != id {
			t.Fatalf("acknowledged %q, want %q", got, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("envelope %s was never acknowledged", id)
	}
}

// press is a click, from the captured envelope fixture, on the button value carries, by user on
// the message at ts in channel; ids makes the rest of the envelope this rig's. It answers the
// dialog the click opened.
func (r *socketRig) press(t *testing.T, id, fixture, user, channel, ts, value string, ids map[string]string) map[string]any {
	t.Helper()
	r.fake.mu.Lock()
	before := len(r.fake.views)
	r.fake.mu.Unlock()
	all := map[string]string{"U0USER1": user, "C0CHAN1": channel, "D0DM1": channel, "U0BOTUSER": "U0"}
	for k, v := range ids {
		all[k] = v
	}
	env := envelope(t, fixture, all)
	p := env["payload"].(map[string]any)
	p["actions"].([]any)[0].(map[string]any)["value"] = value
	m := p["message"].(map[string]any)
	m["ts"] = ts
	p["container"].(map[string]any)["message_ts"] = ts
	r.interact(t, id, env)
	if value == "" {
		return nil // the caller waits for whatever it expects instead
	}
	for range 400 {
		r.fake.mu.Lock()
		if len(r.fake.views) > before {
			v := r.fake.views[before]["view"].(map[string]any)
			r.fake.mu.Unlock()
			return v
		}
		r.fake.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the click opened no dialog")
	return nil
}

// submit is the dialog view submitted by user, with words typed in its box: nil is the box left
// empty, as Slack sent it (submit-empty.json).
func (r *socketRig) submit(t *testing.T, id, user string, view map[string]any, words any) {
	t.Helper()
	fixture := "submit-words.json"
	if words == nil {
		fixture = "submit-empty.json"
	}
	env := envelope(t, fixture, map[string]string{"U0USER1": user})
	v := env["payload"].(map[string]any)["view"].(map[string]any)
	v["private_metadata"] = view["private_metadata"]
	v["callback_id"] = view["callback_id"]
	if words != nil {
		v["state"].(map[string]any)["values"].(map[string]any)["words"].(map[string]any)["w"].(map[string]any)["value"] = words
	}
	r.interact(t, id, env)
}

// waitFor waits for ok, and fails with what it says when it never holds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

// A CLICK OPENS A DIALOG from what its button carries, and answers nothing by itself:
// the option chosen with its `says`, and a box that may be left empty.
func TestAClickOpensADialogAndAnswersNothing(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	value := buttonValue(t, r.fake.posted[0], askedQuestion, "proceed")
	view := r.press(t, "c1", "click-top-level.json", "U7", "C999", r.ts, value, nil)

	if view["type"] != "modal" || view["callback_id"] == "" {
		t.Fatalf("opened %v, want a modal of this program's", view)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(view["private_metadata"].(string)), &meta); err != nil {
		t.Fatal(err)
	}
	if meta["q"] != askedQuestion || meta["o"] != "proceed" || meta["c"] != "C999" || meta["m"] != r.ts {
		t.Errorf("the dialog carries %v, want the question, the option, the channel and the message", meta)
	}
	b, _ := json.Marshal(view["blocks"])
	if !strings.Contains(string(b), "You chose *proceed*") || !strings.Contains(string(b), `"optional":true`) {
		t.Errorf("the dialog shows %s, want the option chosen and a box that may be left empty", b)
	}
	// Slack adds "(optional)" to the label itself, and the dialog opens over the question.
	if strings.Contains(string(b), "(optional)") || strings.Contains(string(b), "waiting on") {
		t.Errorf("the dialog shows %s, want no (optional) of ours and no question", b)
	}
	if title, _ := json.Marshal(view["title"]); !strings.Contains(string(title), `"Answer: proceed"`) {
		t.Errorf("the dialog's title is %s, want it to name the option", title)
	}
	if strings.Contains(value, `"a":`) {
		t.Errorf("the button carries %s, want no question text", value)
	}
	if q := r.question(t); q["status"] != mirror.QuestionPending {
		t.Errorf("a click answered: %v", q)
	}
}

// SUBMIT ANSWERS WITH THE OPTION AND THE WORDS, as whoever submitted it, and the message is redrawn
// without buttons and with the words; the thread is told nothing, since the message says it all.
func TestASubmitAnswersWithItsWords(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	view := r.press(t, "c1", "click-top-level.json", "U7", "C999", r.ts,
		buttonValue(t, r.fake.posted[0], askedQuestion, "deny"), nil)
	r.submit(t, "s1", "U7", view, "not on friday\n<!channel> & the migration")

	select {
	case <-r.kicked:
	case <-time.After(5 * time.Second):
		t.Fatalf("the submit answered nothing: %v", r.question(t))
	}
	q := r.question(t)
	if q["verdict"] != "deny" || q["by"] != "user:walter@example.com" {
		t.Fatalf("answered %v by %v, want walter's deny", q["verdict"], q["by"])
	}
	if said := strings.Join(entity.Strs(q.Payload(), "say"), " "); said != "not on friday\n<!channel> & the migration" {
		t.Errorf("the answer says %q, want the words as typed", said)
	}
	r.pass(t)
	if said := r.fake.saidTo("thread", r.ts); said != "" {
		t.Errorf("the thread was told %q, want nothing: the message shows the answer", said)
	}
	if len(r.fake.updates) != 1 {
		t.Fatalf("updated %d times, want the message redrawn", len(r.fake.updates))
	}
	redrawn := drawnBlocks(t, r.fake.updates[0])
	if len(redrawn) == 0 {
		t.Fatal("redrawn without blocks: Slack would put its own in place of the sections")
	}
	for _, b := range redrawn {
		if b.Type == "actions" {
			t.Errorf("redrawn with buttons on a settled question: %v", r.fake.updates[0]["blocks"])
		}
	}
	// The message shows the words whole, escaped: after the verdict in the text, and in a
	// container of their own, open, in the blocks.
	if want := "\nAnswered *deny* by `walter@example.com`: not on friday\n&lt;!channel&gt; &amp; the migration\n"; !strings.Contains(shown(t, r.fake.updates[0]), want) {
		t.Errorf("redrawn as %q, want the verdict and its words, %q", shown(t, r.fake.updates[0]), want)
	}
	cs := containers(t, r.fake.updates[0])
	if len(cs) != 2 || cs[0].Collapsed || cs[1].Title.Text != "Words with the answer" || cs[1].Collapsed ||
		within(cs[1]) != "not on friday\n&lt;!channel&gt; &amp; the migration" {
		t.Errorf("containers %+v, want the question and the words under it, both open", cs)
	}
}

// A box left empty is `null`, and spaces alone are no words either: the answer carries none.
func TestAnEmptySubmitAnswersWithNoWords(t *testing.T) {
	for _, words := range []any{nil, "  \n "} {
		r := newSocketRig(t)
		r.asking(t)
		view := r.press(t, "c1", "click-top-level.json", "U7", "C999", r.ts,
			buttonValue(t, r.fake.posted[0], askedQuestion, "proceed"), nil)
		r.submit(t, "s1", "U7", view, words)
		r.waitKicked(t)
		q := r.question(t)
		if q["verdict"] != "proceed" || q["say"] != nil {
			t.Errorf("box %q: answered %v saying %v, want proceed and no words", words, q["verdict"], q["say"])
		}
		r.pass(t)
		if cs := containers(t, r.fake.updates[0]); len(cs) != 1 {
			t.Errorf("box %q: %d containers, want the question's alone, and none for words", words, len(cs))
		}
	}
}

// A CLICK VIFF REFUSES is told to whoever clicked, twice: a note where the clicked message is, at
// the channel's level for a message there (a note in a thread with no replies is lost), and a
// direct message, both with the reason and their words given back, escaped.
func TestARefusedClickIsANoteAndADirectMessage(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	value := buttonValue(t, r.fake.posted[0], askedQuestion, "deny")
	r.reply(t, "e1", "U7", "proceed")
	r.waitKicked(t)

	view := r.press(t, "c1", "click-top-level.json", "U8", "C999", r.ts, value, nil)
	r.submit(t, "s1", "U8", view, "<!channel> wait")
	var note map[string]any
	waitFor(t, "peggy was told", func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		for _, m := range r.fake.ephemerals {
			if m["user"] == "U8" {
				note = m
				return true
			}
		}
		return false
	})
	text := note["text"].(string)
	if note["thread_ts"] != "" || note["channel"] != "C999" {
		t.Errorf("the note went to %v in thread %q, want the channel's level", note["channel"], note["thread_ts"])
	}
	for _, want := range []string{"Not answered", "already", ">&lt;!channel&gt; wait", "direct message too"} {
		if !strings.Contains(text, want) {
			t.Errorf("the note says %q, want %q in it", text, want)
		}
	}
	var dm map[string]any
	waitFor(t, "peggy's DM", func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		for _, m := range r.fake.posted {
			if m["channel"] == "DU8" {
				dm = m
				return true
			}
		}
		return false
	})
	if said := dm["text"].(string); !strings.Contains(said, "Not answered") || !strings.Contains(said, ">&lt;!channel&gt; wait") {
		t.Errorf("the DM says %q, want the reason and the words", said)
	}
	if q := r.question(t); q["verdict"] != "proceed" {
		t.Errorf("the refused click changed the answer: %v", q)
	}
}

// Words given back whole that make the note longer than Slack keeps in one message go as sections,
// with the text cut beside them: Slack would split the text into messages of its own, and did,
// inside an `&amp;` (tried live).
func TestLongWordsGivenBackAreSectionsNotSplitBySlack(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	value := buttonValue(t, r.fake.posted[0], askedQuestion, "deny")
	r.reply(t, "e1", "U7", "proceed")
	r.waitKicked(t)

	words := strings.Repeat("a < b && c ", 300)[:2999] + "!"
	view := r.press(t, "c1", "click-top-level.json", "U8", "C999", r.ts, value, nil)
	r.submit(t, "s1", "U8", view, words)
	var note, dm map[string]any
	waitFor(t, "peggy was told, and sent a DM", func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		for _, m := range r.fake.ephemerals {
			if m["user"] == "U8" {
				note = m
			}
		}
		for _, m := range r.fake.posted {
			if m["channel"] == "DU8" {
				dm = m
			}
		}
		return note != nil && dm != nil
	})
	given := ">" + strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(words)
	for name, m := range map[string]map[string]any{"note": note, "DM": dm} {
		if n := utf16Escaped(m["text"].(string)); n > 4000 {
			t.Errorf("the %s's text is %d long as Slack keeps it: Slack would split it", name, n)
		}
		var sections []string
		for _, b := range drawnBlocks(t, m) {
			if n := utf8.RuneCountInString(b.Text.Text); b.Type != "section" || n > 3000 {
				t.Errorf("the %s has a %s block of %d characters", name, b.Type, n)
			}
			sections = append(sections, b.Text.Text)
		}
		// A quoted line cut into sections is quoted again at each piece (`> `), and cut at a space.
		bare := strings.NewReplacer(" ", "", ">", "", "\n", "")
		if whole := bare.Replace(strings.Join(sections, "")); !strings.Contains(whole, bare.Replace(given)) {
			t.Errorf("the %s's sections do not give the words back whole", name)
		}
	}
}

// A click on a question that is itself a reply in a thread has its note in that thread, where the
// person is looking.
func TestARefusedClickOnAReplyIsNotedInItsThread(t *testing.T) {
	r := newSocketRig(t)
	r.raise(t)
	const thread = "1790000050.000001"
	r.ask(t, "C999", "review", entity.Obj{"text": "Confirm:", "asks": askedQuestion, "thread": thread})
	r.pass(t)
	asked := r.fake.inThread[0]
	r.ts = thread
	value := buttonValue(t, asked, askedQuestion, "deny")
	r.reply(t, "e1", "U7", "yes")
	r.waitKicked(t)

	view := r.press(t, "c1", "click-reply.json", "U8", "C999", asked["ts"].(string), value,
		map[string]string{"1797857866.492719": thread})
	r.submit(t, "s1", "U8", view, nil)
	if said := r.heard(t, "U8"); !strings.Contains(said, "Not answered") {
		t.Errorf("peggy was told %q in the thread, want the refusal", said)
	}
}

// A click in the DM with the bot gets the one message, in the question's thread, and no note.
func TestARefusedClickInADMIsOneMessageInItsThread(t *testing.T) {
	r := newSocketRig(t)
	id := r.askPeggy(t)
	r.pass(t)
	r.ts, _ = r.fake.posted[0]["ts"].(string)
	value := buttonValue(t, r.fake.posted[0], id, "deny")
	if code := r.send(t, peggy, "", "POST", "/asks/"+id+"/answer", `{choice: proceed, by: "`+peggy+`"}`); code != 204 {
		t.Fatalf("peggy's own answer: %d", code)
	}

	view := r.press(t, "c1", "click-dm.json", "U8", "DU8", r.ts, value, nil)
	r.submit(t, "s1", "U8", view, "too late?")
	waitFor(t, "peggy was told in the thread", func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		for _, m := range r.fake.inThread {
			if m["channel"] == "DU8" && m["thread_ts"] == r.ts && strings.Contains(m["text"].(string), "Not answered") {
				return true
			}
		}
		return false
	})
	time.Sleep(50 * time.Millisecond)
	r.fake.mu.Lock()
	defer r.fake.mu.Unlock()
	if len(r.fake.ephemerals) != 0 {
		t.Errorf("a note too, in a DM: %v", r.fake.ephemerals)
	}
}

// AN ANSWER FROM THE DIALOG IS THE PERSON'S OWN, whatever a resolver serves: a button answers an
// ask peggy's resolver serves for her, with no `force` typed, and the line says so.
func TestAButtonAnswersAnAskYourResolverServes(t *testing.T) {
	r := newSocketRig(t)
	r.deskForPeggy(t)
	id := r.askPeggy(t)
	r.pass(t)
	r.ts, _ = r.fake.posted[0]["ts"].(string)
	if said := shown(t, r.fake.posted[0]); !strings.Contains(said, "a button answers it yourself") {
		t.Errorf("peggy's DM does not say a button answers it herself: %q", said)
	}
	view := r.press(t, "c1", "click-dm.json", "U8", "DU8", r.ts, buttonValue(t, r.fake.posted[0], id, "proceed"), nil)
	r.submit(t, "s1", "U8", view, "mine")
	select {
	case <-r.kicked:
	case <-time.After(5 * time.Second):
		t.Fatalf("peggy's button answered nothing: %v", r.ask1(t, id))
	}
	if q := r.ask1(t, id); q["verdict"] != "proceed" || q["by"] != peggy {
		t.Fatalf("answered %v by %v, want peggy's own yes", q["verdict"], q["by"])
	}
}

// A BUTTON ANSWERS THE WORDS IT SAW: one drawn before the asker changed what a yes runs carries the
// old edit, and is refused.
func TestAButtonOnWordsSinceChangedIsRefused(t *testing.T) {
	r := newSocketRig(t)
	id := r.askPeggy(t)
	r.pass(t)
	r.ts, _ = r.fake.posted[0]["ts"].(string)
	value := buttonValue(t, r.fake.posted[0], id, "proceed")
	if code := r.send(t, "user:walter@example.com", "", "PATCH", "/asks/"+id,
		`{on: [{match: {verdict: proceed}, then: {spawn: {prompt: "merge it and tag it", environment: {systems: {network: {mode: open}}}}}}]}`); code != 200 {
		t.Fatalf("walter's change: %d", code)
	}
	view := r.press(t, "c1", "click-dm.json", "U8", "DU8", r.ts, value, nil)
	r.submit(t, "s1", "U8", view, nil)
	waitFor(t, "peggy was told", func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		for _, m := range r.fake.inThread {
			if strings.Contains(m["text"].(string), "Not answered") {
				return true
			}
		}
		return false
	})
	if q := r.ask1(t, id); q["status"] != mirror.QuestionPending {
		t.Fatalf("a click on the old words settled the ask: %v", q)
	}
	// The redraw carries the new edit, so its buttons answer.
	r.pass(t)
	if len(r.fake.updates) == 0 {
		t.Fatal("the message was not redrawn")
	}
	if fresh := buttonValue(t, r.fake.updates[len(r.fake.updates)-1], id, "proceed"); fresh == value {
		t.Errorf("the redrawn button carries %s, the edit it had before", fresh)
	}
}

// TYPED WORDS ARE MADE PLAIN on their way to viff: markup becomes what it names or its label, the
// bot's own mention goes, and Slack's escapes are undone last.
func TestTypedWordsAreMadePlain(t *testing.T) {
	r := newSocketRig(t)
	const turn = "run-7~t1"
	go func() {
		_, _ = r.srv.Reg.Resolve(t.Context(), task.GateQuestion{ID: turn, Origin: "run-7", Gate: "turn",
			Reason:  "your turn",
			Options: []task.Option{{ID: task.Reply, Says: "say something"}, {ID: task.End, Says: "end the conversation"}}},
			task.ToolUse{Name: "turn"})
	}()
	waitFor(t, "the turn stood", func() bool { _, ok, _ := r.store.Get(mirror.QuestionRef(turn)); return ok })
	r.ask(t, "C999", "turn", entity.Obj{"text": "your turn", "asks": turn})
	r.pass(t)
	r.ts, _ = r.fake.posted[0]["ts"].(string)
	r.event(t, "e1", map[string]any{"type": "app_mention", "channel": "C999", "user": "U7",
		"ts": "1790000099.000100", "thread_ts": r.ts, "text": "<@U0> see <https://x.test/doc|the doc> <@U0> and <https://x.test/raw>, ask <@U8> in <#C1|ops>, " +
			"<!here>: a &lt; b &amp;&amp; &lt;@U9&gt;"})
	r.waitKicked(t)
	want := "see the doc and https://x.test/raw, ask @peggy in #ops, @here: a < b && <@U9>"
	if said := strings.Join(entity.Strs(r.ask1(t, turn).Payload(), "say"), " "); said != want {
		t.Errorf("the reply says\n%q\nwant\n%q", said, want)
	}
}

// IN A DM, a sentence that names the bot is read, though Slack sends no `app_mention` there.
func TestASentenceAtTheBotInADMIsRead(t *testing.T) {
	r := newSocketRig(t)
	id := r.askPeggy(t)
	r.pass(t)
	r.ts, _ = r.fake.posted[0]["ts"].(string)
	r.event(t, "e1", map[string]any{"type": "message", "channel": "DU8", "channel_type": "im", "user": "U8",
		"text": "<@U0> approve it pls", "ts": "1790000099.000100", "thread_ts": r.ts})
	select {
	case <-r.kicked:
	case <-time.After(5 * time.Second):
		t.Fatalf("the sentence at the bot answered nothing: %v", r.ask1(t, id))
	}
	if q := r.ask1(t, id); q["verdict"] != "proceed" {
		t.Errorf("answered %v, want proceed", q["verdict"])
	}
}

// In a DM, talk in a question's thread is told what became of it, since there is nobody else
// there to be talking to.
func TestTalkInADMIsToldItAnswersNothing(t *testing.T) {
	r := newSocketRig(t)
	id := r.askPeggy(t)
	r.pass(t)
	r.ts, _ = r.fake.posted[0]["ts"].(string)
	r.event(t, "e1", map[string]any{"type": "message", "channel": "DU8", "channel_type": "im", "user": "U8",
		"text": "hold on, checking the tests", "ts": "1790000099.000100", "thread_ts": r.ts})
	if said := r.heard(t, "U8"); !strings.Contains(said, "noted") || !strings.Contains(said, "press a button") {
		t.Errorf("peggy was told %q, want it noted and how to answer", said)
	}
	if q := r.ask1(t, id); q["status"] != mirror.QuestionPending {
		t.Errorf("talk answered: %v", q)
	}
}

// AT THE TOP LEVEL OF A DM, a message with a question open there is told where answers go, and
// one with nothing open is let be. The envelope is the one Slack sent for `a < b & c @bot` typed
// in a DM.
func TestATopLevelMessageInADMIsToldWhereAnswersGo(t *testing.T) {
	r := newSocketRig(t)
	ids := map[string]string{"U0USER1": "U8", "D0DM1": "DU8", "U0BOTUSER": "U0"}

	r.interact(t, "e0", envelope(t, "event-dm-typed.json", ids))
	time.Sleep(100 * time.Millisecond)
	if got := waitSaid(t, r, "U8", ""); got != "" {
		t.Errorf("with nothing open, peggy was told %q", got)
	}

	r.askPeggy(t)
	r.pass(t)
	r.interact(t, "e1", envelope(t, "event-dm-typed.json", ids))
	got := waitSaid(t, r, "U8", "")
	if !strings.Contains(got, "press") || !strings.Contains(got, "thread") {
		t.Errorf("peggy was told %q, want where an answer goes", got)
	}
}

// A LONG MESSAGE FITS: its text is cut from the writer's end, never its last line, to what
// `chat.update` takes, and its blocks carry the whole of it in sections Slack takes, a code block
// closed and opened again across a cut.
func TestALongMessageIsCutToFit(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?",
		"options": []any{map[string]any{"id": "proceed"}, map[string]any{"id": "deny"}}})
	writer := strings.Repeat("the change & its notes 🚀 ✅ by ana@x.test, see https://x.test/pr/1\n", 200) + "```\n" + strings.Repeat("go test ./...\n", 400) + "```\nend"
	r.ask(t, "C999", "review", entity.Obj{"text": writer, "asks": "q~1"})
	r.pass(t)
	if len(r.fake.posted) != 1 {
		t.Fatalf("posted %v: %v", r.fake.posted, r.status(t, "review"))
	}
	text := shown(t, r.fake.posted[0])
	if n := utf16Escaped(text); n > 4000 {
		t.Errorf("the text is %d long as Slack keeps it, more than chat.update takes", n)
	}
	if strings.Count(text, "```")%2 != 0 {
		t.Errorf("the text leaves the writer's code block open over the question")
	}
	if !strings.HasSuffix(text, "\nShip it?\n`q~1`\nAnswer in this thread: `proceed`, `deny`") || !strings.Contains(text, "…") {
		t.Errorf("the text ends %q, want the writer's cut and the question and how to answer whole", text[len(text)-80:])
	}
	var sections []string
	for _, b := range drawnBlocks(t, r.fake.posted[0]) {
		if b.Type != "section" {
			continue
		}
		if n := utf8.RuneCountInString(b.Text.Text); n > 3000 {
			t.Errorf("a section of %d characters", n)
		}
		if strings.Count(b.Text.Text, "```")%2 != 0 {
			t.Errorf("a section leaves a code block open: …%q", b.Text.Text[len(b.Text.Text)-40:])
		}
		sections = append(sections, b.Text.Text)
	}
	whole := strings.Join(sections, "\n")
	if !strings.Contains(whole, "\nend") || strings.Count(whole, "go test ./...") != 400 {
		t.Errorf("the blocks do not carry the whole of the writer's text")
	}
}

// utf16Escaped is text's length as Slack keeps it, as seen live: UTF-16 units, `&`, `<`, `>` as
// escapes, an emoji as its shortcode (`🙂` was kept as `:slightly_smiling_face:`, 23), an email as
// `<mailto:a@b|a@b>` and a url as `<url>`. A text counted 4000 without the last three was kept as
// 4701, and its chat.update refused with msg_too_long.
func utf16Escaped(s string) int {
	n := 0
	for _, e := range []string{"&amp;", "&lt;", "&gt;"} { // kept as they are, and counted so
		n += strings.Count(s, e) * len(e)
		s = strings.ReplaceAll(s, e, "")
	}
	for _, r := range s {
		switch {
		case r == '&':
			n += 5
		case r == '<' || r == '>':
			n += 4
		case r > 0xFFFF || unicode.Is(unicode.So, r):
			n += 23
		default:
			n++
		}
	}
	for _, m := range regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`).FindAllString(s, -1) {
		n += len(m) + len("<mailto:|>")
	}
	n += 2 * len(regexp.MustCompile(`https?://[^\s<>|]+`).FindAllString(s, -1))
	return n
}

// waitKicked waits for an answer to ask for the message to be redrawn.
func (r *socketRig) waitKicked(t *testing.T) {
	t.Helper()
	select {
	case <-r.kicked:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was answered")
	}
}

// WITHOUT A SOCKET, NO BUTTONS: a message is text, answered by a reply, as before there were
// buttons, rather than buttons nothing hears.
func TestOutDrawsNoButtonsWhereNothingHearsAClick(t *testing.T) {
	r := newOutRig(t)
	r.sink.Clicks = false
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending,
		"options": []any{map[string]any{"id": "proceed"}, map[string]any{"id": "deny"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	if r.fake.posted[0]["blocks"] != nil {
		t.Errorf("blocks %v with nothing to hear a click", r.fake.posted[0]["blocks"])
	}
	if said := shown(t, r.fake.posted[0]); !strings.HasSuffix(said, "Answer in this thread: `proceed`, `deny`") {
		t.Errorf("said %q, want how to answer by a reply", said)
	}
}

// A BARE `<` IS TEXT: the cut backs off only from a `<` that opens Slack's markup, and `a < b`
// does not take the writer's text down with it.
func TestALongMessageKeepsABareLessThan(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?"})
	r.ask(t, "C999", "review", entity.Obj{"text": "if a < b then " + strings.Repeat("more words ", 900), "asks": "q~1"})
	r.pass(t)
	text := shown(t, r.fake.posted[0])
	if n := utf16Escaped(text); n > 4000 || n < 3500 {
		t.Errorf("the text is %d long as Slack keeps it, want it cut to near 4000: %q", n, text[:60])
	}
}

// WHERE THE QUESTIONS THEMSELVES ARE TOO LONG, they share what the writer's text leaves, and the
// line on how to answer keeps the options' ids, dropping their `says`.
func TestQuestionsTooLongShareTheRoom(t *testing.T) {
	r := newOutRig(t)
	opts := []any{map[string]any{"id": "proceed", "says": strings.Repeat("ship ", 500)},
		map[string]any{"id": "deny", "says": strings.Repeat("hold ", 500)}}
	var asks []any
	for _, id := range []string{"q~1", "q~2", "q~3"} {
		r.pose(t, id, entity.Obj{"status": mirror.QuestionPending, "pose": id + " " + strings.Repeat("why ", 750), "options": opts})
		asks = append(asks, id)
	}
	r.ask(t, "C999", "review", entity.Obj{"text": "three at once", "asks": asks})
	r.pass(t)
	text := shown(t, r.fake.posted[0])
	if n := utf16Escaped(text); n > 4000 {
		t.Errorf("the text is %d long as Slack keeps it", n)
	}
	if !strings.HasSuffix(text, "\nAnswer in this thread: `proceed`, `deny`") {
		t.Errorf("the text ends %q, want the options' ids alone", text[len(text)-80:])
	}
	for _, id := range []string{"q~1", "q~2", "q~3"} {
		if !strings.Contains(text, "\n"+id+" why") {
			t.Errorf("the text lost %s's line", id)
		}
	}
}

// A LINE LONGER THAN A SECTION, here a question that asks in escapes, is cut into sections, none
// cut inside an escape.
func TestALongLineIsCutIntoSections(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": strings.Repeat("&lt;", 1500),
		"options": []any{map[string]any{"id": "proceed"}}})
	r.askAbout(t, "q~1")
	r.pass(t)
	var cut []string
	for _, c := range containers(t, r.fake.posted[0]) {
		for _, b := range c.Children {
			cut = append(cut, b.Text.Text)
		}
	}
	if len(cut) < 2 {
		t.Fatalf("sections %d, want the line cut", len(cut))
	}
	for _, sec := range cut {
		if utf8.RuneCountInString(sec) > 3000 {
			t.Errorf("a section of %d starting %q, want it within a section", utf8.RuneCountInString(sec), sec[:10])
		}
		if strings.Count(sec, "&") != strings.Count(sec, ";") {
			t.Errorf("a section cut inside an escape: …%q", sec[len(sec)-12:])
		}
	}
}

// A click on a question at the channel's level that already has replies (its thread_ts is its own
// ts) is still at the channel's level: a refusal's note goes there.
func TestAClickOnAQuestionWithRepliesIsAtTheChannelsLevel(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	value := buttonValue(t, r.fake.posted[0], askedQuestion, "proceed")
	ids := map[string]string{"1797857866.287549": r.ts}
	view := r.press(t, "c1", "click-top-level-with-replies.json", "U7", "C999", r.ts, value, ids)
	r.submit(t, "s1", "U7", view, nil)
	r.waitKicked(t)
	view = r.press(t, "c2", "click-top-level-with-replies.json", "U8", "C999", r.ts, value, ids)
	r.submit(t, "s2", "U8", view, nil)
	if got := waitSaid(t, r, "U8", "Not answered"); got == "" {
		t.Fatalf("peggy was not told: %v", r.fake.ephemerals)
	}
	r.fake.mu.Lock()
	defer r.fake.mu.Unlock()
	for _, m := range r.fake.ephemerals {
		if m["user"] == "U8" && m["thread_ts"] != "" {
			t.Errorf("the note went in thread %q, want the channel's level", m["thread_ts"])
		}
	}
}

// A DIALOG THAT DOES NOT OPEN is told as a refusal is: a note, and a direct message.
func TestADialogThatDoesNotOpenIsTold(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	value := buttonValue(t, r.fake.posted[0], askedQuestion, "proceed")
	r.fake.mu.Lock()
	r.fake.fail["views.open"] = "expired_trigger_id"
	r.fake.mu.Unlock()
	env := envelope(t, "click-top-level.json", map[string]string{"U0USER1": "U7", "C0CHAN1": "C999", "U0BOTUSER": "U0"})
	p := env["payload"].(map[string]any)
	p["actions"].([]any)[0].(map[string]any)["value"] = value
	p["message"].(map[string]any)["ts"] = r.ts
	r.interact(t, "c1", env)
	if got := waitSaid(t, r, "U7", "did not open"); !strings.Contains(got, "expired_trigger_id") {
		t.Errorf("walter was told %q, want the dialog's failure", got)
	}
	waitFor(t, "walter's DM", func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		for _, m := range r.fake.posted {
			if m["channel"] == "DU7" && strings.Contains(m["text"].(string), "did not open") {
				return true
			}
		}
		return false
	})
	if q := r.question(t); q["status"] != mirror.QuestionPending {
		t.Errorf("a dialog that did not open answered: %v", q)
	}
}

// A CODE BLOCK WHOSE OPENING LINE IS LONGER THAN A SECTION is closed and opened again across each
// cut once, not twice: every section holds whole blocks, and every line of code stays in one.
func TestALongLineOpeningACodeBlockStaysCode(t *testing.T) {
	r := newOutRig(t)
	r.pose(t, "q~1", entity.Obj{"status": mirror.QuestionPending, "pose": "Ship it?"})
	writer := "```" + strings.Repeat("x", 4000) + "\n" + strings.Repeat("go test ./...\n", 300) + "```\nafter"
	r.ask(t, "C999", "review", entity.Obj{"text": writer, "asks": "q~1"})
	r.pass(t)
	var code []string
	for _, b := range drawnBlocks(t, r.fake.posted[0]) {
		if b.Type != "section" || !strings.Contains(b.Text.Text, "x") && !strings.Contains(b.Text.Text, "go test") {
			continue
		}
		sec := b.Text.Text
		if utf8.RuneCountInString(sec) > 3000 {
			t.Errorf("a section of %d characters", utf8.RuneCountInString(sec))
		}
		if strings.Count(sec, "```")%2 != 0 {
			t.Errorf("a section leaves a code block open: …%q", sec[max(0, len(sec)-40):])
		}
		if strings.Contains(sec, "go test") && !strings.HasPrefix(sec, "```") {
			t.Errorf("code outside a block: %q…", sec[:40])
		}
		code = append(code, sec)
	}
	if got := strings.Count(strings.Join(code, "\n"), "go test ./..."); got != 300 {
		t.Errorf("the blocks carry %d lines of code, want 300", got)
	}
}

// A BUTTON DRAWN BEFORE carries what the question asks as well; a click on it opens the same
// dialog, and the question text goes unused.
func TestAButtonDrawnBeforeStillOpensTheDialog(t *testing.T) {
	r := newSocketRig(t)
	r.asking(t)
	value := strings.Replace(buttonValue(t, r.fake.posted[0], askedQuestion, "deny"), `}`, `,"a":"the old first line"}`, 1)
	view := r.press(t, "c1", "click-top-level.json", "U7", "C999", r.ts, value, nil)
	b, _ := json.Marshal(view["blocks"])
	if !strings.Contains(string(b), "You chose *deny*") || strings.Contains(string(b), "the old first line") {
		t.Errorf("the dialog shows %s, want the option chosen and nothing of the question", b)
	}
}
