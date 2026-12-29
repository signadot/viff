package slack_test

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/io/slack"
)

// A card on a message: the input's `ui`, drawn by the card service and shown over the questions.

// cardSpec is a json-render spec, as a charter or a model writes one.
func cardSpec() entity.Obj {
	el := func(kind string, props map[string]any, children ...any) map[string]any {
		if children == nil {
			children = []any{}
		}
		return map[string]any{"type": kind, "props": props, "children": children}
	}
	return entity.Obj{"root": "card", "elements": map[string]any{
		"card":  el("Card", map[string]any{"title": "Release v1.2.0"}, "what", "stats"),
		"what":  el("Text", map[string]any{"content": "**3 changes** are ready to ship."}),
		"stats": el("Stats", map[string]any{}, "tests"),
		"tests": el("Stat", map[string]any{"label": "Tests", "value": "All passed", "tone": "good"}),
	}}
}

// drawnBy is a card service that answers every spec with status and body, and counts the asking.
func drawnBy(t *testing.T, status *int, body *string) (*slack.Cards, *atomic.Int32) {
	t.Helper()
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// What tells a service that is down from a card it fails on.
		if spec, _ := io.ReadAll(req.Body); strings.Contains(string(spec), "Is the card service well?") && *status != 502 {
			_, _ = io.WriteString(w, drawn)
			return
		}
		asked.Add(1)
		w.WriteHeader(*status)
		_, _ = io.WriteString(w, *body)
	}))
	t.Cleanup(srv.Close)
	return slack.NewCards(srv.URL), &asked
}

const (
	aCard   = `{"type": "header", "text": {"type": "plain_text", "text": "Release v1.2.0"}}`
	newCard = `{"type": "layout", "rows": []}`
	oldCard = `{"type": "section", "text": {"type": "mrkdwn", "text": "All passed"}}`
	drawn   = `{"blocks": [` + aCard + `, ` + newCard + `], "plain": [` + aCard + `, ` + oldCard + `]}`
)

// cardOn poses the rig's question in a message with a card.
func (r *socketRig) cardOn(t *testing.T) map[string]any {
	t.Helper()
	r.raise(t)
	r.ask(t, "C999", "review", entity.Obj{"text": "v1.2.0 is ready", "ui": cardSpec(), "asks": askedQuestion})
	r.pass(t)
	if len(r.fake.posted) != 1 {
		t.Fatalf("posted %v, want one message: %v", r.fake.posted, r.status(t, "review"))
	}
	r.ts, _ = r.fake.posted[0]["ts"].(string)
	return r.fake.posted[0]
}

// THE CARD STANDS OVER THE QUESTION, in place of the writer's text and the header, and the question
// is answered as any other: a click, the dialog, and words the message then shows.
func TestACardStandsOverItsQuestion(t *testing.T) {
	status, body := 200, drawn
	r := newSocketRig(t)
	r.sink.Cards, _ = drawnBy(t, &status, &body)
	m := r.cardOn(t)
	if got := kinds(drawnBlocks(t, m)); got != "header layout divider section section context actions context context divider" {
		t.Errorf("drawn as %q, want the card, then the question, its buttons, how to answer and its id", got)
	}
	if got := idsOf(t, m); got != "`"+askedQuestion+"`" {
		t.Errorf("ids %q, want the question's", got)
	}
	if text := shown(t, m); !strings.Contains(text, "v1.2.0 is ready") || !strings.Contains(text, "Answer in this thread") {
		t.Errorf("the text beside the card is %q, want the writer's, and how to answer", text)
	}
	if m["unfurl_links"] != false {
		t.Errorf("unfurl_links %v, want a card's links left alone", m["unfurl_links"])
	}
	view := r.press(t, "c1", "click-top-level.json", "U7", "C999", r.ts, buttonValue(t, m, askedQuestion, "deny"), nil)
	r.submit(t, "s1", "U7", view, "not on friday")
	r.waitKicked(t)
	r.pass(t)
	u := r.fake.updates[len(r.fake.updates)-1]
	if got := kinds(drawnBlocks(t, u)); got != "header layout divider section section context section context divider" {
		t.Errorf("answered, drawn as %q, want the card kept and no buttons", got)
	}
	if got := drawnText(t, u); !strings.Contains(got, "*The answer: deny*") || !strings.Contains(got, "not on friday") {
		t.Errorf("answered, it reads %q, want the answer and its words", got)
	}
}

