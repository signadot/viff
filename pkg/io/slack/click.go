package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// A click on a button, and the dialog it opens: how a question is answered in Slack with words.
//
// A CLICK OPENS A DIALOG, EVERY TIME: the option chosen, with its `says`, and one text box that
// may be left empty. Not what the question asks: the dialog opens over the message that asks it,
// where the person just clicked, and the first line of a pose, which is all a button could carry,
// is as often a heading as the question (a draft's "Draft answer for ticket #163…"). Submit answers with the option and the words. It needs
// nothing from the option, so `reply` and `revise` are buttons like any other, and nothing here
// knows an option by name. It costs two taps for a plain approve, which is also what stops a
// misclick in a busy channel from answering a gate.
//
// THREE SECONDS, ONE DIALOG. Slack gives three seconds from the click to open the dialog, and the
// click's trigger opens one and no more (tried). So the dialog is opened from what the button
// carries (blocks.go, pressed), with nothing read from viff first, and viff is asked on submit.
//
// A SUBMIT SAYS WHO AND WHAT WAS TYPED, AND NOTHING OF WHERE (tried): no channel, no message, no
// url to answer through. So the dialog carries them from the click (`private_metadata`).
//
// AN ANSWER FROM THE DIALOG IS THE PERSON'S OWN, whatever a resolver serves: it is sent with
// force, always. viff refuses an answer to an ask a resolver serves unless whoever gives it says
// they mean it, so that a resolver is never overruled by accident; a dialog that shows what is
// asked, with an option chosen and Submit pressed, is no accident. Nothing here knows of
// resolvers. What it gives up: in a channel a person may overrule their resolver without knowing
// one had the question, and nothing records the force.
//
// A REFUSAL IS SAID AFTERWARDS, as for a typed reply: the acknowledgement is empty and at once
// (socket.go), which closes the dialog. Said to the person alone where the clicked message is,
// and as a direct message too, with their words given back (refused).

// answerCallback names this program's dialog, so a submit of anything else is left alone.
const answerCallback = "answer"

// wordsMax is the most a dialog's box takes, which is Slack's most for it.
const wordsMax = 3000

// answering is what a dialog carries from its click to its submit: the question, the option, the
// edit the message showed, the channel, the clicked message's ts and its thread_ts.
type answering struct {
	Q string `json:"q"`
	O string `json:"o"`
	E int    `json:"e,omitempty"`
	C string `json:"c"`
	M string `json:"m"`
	T string `json:"t,omitempty"`
}

// replies is the question's thread: the thread the clicked message is in, or its own where it is
// in none, which is the thread the out half remembers the question under (out.go).
func (a answering) replies() string {
	if a.T != "" {
		return a.T
	}
	return a.M
}

// reply says whether the clicked message is itself a reply in a thread: its thread_ts is set and
// not its own ts. A message at the top level has none until somebody replies, and its own ts after
// (tried).
func (a answering) reply() bool { return a.T != "" && a.T != a.M }

// interacted reads an `interactive` envelope: a click (`block_actions`) or a submit
// (`view_submission`). Anything else is acknowledged and dropped.
func (k *Socket) interacted(ctx context.Context, payload json.RawMessage) {
	var p struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		k.s.log("slack socket: an interaction that does not decode: %v", err)
		return
	}
	switch p.Type {
	case "block_actions":
		k.clicked(ctx, payload)
	case "view_submission":
		k.submitted(ctx, payload)
	}
}

