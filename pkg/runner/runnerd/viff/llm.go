package viff

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.viff.dev/viff/pkg/task"
)

// THIS FILE AND anthropic.go ARE THE PLACES VIFF STILL SPEAKS JSON, deliberately. The schema below
// is OpenAI's, not viff's: it is what the remote endpoint accepts and returns, so it is not ours to
// re-render. The json: tags and encoding/json calls here are correct and must stay — a sweep that
// "finishes the tony migration" by converting them would break every model call. Everything viff
// itself defines lives in codec.
//
// OpenAI Chat Completions wire types: the openai provider's wire, served by OpenAI and by any
// OpenAI-compatible endpoint (OPENAI_BASE_URL). They are also the shape the driver keeps its
// conversation in, whichever provider it calls: the anthropic client translates them to Messages
// and back (anthropic.go).

type chatMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
	// blocks is the turn as Anthropic sent it, for an assistant turn the anthropic client
	// answered: sent back verbatim, so what the translation does not model (a thinking block and
	// its signature) survives the round trip. Never on the wire here.
	blocks []json.RawMessage
	// cut is whether a tool call of the turn was dropped, the turn having ended at its output
	// limit mid-call (the anthropic client's, fromAnthropic). Never on the wire.
	cut bool
}

type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type toolDef struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description,omitempty"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

type chatRequest struct {
	Model      string        `json:"model"`
	Messages   []chatMessage `json:"messages"`
	Tools      []toolDef     `json:"tools,omitempty"`
	ToolChoice string        `json:"tool_choice,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message      chatMessage `json:"message"`
		FinishReason string      `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// openaiClient is a zero-dependency Chat Completions client, the openai provider's. Credentials
// come from the caller (Build's LLM fields), never hardcoded.
type openaiClient struct {
	url   string
	key   string
	model string
	http  *http.Client
}

// DefaultModel is the model a provider is called with where the launch and the runner name none.
func DefaultModel(provider string) string {
	switch provider {
	case ProviderOpenAI:
		return "gpt-4o"
	case ProviderBedrock:
		return DefaultBedrockModel
	}
	return "claude-sonnet-5"
}

// clientFor builds provider's client at e from explicit creds (e.g. resolved viff config), applying
// the base-URL and model defaults for any empty value. An empty key is refused here rather than
// sent: the far side reports it as an invalid key, not as the missing configuration it is.
func clientFor(provider string, e Endpoint, model string) (completer, error) {
	if err := CheckProvider(provider); err != nil {
		return nil, err
	}
	if e.APIKey == "" {
		return nil, fmt.Errorf("no %s key (%s)", provider, KeyEnv(provider))
	}
	base := BaseURL(provider, e)
	model = cmp.Or(model, DefaultModel(provider))
	hc := &http.Client{Timeout: modelCallTimeout}
	if provider != ProviderOpenAI {
		hc.Timeout = messagesCallTimeout
	}
	switch provider {
	case ProviderAnthropic:
		return &anthropicClient{url: MessagesURL(base), model: model, http: hc, auth: keyed(e.APIKey)}, nil
	case ProviderBedrock:
		return &anthropicClient{url: MessagesURL(base), model: model, http: hc, auth: bedrockAuth(e.APIKey, e.Project)}, nil
	}
	return &openaiClient{url: base + "/chat/completions", key: e.APIKey, model: model, http: hc}, nil
}

// modelCallTimeout bounds ONE model call. It is generous because it is a backstop against a
// stalled connection, not a latency budget: a completion over a large conversation legitimately
// takes minutes, and 120s — the first guess — killed a task that had done 43 boundaries of real
// work, on one slow response. Without streaming there is no way to tell slow from stuck, so the
// number errs toward slow and the retry below covers stuck.
const modelCallTimeout = 5 * time.Minute

// messagesCallTimeout is modelCallTimeout for a Messages call (anthropic, bedrock), which is
// asked for up to anthropicMaxTokens and answers only when the whole turn is written: a turn near
// that cap, a large file written in one call, takes minutes at a model's pace (16,000 tokens at
// 30 a second is nine), and one cut off by the timeout would be asked again for the same turn and
// cut off again. The retried sequence's budget is longer by as much (retryBudget), so one call
// that stalls to this timeout is still asked again, as one on Chat Completions is.
const messagesCallTimeout = 10 * time.Minute

// transient marks a failure worth trying again: the request did not reach a decision, or the far
// side said "not now". The distinction is the whole of the retry policy — a bad key, a malformed
// request and a refused tool schema are all permanent, and retrying them spends a task's budget
// on a result that cannot change.
//
// after is how long the far side asked to be left alone, its Retry-After, and zero where it named
// no time.
type transient struct {
	err   error
	after time.Duration
}

func (t transient) Error() string { return t.err.Error() }
func (t transient) Unwrap() error { return t.err }

// answered classifies a failure the far side answered with, by its status and nothing else. 429
// and 5xx are the far side saying "not now" and "not me"; everything else is this request being
// wrong, and asking again will not fix it. What the body holds does not enter into it: a rate
// limit comes with an error object, and a gateway's 502 with a page that is not JSON, and each is
// as much "not now" as a bare status is.
func answered(resp *http.Response, err error) error {
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return transient{err: err, after: retryAfter(resp.Header.Get("Retry-After"), time.Now())}
	}
	return err
}