// A CARD THAT CANNOT BE SHOWN COSTS THE MESSAGE NOTHING BUT THE CARD, and its writer is told, in this
// program's words and not the card's: everyone may read a status. The service is not asked again on
// the next pass.
func TestACardThatCannotBeDrawnIsSaidAsText(t *testing.T) {
	press := func(button string) string {
		return `{"blocks": [{"type": "actions", "elements": [` + button + `]}]}`
	}
	for _, c := range []struct {
		name, body, want string
		status           int
		asks             int32
	}{
		{"refused", `{"error": "x: a card has no Nope", "at": "x"}`, "refused the card, at its element x", 422, 1},
		{"refused at a name that is words", `{"error": "no", "at": "the codes are 1234"}`, "refused the card", 422, 1},
		{"failed on", `{"error": "the card could not be drawn"}`, "failed on the card", 500, 1},
		{"down", `oops`, "does not answer", 502, 1},
		{"too large", `{"blocks": ["` + strings.Repeat("x", 1<<20) + `"]}`, "too large", 200, 1},
		{"empty", `{"blocks": []}`, "draws nothing", 200, 1},
		{"a button that answers", press(`{"type": "button", "value": "{\"q\":\"x\",\"o\":\"proceed\"}"}`), "not a link", 200, 1},
		{"a link that answers", press(`{"type": "button", "url": "https://a.test", "value": "{\"q\":\"x\",\"o\":\"proceed\"}"}`), "not a link", 200, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newOutRig(t)
			var asked *atomic.Int32
			r.sink.Cards, asked = drawnBy(t, &c.status, &c.body)
			r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": cardSpec()})
			r.pass(t)
			r.pass(t)
			if len(r.fake.posted) != 1 || r.fake.posted[0]["text"] != "v1.2.0 is ready" || r.fake.posted[0]["blocks"] != nil {
				t.Fatalf("posted %v, want the text alone, once", r.fake.posted)
			}
			if got := entity.Str(r.status(t, "brief").Payload(), "cardError"); !strings.HasSuffix(got, c.want) || len(got) > 200 {
				t.Errorf("cardError %q, want it to end %q", got, c.want)
			}
			if asked.Load() != c.asks {
				t.Errorf("the service was asked %d times, want %d", asked.Load(), c.asks)
			}
		})
	}
}

// A CARD SERVICE THAT IS DOWN UNDRAWS NOTHING that stands, over a restart too, and is told about
// once it is back.
func TestADownCardServiceLeavesACardStanding(t *testing.T) {
	status, body := 200, drawn
	r := newOutRig(t)
	r.sink.Cards, _ = drawnBy(t, &status, &body)
	r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": cardSpec()})
	r.pass(t)
	status, body = 502, "oops"
	r.sink.Cards, _ = drawnBy(t, &status, &body) // a restart: it remembers no card
	r.pass(t)
	if len(r.fake.posted) != 1 || len(r.fake.updates) != 0 {
		t.Fatalf("posted %d and updated %v, want the card left as it stands", len(r.fake.posted), r.fake.updates)
	}
	if got := entity.Str(r.status(t, "brief").Payload(), "cardError"); got != "" {
		t.Errorf("a card that stands has a cardError: %q", got)
	}
	status, body = 200, strings.Replace(drawn, "v1.2.0", "v1.2.1", 1)
	r.sink.Cards, _ = drawnBy(t, &status, &body)
	r.pass(t)
	if len(r.fake.updates) != 1 {
		t.Errorf("updated %d times once it was back, want the card as it now is", len(r.fake.updates))
	}
}

