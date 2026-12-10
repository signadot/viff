package viff

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"
)

// Anthropic's Messages API, the anthropic provider's wire. Like llm.go's, the JSON here is
// Anthropic's and not viff's to re-render: the json: tags and encoding/json calls stay.
//
// The driver keeps its conversation in the Chat Completions shape (chatMessage), whichever
// provider it calls, so this client translates it on each call, both ways:
//
//   - system messages become the request's `system`;
//   - an assistant turn becomes a text block and a tool_use block per call, or, where this client
//     answered it, the blocks Anthropic sent, verbatim (chatMessage.blocks);
//   - a tool result becomes a tool_result block in a user turn;
//   - turns of one role in a row become one turn, which is how the tool results of one assistant
//     turn come to answer it together, as Messages requires, and a steer folded in after them
//     lands in the same user turn, after them.
//
// And back: the text blocks are the message's content, each tool_use block a tool call, and
// stop_reason `tool_use` is finish reason `tool_calls`.

// anthropicVersion is the API version every request names (the `anthropic-version` header).
const anthropicVersion = "2023-06-01"

// anthropicMaxTokens is the most a turn may say. Messages requires a number, and Chat Completions
// had the provider's; this is room for a long answer or a large file written in one call. A turn
// that reaches it ends there (stop_reason max_tokens): its words stand, and a tool call it was
// in the middle of is not run, which the model is told (llmDriver, cutNotice). A model, or a
// compatible endpoint, whose own limit is lower refuses every call: the agent needs one that
// takes this many.
const anthropicMaxTokens = 16000

type anthropicClient struct {
	url   string
	model string
	http  *http.Client
	// auth authenticates a call: Anthropic's key as x-api-key (keyed), a Bedrock API key as a
	// bearer token (bearer).
	auth func(*http.Request)
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

// anthropicBlock is one content block, of the kinds this client writes and reads: text, tool_use,
// tool_result. A block of another kind is carried as the raw JSON it came as.
type anthropicBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
}

type anthropicTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
}

type anthropicRequest struct {
	Model      string             `json:"model"`
	MaxTokens  int                `json:"max_tokens"`
	System     string             `json:"system,omitempty"`
	Messages   []anthropicMessage `json:"messages"`
	Tools      []anthropicTool    `json:"tools,omitempty"`
	ToolChoice map[string]string  `json:"tool_choice,omitempty"`
}