// retryAfter reads a Retry-After header, which is a number of seconds or an HTTP date. Absent,
// unreadable or already past is zero, and nothing is longer than maxRetryAfter: past it the
// number says "not soon" and no more, and a count of seconds large enough overflows a Duration.
func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs > int64(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		return max(0, time.Duration(secs)*time.Second)
	}
	if at, err := http.ParseTime(v); err == nil {
		return min(max(0, at.Sub(now)), maxRetryAfter)
	}
	return 0
}

const maxRetryAfter = 24 * time.Hour

func (c *openaiClient) complete(ctx context.Context, msgs []chatMessage, tools []toolDef) (chatMessage, string, error) {
	body, _ := json.Marshal(chatRequest{Model: c.model, Messages: msgs, Tools: tools, ToolChoice: "auto"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return chatMessage{}, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		// Nothing came back: a timeout, a reset, a DNS failure. None of them says the request
		// was wrong, which is what makes them worth repeating.
		return chatMessage{}, "", transient{err: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		// The answer stopped part way: a reset, or the client's timeout during the body. What
		// arrived decides nothing, whatever status came ahead of it.
		return chatMessage{}, "", transient{err: fmt.Errorf("reading the answer (http %d): %w", resp.StatusCode, err)}
	}
	var out chatResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return chatMessage{}, "", answered(resp,
			fmt.Errorf("decode (http %d): %s", resp.StatusCode, truncate(string(raw), 300)))
	}
	if out.Error != nil {
		return chatMessage{}, "", answered(resp,
			fmt.Errorf("api (http %d): %s", resp.StatusCode, out.Error.Message))
	}
	if resp.StatusCode >= 300 || len(out.Choices) == 0 {
		return chatMessage{}, "", answered(resp,
			fmt.Errorf("http %d: %s", resp.StatusCode, truncate(string(raw), 300)))
	}
	return out.Choices[0].Message, out.Choices[0].FinishReason, nil
}

// modelBackoff is how many EXTRA attempts a transient model failure gets, and the least wait
// before each. The first two cover a hiccup. The last two together outlast a minute, which is the
// window a provider counts a rate limit over: a wait shorter than the window asks again inside
// it, and is refused again. It stops there: this covers a limit and a hiccup, not an outage, and
// a task that keeps failing should fail while somebody still has the context to care.
var modelBackoff = []time.Duration{2 * time.Second, 8 * time.Second, 30 * time.Second, 60 * time.Second}

// modelWait is the wait before the retry after attempt, for a failure that asked for after.
//
// What the far side asked for is honoured only up to the schedule's longest wait: a gateway's
// 503 that names ten minutes is capped there, not waited out in full, and the schedule is
// consulted even when the far side named a time — the wait taken is the GREATER of that capped
// value and the schedule's own wait for this attempt, so a late attempt is never shortened by an
// early after.
//
// Nothing about it is exact: up to a quarter more is added on top, at random, so retries that
// queued at the same moment do not all ask again at the same moment.
func modelWait(attempt int, after time.Duration) time.Duration {
	wait := max(modelBackoff[attempt], min(after, modelBackoff[len(modelBackoff)-1]))
	return wait + time.Duration(rand.Int64N(int64(wait)/4+1))
}

// modelWaitNotice is how often a call still in flight says so on the read plane, and
// modelTotalBudget bounds the whole retried sequence.
//
// Both exist because the retry, on its own, makes a stall INVISIBLE FOR LONGER. One stuck call
// fails in five minutes; five attempts at five minutes each, and the waits between them, are
// most of half an hour in which a task emits nothing at all and cannot be told from one that
// has died. A drive watched
// exactly that and reported "it appears hung" — which was the correct reading of the evidence
// available, and is findings 6 and 7 of that drive with a new cause.
//
// So a long call announces itself while it is still going, rather than only when it fails, and
// the sequence stops asking once the budget is spent. The point of a retry is a hiccup; past a
// few minutes it is not a hiccup and somebody should be told rather than waited out.
var (
	modelWaitNotice  = 30 * time.Second
	modelTotalBudget = 8 * time.Minute
)

// retryBudget is modelTotalBudget for this driver's client: longer by as much as one call of
// the client's may run past modelCallTimeout (a Messages client's, messagesCallTimeout). The
// budget is sized so that one call stalled to its timeout is asked again, and a timeout longer
// than the budget would end the task on the first stall, unretried.
func (d *llmDriver) retryBudget() time.Duration {
	budget := modelTotalBudget
	if c, ok := d.client.(interface{ callTimeout() time.Duration }); ok {
		if extra := c.callTimeout() - modelCallTimeout; extra > 0 {
			budget += extra
		}
	}
	return budget
}

// completeWithRetry is the model call, repeated when the failure says nothing about the request.
//
// It exists because one slow response used to be terminal for the whole task. Forty-three
// boundaries of work — reads, reasoning, a finding half-written — ended on a client timeout, and
// the run was not resumable because a task's conversation lives in its driver. Against that, a
// few retries inside the budget are free.
//
// Each attempt is announced on the read plane. A run that pauses for a minute and says nothing
// is indistinguishable from one that has hung, which is the complaint findings 6 and 7 of the
// drive make about everything else.
func (d *llmDriver) completeWithRetry(ctx context.Context) (chatMessage, string, error) {
	var last error
	tries := 0
	started := time.Now()
	for attempt := 0; ; attempt++ {
		msg, finish, err := d.completeAloud(ctx)
		if err == nil {
			return msg, finish, nil
		}
		last, tries = err, attempt+1
		var t transient
		if !errors.As(err, &t) || attempt >= len(modelBackoff) {
			break
		}
		// A wait the budget cannot cover is not begun: the sequence would end in it anyway.
		wait := modelWait(attempt, t.after)
		if spent := time.Since(started); spent+wait > d.retryBudget() {
			last = fmt.Errorf("%w (giving up after %s of retrying, with the next attempt %s away: "+
				"this is not a hiccup)", err, spent.Round(time.Second), wait.Round(time.Second))
			break
		}
		note := fmt.Sprintf("the model call failed and is being retried in %s (attempt %d of %d): %v",
			wait.Round(time.Millisecond), attempt+2, len(modelBackoff)+1, err)
		fmt.Fprintf(d.log, "   ↻ %s\n", note)
		if d.emit != nil {
			d.emit(task.Event{Kind: task.EventSay, Text: note})
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			// A cancelled task must not keep asking. The cancel is the better account of why
			// this ended than the failure that was being retried.
			return chatMessage{}, "", ctx.Err()
		}
	}
	return chatMessage{}, "", fmt.Errorf("the model call failed %d time(s) and this task cannot "+
		"continue without it: %w", tries, last)
}

// completeAloud is one attempt, saying so periodically while it is still in flight.
//
// A model call is the one step of the loop that emits nothing until it is over, and it is also the
// longest. Everything else — a read, a write, a gate — puts a frame on the read plane the moment it
// happens, so silence during a call reads as death rather than as thought.
func (d *llmDriver) completeAloud(ctx context.Context) (chatMessage, string, error) {
	done := make(chan struct{})
	// The interval is read HERE rather than inside the goroutine, and that is not a style
	// preference. Nothing waits for that goroutine — `close(done)` tells it to stop but
	// establishes no ordering with anything it already did — so a read inside it is unordered
	// against every later write to the package variable. The tests shorten these to run in
	// milliseconds, so the detector sees one test's leftover ticker racing the next test's
	// setup. Reading on the caller's goroutine puts the read in the call's own order, which is
	// also what the value means: how often THIS call should announce itself, decided when it
	// starts rather than whenever the goroutine happens to be scheduled.
	every := modelWaitNotice
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		started := time.Now()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				note := fmt.Sprintf("still waiting on the model (%s)",
					time.Since(started).Round(time.Second))
				fmt.Fprintf(d.log, "   … %s\n", note)
				if d.emit != nil {
					d.emit(task.Event{Kind: task.EventSay, Text: note})
				}
			}
		}
	}()
	msg, finish, err := d.client.complete(ctx, d.messages, d.tools)
	close(done)
	return msg, finish, err
}

