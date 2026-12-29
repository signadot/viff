package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	viffio "go.viff.dev/viff/pkg/io"
)

// The Slack Web API, as much of it as a reflection and the out half need.
//
// encoding/json rather than codec, and this file is on scripts/check-json.sh's allowlist for
// the reason pkg/runner/runnerd/viff/llm.go is: this is somebody else's wire format.
// viff renders in tony; Slack does not, and re-rendering its schema through codec would buy
// nothing but a second place for it to be wrong.
//
// Hand-rolled rather than slack-go, which is the same call the tree already made for the
// OpenAI schema. What is needed is ten methods and a handful of structs; a client library would
// bring a retry policy, an events framework and a bot toolkit, and the one thing a connector
// must be is small enough to read.

// APIBase is where the Web API lives. Overridable so a test can point at an httptest server.
const APIBase = "https://slack.com/api"

type api struct {
	token string
	base  string
	cl    *http.Client
}

// envelope is the part of every Slack response that says whether it is an answer.
//
// THE TRAP THIS FILE EXISTS TO AVOID: Slack answers a refused call with HTTP 200 and
// `{"ok": false, "error": "…"}`. A client that checked the status and decoded the rest would
// read a permission failure as a workspace with no channels in it — and an empty reflection
// carrying covers is a legitimate instruction to tombstone everything under them. So `ok` is
// checked on every call, in one place, and nothing here can forget to.
type envelope struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
	Meta  struct {
		NextCursor string `json:"next_cursor"`
	} `json:"response_metadata"`
}

func (e envelope) err() error {
	if e.OK {
		return nil
	}
	if e.Error == "" {
		return fmt.Errorf("slack: refused, with no reason given")
	}
	err := fmt.Errorf("slack: %s", e.Error)
	if transientCodes[e.Error] {
		return err
	}
	// A REFUSAL: asked the same way, Slack says the same thing (viffio.Permanent).
	return viffio.Permanent(err)
}

// transientCodes are the refusals Slack names that fix themselves, and are asked again. Every
// other `error` is about what was asked, or the credential it was asked with, and asking again
// the same way gets the same answer.
var transientCodes = map[string]bool{
	"ratelimited": true, "internal_error": true, "fatal_error": true,
	"service_unavailable": true, "request_timeout": true,
}

func (e envelope) cursor() string { return e.Meta.NextCursor }

// answer is what call() needs of a response type: whether Slack said yes, and where the next
// page is.
type answer interface {
	err() error
	cursor() string
}

// call issues one Web API request and decodes it, treating every way it can fail as an error.
func (a *api) call(ctx context.Context, method string, params url.Values, out answer) error {
	u := a.base + "/" + method
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	return a.do(req, method, out)
}

// post issues one Web API call whose arguments are a JSON body: the writes, which Slack takes as
// POST, and whose text should not ride in a URL.
func (a *api) post(ctx context.Context, method string, args any, out answer) error {
	b, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/"+method, strings.NewReader(string(b)))
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	return a.do(req, method, out)
}

// do sends a request and decodes the answer, treating every way it can fail as an error.
func (a *api) do(req *http.Request, method string, out answer) error {
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.cl.Do(req)
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	// A 429 is the one status worth naming: it is the answer a source gets for asking too
	// often, it fixes itself, and reading it as anything else would send an operator looking
	// at scopes. See viffio.Throttle for the side that prevents it.
	if resp.StatusCode == http.StatusTooManyRequests {
		return fmt.Errorf("slack %s: rate limited (retry after %s)", method,
			resp.Header.Get("Retry-After"))
	}
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("slack %s: %s", method, resp.Status)
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout {
			return viffio.Permanent(err) // a 4xx is not asked again; a 429 is answered above
		}
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("slack %s: undecodable answer: %w", method, err)
	}
	return out.err()
}

// paged runs a cursor-paged method to exhaustion, calling take for each page.
//
// To EXHAUSTION rather than to a first page, because a partial list under a complete cover is
// how a reflection tombstones what it merely failed to read. The cap is a runaway guard, and
// hitting it is an error for the same reason.
func (a *api) paged(ctx context.Context, method string, params url.Values, out answer, take func()) error {
	const maxPages = 50
	q := url.Values{}
	for k, v := range params {
		q[k] = v
	}
	for page := 0; ; page++ {
		if page == maxPages {
			return fmt.Errorf("slack %s: more than %d pages — narrow what this source "+
				"reflects rather than reflecting a slice it cannot answer completely for",
				method, maxPages)
		}
		if err := a.call(ctx, method, q, out); err != nil {
			return err
		}
		take()
		next := out.cursor()
		if next == "" {
			return nil
		}
		q.Set("cursor", next)
	}
}

