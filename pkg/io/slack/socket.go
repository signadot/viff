package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/websocket"

	viffapi "go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/client"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/task"
)

// Socket Mode: how what somebody says in Slack reaches this program with no Ingress in front of it.
//
// Slack can post an event to a public url, and a viff instance with no Ingress (staging has none, and is
// not meant to) has none to give it. In Socket Mode this program dials OUT instead: it asks for a
// url with the app-level token (`xapp-…`, `connections:write`), opens a WebSocket to it, and Slack
// sends each event down it as an envelope, which is acknowledged by its id. Slack refreshes the
// connection every few hours by saying `disconnect`; the loop dials again, as it does when the
// socket fails.
//
// Once an app is in Socket Mode, Slack sends its Events API deliveries down the socket too, and
// no longer to the request url. They become the same hints the request url's handler sends
// (events.go), so the reflection hears a new message in seconds with no public endpoint.
//
// A QUESTION IS ANSWERED BY A BUTTON, OR BY REPLYING TO IT. The out half posts a message asking
// one, with a button for each option after the question's line. A click opens a dialog showing
// what is asked and the option chosen, with a box for words that may be left empty, and Submit
// answers with the option and the words (click.go). A reply in that message's thread saying one of
// the question's options answers too — typed plainly, or addressed to the bot (`@viff proceed`),
// which is the same event with a mention in it. The reply stays because it renders wherever Slack
// does, a notification and a client that draws no blocks included, and a conversation's turn is
// typed; a typed answer carries no words, and the dialog is how words are given.
//
// Two halves, kept apart, because only one of them is allowed to be clever. WHICH question a reply
// answers is decided without reading the words at all: the thread's parent is a message this
// program posted, and it remembers what each of its messages is asking (Out.Asked). WHAT the reply
// says is matched against that question's own options, plus `y`/`n` for the two a gate has unless
// it says otherwise. A reply matching none of them is somebody talking, and is left alone. When
// something interprets prose here one day, it inherits that split: it chooses among the options on
// the record or says it cannot tell, and it never decides which question is meant.
//
// A REPLY ANSWERS THE WORDS IT SAW (9ce3bva0, stage 8). It carries the edit of the ask the message
// shows, so one to an ask whose `then` has changed since is refused, and the redrawn message is
// answered as it now reads. `force <option>` answers yourself an ask a resolver serves for you.
// Under a turn — an ask that takes `reply` — any words are the reply.
//
// AS THE PERSON WHO TYPED IT: users.info turns their Slack id into `user:<email>`, and the answer
// goes to viffd's resolve route as them, so viffd's permissions decide whether they may answer.
// An answer is said back in the thread, where everyone reading it can see what was decided; a
// refusal — not an answerer, somebody answered first — is said to them alone, in viffd's words,
// since it is about them rather than about the question. The question's own record is what the
// message then shows, redrawn by the out half (out.go, body), which Answered asks for at once.
//
// It is never made as this program's own principal: an answer recorded as agent:slack-iod would be
// an answer nobody gave. The Slack user comes from an envelope on a socket the app token
// authenticated, and this program presents that person to viff with the account they are,
// `slack:<user id>`, beside its own credential; a viff instance that verifies people admits the request
// through the account's binding, from a Slack io it trusts, and the ballot says so.
type Socket struct {
	s   *Slack
	app *api // holding the app-level token, which only apps.connections.open takes
	// as is the client factory io.Controller is handed: one viff instance, and a request made as
	// whoever Slack says did the thing, with their account. nil until Control runs, and then
	// never as this program.
	as func(principal, account string) *client.Client

	// Viff, when set, is the viff instance as this io itself: whose word it is that a member said
	// `/viff link <nonce>` (link). Nil links nobody, and says so.
	Viff *client.Client

	// Hint, when set, receives the hint each Events API delivery calls for, as the request url's
	// handler would send it.
	Hint viffio.Hinter

	// Asking, when set, answers which questions the message at (channel, ts) is asking: the out
	// half's index of its own messages. Without it nothing here answers anything.
	Asking func(channel, ts string) []Asked

	// Answered, when set, is called after a reply answers a question or casts a ballot: the out
	// half's Kick, so the message says so without waiting for its next pass.
	Answered func()

	// OpenIn, when set, says whether a question is open in a message the out half posted in the
	// channel: in a DM, a message at the top level is then told where an answer goes.
	OpenIn func(channel string) bool
}