// llmDriver adapts the model's turn-based tool calling onto the task loop's
// one-boundary-at-a-time Driver: a model turn can emit several tool calls, so it
// dispatches them FIFO and only requests the next model turn once all their
// results are collected. A gate-DENIED action is fed back as a tool error, which
// the model sees and re-plans around — the gate steering a real agent.
// completer is the model-call seam (satisfied by *openaiClient and *anthropicClient) — an interface so
// the driver can be unit-tested with a fake.
type completer interface {
	complete(ctx context.Context, msgs []chatMessage, tools []toolDef) (chatMessage, string, error)
}

// maxCutTurns is how many turns running may end at the output limit mid-call before the task
// fails; cutNotice is what the model is told of one.
const (
	maxCutTurns = 3
	cutNotice   = "Your last turn reached its output limit in the middle of a tool call, so that call was NOT run. " +
		"Make the call again in smaller parts: write a large file in several calls, each well under the limit."
)

type llmDriver struct {
	// cuts is how many turns running ended at the output limit mid-call (maxCutTurns).
	cuts     int
	client   completer
	tools    []toolDef
	messages []chatMessage
	// answer is the model's last words, so far: what Result reports, under its own lock since
	// a snapshot reads it while the run goes on.
	answer  string
	amu     sync.Mutex
	pending []toolCall
	idx     int
	last    *toolCall
	started bool
	frame   string // system prompt; empty is legal (a driver built without one)
	prompt  string
	log     io.Writer
	emit    func(task.Event) // publish narration onto the task read plane; nil = log only
	folding []chatMessage    // messages waiting to land, folded in before the next model turn
	ended   bool             // the model ended the RUN (yield done), not merely its turn
}

