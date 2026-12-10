package viff

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// endpoint serves one canned answer per request, at status, and keeps what it was sent.
type endpoint struct {
	status  int
	answers []string
	got     []*http.Request
	bodies  []map[string]any
	raw     []string
}

// field is a body's field as it was sent, its keys in their order.
func (e *endpoint) field(t *testing.T, i int, name string) string {
	t.Helper()
	var b map[string]json.RawMessage
	if err := json.Unmarshal([]byte(e.raw[i]), &b); err != nil {
		t.Fatal(err)
	}
	return string(b[name])
}

func serveEndpoint(t *testing.T, e *endpoint) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		e.got, e.bodies, e.raw = append(e.got, r), append(e.bodies, body), append(e.raw, string(raw))
		w.WriteHeader(e.status)
		_, _ = io.WriteString(w, e.answers[len(e.got)-1])
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func reencode(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// THE CONVERSATION CROSSES TO MESSAGES AND BACK: the system prompt is `system`, the tool results of
// one assistant turn answer it together in one user turn, with a steer folded in after them, and
// the answer's tool_use blocks are the driver's tool calls. A block the translation does not model
// (thinking, with its signature) is sent back as it came, which Messages requires of a turn that
// used tools.
func TestAnthropicRoundTrip(t *testing.T) {
	thinking := `{"type":"thinking","thinking":"look first","signature":"sig-1"}`
	e := &endpoint{status: 200, answers: []string{
		`{"content":[` + thinking + `,{"type":"text","text":"Reading both."},` +
			`{"type":"tool_use","id":"toolu_1","name":"read_file","input":{"path":"a"}},` +
			`{"type":"tool_use","id":"toolu_2","name":"read_file","input":{"path":"b"}}],"stop_reason":"tool_use"}`,
		`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`,
	}}
	c, err := clientFor(ProviderAnthropic, Endpoint{BaseURL: serveEndpoint(t, e) + "/", APIKey: "ak"}, "claude-x")
	if err != nil {
		t.Fatal(err)
	}
	tools, _ := selectTools([]string{"read_file"}, nil)
	msgs := []chatMessage{{Role: "system", Content: "frame"}, {Role: "user", Content: "go"}}
	msg, finish, err := c.complete(context.Background(), msgs, tools)
	if err != nil {
		t.Fatal(err)
	}
	if finish != "tool_calls" || msg.Content != "Reading both." || len(msg.ToolCalls) != 2 ||
		msg.ToolCalls[1].ID != "toolu_2" || msg.ToolCalls[1].Function.Name != "read_file" || msg.ToolCalls[1].Function.Arguments != `{"path":"b"}` {
		t.Fatalf("answer: %+v, finish %q", msg, finish)
	}

	r := e.got[0]
	if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "ak" || r.Header.Get("anthropic-version") != anthropicVersion {
		t.Errorf("request %s, headers %v", r.URL.Path, r.Header)
	}
	b := e.bodies[0]
	if b["model"] != "claude-x" || b["system"] != "frame" || b["max_tokens"] != float64(anthropicMaxTokens) ||
		reencode(t, b["tool_choice"]) != `{"type":"auto"}` {
		t.Errorf("request body %v", b)
	}
	if got := reencode(t, b["tools"]); !strings.Contains(got, `"name":"read_file"`) || !strings.Contains(got, `"input_schema":{`) {
		t.Errorf("tools %s", got)
	}
	if got := e.field(t, 0, "messages"); got != `[{"role":"user","content":[{"type":"text","text":"go"}]}]` {
		t.Errorf("first messages %s", got)
	}

	msgs = append(msgs, msg,
		chatMessage{Role: "tool", ToolCallID: "toolu_1", Content: "A"},
		chatMessage{Role: "tool", ToolCallID: "toolu_2", Content: "B"},
		chatMessage{Role: "user", Content: "and be brief"})
	msg, finish, err = c.complete(context.Background(), msgs, tools)
	if err != nil || finish != "stop" || msg.Content != "done" || len(msg.ToolCalls) != 0 {
		t.Fatalf("second answer: %+v, %q, %v", msg, finish, err)
	}
	var turns []struct {
		Role    string            `json:"role"`
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal([]byte(e.field(t, 1, "messages")), &turns); err != nil {
		t.Fatal(err)
	}
	if len(turns) != 3 || turns[1].Role != "assistant" || turns[2].Role != "user" {
		t.Fatalf("turns %+v", turns)
	}
	if len(turns[1].Content) != 4 || string(turns[1].Content[0]) != thinking {
		t.Errorf("the assistant turn is not sent back as it came: %s", reencode(t, turns[1].Content))
	}
	want := `[{"type":"tool_result","tool_use_id":"toolu_1","content":"A"},` +
		`{"type":"tool_result","tool_use_id":"toolu_2","content":"B"},{"type":"text","text":"and be brief"}]`
	var parts []string
	for _, c := range turns[2].Content {
		parts = append(parts, string(c))
	}
	if got := "[" + strings.Join(parts, ",") + "]"; got != want {
		t.Errorf("the results and the steer:\n got %s\nwant %s", got, want)
	}
}

// A turn the driver wrote itself (no blocks of Anthropic's) is written as text and tool_use; a call
// whose arguments are not a JSON object goes as an empty input, which is how toToolUse reads it.
func TestAnthropicWritesTheDriversOwnTurns(t *testing.T) {
	tc := mkTC("c1", "list_dir")
	tc.Function.Arguments = "not json"
	_, turns := toAnthropic([]chatMessage{
		{Role: "user", Content: "go"},
		{Role: "assistant", Content: "listing", ToolCalls: []toolCall{tc}},
		{Role: "tool", ToolCallID: "c1", Content: "(ok)"},
		{Role: "assistant"}, // said nothing: no turn
		{Role: "user", Content: "next"},
	})
	want := `[{"role":"user","content":[{"type":"text","text":"go"}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"listing"},{"type":"tool_use","id":"c1","name":"list_dir","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"(ok)"},{"type":"text","text":"next"}]}]`
	if got := reencode(t, turns); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

// A turn that ended without using its tools has no tool calls, and no tool_use blocks to send back:
// a call cut off at max_tokens is half a call, and an unanswered one is refused at the next turn.
func TestAnthropicDropsCallsItDidNotEndToMake(t *testing.T) {
	msg, finish := fromAnthropic(anthropicResponse{StopReason: "max_tokens", Content: []json.RawMessage{
		json.RawMessage(`{"type":"text","text":"writing"}`),
		json.RawMessage(`{"type":"tool_use","id":"t","name":"write_file","input":{"path":"x"}}`),
	}})
	if finish != "length" || len(msg.ToolCalls) != 0 || len(msg.blocks) != 1 || msg.Content != "writing" {
		t.Errorf("%+v, %q", msg, finish)
	}
}

// AN EMPTY TEXT BLOCK IS NOT KEPT, to be sent back in the next turn's request: Messages refuses
// one there. The rest of the turn is kept as it came.
func TestAnthropicDropsEmptyText(t *testing.T) {
	msg, finish := fromAnthropic(anthropicResponse{StopReason: "tool_use", Content: []json.RawMessage{
		json.RawMessage(`{"type":"text","text":""}`),
		json.RawMessage(`{"type":"tool_use","id":"t","name":"list_dir","input":{}}`),
	}})
	if finish != "tool_calls" || len(msg.ToolCalls) != 1 || len(msg.blocks) != 1 || msg.Content != "" {
		t.Fatalf("%+v, %q", msg, finish)
	}
	_, turns := toAnthropic([]chatMessage{{Role: "user", Content: "go"}, msg, {Role: "tool", ToolCallID: "t", Content: "ok"}})
	if got := reencode(t, turns); strings.Contains(got, `"text":""`) {
		t.Errorf("an empty text block is sent back: %s", got)
	}
	// Nor one of whitespace alone, in an answer, in the driver's own turn, or in a steer.
	msg, _ = fromAnthropic(anthropicResponse{StopReason: "tool_use", Content: []json.RawMessage{
		json.RawMessage(`{"type":"text","text":"\n\n "}`),
		json.RawMessage(`{"type":"tool_use","id":"t","name":"list_dir","input":{}}`),
	}})
	if len(msg.blocks) != 1 || msg.Content != "" {
		t.Errorf("a whitespace block is kept: %+v", msg)
	}
	_, turns = toAnthropic([]chatMessage{{Role: "user", Content: "go"}, msg, {Role: "tool", ToolCallID: "t", Content: "ok"},
		{Role: "user", Content: "  \n"}, {Role: "assistant", Content: "\n", ToolCalls: []toolCall{mkTC("c1", "list_dir")}}})
	var sent []struct {
		Content []struct{ Type, Text string } `json:"content"`
	}
	if err := json.Unmarshal([]byte(reencode(t, turns)), &sent); err != nil {
		t.Fatal(err)
	}
	for _, turn := range sent {
		for _, b := range turn.Content {
			if b.Type == "text" && strings.TrimSpace(b.Text) == "" {
				t.Errorf("a whitespace text block is sent: %s", reencode(t, turns))
			}
		}
	}
}

// A TOOL'S SCHEMA REACHES MESSAGES AS A SCHEMA: a `required` listing nothing (a tool whose
// arguments are all optional builds it nil) is left out rather than sent as null, and a nil
// `properties` is an empty object. The tool's own parameters are not changed.
func TestAnthropicToolSchemasAreSchemas(t *testing.T) {
	params := map[string]any{"type": "object", "properties": map[string]any{"repo": map[string]any{"type": "string"}}, "required": []string(nil)}
	for _, p := range []map[string]any{
		params,
		{"type": "object", "properties": map[string]any(nil), "required": nil},
		{"type": "object", "properties": map[string]any{}, "required": []any{}},
	} {
		got := reencode(t, inputSchema(p))
		if strings.Contains(got, "required") || strings.Contains(got, "null") {
			t.Errorf("%v: sent as %s", p, got)
		}
	}
	if got := reencode(t, inputSchema(map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{"path"}})); !strings.Contains(got, `"required":["path"]`) {
		t.Errorf("a required list is dropped: %s", got)
	}
	if _, kept := params["required"]; !kept {
		t.Error("the tool's own parameters were changed")
	}

	e := &endpoint{status: 200, answers: []string{`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`}}
	c, err := clientFor(ProviderAnthropic, Endpoint{APIKey: "ak", BaseURL: serveEndpoint(t, e)}, "")
	if err != nil {
		t.Fatal(err)
	}
	var td toolDef
	td.Function.Name, td.Function.Parameters = "push", params
	if _, _, err := c.complete(context.Background(), []chatMessage{{Role: "user", Content: "go"}}, []toolDef{td}); err != nil {
		t.Fatal(err)
	}
	if got := e.field(t, 0, "tools"); strings.Contains(got, "null") {
		t.Errorf("tools sent as %s", got)
	}
}

// A Messages call (anthropic, bedrock) has longer than a Chat Completions one: it answers only
// once a turn of up to anthropicMaxTokens is written.
func TestAMessagesCallHasTimeForALongTurn(t *testing.T) {
	for provider, want := range map[string]time.Duration{ProviderAnthropic: messagesCallTimeout, ProviderBedrock: messagesCallTimeout, ProviderOpenAI: modelCallTimeout} {
		c, err := clientFor(provider, Endpoint{APIKey: "k"}, "")
		if err != nil {
			t.Fatal(err)
		}
		var got time.Duration
		switch c := c.(type) {
		case *anthropicClient:
			got = c.http.Timeout
		case *openaiClient:
			got = c.http.Timeout
		}
		if got != want {
			t.Errorf("%s: a call has %s, want %s", provider, got, want)
		}
		// ONE CALL STALLED TO ITS TIMEOUT IS STILL ASKED AGAIN: the retried sequence's budget
		// covers the timeout and the wait before the next attempt, on every provider.
		d := &llmDriver{client: c}
		if budget := d.retryBudget(); budget < want+modelWait(0, 0) {
			t.Errorf("%s: the retry budget is %s, under one call's %s and the wait after it: a stalled call would not be retried", provider, budget, want)
		}
		if provider == ProviderOpenAI && d.retryBudget() != modelTotalBudget {
			t.Errorf("openai: the retry budget is %s, want %s unchanged", d.retryBudget(), modelTotalBudget)
		}
	}
}

// Overloaded (529) and rate-limited are worth asking again; a request the API calls invalid is not.
func TestAnthropicErrors(t *testing.T) {
	for _, tc := range []struct {
		status    int
		transient bool
	}{{529, true}, {429, true}, {400, false}, {401, false}} {
		e := &endpoint{status: tc.status, answers: []string{`{"type":"error","error":{"type":"some_error","message":"no"}}`}}
		c, _ := clientFor(ProviderAnthropic, Endpoint{BaseURL: serveEndpoint(t, e), APIKey: "ak"}, "")
		_, _, err := c.complete(context.Background(), []chatMessage{{Role: "user", Content: "go"}}, nil)
		var tr transient
		if err == nil || errors.As(err, &tr) != tc.transient || !strings.Contains(err.Error(), "some_error: no") {
			t.Errorf("http %d: %v (transient %v)", tc.status, err, errors.As(err, &tr))
		}
	}
}

// The openai provider is called with its key as a bearer token, at Chat Completions, and each
// provider without a model named is called with its own default.
func TestEachProviderIsCalledWithItsOwnKey(t *testing.T) {
	e := &endpoint{status: 200, answers: []string{`{"choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`}}
	c, err := clientFor(ProviderOpenAI, Endpoint{BaseURL: serveEndpoint(t, e), APIKey: "ok"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.complete(context.Background(), []chatMessage{{Role: "user", Content: "go"}}, nil); err != nil {
		t.Fatal(err)
	}
	r := e.got[0]
	if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer ok" || e.bodies[0]["model"] != DefaultModel(ProviderOpenAI) {
		t.Errorf("request %s %v %v", r.URL.Path, r.Header, e.bodies[0])
	}
	if _, err := clientFor(ProviderAnthropic, Endpoint{}, ""); err == nil || !strings.Contains(err.Error(), EnvAnthropicKey) {
		t.Errorf("no key: %v", err)
	}
	if _, err := clientFor("portkey", Endpoint{APIKey: "k"}, ""); err == nil {
		t.Error("a provider that is none was built")
	}
}

// Which provider a run calls: the one named, where its key is held; the one held, where none is
// named; and neither guessed nor defaulted where two are held and none is named.
func TestTheProviderIsPicked(t *testing.T) {
	both := Creds{Anthropic: Endpoint{APIKey: "a"}, OpenAI: Endpoint{APIKey: "o"}}
	anth := Creds{Anthropic: Endpoint{APIKey: "a"}}
	bedrock := Creds{Bedrock: Endpoint{APIKey: "b"}}
	for _, tc := range []struct {
		c           Creds
		named, want string
	}{
		{both, ProviderOpenAI, ProviderOpenAI},
		{both, ProviderAnthropic, ProviderAnthropic},
		{anth, "", ProviderAnthropic},
		{both, "", "error"},
		{anth, ProviderOpenAI, "error"},
		{Creds{}, "", "error"},
		{both, ProviderBedrock, "error"},
		{bedrock, "", ProviderBedrock},
		{bedrock, ProviderAnthropic, "error"},
		{both, "portkey", "error"},
	} {
		got, err := tc.c.Provider(tc.named)
		if err != nil {
			got = "error"
		}
		if got != tc.want {
			t.Errorf("%+v named %q: %q (%v), want %q", tc.c.Held(), tc.named, got, err, tc.want)
		}
	}
}

// AN ANSWER THAT NAMES NO STOP REASON IS NO ANSWER: a gateway's `{}`, or an error in a shape of
// its own, with a 200, is a failed call and not a turn that ended with nothing to say.
func TestAnAnswerWithoutAStopReasonIsNoAnswer(t *testing.T) {
	for _, body := range []string{`{}`, `{"message":"forbidden"}`, `{"content":[{"type":"text","text":"hi"}]}`} {
		e := &endpoint{status: 200, answers: []string{body}}
		c, _ := clientFor(ProviderAnthropic, Endpoint{BaseURL: serveEndpoint(t, e), APIKey: "ak"}, "")
		msg, finish, err := c.complete(context.Background(), []chatMessage{{Role: "user", Content: "go"}}, nil)
		var tr transient
		if err == nil || errors.As(err, &tr) || !strings.Contains(err.Error(), "stop_reason") {
			t.Errorf("%s: msg %+v, finish %q, err %v: want a failure that is not retried", body, msg, finish, err)
		}
	}
}

// A turn that ends at its output limit with a tool call half written says so (cut), which the
// driver asks again on; one that ends there in words alone does not.
func TestAnthropicMarksACallCutOff(t *testing.T) {
	cut := anthropicResponse{StopReason: "max_tokens", Content: []json.RawMessage{
		json.RawMessage(`{"type":"text","text":"writing"}`), json.RawMessage(`{"type":"tool_use","id":"t1","name":"write_file","input":{}}`)}}
	if msg, finish := fromAnthropic(cut); !msg.cut || finish != "length" || len(msg.ToolCalls) != 0 || len(msg.blocks) != 1 {
		t.Errorf("cut mid-call: %+v, finish %q", msg, finish)
	}
	words := anthropicResponse{StopReason: "max_tokens", Content: []json.RawMessage{json.RawMessage(`{"type":"text","text":"long"}`)}}
	if msg, finish := fromAnthropic(words); msg.cut || finish != "length" {
		t.Errorf("words at the limit: %+v, finish %q", msg, finish)
	}
}

// A base URL is shown without the user or password it may carry.
func TestABaseURLIsShownWithoutItsCredential(t *testing.T) {
	for in, want := range map[string]string{
		"https://gateway.example/v1":          "https://gateway.example/v1",
		"https://user:tok@gateway.example/v1": "https://redacted@gateway.example/v1",
		"https://tok@gateway.example/v1":      "https://redacted@gateway.example/v1",
		"user:tok@/v1":                        "(not shown: it may carry a credential)",
	} {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
	if _, err := ModelHost(ProviderOpenAI, Endpoint{BaseURL: "user:tok@/v1"}); err == nil || strings.Contains(err.Error(), "tok") {
		t.Errorf("a base url with no host: %v, want it refused without its credential", err)
	}
}
