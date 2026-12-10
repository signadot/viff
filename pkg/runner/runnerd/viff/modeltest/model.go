// Package modeltest serves a SCRIPTED model on the wires the llm driver speaks (OpenAI Chat
// Completions, pkg/runner/runnerd/viff/llm.go, and Anthropic Messages, anthropic.go), so a test
// outside package viff can run a real task — a real loop, real tools, a real answer contract —
// against a model whose every reply the test decides. It is the double for the one thing a test
// cannot own: what the model says.
//
// Point a harness at it with the openai provider's base URL = (*Model).URL, or the anthropic
// provider's = (*Model).URL too, and any non-empty key. Either way the script sees the request in
// one shape, Chat Completions'.
package modeltest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Message is one message of the conversation as the driver sent it.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

// ToolCall is a tool call on the wire.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// Request is what the driver asked: the conversation so far and the tools on offer.
type Request struct {
	// Provider is the wire the request came on, `openai`, `anthropic` or `bedrock`, and Key the
	// key it was sent with (its header). Project is the Bedrock project a bedrock request named
	// (anthropic-workspace-id), "" for none.
	Provider string    `json:"-"`
	Key      string    `json:"-"`
	Project  string    `json:"-"`
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Tools    []Tool    `json:"tools,omitempty"`
}

// Tool is a tool on offer.
type Tool struct {
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

// System is the frame the task was given.
func (r Request) System() string {
	for _, m := range r.Messages {
		if m.Role == "system" {
			return m.Content
		}
	}
	return ""
}

// Prompt is the task's prompt: the first user message.
func (r Request) Prompt() string {
	for _, m := range r.Messages {
		if m.Role == "user" {
			return m.Content
		}
	}
	return ""
}

// Results are the tool results the conversation holds, in order.
func (r Request) Results() []string {
	var out []string
	for _, m := range r.Messages {
		if m.Role == "tool" {
			out = append(out, m.Content)
		}
	}
	return out
}

// Offered says whether a tool of that name was on offer.
func (r Request) Offered(name string) bool {
	for _, t := range r.Tools {
		if t.Function.Name == name {
			return true
		}
	}
	return false
}

// Reply is the model's next message: text, or tool calls.
type Reply struct {
	Text  string
	Calls []Call
}

// Call is one tool call the model makes.
type Call struct {
	Name string
	Args map[string]any
}

// Say is a reply of text.
func Say(text string) Reply { return Reply{Text: text} }

// Use is a reply calling one tool.
func Use(name string, args map[string]any) Reply {
	return Reply{Calls: []Call{{Name: name, Args: args}}}
}

// Model is the scripted endpoint.
type Model struct {
	URL    string
	mu     sync.Mutex
	script func(Request) Reply
	seen   []Request
	calls  int
}

// New serves a model answering each request with script's reply. It stops with the test.
func New(t testing.TB, script func(Request) Reply) *Model {
	m := &Model{script: script}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)
	m.URL = srv.URL
	return m
}

// Seen is every request the model was sent, in order.
func (m *Model) Seen() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Request(nil), m.seen...)
}

func (m *Model) serve(w http.ResponseWriter, r *http.Request) {
	var req Request
	switch {
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Provider, req.Key = "openai", strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	case strings.HasSuffix(r.URL.Path, "/v1/messages"):
		var err error
		if req, err = fromMessages(r); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Bedrock's wire is Messages too, with its key as a bearer token.
		if key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			req.Provider, req.Key, req.Project = "bedrock", key, r.Header.Get("anthropic-workspace-id")
		}
	default:
		http.NotFound(w, r)
		return
	}
	m.mu.Lock()
	m.seen = append(m.seen, req)
	m.calls++
	n := m.calls
	script := m.script
	m.mu.Unlock()
	reply := script(req)
	var resp any
	if req.Provider != "openai" {
		resp = toMessages(reply, n)
	} else {
		msg := Message{Role: "assistant", Content: reply.Text}
		finish := "stop"
		for i, c := range reply.Calls {
			args, err := json.Marshal(c.Args)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			tc := ToolCall{ID: fmt.Sprintf("call_%d_%d", n, i), Type: "function"}
			tc.Function.Name, tc.Function.Arguments = c.Name, string(args)
			msg.ToolCalls = append(msg.ToolCalls, tc)
			finish = "tool_calls"
		}
		resp = map[string]any{"choices": []any{map[string]any{"message": msg, "finish_reason": finish}}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// block is a Messages content block, of the kinds the driver sends.
type block struct {
	Type      string         `json:"type"`
	Text      string         `json:"text,omitempty"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	ToolUseID string         `json:"tool_use_id,omitempty"`
	Content   string         `json:"content,omitempty"`
}

// fromMessages reads a Messages request as the Chat Completions request it stands for, so a
// script reads one shape whichever wire it was asked on.
func fromMessages(r *http.Request) (Request, error) {
	var in struct {
		Model    string `json:"model"`
		System   string `json:"system"`
		Messages []struct {
			Role    string  `json:"role"`
			Content []block `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return Request{}, err
	}
	req := Request{Provider: "anthropic", Key: r.Header.Get("x-api-key"), Model: in.Model}
	if in.System != "" {
		req.Messages = append(req.Messages, Message{Role: "system", Content: in.System})
	}
	for _, msg := range in.Messages {
		said := -1 // the assistant message this turn is, once it has one
		for _, b := range msg.Content {
			switch b.Type {
			case "text":
				if msg.Role == "assistant" && said >= 0 {
					req.Messages[said].Content += b.Text
					continue
				}
				req.Messages = append(req.Messages, Message{Role: msg.Role, Content: b.Text})
				if msg.Role == "assistant" {
					said = len(req.Messages) - 1
				}
			case "tool_use":
				if said < 0 {
					req.Messages = append(req.Messages, Message{Role: "assistant"})
					said = len(req.Messages) - 1
				}
				args, _ := json.Marshal(b.Input)
				tc := ToolCall{ID: b.ID, Type: "function"}
				tc.Function.Name, tc.Function.Arguments = b.Name, string(args)
				req.Messages[said].ToolCalls = append(req.Messages[said].ToolCalls, tc)
			case "tool_result":
				req.Messages = append(req.Messages, Message{Role: "tool", ToolCallID: b.ToolUseID, Content: b.Content})
			}
		}
	}
	for _, t := range in.Tools {
		var tool Tool
		tool.Function.Name = t.Name
		req.Tools = append(req.Tools, tool)
	}
	return req, nil
}

// toMessages is reply as a Messages answer.
func toMessages(reply Reply, n int) map[string]any {
	var content []block
	if reply.Text != "" {
		content = append(content, block{Type: "text", Text: reply.Text})
	}
	stop := "end_turn"
	for i, c := range reply.Calls {
		input := c.Args
		if input == nil {
			input = map[string]any{}
		}
		content = append(content, block{Type: "tool_use", ID: fmt.Sprintf("toolu_%d_%d", n, i), Name: c.Name, Input: input})
		stop = "tool_use"
	}
	return map[string]any{"type": "message", "role": "assistant", "content": content, "stop_reason": stop}
}