// Ended reports whether the model ended the run itself. In a conversation the loop hands the
// person the turn whenever the model stops talking; `yield done` is the model saying there is
// nothing more to talk about, and this is how the loop can tell.
func (d *llmDriver) Ended() bool { return d.ended }

func (d *llmDriver) Next(ctx context.Context, prev task.StepResult) (task.ToolUse, bool, error) {
	if d.last != nil { // record the result of the tool call we dispatched last
		d.messages = append(d.messages, chatMessage{
			Role: "tool", ToolCallID: d.last.ID, Name: d.last.Function.Name,
			Content: resultContent(prev),
		})
		d.last = nil
	}
	for {
		if d.idx < len(d.pending) { // dispatch the next buffered tool call
			tc := d.pending[d.idx]
			d.idx++
			// `fail` is a TERMINAL tool: it is not dispatched to the executor, it ends the
			// loop with an error, which is the task's Failed path (the same one failDriver
			// takes). Without it the model has no structural way to distinguish "I did it"
			// from "I could not" — the loop below ends on "no more tool calls" either way — so
			// a task that could not open the file it was asked to review completes as
			// `done` with prose explaining the failure. A tool call is a discrete branch the
			// model must choose, which is a far better signal than hoping prose gets read.
			//
			// It raises the floor; it is not a guarantee. A model can still stop without
			// calling it. What does not depend on the model's honesty is the charter naming
			// what it expects (see the deref in internal/trigger/refs/deref.go): an agent that failed
			// cannot produce the value, so the firing fails whether or not it admitted
			// anything.
			if tc.Function.Name == yieldTool {
				return d.yield(tc)
			}
			d.last = &tc
			return toToolUse(tc), true, nil
		}
		if !d.started {
			d.started = true
			// The frame is per-driver, not a package constant: it is what the launch (or,
			// failing that, defaultFrame) says this agent's task is to be read in. An empty
			// frame sends no system message at all rather than an empty one — a blank
			// system turn is a claim about the agent's standing instructions, and "none"
			// is the honest wire form of having none.
			if d.frame != "" {
				d.messages = append(d.messages, chatMessage{Role: "system", Content: d.frame})
			}
			d.messages = append(d.messages, chatMessage{Role: "user", Content: d.prompt})
		}
		if len(d.folding) > 0 { // conversation lands here — tool calls drained, results already appended
			d.messages = append(d.messages, d.folding...)
			d.folding = nil
		}
		msg, finish, err := d.completeWithRetry(ctx)
		if err != nil {
			return task.ToolUse{}, false, err
		}
		d.messages = append(d.messages, msg)
		if c := strings.TrimSpace(msg.Content); c != "" {
			d.amu.Lock()
			d.answer = msg.Content
			d.amu.Unlock()
			fmt.Fprintf(d.log, "\n🗣  said %d characters\n", len(c)) // the words are the task's: on its read plane, not this log
			if d.emit != nil {                                      // put the agent's words on the read plane (attach sees them)
				d.emit(task.Event{Kind: task.EventSay, Text: c})
			}
		}
		// A TURN CUT OFF MID-CALL IS NOT THE MODEL STOPPING. The turn reached its output limit
		// with a tool call half written (a large file, say): the call is not run, and to end
		// here would report a task done whose work was never done. The model is told, and
		// asked again; one that keeps running into the limit fails the task.
		if finish == "length" && (msg.cut || len(msg.ToolCalls) > 0) {
			if d.cuts++; d.cuts > maxCutTurns {
				return task.ToolUse{}, false, fmt.Errorf("the model's turn ended at its output limit in the middle of a tool call, %d times running: the call is too large for one turn", d.cuts)
			}
			last := &d.messages[len(d.messages)-1]
			last.ToolCalls = nil // half a call, and one left unanswered is refused at the next turn
			if strings.TrimSpace(last.Content) == "" && len(last.blocks) == 0 {
				d.messages = d.messages[:len(d.messages)-1] // a turn of nothing is not sent back
			}
			d.messages = append(d.messages, chatMessage{Role: "user", Content: cutNotice})
			fmt.Fprintf(d.log, "\n✂️  the turn ended at its output limit mid-call; asked again\n")
			continue
		}
		d.cuts = 0
		if finish != "tool_calls" || len(msg.ToolCalls) == 0 {
			// The model has stopped talking, which is the only way it can stop, and that is
			// ALL this reports. Whether the TASK is finished is a different question, and it
			// is not the driver's: with a child still working, "the model stopped" means "it
			// is waiting". The answer contract used to be checked right here, which is why it
			// could certify a draft written while a child was still editing the tree it
			// described. The loop now asks when the input has actually gone quiet
			// (task.AnswerCheck), and a repair comes back through the same channel every
			// other message into this conversation does.
			return task.ToolUse{}, false, nil
		}
		d.pending = msg.ToolCalls
		d.idx = 0
	}
}