// A MESSAGE THAT ASKS KEEPS ITS CARD THROUGH AN OUTAGE TOO, and no restart redraws it; and what
// becomes of its question is shown at once, without the card, which comes back with the service.
func TestAQuestionKeepsItsCardWhileTheServiceIsDown(t *testing.T) {
	status, body := 200, drawn
	r := newSocketRig(t)
	restart := func() { r.sink.Cards, _ = drawnBy(t, &status, &body) }
	restart()
	m := r.cardOn(t)
	for range 2 {
		status, body = 502, "oops"
		restart()
		r.pass(t)
		status, body = 200, drawn
		restart()
		r.pass(t)
	}
	if len(r.fake.updates) != 0 {
		t.Fatalf("redrawn %d times over two restarts in which nothing changed", len(r.fake.updates))
	}
	status, body = 502, "oops"
	restart()
	view := r.press(t, "c1", "click-top-level.json", "U7", "C999", r.ts, buttonValue(t, m, askedQuestion, "deny"), nil)
	r.submit(t, "s1", "U7", view, "not on friday")
	r.waitKicked(t)
	r.pass(t)
	r.pass(t)
	if n := len(r.fake.updates); n != 1 || !strings.Contains(drawnText(t, r.fake.updates[0]), "The answer: deny") {
		t.Fatalf("updated %d times, want the answer shown, once", n)
	}
	status, body = 200, drawn
	restart()
	r.pass(t)
	r.pass(t)
	if n := len(r.fake.updates); n != 2 || !strings.HasPrefix(kinds(drawnBlocks(t, r.fake.updates[1])), "header layout") {
		t.Errorf("updated %d times, want the card back, once", n)
	}
}

// NOBODY DECIDES BY AN EARLIER CARD: where the ui changes while the service is down, a message that
// tells says its card is of an earlier one, and a message that asks is drawn without it.
func TestAnEarlierCardIsSaidToBeOne(t *testing.T) {
	other := cardSpec()
	other["elements"].(map[string]any)["tests"] = map[string]any{"type": "Stat", "children": []any{},
		"props": map[string]any{"label": "Tests", "value": "3 failed", "tone": "bad"}}
	status, body := 200, drawn
	down := func(r *outRig) {
		status, body = 502, "oops"
		r.sink.Cards, _ = drawnBy(t, &status, &body)
	}
	back := func(r *outRig) {
		status, body = 200, strings.Replace(drawn, "All passed", "3 failed", 1)
		r.sink.Cards, _ = drawnBy(t, &status, &body)
	}

	r := newOutRig(t)
	back(r)
	says := func(want string, updates int) {
		t.Helper()
		r.pass(t)
		r.pass(t)
		if got := entity.Str(r.status(t, "brief").Payload(), "cardError"); got != want {
			t.Errorf("cardError %q, want %q", got, want)
		}
		if len(r.fake.posted) != 1 || len(r.fake.updates) != updates {
			t.Errorf("posted %d and updated %d times, want %d", len(r.fake.posted), len(r.fake.updates), updates)
		}
	}
	const earlier = "the card shown is of an earlier ui: the card service does not answer"
	r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": cardSpec()})
	says("", 0)
	down(r)
	says("", 0)
	r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": other})
	says(earlier, 0)
	r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": cardSpec()})
	says("", 0)
	r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": other})
	back(r) // which draws it the same
	says("", 0)
	down(r)
	says("", 0)

	q := newSocketRig(t)
	back(q.outRig)
	q.cardOn(t)
	down(q.outRig)
	q.ask(t, "C999", "review", entity.Obj{"text": "v1.2.0 is ready", "ui": other, "asks": askedQuestion})
	q.pass(t)
	q.pass(t)
	if n := len(q.fake.updates); n != 1 || strings.Contains(kinds(drawnBlocks(t, q.fake.updates[0])), "layout") ||
		buttonValue(t, q.fake.updates[0], askedQuestion, "proceed") == "" {
		t.Fatalf("updated %d times, want the question without its card, once", n)
	}
	if got := entity.Str(q.status(t, "review").Payload(), "cardError"); got != "the card service does not answer" {
		t.Errorf("cardError %q", got)
	}
	back(q.outRig)
	q.pass(t)
	q.pass(t)
	if n := len(q.fake.updates); n != 2 || !strings.Contains(kinds(drawnBlocks(t, q.fake.updates[1])), "layout") {
		t.Errorf("updated %d times, want the card back, once", n)
	}
}