// clicked opens the dialog for a click on an option's button, from what the button carries.
func (k *Socket) clicked(ctx context.Context, payload json.RawMessage) {
	var c struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		TriggerID string `json:"trigger_id"`
		Container struct {
			ChannelID string `json:"channel_id"`
			MessageTS string `json:"message_ts"`
			ThreadTS  string `json:"thread_ts"`
		} `json:"container"`
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
		Message struct {
			TS       string `json:"ts"`
			ThreadTS string `json:"thread_ts"`
		} `json:"message"`
		Actions []struct {
			Value string `json:"value"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(payload, &c); err != nil || len(c.Actions) == 0 || c.User.ID == "" {
		return
	}
	var p pressed
	if err := json.Unmarshal([]byte(c.Actions[0].Value), &p); err != nil || p.Q == "" || p.O == "" {
		k.s.log("slack socket: a click on a button this program did not draw: %q", c.Actions[0].Value)
		return
	}
	a := answering{Q: p.Q, O: p.O, E: p.E, C: first(c.Container.ChannelID, c.Channel.ID),
		M: first(c.Message.TS, c.Container.MessageTS), T: first(c.Message.ThreadTS, c.Container.ThreadTS)}
	meta, _ := marshal(a)

	chosen := "You chose *" + p.O + "*"
	if p.S != "" {
		chosen += ": " + p.S
	}
	view := map[string]any{
		"type":             "modal",
		"callback_id":      answerCallback,
		"private_metadata": string(meta),
		// Slack takes 24 characters for a dialog's title.
		"title":  plainText(cutRunes("Answer: "+p.O, titleMax)),
		"submit": plainText("Submit"),
		"close":  plainText("Cancel"),
		"blocks": []block{
			{Type: "section", Text: mrkdwn(cutRunes(chosen, sectionMax))},
			// Slack says "(optional)" after the label of an optional box itself.
			{Type: "input", BlockID: "words", Optional: true,
				Label:   plainText("Words to go with your answer"),
				Element: &element{Type: "plain_text_input", ActionID: "w", Multiline: true, MaxLength: wordsMax}},
		},
	}
	if err := k.s.api.viewsOpen(ctx, c.TriggerID, view); err != nil {
		k.refused(ctx, a, c.User.ID, fmt.Sprintf("Not answered: the box to answer `%s` did not open: %v.", p.Q, err), "")
	}
}

// submitted answers the question a dialog was opened for, as the person who submitted it, with
// force and with their words.
func (k *Socket) submitted(ctx context.Context, payload json.RawMessage) {
	var s struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		View struct {
			CallbackID      string `json:"callback_id"`
			PrivateMetadata string `json:"private_metadata"`
			State           struct {
				Values map[string]map[string]struct {
					Value *string `json:"value"`
				} `json:"values"`
			} `json:"state"`
		} `json:"view"`
	}
	if err := json.Unmarshal(payload, &s); err != nil || s.View.CallbackID != answerCallback || s.User.ID == "" {
		return
	}
	var a answering
	if err := json.Unmarshal([]byte(s.View.PrivateMetadata), &a); err != nil || a.Q == "" || a.O == "" {
		k.s.log("slack socket: a dialog submitted with nothing to say what it answers: %q", s.View.PrivateMetadata)
		return
	}
	// Words come as typed, lines joined by `\n`; a box left empty is `null`, and only spaces are
	// no words either.
	words := ""
	if v := s.View.State.Values["words"]["w"].Value; v != nil {
		words = strings.TrimSpace(*v)
	}
	// Named as the thread names it where it is about several questions, as the out half last read
	// them. Where it has not read the thread since a restart, it does not know there are several,
	// and the line names no question until its first pass.
	var thread []Asked
	if k.Asking != nil {
		thread = k.Asking(a.C, a.replies())
	}
	said, answered, public := k.answer(ctx, s.User.ID, Asked{ID: a.Q, Edit: a.E}, a.O, words, true, nameIn(thread, a.Q))
	if answered && k.Answered != nil {
		k.Answered()
	}
	if public {
		k.inThread(ctx, a.C, a.replies(), said)
		return
	}
	k.refused(ctx, a, s.User.ID, said, words)
}

// refused tells the person who clicked what became of it where viff did not take their answer, or
// was not asked: with the reason, then their words given back as a quote, so long or formatted
// words read as theirs and can be copied.
//
// TWICE. A note to them alone, where the clicked message is: in its thread where the message is
// itself a reply, and at the channel's level otherwise, since a note in a thread nobody has
// replied in is lost with no error (tried). And a direct message, since a note goes on a reload,
// shows on one device, does not reach somebody not in the channel, and lands at the channel's
// bottom where whoever clicked further up does not see it (tried). The direct message is what is
// always seen and what keeps the words. A click in the DM itself gets the one message, in the
// question's thread, in place of the note.
func (k *Socket) refused(ctx context.Context, a answering, user, reason, words string) {
	body := reason
	if words != "" {
		body += "\nYour words:\n" + quote(escape(words))
	}
	dm, err := k.s.api.openDM(ctx, user)
	if err != nil {
		k.s.log("slack socket: the DM with %s, to say an answer was not taken: %v", user, err)
	}
	if dm != "" && dm == a.C {
		if _, _, err := k.s.api.postMessage(ctx, dm, a.replies(), body, nil); err != nil {
			k.s.log("slack socket: telling %s an answer was not taken: %v", user, err)
		}
		return
	}
	note := body
	if dm != "" {
		if _, _, err := k.s.api.postMessage(ctx, dm, "", "About your answer in <#"+a.C+">: "+body, nil); err != nil {
			k.s.log("slack socket: telling %s in a DM an answer was not taken: %v", user, err)
		} else {
			note += "\n_I have sent you this in a direct message too._"
		}
	}
	thread := ""
	if a.reply() {
		thread = a.T
	}
	k.aside(ctx, a.C, thread, user, note)
}

// withWords is a line saying what became of an answer, with the words that went with it: after a
// colon where they are one line, under it as a quote where they are more. Escaped, so they show as
// typed; cut where they would not fit, and whole on the question.
func withWords(line, words string) string {
	words = strings.TrimSpace(words)
	if words == "" {
		return line + "."
	}
	words = escape(cutRunes(words, wordsMax))
	if !strings.Contains(words, "\n") {
		return line + ": " + words
	}
	return line + ":\n" + quote(words)
}

// first is the first of its arguments that is not empty.
func first(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// ── typed words, made plain ─────────────────────────────────────────────────

// plainWords is what somebody typed, as text, for viff to keep: Slack sends a typed message
// escaped and marked up (`&lt;`, `<@U…>`, `<https://…|…>`; tried), and viff keeps words as they
// read, which is also what the CLI, the TUI and GitHub show.
//
// IN THIS ORDER. The bot's own mention is taken out. Each other piece of markup becomes its label
// where it has one, and what it names where not: a link its url, a mention `@name`, `<!here>`
// `@here`. Then the three escapes are undone, last, so a `<@U123>` somebody typed as text, which
// Slack sends as `&lt;@U123&gt;`, is not taken for a mention. A mention shown back is text and
// notifies nobody, which is right for words given back.
func (k *Socket) plainWords(ctx context.Context, text string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(text, '<')
		if i < 0 {
			break
		}
		j := strings.IndexByte(text[i:], '>')
		if j < 0 {
			break
		}
		b.WriteString(text[:i])
		said := k.unmark(ctx, text[i+1:i+j])
		b.WriteString(said)
		text = text[i+j+1:]
		// What was taken out (the bot's mention) takes one of the spaces around it with it, so
		// "ask <@bot> x" reads "ask x".
		if said == "" && strings.HasPrefix(text, " ") && (b.Len() == 0 || strings.HasSuffix(b.String(), " ")) {
			text = text[1:]
		}
	}
	b.WriteString(text)
	out := strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(b.String())
	return strings.TrimSpace(out)
}

// unmark is one piece of Slack's markup, what is between `<` and `>`, as plain text.
func (k *Socket) unmark(ctx context.Context, inner string) string {
	target, label, labelled := strings.Cut(inner, "|")
	switch {
	case strings.HasPrefix(target, "@"):
		id := target[1:]
		if id == k.s.me {
			return ""
		}
		if labelled && label != "" {
			return "@" + strings.TrimPrefix(label, "@")
		}
		// A mention's name is asked of Slack, one call each, and is its id where that fails.
		if name, err := k.s.api.userName(ctx, id); err == nil {
			return "@" + name
		}
		return "@" + id
	case strings.HasPrefix(target, "#"):
		if labelled && label != "" {
			return "#" + label
		}
		return target
	case strings.HasPrefix(target, "!"):
		if labelled && label != "" {
			return label // a group's `@name`, a date's fallback
		}
		switch t := target[1:]; t {
		case "here", "channel", "everyone":
			return "@" + t
		default:
			return t
		}
	}
	if labelled && label != "" {
		return label
	}
	return strings.TrimPrefix(target, "mailto:")
}