// Fold buffers messages as user turns (implements task.Conversation). They land at the next
// model turn, after any in-flight tool calls and their results — so the message sequence stays
// valid (never a user message between an assistant tool_calls and its tool results).
//
// Whose words these are is not this driver's business: an operator, a finished child, a
// resolver, or the runtime asking for a repair all arrive here, and the read plane is where
// they stay told apart.
func (d *llmDriver) Fold(messages []string) {
	for _, m := range messages {
		d.folding = append(d.folding, chatMessage{Role: "user", Content: m})
	}
}

func toToolUse(tc toolCall) task.ToolUse {
	var args map[string]any
	if tc.Function.Arguments != "" {
		_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
	}
	tu := task.ToolUse{Name: tc.Function.Name, Input: args}
	if tc.Function.Name == "call_agent" { // a delegation: agent.call-sub-agent, then an async sub-agent
		agent, _ := args["agent"].(string)
		prompt, _ := args["prompt"].(string)
		tu.CallAgent = &task.CallAgentRequest{Agent: agent, Prompt: prompt}
	}
	return tu
}

// Result implements task.Resulter — the driver's last assistant message, folded into the
// parent when this (sub-)task completes, and on the snapshot while it runs.
func (d *llmDriver) Result() string {
	d.amu.Lock()
	defer d.amu.Unlock()
	return d.answer
}