// WHAT IS WRONG WITH A CARD LEAVES THE STATUS WITH IT, where the message itself stays as it was.
func TestACardErrorGoesWithItsCard(t *testing.T) {
	status, body := 422, `{"error": "no", "at": "x"}`
	r := newOutRig(t)
	r.sink.Cards, _ = drawnBy(t, &status, &body)
	says := func(want string) {
		t.Helper()
		r.pass(t)
		if got := entity.Str(r.status(t, "brief").Payload(), "cardError"); got != want {
			t.Errorf("cardError %q, want %q", got, want)
		}
	}
	r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": cardSpec()})
	says("the card service refused the card, at its element x")
	body = `{"error": "no", "at": "y"}`
	other := cardSpec()
	other["root"] = "y"
	r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": other})
	says("the card service refused the card, at its element y")
	r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": entity.Removed()})
	says("")
	if len(r.fake.posted) != 1 || len(r.fake.updates) != 0 {
		t.Errorf("posted %d and updated %d times, want the message left alone", len(r.fake.posted), len(r.fake.updates))
	}
}

// THE BLOCKS INSIDE A CARD'S BLOCKS DO NOT COUNT toward Slack's 50 (tried).
func TestACardOfFullPanelsIsShown(t *testing.T) {
	panel := `{"type": "container", "child_blocks": [` + strings.TrimSuffix(strings.Repeat(oldCard+",", 10), ",") + `]}`
	status, body := 200, `{"blocks": [`+strings.TrimSuffix(strings.Repeat(panel+",", 6), ",")+`]}`
	r := newOutRig(t)
	r.sink.Cards, _ = drawnBy(t, &status, &body)
	r.ask(t, "C1", "brief", entity.Obj{"text": "v1.2.0 is ready", "ui": cardSpec()})
	r.pass(t)
	if got := kinds(drawnBlocks(t, r.fake.posted[0])); got != strings.TrimSpace(strings.Repeat("container ", 6)) {
		t.Errorf("drawn as %q, want the six panels", got)
	}
}

// THE CARD GIVES WAY TO THE BUTTONS where a message has no room for both: it is cut, and says so.
func TestACardWithNoRoomIsCutForTheButtons(t *testing.T) {
	status, body := 200, `{"blocks": [`+strings.TrimSuffix(strings.Repeat(oldCard+",", 48), ",")+`]}`
	r := newSocketRig(t)
	r.sink.Cards, _ = drawnBy(t, &status, &body)
	m := r.cardOn(t)
	bs := drawnBlocks(t, m)
	if buttonValue(t, m, askedQuestion, "proceed") == "" || len(bs) != 50 {
		t.Errorf("drawn as %d blocks, want 50 with the buttons: %q", len(bs), kinds(bs))
	}
	if got := drawnText(t, m); !strings.Contains(got, "All passed") || !strings.Contains(got, "The rest of this card is not shown") {
		t.Errorf("it reads %q, want the card as far as it goes, and that it is cut", got)
	}
	if got := entity.Str(r.status(t, "review").Payload(), "cardError"); !strings.Contains(got, "the end of the card is not shown") {
		t.Errorf("cardError %q, want that the card is cut", got)
	}
	updates := len(r.fake.updates)
	r.pass(t)
	if len(r.fake.posted) != 1 || len(r.fake.updates) != updates {
		t.Error("a cut card is sent again on the next pass")
	}
}