// Socket is this workspace's Socket Mode listener, answering clicks at the viff instance at viffAddr.
func (s *Slack) Socket(appToken string) *Socket {
	return &Socket{s: s, app: newAPI(appToken, s.api.base, s.api.cl)}
}

// Control is io.Controller: the socket, run until ctx is done, answering as whoever typed.
func (k *Socket) Control(ctx context.Context, as func(principal, account string) *client.Client) error {
	k.as = as
	k.Run(ctx)
	return ctx.Err()
}

// account is a Slack member as viff's `slack` provider knows them: the workspace's own id for
// them. One io serves one workspace, so the id needs no team beside it.
func account(userID string) string { return "slack:" + userID }

var _ viffio.Controller = (*Socket)(nil)

// Run keeps a connection open until ctx is done. Slack's disconnect is a request to dial again,
// which is done at once; a failure is dialled again after a backoff that resets once a connection
// holds.
func (k *Socket) Run(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		held, err := k.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if held {
			wait = time.Second
		}
		if err == nil {
			continue // asked to reconnect
		}
		k.s.log("slack socket: %v; dialling again in %s", err, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if !held && wait < time.Minute {
			wait *= 2
		}
	}
}

// session is one connection: dial, then read envelopes until Slack asks for a new one or the
// socket fails. held says whether it got as far as Slack's hello.
func (k *Socket) session(ctx context.Context) (held bool, err error) {
	u, err := k.app.connectionsOpen(ctx)
	if err != nil {
		return false, err
	}
	cfg, err := websocket.NewConfig(u, "https://slack.com")
	if err != nil {
		return false, err
	}
	dial, cancel := context.WithTimeout(ctx, 30*time.Second)
	ws, err := cfg.DialContext(dial)
	cancel()
	if err != nil {
		return false, fmt.Errorf("dialling Socket Mode: %w", err)
	}
	defer ws.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			ws.Close()
		case <-done:
		}
	}()

	for {
		var raw []byte
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			return held, err
		}
		var env struct {
			EnvelopeID string          `json:"envelope_id"`
			Type       string          `json:"type"`
			Payload    json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			k.s.log("slack socket: an envelope that is not JSON: %v", err)
			continue
		}
		// Acknowledged first, before anything is done about it: an envelope Slack does not see
		// acknowledged within a few seconds is sent again, and a reply would be answered twice.
		if env.EnvelopeID != "" {
			if err := websocket.JSON.Send(ws, map[string]string{"envelope_id": env.EnvelopeID}); err != nil {
				return held, err
			}
		}
		switch env.Type {
		case "hello":
			held = true
		case "disconnect":
			return held, nil
		case "events_api":
			var d delivery
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				k.s.log("slack socket: an event that does not decode: %v", err)
				continue
			}
			// Off the read loop, so acknowledgements keep flowing: the hint the reflection
			// wants, and the answer somebody may have just typed.
			go k.s.hintFor(ctx, d, k.Hint)
			go k.said(ctx, env.Payload)
		case "slash_commands":
			go k.commanded(ctx, env.Payload)
		case "interactive":
			// A click, or a dialog submitted (click.go). The empty acknowledgement above is what
			// closes a submitted dialog; what became of the answer is said afterwards.
			go k.interacted(ctx, env.Payload)
		}
	}
}