func resultContent(prev task.StepResult) string {
	switch {
	case prev.Blocked:
		// DENIED, and NOT "by supervisor gate". The gate is one thing that refuses an action
		// and it stopped being the only one the moment a runtime's tool could reach an
		// authority outside the viff instance — a remote enforcing its own rules about its own history
		// refuses, and telling the model a supervisor did it names the wrong party and points
		// its next attempt at the wrong repair. The reason says who; the word stays, because
		// the frame is written against it.
		return "DENIED: " + prev.Note +
			". Do not retry this exact action; choose a different approach or explain why you cannot proceed."
	case prev.Err != nil:
		return "ERROR: " + prev.Err.Error()
	case prev.Output == "":
		return "(ok)"
	default:
		return prev.Output
	}
}

// selectTools returns the tool definitions to offer: all of them when only is empty, else
// exactly the ones named — plus yieldTool, always.
//
// fail is not optional because the loop's contract depends on it. It is the only structural
// way an agent can say "I could not": a driver that simply stops is read as SUCCESS by
// everything downstream, so a launch that withheld fail would turn every failure into a
// completed task with an excuse in its result. A charter reading `result` is exactly
// the caller that cannot afford that.
//
// An unknown name is an error rather than a skip. Quietly offering fewer tools than the
// charter asked for is the failure mode this change exists to remove: a field that reads
// back as written and does something else.
func selectTools(only []string, extra []Tool) ([]toolDef, error) {
	all := toolDefs()
	for _, t := range extra {
		// A runtime's own tool is offered on exactly the terms the built-in ones are: it can be
		// narrowed away by a launch's tools, it is described in the derived frame, and its
		// name has to be one somebody can write. Appended rather than merged, so a runtime
		// cannot quietly replace `run_bash` with something of its own.
		var td toolDef
		td.Type = "function"
		td.Function.Name = t.Name
		td.Function.Description = t.Description
		td.Function.Parameters = map[string]any{
			"type": "object", "properties": t.Params, "required": t.Required,
		}
		all = append(all, td)
	}
	if len(only) == 0 {
		return all, nil
	}
	byName := make(map[string]toolDef, len(all))
	for _, td := range all {
		byName[td.Function.Name] = td
	}
	var out []toolDef
	seen := map[string]bool{}
	for _, n := range only {
		td, ok := byName[n]
		if !ok {
			return nil, fmt.Errorf("no such tool %q (have %s)", n, strings.Join(toolNames(all), ", "))
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, td)
		}
	}
	// yield is not optional, and is the one tool that never was. It carries the only
	// structural way to say "I could not", which everything downstream depends on — a task that
	// merely stops reads as success — and now also the only way to wait. A launch that withheld
	// it would turn every failure into a completed task with an excuse, and every wait into
	// whatever the model could improvise.
	if !seen[yieldTool] {
		out = append(out, byName[yieldTool])
	}
	return out, nil
}

// toolNames lists what is on offer, in order — used by the frame, so the prompt cannot name
// a tool the request does not actually carry.
func toolNames(tds []toolDef) []string {
	out := make([]string, 0, len(tds))
	for _, td := range tds {
		out = append(out, td.Function.Name)
	}
	return out
}