// A MESSAGE IS CUT TO WHAT SLACK TAKES IN LENGTH TOO, the questions counted with the card.
func TestACardTooLongForTheMessageIsCutForTheButtons(t *testing.T) {
	long := `{"type": "section", "text": {"type": "mrkdwn", "text": "` + strings.Repeat("漢", 2900) + `"}}`
	status, body := 200, `{"blocks": [`+oldCard+strings.Repeat(","+long, 20)+`]}`
	r := newSocketRig(t)
	r.sink.Cards, _ = drawnBy(t, &status, &body)
	m := r.cardOn(t)
	bs := drawnBlocks(t, m)
	if buttonValue(t, m, askedQuestion, "proceed") == "" {
		t.Errorf("the buttons are gone: %q", kinds(bs))
	}
	got := drawnText(t, m)
	if n := strings.Count(got, "漢") / 2900; n < 8 || n > 12 {
		t.Errorf("%d of the long blocks are sent, want about 220,000 characters as Slack counts them", n)
	}
	if !strings.Contains(got, "The rest of this card is not shown") {
		t.Error("it does not say that it is cut")
	}
}

// Slack has other words for a message whose card is too much for it, and the buttons are there all the same.
func TestACardSlackSaysIsTooLongGivesWay(t *testing.T) {
	for _, refusal := range []string{"msg_blocks_too_long", "msg_too_long", "msg_too_large"} {
		status, body := 200, drawn
		r := newSocketRig(t)
		r.fake.lacks, r.fake.refusal = "layout", refusal
		r.sink.Cards, _ = drawnBy(t, &status, &body)
		if m := r.cardOn(t); buttonValue(t, m, askedQuestion, "proceed") == "" {
			t.Errorf("%s: no buttons", refusal)
		}
	}
}

// WHERE SLACK REFUSES A BLOCK OF THE CARD, the card is shown in older ones; and where it refuses those
// too, the message stands without a card. The buttons are there each time, and it is said once.
func TestACardSlackRefusesIsShownSimply(t *testing.T) {
	for lacks, want := range map[string]string{
		"layout": "header section divider section section context actions context context divider",
		"plain":  "header section section context section section context actions context divider",
	} {
		t.Run(lacks, func(t *testing.T) {
			status, body := 200, drawn
			if lacks == "plain" {
				body = strings.ReplaceAll(strings.ReplaceAll(drawn, aCard, newCard), oldCard, newCard)
			}
			r := newSocketRig(t)
			r.fake.lacks = "layout"
			r.sink.Cards, _ = drawnBy(t, &status, &body)
			m := r.cardOn(t)
			if got := kinds(drawnBlocks(t, m)); got != want {
				t.Errorf("drawn as %q, want %q", got, want)
			}
			if got := entity.Str(r.status(t, "review").Payload(), "cardError"); got != "Slack refused the card as it was drawn" {
				t.Errorf("cardError %q, want Slack's refusal", got)
			}
			r.pass(t)
			if got := entity.Str(r.status(t, "review").Payload(), "cardError"); got == "" {
				t.Error("the next pass took Slack's refusal off the status")
			}
			if len(r.fake.posted) != 1 || len(r.fake.updates) != 0 {
				t.Errorf("posted %d and updated %d times, want it said once", len(r.fake.posted), len(r.fake.updates))
			}
		})
	}
}

// cardService runs web/cards, the real one.
func cardService(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../../web/cards")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules")); err != nil {
		t.Skip("web/cards is not installed: make cards")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command("node", "server.mjs")
	cmd.Dir, cmd.Env, cmd.Stderr = dir, append(os.Environ(), "CARDS_ADDR="+addr), os.Stderr
	if err := cmd.Start(); err != nil {
		t.Skipf("node: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for range 200 {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return "http://" + addr
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("the card service never listened")
	return ""
}

// THE WHOLE WAY: a json-render card, drawn by the real service, over a question with its buttons.
func TestTheRealServiceDrawsACardOverAQuestion(t *testing.T) {
	url := cardService(t)
	r := newSocketRig(t)
	r.sink.Cards = slack.NewCards(url)
	m := r.cardOn(t)
	if got := kinds(drawnBlocks(t, m)); !strings.HasPrefix(got, "header section layout divider section") {
		t.Errorf("drawn as %q, want the card and then the question", got)
	}
	if e := r.status(t, "review").Payload(); entity.Str(e, "cardError") != "" {
		t.Errorf("a card that is shown has a cardError: %v", e)
	}
	if buttonValue(t, m, askedQuestion, "proceed") == "" {
		t.Error("no button to answer with")
	}
}
