package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/mirror"
)

// A CARD SHOWS WHEREVER ITS QUESTION DOES: a record names its card, and the command line and an agent
// over MCP both read it, by the question or by the record. A program that reads the question gets the
// record and nothing else, and who may not read the card is told no more than that.
func TestACardShowsInEveryClient(t *testing.T) {
	store := serveAsking(t)
	as(t, victor)
	for at, doc := range map[string]string{
		"cards.v2": `{ui: {root: c, elements: {c: {type: Card, props: {title: "Release v2"}, children: [s]},
			s: {type: Stat, props: {label: Tests, value: "25 passed", tone: good}}}}}`,
		"rel.v2": `{stage: proposed, card: cards.v2}`,
		"rel.v3": `{stage: proposed}`,
	} {
		if out, err := runCLI(t, append([]string{"data"}, append(strings.Split(at, "."), "--put", doc)...)...); err != nil {
			t.Fatalf("%s: %v\n%s", at, err, out)
		}
	}
	vic, osc := mcpSessionAs(t, victor), mcpSessionAs(t, oscar)
	ask := func(name, about string) string {
		out, isErr := callTool(t, vic, "viff_ask_create", map[string]any{"name": name, "question": "Ship it?", "to": "oscar@example.com", "about": about})
		if isErr {
			t.Fatal(out)
		}
		return questionOn(t, store, mirror.AskRef(strings.TrimSuffix(strings.TrimPrefix(out, "raised question "), ": Ship it?")))
	}
	with, without := ask("two", "rel.v2"), ask("three", "rel.v3")
	const want = "│ Release v2\n│\n│ Tests: ✓ 25 passed"

	if out, isErr := callTool(t, osc, "viff_card", map[string]any{"at": with}); isErr || !strings.Contains(out, want) {
		t.Errorf("viff_card of the question: error=%v\n%s", isErr, out)
	}
	if out, isErr := callTool(t, osc, "viff_card", map[string]any{"at": "rel.v2"}); isErr || !strings.Contains(out, want) {
		t.Errorf("viff_card of the record: error=%v\n%s", isErr, out)
	}
	if out, isErr := callTool(t, osc, "viff_question", map[string]any{"id": with}); isErr || !strings.Contains(out, "Ship it?") || !strings.Contains(out, want) {
		t.Errorf("viff_question: error=%v\n%s", isErr, out)
	}
	if out, isErr := callTool(t, osc, "viff_question", map[string]any{"id": without}); isErr || strings.Contains(out, "The card") {
		t.Errorf("a question with no card: error=%v\n%s", isErr, out)
	}
	if out, isErr := callTool(t, osc, "viff_card", map[string]any{"at": without}); !isErr || !strings.Contains(out, "has no card") {
		t.Errorf("viff_card with no card: error=%v\n%s", isErr, out)
	}
	was := mcpAnswerMax
	mcpAnswerMax = 100
	if out, isErr := callTool(t, osc, "viff_card", map[string]any{"at": with}); !isErr || !strings.Contains(out, "more than the 100") {
		t.Errorf("viff_card of more than a tool answers: error=%v\n%s", isErr, out)
	}
	mcpAnswerMax = was
	as(t, oscar)
	if out, err := runCLI(t, "card", with); err != nil || strings.TrimSpace(out) != want {
		t.Errorf("viff card: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "question", with); err != nil || strings.Contains(out, "│") {
		t.Errorf("a program that reads the question is given its card: %v\n%s", err, out)
	}

	as(t, victor)
	if out, err := runCLI(t, "perms", "cards", "v2", "--grants", "[]", "--child-grants", "{}"); err != nil {
		t.Fatalf("making it private: %v\n%s", err, out)
	}
	if out, isErr := callTool(t, osc, "viff_card", map[string]any{"at": with}); !isErr || strings.Contains(out, "25 passed") {
		t.Errorf("a card oscar may not read is shown to them: error=%v\n%s", isErr, out)
	}
	if out, isErr := callTool(t, osc, "viff_question", map[string]any{"id": with}); isErr || strings.Contains(out, "25 passed") || !strings.Contains(out, "Ship it?") {
		t.Errorf("the question, without the card oscar may not read: error=%v\n%s", isErr, out)
	}
}

// THE TUI SHOWS THE CARD ABOVE THE ANSWERS, and says why where it cannot.
func TestTheTuiShowsTheCardOfAQuestion(t *testing.T) {
	q := tuiQuestion{id: "ship~1", pose: "Ship it?", options: []string{"proceed", "deny"}}
	node := func(s string) *ir.Node {
		n, err := codec.ParseNode([]byte(s), codec.Tony)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	q.record = node(`{pose: "Ship it?"}`)
	if s := ansi.Strip(questionText(q, defaultKeymap(), 80)); strings.Contains(s, "│") || strings.Contains(s, "card") {
		t.Errorf("a question with no card:\n%s", s)
	}
	q.card = node(`{root: c, elements: {c: {type: Card, props: {title: "Release v2"}, children: []}}}`)
	s := ansi.Strip(questionText(q, defaultKeymap(), 80))
	if c, a := strings.Index(s, "│ Release v2"), strings.Index(s, "ANSWER"); c < 0 || a < c {
		t.Errorf("the card is not above the answers:\n%s", s)
	}
	q.card = node(`{root: c, elements: {}}`)
	if s := ansi.Strip(questionText(q, defaultKeymap(), 80)); !strings.Contains(s, "its card is not shown") || !strings.Contains(s, "ANSWER") {
		t.Errorf("a card that cannot be shown:\n%s", s)
	}
	q.card, q.cardErr = nil, "the card at cards.v2: not permitted"
	if s := ansi.Strip(questionText(q, defaultKeymap(), 80)); !strings.Contains(s, "its card is not shown: the card at cards.v2: not permitted") {
		t.Errorf("a card that did not read:\n%s", s)
	}
}

// A CARD MOVES WHILE ITS QUESTION STANDS STILL, and somebody decides by it: the tui reads it again
// every tuiCardEvery, whether or not the question changed, and no more often.
func TestTheTuiKeepsUpWithACard(t *testing.T) {
	store := serveAsking(t)
	put := func(at, doc string) {
		t.Helper()
		if out, err := runCLI(t, append([]string{"data"}, append(strings.Split(at, "."), "--put", doc)...)...); err != nil {
			t.Fatalf("%s: %v\n%s", at, err, out)
		}
	}
	card := func(says string) string {
		return `{ui: {root: c, elements: {c: {type: Card, props: {title: "` + says + `"}, children: []}}}}`
	}
	as(t, victor)
	put("cards.v2", card("Synced"))
	put("rel.v2", `{stage: proposed, card: cards.v2}`)
	out, _ := callTool(t, mcpSessionAs(t, victor), "viff_ask_create", map[string]any{"name": "two", "question": "Ship it?", "to": "oscar@example.com", "about": "rel.v2"})
	questionOn(t, store, mirror.AskRef(strings.TrimSuffix(strings.TrimPrefix(out, "raised question "), ": Ship it?")))

	h := &httpSource{c: mcpClient(oscar, nil)}
	shows := func(want string) []tuiQuestion {
		t.Helper()
		qs, err := h.questions()
		if err != nil || len(qs) != 1 {
			t.Fatalf("oscar's questions: %v %v", qs, err)
		}
		if s := ansi.Strip(questionText(qs[0], defaultKeymap(), 80)); !strings.Contains(s, "│ "+want) {
			t.Errorf("the card does not say %q:\n%s", want, s)
		}
		return qs
	}
	shows("Synced")
	put("cards.v2", card("OutOfSync"))
	shows("Synced") // read a moment ago
	for id, s := range h.subjects {
		s.at = s.at.Add(-tuiCardEvery)
		h.subjects[id] = s
	}
	qs := shows("OutOfSync")

	now := time.Now()
	m := watching(loaded(t, twoQuestions()), now)
	m.watch.tasks.live.Store(true)
	m.watch.questions.live.Store(true)
	if m.due(now).has(tabQuestions) {
		t.Fatal("questions with no card are read every round")
	}
	m.snap.questions = qs
	if m.due(now).has(tabQuestions) {
		t.Error("a question with a card is read every round")
	}
	if !m.due(now.Add(tuiCardEvery)).has(tabQuestions) {
		t.Error("a question with a card is not read again")
	}
}