func toolDefs() []toolDef {
	s := map[string]any{"type": "string"}
	mk := func(name, desc string, props map[string]any, req []string) toolDef {
		var t toolDef
		t.Type = "function"
		t.Function.Name = name
		t.Function.Description = desc
		t.Function.Parameters = map[string]any{"type": "object", "properties": props, "required": req}
		return t
	}
	return []toolDef{
		mk("read_file", "Read a UTF-8 text file within the working directory.",
			map[string]any{"path": s}, []string{"path"}),
		mk("list_dir", "List directory entries within the working directory.",
			map[string]any{"path": s}, []string{"path"}),
		mk("write_file", "Create or overwrite a text file within the working directory.",
			map[string]any{"path": s, "content": s}, []string{"path", "content"}),
		mk("run_bash", "Run a bash command in the working directory; returns combined stdout/stderr.",
			map[string]any{"command": s}, []string{"command"}),
		// HOW TO WAIT is half of this description, and it has now been got wrong twice in
		// opposite directions.
		//
		// The loop joins children only when a turn ENDS, so ending the turn is the correct way
		// to wait and a free one: it blocks in Go, costs no tokens, and the model is called
		// again the moment a child reports. Told only that a result "comes back when it
		// finishes", a model reached for the wait it could see — `run_bash {command: "sleep
		// 120"}` — and paid a round trip per poll to learn nothing (git-issue
		// 91r674qzh12ks35vfnn0: eighteen minutes, twenty-five boundaries, mostly asleep).
		//
		// So this said "END YOUR TURN: say what you are waiting for and stop, without calling a
		// tool", and a drive watched a model do the first half and not the second — narrating
		// "Still waiting for server_go_reviewer and test_go_reviewer" at every boundary while
		// spawning `noop`, `noop2` … `noop10` to fill them. A turn carries content AND tool
		// calls, so "say it and stop" asks for a thing the model has no way to commit to, and
		// waiting stayed the one thing it wanted with no verb for it.
		//
		// Hence `wait` below, and this description points at it rather than describing a
		// discipline. Advice that has failed twice is not advice that needs stating a third
		// time.
		mk("call_agent", "Delegate a self-contained subtask to a sub-agent that runs concurrently. "+
			"Give a short agent name and a full prompt describing the task. Use for independent "+
			"subtasks you can run in parallel. TO WAIT FOR THEIR RESULTS, call "+yieldTool+" with "+
			"reason \""+yieldWaiting+"\" — that is what it is for, and it is free. Never poll: not "+
			"with sleep, and not by delegating filler work. A turn that is still running is a turn "+
			"whose sub-agents cannot report to you, so anything you do to pass the time delays the "+
			"results rather than waiting for them.",
			map[string]any{"agent": s, "prompt": s}, []string{"agent", "prompt"}),
		// ONE verb for every way a turn can end, because the model had none and kept building
		// them out of whatever was to hand. The reason is enumerated rather than free text: it
		// is the difference between failing and pausing, and a field a model can waffle into is
		// how a terminal tool became a scratchpad.
		mk(yieldTool, "Hand control back to the loop that is running you. This ENDS YOUR TURN — "+
			"the only way to do that deliberately — and says why, which decides what happens next:\n"+
			"  \""+yieldWaiting+"\": you have delegated work and have nothing to do until it comes "+
			"back. Costs nothing and takes no time from your sub-agents; you are called again the "+
			"moment one reports, with its result. This is the ONLY way to wait. Do not sleep, do "+
			"not re-run commands to pass the time, and do not delegate filler work — all of those "+
			"keep your turn running, which is what stops a result from reaching you.\n"+
			"  \""+yieldDone+"\": the work is finished and your last message is the answer.\n"+
			"  \""+yieldCannot+"\": you could NOT do it — a file you needed was missing, a command "+
			"failed, the request was impossible. Say why in `note`. This is the only reason that "+
			"fails the task, and it must be this call: simply stopping is read as SUCCESS by "+
			"everything downstream, so an explanation in your final message is not enough.",
			map[string]any{
				"reason": map[string]any{"type": "string",
					"enum":        []string{yieldWaiting, yieldDone, yieldCannot},
					"description": "why control is being handed back"},
				"note": map[string]any{"type": "string",
					"description": "for " + yieldCannot + ", what went wrong"},
			}, []string{"reason"}),
	}
}