// ── the shapes, and only the fields a reflection carries ─────────────────────

type textValue struct {
	Value string `json:"value"`
}

type channel struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	IsPrivate  bool      `json:"is_private"`
	IsArchived bool      `json:"is_archived"`
	IsGeneral  bool      `json:"is_general"`
	NumMembers int       `json:"num_members"`
	Created    int64     `json:"created"`
	Topic      textValue `json:"topic"`
	Purpose    textValue `json:"purpose"`
}

type reaction struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type message struct {
	Type       string     `json:"type"`
	Subtype    string     `json:"subtype"`
	TS         string     `json:"ts"`
	ThreadTS   string     `json:"thread_ts"`
	User       string     `json:"user"`
	BotID      string     `json:"bot_id"`
	Username   string     `json:"username"`
	Text       string     `json:"text"`
	ReplyCount int        `json:"reply_count"`
	Reactions  []reaction `json:"reactions"`
	Edited     *struct {
		TS   string `json:"ts"`
		User string `json:"user"`
	} `json:"edited"`
}

type user struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RealName string `json:"real_name"`
	Deleted  bool   `json:"deleted"`
	IsBot    bool   `json:"is_bot"`
	IsAdmin  bool   `json:"is_admin"`
	TZ       string `json:"tz"`
	Profile  struct {
		Email       string `json:"email"`
		Title       string `json:"title"`
		DisplayName string `json:"display_name"`
	} `json:"profile"`
}

// ── the reflection's six calls ──────────────────────────────────────────────

// Identity is what a token turns out to be — the answer to auth.test.
type Identity struct {
	Team   string `json:"team"`
	TeamID string `json:"team_id"`
	URL    string `json:"url"`
	User   string `json:"user"`
	UserID string `json:"user_id"`
	BotID  string `json:"bot_id"`
}

type authTestResp struct {
	envelope
	Identity
}

// authTest asks who this token is. It is the cheapest call with an answer, so it doubles as
// the startup check: a bad token fails the task rather than every reflect.
func (a *api) authTest(ctx context.Context) (Identity, error) {
	var r authTestResp
	if err := a.call(ctx, "auth.test", nil, &r); err != nil {
		return Identity{}, err
	}
	return r.Identity, nil
}

// ── the out half's four: open a DM, post, update, and ask for a permalink ──────

type openResp struct {
	envelope
	Channel struct {
		ID string `json:"id"`
	} `json:"channel"`
}

// openDM answers the DM channel with one person (`im:write`), opening it if it is not open yet.
// Opening an open one answers the same channel, so it is safe on every post.
func (a *api) openDM(ctx context.Context, userID string) (string, error) {
	var r openResp
	if err := a.post(ctx, "conversations.open", map[string]any{"users": userID}, &r); err != nil {
		return "", err
	}
	if r.Channel.ID == "" {
		return "", fmt.Errorf("slack conversations.open: answered no channel for %s", userID)
	}
	return r.Channel.ID, nil
}

type postResp struct {
	envelope
	Channel string `json:"channel"`
	TS      string `json:"ts"`
}

// postMessage says text in channel (`chat:write`) and answers where it landed: the channel Slack
// names and the message's ts, which is what an update needs. In a thread when thread names one,
// which is how an answer's receipt lands beside the question it answered.
//
// TEXT, AND BLOCKS BESIDE IT WHERE THERE ARE ANY. A message with blocks has both: the blocks are
// what the Slack window draws, and the text is what a phone's notification and a client that draws
// no blocks show. So the text is always whole enough to answer by (out.go,
// layout), and blocks are added only where a message asks something a button can answer.
func (a *api) postMessage(ctx context.Context, channel, thread, text string, blocks []block) (string, string, error) {
	var r postResp
	if len(blocks) == 0 {
		text, blocks = long(text)
	}
	args := map[string]any{"channel": channel, "text": text}
	if thread != "" {
		args["thread_ts"] = thread
	}
	if len(blocks) > 0 {
		args["blocks"] = blocks
	}
	// Slack fetches a link to unfurl it, and a card's links may be a model's.
	if slices.ContainsFunc(blocks, func(b block) bool { return b.ready != nil }) {
		args["unfurl_links"], args["unfurl_media"] = false, false
	}
	if err := a.post(ctx, "chat.postMessage", args, &r); err != nil {
		return "", "", err
	}
	if r.TS == "" {
		return "", "", fmt.Errorf("slack chat.postMessage: answered no ts")
	}
	if r.Channel == "" {
		r.Channel = channel
	}
	return r.Channel, r.TS, nil
}