type anthropicResponse struct {
	Content    []json.RawMessage `json:"content"`
	StopReason string            `json:"stop_reason"`
	Error      *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// callTimeout is how long one call may run (llmDriver.retryBudget).
func (c *anthropicClient) callTimeout() time.Duration { return c.http.Timeout }

func (c *anthropicClient) complete(ctx context.Context, msgs []chatMessage, tools []toolDef) (chatMessage, string, error) {
	system, messages := toAnthropic(msgs)
	body := anthropicRequest{Model: c.model, MaxTokens: anthropicMaxTokens, System: system, Messages: messages}
	for _, td := range tools {
		body.Tools = append(body.Tools, anthropicTool{
			Name: td.Function.Name, Description: td.Function.Description, InputSchema: inputSchema(td.Function.Parameters),
		})
	}
	if len(body.Tools) > 0 {
		body.ToolChoice = map[string]string{"type": "auto"}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return chatMessage{}, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(raw))
	if err != nil {
		return chatMessage{}, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", anthropicVersion)
	c.auth(req)
	resp, err := c.http.Do(req)
	if err != nil {
		// Nothing came back, as in the openai client: worth repeating.
		return chatMessage{}, "", transient{err: err}
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		return chatMessage{}, "", transient{err: fmt.Errorf("reading the answer (http %d): %w", resp.StatusCode, err)}
	}
	var out anthropicResponse
	if err := json.Unmarshal(got, &out); err != nil {
		return chatMessage{}, "", answered(resp,
			fmt.Errorf("decode (http %d): %s", resp.StatusCode, truncate(string(got), 300)))
	}
	if out.Error != nil {
		return chatMessage{}, "", answered(resp,
			fmt.Errorf("api (http %d): %s: %s", resp.StatusCode, out.Error.Type, out.Error.Message))
	}
	if resp.StatusCode >= 300 {
		return chatMessage{}, "", answered(resp,
			fmt.Errorf("http %d: %s", resp.StatusCode, truncate(string(got), 300)))
	}
	// An answer names why it stopped. One that does not is no Messages answer, whatever its
	// status: a gateway's `{}`, or an error in a shape of its own, is not a turn that ended.
	if out.StopReason == "" {
		return chatMessage{}, "", answered(resp,
			fmt.Errorf("the answer (http %d) names no stop_reason, so it is not a Messages answer: %s", resp.StatusCode, truncate(string(got), 300)))
	}
	msg, finish := fromAnthropic(out)
	return msg, finish, nil
}

// toAnthropic is the conversation as Messages takes it: the system messages joined, and the rest
// as turns, one role's in a row made one.
func toAnthropic(msgs []chatMessage) (string, []anthropicMessage) {
	var system []string
	var out []anthropicMessage
	add := func(role string, blocks ...any) {
		if len(blocks) == 0 {
			return // Messages refuses a turn with no content; a turn of nothing says nothing
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, anthropicMessage{Role: role, Content: blocks})
	}
	for _, m := range msgs {
		switch m.Role {
		case "system":
			if m.Content != "" {
				system = append(system, m.Content)
			}
		case "tool":
			add("user", anthropicBlock{Type: "tool_result", ToolUseID: m.ToolCallID, Content: m.Content})
		case "assistant":
			if m.blocks != nil {
				blocks := make([]any, len(m.blocks))
				for i, b := range m.blocks {
					blocks[i] = b
				}
				add("assistant", blocks...)
				continue
			}
			var blocks []any
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, anthropicBlock{Type: "text", Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				blocks = append(blocks, anthropicBlock{Type: "tool_use", ID: tc.ID, Name: tc.Function.Name,
					Input: toolInput(tc.Function.Arguments)})
			}
			add("assistant", blocks...)
		default:
			// Messages refuses a text block of nothing but whitespace, as it does an empty one.
			if strings.TrimSpace(m.Content) != "" {
				add("user", anthropicBlock{Type: "text", Text: m.Content})
			}
		}
	}
	return strings.Join(system, "\n\n"), out
}

// toolInput is a call's arguments as a tool_use block's input, which must be an object: arguments
// that are none, or not JSON, are an empty one, as toToolUse reads them.
func toolInput(args string) json.RawMessage {
	var obj map[string]any
	if json.Unmarshal([]byte(args), &obj) != nil || obj == nil {
		return json.RawMessage("{}")
	}
	return json.RawMessage(args)
}

// fromAnthropic is an answer as the driver reads it: its text, its tool calls, and the finish
// reason Chat Completions would have said. A turn that did not end to use its tools has its
// tool_use blocks dropped, text and all else kept: a call cut off at max_tokens is half a call,
// and one left in the conversation unanswered is a request Messages refuses at the next turn.
func fromAnthropic(r anthropicResponse) (chatMessage, string) {
	msg := chatMessage{Role: "assistant"}
	using := r.StopReason == "tool_use"
	var text []string
	for _, raw := range r.Content {
		var b anthropicBlock
		if json.Unmarshal(raw, &b) != nil {
			continue
		}
		switch b.Type {
		case "text":
			// A text block of nothing, or nothing but whitespace, is no part of the answer, and
			// Messages refuses one sent back in the next turn's request.
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			text = append(text, b.Text)
		case "tool_use":
			if !using {
				msg.cut = msg.cut || r.StopReason == "max_tokens"
				continue
			}
			tc := toolCall{ID: b.ID, Type: "function"}
			tc.Function.Name = b.Name
			tc.Function.Arguments = string(b.Input)
			msg.ToolCalls = append(msg.ToolCalls, tc)
		}
		msg.blocks = append(msg.blocks, raw)
	}
	msg.Content = strings.Join(text, "\n\n")
	switch r.StopReason {
	case "tool_use":
		if len(msg.ToolCalls) > 0 {
			return msg, "tool_calls"
		}
		return msg, "stop"
	case "max_tokens":
		return msg, "length"
	case "end_turn", "stop_sequence":
		return msg, "stop"
	}
	return msg, r.StopReason
}

// inputSchema is a tool's parameters as Messages takes them, a JSON Schema checked as one: a
// `required` that lists nothing is left out rather than sent as null, which a schema refuses
// (a tool whose arguments are all optional builds it nil), and a nil `properties` is an empty
// object. The rest is as given; params is not changed.
func inputSchema(params map[string]any) map[string]any {
	out := maps.Clone(params)
	switch r := out["required"].(type) {
	case nil:
		delete(out, "required")
	case []string:
		if len(r) == 0 {
			delete(out, "required")
		}
	case []any:
		if len(r) == 0 {
			delete(out, "required")
		}
	}
	if p, ok := out["properties"]; ok {
		if m, isMap := p.(map[string]any); p == nil || (isMap && m == nil) {
			out["properties"] = map[string]any{}
		}
	}
	return out
}