// said answers the question a reply in a thread is answering, if it is answering one.
//
// A delivery is read TWICE, here and as a hint (events.go), and deliberately so: `delivery` is
// incapable of carrying a payload into the store, which is the law the reflection lives under,
// while an answer is a control act and never a write. Two narrow readers of one envelope, neither
// able to do the other's job.
func (k *Socket) said(ctx context.Context, payload json.RawMessage) {
	var p struct {
		Event struct {
			Type     string `json:"type"`
			Subtype  string `json:"subtype"`
			Channel  string `json:"channel"`
			User     string `json:"user"`
			BotID    string `json:"bot_id"`
			Text     string `json:"text"`
			TS       string `json:"ts"`
			ThreadTS string `json:"thread_ts"`
			// "im" in a DM with the bot, which is the one place this program is told it is in
			// one.
			ChannelType string `json:"channel_type"`
		} `json:"event"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return
	}
	e := p.Event
	// A person saying something new — said plainly (`message`) or at the bot (`app_mention`),
	// which are one act and arrive as two events. Not this program's own messages, since its
	// receipts are in the same threads; not an edit or a join.
	if (e.Type != "message" && e.Type != "app_mention") || e.Subtype != "" || e.BotID != "" || e.User == "" {
		return
	}
	// ONE MESSAGE, TWO EVENTS. A message that mentions this bot arrives twice — as `message` and
	// as `app_mention` — and handling both would record what somebody said twice, or record it
	// as talk while answering it. The mention is the copy that says it was addressed here, so
	// the plain one is dropped and the mention does the work.
	//
	// EXCEPT IN A DM, where Slack sends no `app_mention` (tried): there the bot's name is found in
	// the message's own text, and that copy is read as said at the bot. One rule in a channel and
	// in a DM: a sentence is read only where it names the bot. Not everything in a DM counts as
	// said to it, since a sentence at the bot is read for an option's word anywhere in it, and
	// "hold on, checking the tests" would answer `hold`.
	dm := e.ChannelType == "im"
	named := k.s.me != "" && strings.Contains(e.Text, "<@"+k.s.me+">")
	if e.Type == "message" && named && !dm {
		return
	}
	addressed := e.Type == "app_mention" || (dm && named)
	// `link <nonce>`, said to the app in a message or a DM, is the person proving a viff instance
	// account is theirs, and is about no question. The slash command is the same words (commanded).
	if nonce, ok := linking(e.Text); ok {
		k.link(ctx, e.Channel, e.ThreadTS, e.User, "", nonce)
		return
	}
	// In a thread, and not at channel level, which is somebody talking: nothing says which
	// question that would be about.
	if e.ThreadTS == "" || e.ThreadTS == e.TS || k.Asking == nil {
		// AT THE TOP LEVEL OF A DM, where one types by habit, somebody with a question open there
		// is told where an answer goes. Not read as an answer, even with one question open: a
		// `yes` could land on yesterday's. With nothing open it says nothing, or it would answer
		// every stray message with instructions.
		if dm && k.OpenIn != nil && k.OpenIn(e.Channel) {
			k.aside(ctx, e.Channel, "", e.User, "That answers nothing: to answer a question, press "+
				"one of its buttons, or reply in its thread with an option's word alone.")
		}
		return
	}
	asked := k.Asking(e.Channel, e.ThreadTS)
	if len(asked) == 0 {
		return // not one of this program's questions
	}
	// A thread whose questions have all settled still hears what is said in it — the words go on
	// the questions, where whoever asks why later will look — and tells somebody who addressed
	// the bot what became of the thing they were answering.
	thread := asked
	if open := pending(asked); len(open) == 0 {
		noted := k.say(ctx, e.User, asked, e.Text)
		if addressed || dm {
			say := settledSay(asked)
			if noted {
				say += " I have noted what you said on the question."
			}
			k.aside(ctx, e.Channel, e.ThreadTS, e.User, say)
		}
		return
	} else {
		asked = open
	}
	// `force <option>`: the person answers an ask their resolver serves for them, themselves
	// (9ce3bva0, stage 5). Said, so it is never done by accident.
	text, force := forcing(e.Text)
	id, option, err := choose(text, asked, addressed)
	if err != nil {
		// It was meant as an answer and could not be read as one, so the words are kept and the
		// person is told both things: an answer nobody recorded and nobody mentioned is the one
		// outcome they cannot act on.
		say := err.Error() + "."
		if k.say(ctx, e.User, asked, e.Text) {
			say += " I have noted what you said on the question."
		}
		k.aside(ctx, e.Channel, e.ThreadTS, e.User, say)
		return
	}
	// A TURN TAKES WORDS: where the one thing open here is a conversation's turn, what is said is
	// the reply, and the words go with it rather than beside it.
	if id == "" {
		if turn, ok := replying(asked); ok {
			id, option = turn.ID, task.Reply
		}
	}
	if id == "" {
		// Not an answer, so it is talk about the question — and talk about a question belongs ON
		// the question, where whoever reads it later reads it too, rather than only in the
		// window it was typed in. It decides nothing: a say carries no choice.
		noted := k.say(ctx, e.User, asked, e.Text)
		// Silence for the thread at large, since answering people for talking would make every
		// conversation under a question a conversation with a program. Somebody who addressed
		// the bot by name is owed a reply, and "I did not understand you, so I wrote it down"
		// is one. So is anybody in a DM, where there is nobody else to be talking to.
		switch {
		case addressed:
			say := "Sorry — I did not get that. To answer, press a button, or say one of " +
				code(optionsOf(asked)) + "."
			if noted {
				say += " I have noted what you said on the question."
			}
			k.aside(ctx, e.Channel, e.ThreadTS, e.User, say)
		case dm:
			say := "That answers nothing."
			if noted {
				say = "I have noted what you said on the question; it answers nothing."
			}
			say += " To answer, press a button, or reply here with one of " + code(optionsOf(asked)) + " alone."
			k.aside(ctx, e.Channel, e.ThreadTS, e.User, say)
		}
		return
	}
	// A TYPED ANSWER CARRIES NO WORDS, but for a turn's reply, whose words are the reply. Made
	// plain on the way in (plainWords), as all typed words are.
	var say string
	if option == task.Reply {
		say = k.plainWords(ctx, text)
		if strings.EqualFold(say, task.Reply) {
			say = ""
		}
	}
	said, answered, public := k.answer(ctx, e.User, askedAs(asked, id), option, say, force, nameIn(thread, id))
	if answered && k.Answered != nil {
		k.Answered()
	}
	if public {
		k.inThread(ctx, e.Channel, e.ThreadTS, said)
		return
	}
	// What went wrong is about the person who typed it rather than about the question, so the
	// thread does not need it.
	k.aside(ctx, e.Channel, e.ThreadTS, e.User, said)
}

// pending is the questions in a thread that still take an answer.
func pending(asked []Asked) []Asked {
	var out []Asked
	for _, a := range asked {
		if !a.Settled {
			out = append(out, a)
		}
	}
	return out
}

// choose reads a reply as one of the options the thread's questions take: the question and the
// option, nothing at all for a reply that is not an answer, and an error for one that could be
// two.
//
// TWO READINGS, and which one applies is not a matter of degree. A reply to the thread at large
// must SAY an option — one word, the question's own or `y`/`n` — because people talk under these
// messages and no amount of confidence should let a conversation answer a gate by accident.
// Addressed to the bot BY NAME (`@viff approve it pls`), prose is read as well, because that
// message was written to this program and means to be acted on.
//
// What prose may yield is still one of the ids on the record — never an effect of its own — and
// when it could be two, or carries a negation this program has no business resolving, it yields
// nothing and says so. That is the seam a model slots into later: it chooses among the options or
// says it cannot tell, and it never decides which question was meant (Socket.Asking does that,
// without reading a word).
func choose(text string, asked []Asked, addressed bool) (id, option string, err error) {
	said := strings.ToLower(strings.TrimSpace(stripMentions(text)))
	if said == "" {
		return "", "", nil
	}
	if word := strings.Trim(said, ".!?,;:"); !strings.ContainsAny(word, " \t\n") {
		id, option, err = matching(asked, func(opt string) bool {
			return word == strings.ToLower(opt) || slices.Contains(aliases(opt), word)
		})
		if id != "" || err != nil || !addressed {
			return id, option, err
		}
	} else if !addressed {
		return "", "", nil // a sentence in the thread is talk, and talk is not an answer
	}

	// Addressed, and not one bare word: read it as a sentence.
	words := strings.FieldsFunc(said, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	has := func(w string) bool { return slices.Contains(words, w) }
	for _, no := range []string{"not", "dont", "don", "never", "cannot", "cant", "unless", "until"} {
		if has(no) {
			// "do not ship it" and "ship it" differ by one word, and a program that reads them
			// the same answers gates nobody answered. Whoever wrote it can say the word.
			return "", "", fmt.Errorf("I am not sure whether that is a yes or a no")
		}
	}
	return matching(asked, func(opt string) bool {
		if has(strings.ToLower(opt)) {
			return true
		}
		for _, w := range meaning(opt) {
			if has(w) {
				return true
			}
		}
		return false
	})
}

// matching is the one option some test picks out of the thread's questions, or an error when it
// picks more than one — two questions in a thread, each taking `proceed`, is a reply that cannot
// be placed rather than one to place twice.
func matching(asked []Asked, picks func(option string) bool) (id, option string, err error) {
	var could []string
	for _, a := range asked {
		for _, opt := range a.Options {
			if !picks(opt) {
				continue
			}
			if id == "" {
				id, option = a.ID, opt
			} else if opt != option || a.ID != id {
				could = append(could, "`"+opt+"`")
			}
		}
	}
	if len(could) > 0 {
		return "", "", fmt.Errorf("I read that as %s and `%s` both — say one of them on its own",
			strings.Join(could, ", "), option)
	}
	return id, option, nil
}

// meaning is the everyday words for an option a gate did not name itself: the two every gate has
// unless it says otherwise. An option of the gate's own is said by its id, which is the word its
// author chose for it.
func meaning(option string) []string {
	switch option {
	case "proceed":
		return []string{"approve", "approved", "approves", "yes", "yep", "yeah", "ok", "okay",
			"lgtm", "ship", "go", "sure", "please", "agreed", "fine"}
	case "deny":
		return []string{"reject", "rejected", "no", "nope", "refuse", "refused", "block",
			"blocked", "stop", "hold", "veto"}
	}
	return nil
}

// optionsOf is every word the thread's questions take, said once each.
func optionsOf(asked []Asked) []string {
	var out []string
	for _, a := range asked {
		for _, opt := range a.Options {
			if !slices.Contains(out, opt) {
				out = append(out, opt)
			}
		}
	}
	return out
}

// aliases are the other words that ARE an option, said alone: for the two a gate has unless it
// says otherwise, the short one and the plain one. "yes" to "Ask peggy to review it?" is the answer
// everybody types, and a reply that has to be spelled `proceed` is a reply people get wrong.
func aliases(option string) []string {
	switch option {
	case "proceed":
		return []string{"y", "yes"}
	case "deny":
		return []string{"n", "no"}
	}
	return nil
}

// stripMentions drops `<@U123>` and the like, so that answering the bot by name is answering. It
// is for reading a reply for an option; words that go to viff are made plain instead
// (plainWords), which keeps what the markup named.
func stripMentions(text string) string {
	for {
		i := strings.Index(text, "<")
		if i < 0 {
			return text
		}
		j := strings.Index(text[i:], ">")
		if j < 0 {
			return text
		}
		text = text[:i] + text[i+j+1:]
	}
}

// commanded reads a slash command sent down the socket: `/viff link <nonce>`, where the app
// registers `/viff`. Said anywhere, a channel the bot is not in included, so what became of it
// goes back through the command's `response_url`, which reaches the person alone.
func (k *Socket) commanded(ctx context.Context, payload json.RawMessage) {
	var c struct {
		Command     string `json:"command"`
		Text        string `json:"text"`
		User        string `json:"user_id"`
		Channel     string `json:"channel_id"`
		ResponseURL string `json:"response_url"`
	}
	if err := json.Unmarshal(payload, &c); err != nil || c.User == "" {
		return
	}
	nonce, ok := linking(c.Command + " " + c.Text)
	if !ok {
		k.tell(ctx, c.Channel, "", c.User, c.ResponseURL,
			fmt.Sprintf("`%s %s` is not a command I know: `%s link <nonce>` links your Slack account "+
				"to who you are in viff (`viff account -link slack` gives the nonce).",
				c.Command, strings.TrimSpace(c.Text), c.Command))
		return
	}
	k.link(ctx, c.Channel, "", c.User, c.ResponseURL, nonce)
}

// linking reads `link <nonce>` from what was said to the app — `/viff link <nonce>` as the
// command or typed out, `@viff link <nonce>`, or `link <nonce>` in a DM — and nothing else: a
// nonce is the whole of the message, never a word in one.
func linking(text string) (nonce string, ok bool) {
	f := strings.Fields(stripMentions(text))
	if len(f) == 3 && (f[0] == "/viff" || strings.EqualFold(f[0], "viff")) {
		f = f[1:]
	}
	if len(f) == 2 && strings.EqualFold(f[0], "link") {
		return f[1], true
	}
	return "", false
}

// link proves the Slack account is the claimant's. The viff instance gave somebody the nonce
// (`viff account -link slack`); this io's word that this account said it is what binds the two
// (`POST /accounts/slack/heard`; perms.md, "accounts in other systems"). The word is the io's own,
// so it is given as the io itself; what became of it is said to the person alone.
func (k *Socket) link(ctx context.Context, channel, thread, user, responseURL, nonce string) {
	tell := func(text string) { k.tell(ctx, channel, thread, user, responseURL, text) }
	if k.Viff == nil {
		tell("Not linked: this program was not told which viff to tell.")
		return
	}
	resp, err := k.Viff.Post("/accounts/slack/heard", nil, viffapi.AccountHeard{Nonce: nonce, Account: account(user)})
	if err != nil {
		tell("Not linked: " + err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		tell("Not linked: " + client.StatusError(resp, "`/viff link`").Error())
		return
	}
	var row struct {
		Principal string `tony:"field=principal"`
	}
	if err := client.Decode(resp, &row); err != nil {
		tell("Linked, though the viff instance's answer did not decode: " + err.Error())
		return
	}
	tell(fmt.Sprintf("Linked: in viff, <@%s> is %s.", user, row.Principal))
}

// tell says text to one person: through a slash command's response_url where there is one, which
// works in a channel the bot is not in, and otherwise as an ephemeral message where they typed.
func (k *Socket) tell(ctx context.Context, channel, thread, user, responseURL, text string) {
	if responseURL != "" {
		if err := k.s.api.respond(ctx, responseURL, text); err != nil {
			k.s.log("slack socket: answering a command from %s: %v", user, err)
		}
		return
	}
	k.aside(ctx, channel, thread, user, text)
}

// say records what somebody said about the thread's questions, as them, answering nothing. It
// reports whether anything was written, since what it tells them afterwards depends on it.
func (k *Socket) say(ctx context.Context, userID string, asked []Asked, text string) bool {
	text = k.plainWords(ctx, text)
	if text == "" || k.as == nil {
		return false
	}
	email, err := k.s.api.userEmail(ctx, userID)
	if err != nil {
		k.s.log("slack socket: who said %q: %v", text, err)
		return false
	}
	who := "user:" + email
	viff := k.as(who, account(userID))
	noted := false
	for _, a := range asked {
		// Not on a question whose record is gone: there is nothing to note the words on, and
		// viff would say so (404).
		if !a.Standing {
			continue
		}
		resp, err := viff.Post("/asks/"+url.PathEscape(a.ID)+"/say", nil, viffapi.GateSay{ID: a.ID, By: who, Say: text})
		if err != nil {
			k.s.log("slack socket: saying on %s: %v", a.ID, err)
			continue
		}
		if resp.StatusCode >= http.StatusBadRequest {
			k.s.log("slack socket: %v", client.StatusError(resp, "saying on "+a.ID))
		} else {
			noted = true
		}
		resp.Body.Close()
	}
	return noted
}

// answer makes the answer as the person who typed it, and says what became of it: whether it
// counted — an answer, or a ballot on a question that takes more than one voice — and whether what
// there is to say belongs in the thread or to them alone. name is how the thread's line names the
// question, where the thread is about several (nameIn), and "" where it is about this one alone.
//
// THE THREAD'S LINE SAYS NO ID: it is under the message that asks the question, and an address
// tells whoever reads it nothing. A refusal keeps it, in viff's own words, since it is for the
// person who answered and says what went wrong with which question.
func (k *Socket) answer(ctx context.Context, userID string, a Asked, option, say string, force bool, name string) (said string, answered, public bool) {
	id := a.ID
	if k.as == nil {
		return "Not answered: this program was not told which viff the question is in", false, false
	}
	email, err := k.s.api.userEmail(ctx, userID)
	if err != nil {
		return "Not answered: " + err.Error(), false, false
	}
	who := "user:" + email
	// THE EDIT THE MESSAGE SHOWED, which is what was consented to: a reply to words since changed
	// is refused by viffd rather than counted against the new ones.
	body := viffapi.Resolve{ID: id, Choice: option, By: who, Edit: a.Edit, Force: force}
	if say != "" {
		body.Say = []string{say}
	}
	resp, err := k.as(who, account(userID)).Post("/asks/"+url.PathEscape(id)+"/answer", nil, body)
	if err != nil {
		return "Not answered: " + err.Error(), false, false
	}
	defer resp.Body.Close()
	// THE LINE IN THE THREAD CARRIES THE WORDS: a click and a dialog leave nothing else there, and
	// the message may have scrolled away.
	switch resp.StatusCode {
	case http.StatusNoContent:
		if name != "" {
			return withWords(fmt.Sprintf("%s: answered *%s*, by <@%s>", name, option, userID), say), true, true
		}
		return withWords(fmt.Sprintf("Answered *%s*, by <@%s>", option, userID), say), true, true
	case http.StatusAccepted:
		// The server says where the tally stands, and the thread is where the others it waits
		// on will look.
		line := fmt.Sprintf("<@%s> said *%s*", userID, option)
		if name != "" {
			line = name + ": " + line
		}
		var tally viffapi.Recorded
		if err := client.Decode(resp, &tally); err != nil {
			return withWords(line+" (recorded)", say), true, true
		}
		return withWords(line+" ("+tally.String()+")", say), true, true
	}
	return "Not answered: " + client.StatusError(resp, "`"+id+"`").Error(), false, false
}

// inThread says text where the question was asked, so everyone reading it learns what was decided.
func (k *Socket) inThread(ctx context.Context, channel, thread, text string) {
	if _, _, err := k.s.api.postMessage(ctx, channel, thread, text, nil); err != nil {
		k.s.log("slack socket: saying what became of an answer: %v", err)
	}
}

// aside says text to one person in the thread they typed in, and to nobody else.
func (k *Socket) aside(ctx context.Context, channel, thread, user, text string) {
	if err := k.s.api.ephemeral(ctx, channel, thread, user, text); err != nil {
		k.s.log("slack socket: saying %q to %s: %v", text, user, err)
	}
}

// forcing reads a leading `force`: what remains is the answer, said by somebody answering an ask
// their resolver serves for them.
func forcing(text string) (string, bool) {
	t := strings.TrimSpace(stripMentions(text))
	if rest, ok := strings.CutPrefix(strings.ToLower(t), "force "); ok {
		return strings.TrimSpace(t[len(t)-len(rest):]), true
	}
	return text, false
}

// replying is the one open ask in a thread that takes words, a conversation's turn, where it is the
// only thing open there.
func replying(asked []Asked) (Asked, bool) {
	if len(asked) != 1 || !slices.Contains(asked[0].Options, task.Reply) {
		return Asked{}, false
	}
	return asked[0], true
}

// nameMax is how much of the first line of what a question asks names it in a thread.
const nameMax = 60

// nameIn is how a line in a thread about several questions names the one with this id: the first
// line of what it asks, cut short, or its id where that is not at hand, its record gone. "" where
// the thread is about that question alone, which needs no naming. The thread, not the message:
// every input posted into a thread is about it, and settled questions count, since whoever reads
// the thread sees them all.
func nameIn(thread []Asked, id string) string {
	several := false
	for _, a := range thread {
		several = several || a.ID != id
	}
	if !several {
		return ""
	}
	if first := askedAs(thread, id).First; first != "" {
		return "“" + cutRunes(first, nameMax) + "”"
	}
	return "`" + id + "`"
}

// settledSay tells somebody who addressed the bot in a thread whose questions have all settled
// what became of them: each, named where there are several.
func settledSay(asked []Asked) string {
	var ids []string
	for _, a := range asked {
		if !slices.Contains(ids, a.ID) {
			ids = append(ids, a.ID)
		}
	}
	became := func(a Asked) string {
		if a.Kept {
			return "its record is no longer kept"
		}
		return a.Outcome
	}
	if len(ids) == 1 {
		a := askedAs(asked, ids[0])
		switch {
		case a.Kept:
			return "That is settled, and its record is no longer kept. Nothing left to answer."
		case a.Held:
			// Not over: a suspension withdrew it, and it is asked again when that lifts.
			return "That is " + sentence(lowerFirst(a.Outcome)) + " It will be asked again."
		}
		return "That is settled: " + sentence(a.Outcome) + " Nothing left to answer."
	}
	lines := []string{"That is settled:"}
	held := false
	for _, id := range ids {
		a := askedAs(asked, id)
		held = held || a.Held
		lines = append(lines, "• "+nameIn(asked, id)+": "+became(a))
	}
	if held {
		return strings.Join(lines, "\n") + "\nNothing to answer until a held one is asked again."
	}
	return strings.Join(lines, "\n") + "\nNothing left to answer."
}

// sentence is s ending as a sentence does: a full stop, where it does not end in one already.
func sentence(s string) string {
	if strings.HasSuffix(s, ".") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") {
		return s
	}
	return s + "."
}

// lowerFirst is s with its first letter small, for a line said inside a sentence: "held: …".
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToLower(r)) + s[n:]
}

// askedAs is the ask with this id among those a thread is about.
func askedAs(asked []Asked, id string) Asked {
	for _, a := range asked {
		if a.ID == id {
			return a
		}
	}
	return Asked{ID: id}
}