// updateMessage replaces the message at ts in channel (`chat:write`): its text, and its blocks
// where it has any. An update with text and no blocks puts one block of Slack's own in place of
// the blocks the message had (tried), so a message drawn with blocks is redrawn with them, a
// settled question's included.
func (a *api) updateMessage(ctx context.Context, channel, ts, text string, blocks []block) error {
	var r envelope
	args := map[string]any{"channel": channel, "ts": ts, "text": text}
	if len(blocks) > 0 {
		args["blocks"] = blocks
	}
	return a.post(ctx, "chat.update", args, &r)
}

type permalinkResp struct {
	envelope
	Permalink string `json:"permalink"`
}

// permalink is the message's link, for a reader who wants to go and look.
func (a *api) permalink(ctx context.Context, channel, ts string) (string, error) {
	var r permalinkResp
	q := url.Values{"channel": {channel}, "message_ts": {ts}}
	if err := a.call(ctx, "chat.getPermalink", q, &r); err != nil {
		return "", err
	}
	return r.Permalink, nil
}

type conversationsResp struct {
	envelope
	Channels []channel `json:"channels"`
}

// conversations lists the channels the bot is a member of.
//
// users.conversations rather than conversations.list, and the difference is honesty about
// permission: a bot can enumerate public channels it has never been invited to, and can read
// the history of none of them. Reflecting a channel whose messages will always be missing
// would put an entity in the viff instance that no trigger can ever say anything true about. So the
// membership IS the configuration — invite the bot to what you want reflected.
func (a *api) conversations(ctx context.Context) ([]channel, error) {
	var out []channel
	var r conversationsResp
	params := url.Values{
		"types":            {"public_channel,private_channel"},
		"limit":            {"200"},
		"exclude_archived": {"false"},
	}
	err := a.paged(ctx, "users.conversations", params, &r, func() {
		out = append(out, r.Channels...)
		r.Channels = nil
	})
	return out, err
}

type conversationsInfoResp struct {
	envelope
	Channel channel `json:"channel"`
}

// conversationInfo reads one channel, which is what a targeted pass needs instead of the list.
func (a *api) conversationInfo(ctx context.Context, id string) (channel, error) {
	var r conversationsInfoResp
	err := a.call(ctx, "conversations.info", url.Values{"channel": {id}}, &r)
	return r.Channel, err
}

type historyResp struct {
	envelope
	Messages []message `json:"messages"`
}

// history reads the last `limit` messages of a channel — the bounded tip window.
func (a *api) history(ctx context.Context, id string, limit int) ([]message, error) {
	var r historyResp
	err := a.call(ctx, "conversations.history", url.Values{
		"channel": {id},
		"limit":   {fmt.Sprint(limit)},
	}, &r)
	return r.Messages, err
}

// replies reads a thread, parent first. The parent comes back in the list and is dropped by
// the caller, which already has it.
func (a *api) replies(ctx context.Context, id, ts string, limit int) ([]message, error) {
	var r historyResp
	err := a.call(ctx, "conversations.replies", url.Values{
		"channel": {id},
		"ts":      {ts},
		"limit":   {fmt.Sprint(limit)},
	}, &r)
	return r.Messages, err
}

type usersResp struct {
	envelope
	Members []user `json:"members"`
}

// users lists the workspace's members.
func (a *api) users(ctx context.Context) ([]user, error) {
	var out []user
	var r usersResp
	err := a.paged(ctx, "users.list", url.Values{"limit": {"200"}}, &r, func() {
		out = append(out, r.Members...)
		r.Members = nil
	})
	return out, err
}

// ── the click's calls: who clicked, the socket to hear it on, the dialog and the reply ───

type userInfoResp struct {
	envelope
	User user `json:"user"`
}

// userEmail is the email of the person with id userID (`users:read.email`): how a click in Slack
// becomes a principal in the viff.
func (a *api) userEmail(ctx context.Context, userID string) (string, error) {
	var r userInfoResp
	if err := a.call(ctx, "users.info", url.Values{"user": {userID}}, &r); err != nil {
		return "", err
	}
	if r.User.Profile.Email == "" {
		return "", fmt.Errorf("slack users.info: %s has no email this app may read", userID)
	}
	return r.User.Profile.Email, nil
}