// yieldTool is the one thing a model could not previously say: HAND CONTROL BACK.
//
// It had exits and no verb for them. "I am done" was implicit — stop emitting tool calls — and
// worked. "I could not" was `fail`. "I am waiting for my sub-agents" was nothing at all, and a
// model with nothing to say and no way to say it reaches for whatever is to hand: first
// `run_bash sleep 120`, then eleven sub-agents called `noop`, and once for `fail` itself, with
// the reason "placeholder - not actually failing, retracting" — a terminal tool used as a
// scratchpad, discarding a review whose children had both reported clean.
//
// Both are the same defect. Naming the mechanism rather than one of its uses is what stops the
// model approximating it: yielding is a thing it can now DO, so it does not have to build one
// out of a sleep, a sub-agent, or a failure.
const yieldTool = "yield"

// Why a turn is being handed back. Only `cannot` fails the run — see yield for why the
// unrecognised case deliberately does not.
const (
	yieldWaiting = "waiting"
	yieldDone    = "done"
	yieldCannot  = "cannot"
)

// yieldHint is how the answer contract's repair tells a model to give up honestly, rather than
// inventing a value to satisfy a shape. It is a phrase rather than a bare tool name because the
// tool needs its argument to mean anything.
const yieldHint = yieldTool + ` with reason "` + yieldCannot + `"`

// yield hands the turn back, and decides only one thing: whether that is a failure.
//
// `cannot` is the sole failing reason, and it must be said EXPLICITLY. The two ways to get this
// wrong are opposite and both have been paid for: treat an unrecognised reason as failure and a
// model experimenting discards finished work (the `fail`-as-scratchpad run); treat a failure as
// an ordinary stop and a task that could not do its job reports `done` with an excuse in its
// result, which is the floor `fail` was introduced to raise.
//
// So the reason is enumerated in the schema, `cannot` is the only failing value, and anything
// unrecognised yields with the misunderstanding written into the tool result. The model gets
// another turn either way: it can yield properly or produce its answer, and nothing is silently
// discarded or silently declared a success. As `fail` always did, this raises the floor without
// claiming to be a guarantee — a model can still simply stop.
func (d *llmDriver) yield(tc toolCall) (task.ToolUse, bool, error) {
	reason, note := yieldArgs(tc)
	if reason == yieldCannot {
		if note == "" {
			note = "the agent yielded as unable to continue without giving a reason"
		}
		return task.ToolUse{}, false, errors.New(note)
	}
	said := "Control is back with the loop."
	switch reason {
	case yieldWaiting:
		said += " You will be called again as soon as a sub-agent reports, with its result."
	case yieldDone:
		d.ended = true
		said += " Your last message stands as this task's answer."
	default:
		said += fmt.Sprintf(" (Reason %q is not one of %q, %q or %q. If you could not complete "+
			"the task, say so with %s — stopping is otherwise read as success.)",
			reason, yieldWaiting, yieldDone, yieldCannot, yieldHint)
	}
	d.messages = append(d.messages, chatMessage{
		Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: said,
	})
	// Said on the read plane, because a yield is otherwise INVISIBLE there. The polling it
	// replaces was at least legible — a watcher saw exec frames going past — and a boundary
	// with nothing in it reads as a task that has stopped. That is the complaint the model-call
	// notice exists to answer, arriving by a second route, and the fix is the same: a task that
	// is deliberately quiet should say so rather than only look it.
	note = strings.TrimSpace(note)
	line := "yielded (" + reason + ")"
	if note != "" {
		line += ": " + note
	}
	fmt.Fprintf(d.log, "   … yielded (%s)\n", reason) // the note is the model's words: the read plane has it
	if d.emit != nil {
		d.emit(task.Event{Kind: task.EventSay, Text: line})
	}
	return task.ToolUse{}, false, nil
}

// yieldArgs reads the call's arguments, tolerating a model that sent none: an unparseable yield
// is still a yield, and must not be swallowed into something else because the JSON was bad.
func yieldArgs(tc toolCall) (reason, note string) {
	var args struct {
		Reason string `json:"reason"`
		Note   string `json:"note"`
	}
	if tc.Function.Arguments != "" {
		_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
	}
	return strings.TrimSpace(args.Reason), strings.TrimSpace(args.Note)
}