// userName is how Slack shows the person with id userID (`users:read`): their display name, or
// failing that their name. It is how a mention in typed words becomes `@name` on its way to viff.
func (a *api) userName(ctx context.Context, userID string) (string, error) {
	var r userInfoResp
	if err := a.call(ctx, "users.info", url.Values{"user": {userID}}, &r); err != nil {
		return "", err
	}
	for _, n := range []string{r.User.Profile.DisplayName, r.User.Name, r.User.RealName} {
		if n != "" {
			return n, nil
		}
	}
	return "", fmt.Errorf("slack users.info: %s has no name", userID)
}

// viewsOpen opens a dialog (a modal) for the person whose click gave trigger. A trigger opens
// one dialog and no more (`exchanged_trigger_id`), within three seconds of the click. It needs
// no scope.
func (a *api) viewsOpen(ctx context.Context, trigger string, view any) error {
	var r envelope
	return a.post(ctx, "views.open", map[string]any{"trigger_id": trigger, "view": view}, &r)
}

// lookupByEmail is the Slack user with this email (`users:read.email`): how a person viff knows
// as `user:<email>` becomes somebody Slack can be told something.
//
// THE JOIN IS SLACK'S, not a table this program keeps. The reflection already writes every user's
// email (slack.<ws>.user.*), and reading it back would be a second source of truth that is stale
// exactly when somebody has just changed their address — which is the moment a gate goes to the
// wrong person.
func (a *api) lookupByEmail(ctx context.Context, email string) (string, error) {
	var r userInfoResp
	if err := a.call(ctx, "users.lookupByEmail", url.Values{"email": {email}}, &r); err != nil {
		// The address in the message, because Slack's own refusal does not carry it and
		// "users_not_found" on a status tells a reader nothing about WHO was not found.
		return "", fmt.Errorf("%s: %w", email, err)
	}
	if r.User.ID == "" {
		return "", fmt.Errorf("slack users.lookupByEmail: nobody in this workspace has %s", email)
	}
	return r.User.ID, nil
}

type connectionsResp struct {
	envelope
	URL string `json:"url"`
}

// connectionsOpen asks for a Socket Mode url. It is called on an api holding the APP-level token
// (`xapp-…`, `connections:write`), not the bot's.
func (a *api) connectionsOpen(ctx context.Context) (string, error) {
	var r connectionsResp
	if err := a.post(ctx, "apps.connections.open", map[string]any{}, &r); err != nil {
		return "", err
	}
	if r.URL == "" {
		return "", fmt.Errorf("slack apps.connections.open: answered no url")
	}
	return r.URL, nil
}

// ephemeral says text in channel to one person and to nobody else (`chat:write`), in a thread when
// thread names one. What somebody needs to hear about their own message — that it answered
// nothing, that they may not answer this — rather than what the channel needs to see.
func (a *api) ephemeral(ctx context.Context, channel, thread, user, text string) error {
	var r envelope
	text, blocks := long(text)
	args := map[string]any{"channel": channel, "user": user, "text": text}
	if thread != "" {
		args["thread_ts"] = thread
	}
	if len(blocks) > 0 {
		args["blocks"] = blocks
	}
	return a.post(ctx, "chat.postEphemeral", args, &r)
}

// long is a text past what Slack keeps in one message, as sections that carry all of it and the
// text cut to fit beside them; a text that fits is itself, and no blocks. SLACK SPLITS A LONGER
// TEXT INTO SEVERAL MESSAGES ITSELF, AND NOT WHERE IT IS SAFE TO (tried: a refusal giving back
// 3000 characters of `&` and `<` was split inside an `&amp;`, and read `&&am` and `p;` at the
// seam). The sections are cut where a section may be (sections), and a text beyond 50 of them
// keeps its first 50.
func long(text string) (string, []block) {
	if slackLen(text) <= textMax {
		return text, nil
	}
	var blocks []block
	for _, s := range sections(text) {
		if len(blocks) == blocksMax {
			break
		}
		blocks = append(blocks, block{Type: "section", Text: mrkdwn(s)})
	}
	return cutClosed(text, textMax), blocks
}

// respond answers a slash command through its response_url, to the person who typed it alone.
// No token: the url is the credential, and it stands for a few minutes.
func (a *api) respond(ctx context.Context, responseURL, text string) error {
	body, err := json.Marshal(map[string]string{"response_type": "ephemeral", "text": text})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, responseURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.cl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("response_url answered %s", resp.Status)
	}
	return nil
}

// newAPI builds the client. Its own http.Client, never http.DefaultClient, so the timeout
// below bounds this source's calls and nobody else's.
func newAPI(token, base string, cl *http.Client) *api {
	if base == "" {
		base = APIBase
	}
	if cl == nil {
		cl = &http.Client{Timeout: 30 * time.Second}
	}
	return &api{token: token, base: strings.TrimRight(base, "/"), cl: cl}
}
