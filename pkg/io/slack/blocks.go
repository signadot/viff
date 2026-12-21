package slack

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The message a question is asked in, as Slack draws it: blocks for the Slack window, with a
// button for each option, and text beside them for everything that draws no blocks.
//
// THE TEXT STAYS. A message with blocks has both: the blocks are what the Slack window draws, and
// the text is what a phone's notification, a client without blocks and a search result show. The
// text is how its readers know what to type, so it keeps the line on how to answer whole and is
// cut from the writer's end first (fitText).
//
// THE BLOCKS CARRY THE WHOLE OF IT, in order: the writer's text; then, for each question, its line
// and its row of buttons; then the line on how to answer. A row straight after its own question's
// line is what says whose each button is, in a message about several questions that take the
// same options. Each piece is a section, and a section holds 3000 characters, so a longer piece is
// cut into several at the end of a line (sections).
//
// A BUTTON CARRIES ALL A CLICK NEEDS: the question, the option, the edit the message showed, the
// option's `says` and what the question asks (pressed). So a click opens its dialog from the
// button alone, with nothing read from viff first, inside Slack's three seconds, and after a
// restart before the out half has read again what its messages ask.

// Slack's limits (docs.slack.dev, and tried where it says so).
const (
	// textMax is the most of a message's text `chat.update` takes, in UTF-16 units as Slack
	// keeps the text: it refuses 4001 (`msg_too_long`, tried), while `chat.postMessage` took 6000.
	// The redraw is an update, so a message is drawn to fit it from the start.
	textMax = 4000
	// sectionMax is the most characters a section's text holds as sent, an emoji one (tried).
	sectionMax = 3000
	// valueMax is the most characters a button's value holds as sent (tried).
	valueMax = 2000
	// labelMax is the most characters of a button's label.
	labelMax = 75
	// blocksMax is the most blocks a message holds.
	blocksMax = 50
	// contextMax is the most elements a context block holds, each of sectionMax characters
	// (docs.slack.dev).
	contextMax = 10
)

// block is one block of Block Kit, as much of it as a message and a dialog use.
type block struct {
	Type    string   `json:"type"`
	BlockID string   `json:"block_id,omitempty"`
	Text    *textObj `json:"text,omitempty"`
	// An actions block's buttons ([]element), or a context block's text ([]any of *textObj).
	Elements any `json:"elements,omitempty"`
	// An input block's: what it is called, whether it may be left empty, and the box.
	Label    *textObj `json:"label,omitempty"`
	Optional bool     `json:"optional,omitempty"`
	Element  *element `json:"element,omitempty"`
}

type textObj struct {
	Type string `json:"type"` // mrkdwn or plain_text
	Text string `json:"text"`
}

// element is a button in an actions block, or the text box of an input block.
type element struct {
	Type      string   `json:"type"`
	ActionID  string   `json:"action_id"`
	Text      *textObj `json:"text,omitempty"`
	Value     string   `json:"value,omitempty"`
	Multiline bool     `json:"multiline,omitempty"`
	MaxLength int      `json:"max_length,omitempty"`
}

func mrkdwn(s string) *textObj    { return &textObj{Type: "mrkdwn", Text: s} }
func plainText(s string) *textObj { return &textObj{Type: "plain_text", Text: s} }

// drawn is a message as it is sent: its text, and its blocks where it asks something.
type drawn struct {
	text   string
	blocks []block
}

// fingerprint is a short, stable digest of a message, so a message that would show differently is
// an update. It takes in the blocks, and with them what each button carries — the edit above all,
// which a click answers — so a message whose buttons would carry something new is drawn again
// even where its text reads the same. A message with no blocks is digested as its text alone, as
// it was before there were blocks, so a plain message is not drawn again for them.
func fingerprint(d drawn) string {
	h := sha256.New()
	h.Write([]byte(d.text))
	if len(d.blocks) > 0 {
		b, _ := marshal(d.blocks)
		h.Write([]byte{0})
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// marshal is JSON without Go's HTML escaping, so what is counted against Slack's limits is what
// Slack is sent.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// ── what a button carries ───────────────────────────────────────────────────

// pressed is what a button carries, put there when the message is drawn: which question, which
// option, the edit the message showed (a click on words since changed is refused, as a typed reply
// to them is), the option's `says` and what the question asks, for the dialog to show.
type pressed struct {
	Q string `json:"q"`
	O string `json:"o"`
	E int    `json:"e,omitempty"`
	S string `json:"s,omitempty"`
	A string `json:"a,omitempty"`
}

// value is what a button carries, cut to Slack's 2000 characters: what the question asks first,
// then the option's `says`. Both stand whole in the message.
func (p pressed) value() string {
	for range 8 {
		b, _ := marshal(p)
		over := utf8.RuneCount(b) - valueMax
		if over <= 0 {
			return string(b)
		}
		// Cut the longer of the two first, by what is over and a little: escaping in JSON may
		// make a character count for more than one.
		switch {
		case p.A != "" && (utf8.RuneCountInString(p.A) >= utf8.RuneCountInString(p.S) || p.S == ""):
			p.A = cutRunes(p.A, utf8.RuneCountInString(p.A)-over-8)
		case p.S != "":
			p.S = cutRunes(p.S, utf8.RuneCountInString(p.S)-over-8)
		default:
			b, _ := marshal(pressed{Q: p.Q, O: p.O, E: p.E})
			return string(b)
		}
	}
	b, _ := marshal(pressed{Q: p.Q, O: p.O, E: p.E})
	return string(b)
}

// button is an option's button: labelled with its id, and named by it (`action_id`). Two
// questions in one message have rows with the same ids, which Slack takes (tried): a click is
// known by what its button carries.
func button(p pressed) element {
	return element{Type: "button", ActionID: cutRunes(p.O, 255), Text: plainText(cutRunes(p.O, labelMax)), Value: p.value()}
}

// firstLine is what a question asks, for its buttons: the first line of its pose.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// ── counting as Slack counts ────────────────────────────────────────────────

// slackLen is how long text is as Slack keeps it, which is what its 4000 are counted in: UTF-16
// units, and a bare `&`, `<` or `>` as the escape Slack makes of it, an `&` five. An `&amp;`,
// `&lt;` or `&gt;` already there is kept as it is and counts its own length (tried). A `<` that
// opens Slack's own markup (`<!date^…>`, a mention) is counted as escaped too, which is more than
// Slack counts and so on the safe side.
//
// SLACK KEEPS MORE THAN IT IS SENT (tried live, 2026-12-21: a text counted 4000 here was kept as
// 4701, and its redraw refused). An emoji is kept as its shortcode, `🙂` as
// `:slightly_smiling_face:`, so an emoji counts as a long shortcode (emojiCost). An email is kept as
// `<mailto:a@b|a@b>`, and a bare url as `<url>`, so each counts as what it becomes.
func slackLen(s string) int {
	n := 0
	for i := 0; i < len(s); {
		size, cost := token(s[i:])
		n += cost
		i += size
	}
	for _, m := range emailRe.FindAllString(s, -1) {
		n += len(m) + len("<mailto:|>")
	}
	n += 2 * len(urlRe.FindAllStringIndex(s, -1))
	return n
}

// emojiCost is what an emoji counts for: Slack keeps it as its shortcode, and most shortcodes are
// shorter than this (`:slightly_smiling_face:` is 23).
const emojiCost = 45

var (
	emailRe = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	urlRe   = regexp.MustCompile(`https?://[^\s<>|]+`)
)

// token is the next piece of s as slackLen counts it: its length in bytes and what it costs.
func token(s string) (size, cost int) {
	switch s[0] {
	case '&':
		for _, e := range []string{"&amp;", "&lt;", "&gt;"} {
			if strings.HasPrefix(s, e) {
				return len(e), len(e)
			}
		}
		return 1, 5
	case '<', '>':
		return 1, 4
	}
	r, size := utf8.DecodeRuneInString(s)
	if r > 0xFFFF || unicode.Is(unicode.So, r) {
		return size, emojiCost // an emoji, and the symbols Slack may keep as a shortcode
	}
	return size, 1
}

// cutTo is s cut to at most budget as slackLen counts it, ending `…`, and s itself where it fits.
// It never cuts inside an escape, and backs off from a `<` that opens Slack's markup (a mention, a
// channel, `<!here>`, a link) which it would leave open, and which Slack would then show as text.
// A bare `<`, as in `a < b`, is text, and the cut does not back off from it.
func cutTo(s string, budget int) string {
	if slackLen(s) <= budget {
		return s
	}
	if budget < 1 {
		return ""
	}
	n, end := 0, 0
	for i := 0; i < len(s); {
		size, cost := token(s[i:])
		if n+cost > budget-1 { // room for the `…`
			break
		}
		n += cost
		i += size
		end = i
	}
	cut := s[:end]
	// What the tokens leave out, an email or a url that Slack makes longer, is taken back off the
	// end until the whole fits.
	for len(cut) > 0 && slackLen(cut+"…") > budget {
		over := slackLen(cut+"…") - budget
		r := []rune(cut)
		cut = string(r[:max(0, len(r)-over)])
		if amp := strings.LastIndexByte(cut, '&'); amp >= 0 && len(cut)-amp < len("&amp;") && !strings.Contains(cut[amp:], ";") {
			cut = cut[:amp] // not inside an escape
		}
	}
	if open := strings.LastIndexByte(cut, '<'); open > strings.LastIndexByte(cut, '>') && opensMarkup(s[open+1:]) {
		cut = cut[:open]
	}
	return strings.TrimRight(cut, " \t\n") + "…"
}

// opensMarkup says whether what follows a `<` is Slack's markup: `@`, `#` or `!`, or a link's
// scheme (`https:`, `mailto:`).
func opensMarkup(s string) bool {
	if s == "" {
		return false
	}
	if strings.ContainsRune("@#!", rune(s[0])) {
		return true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '.' || c == '-'):
		case i > 0 && c == ':':
			return true
		default:
			return false
		}
	}
	return false
}

// cutClosed is cutTo, closing a code block the cut leaves open, so what follows it in the text —
// the questions and how to answer them — is not read as code.
func cutClosed(s string, budget int) string {
	if slackLen(s) <= budget {
		return s
	}
	const fence = "\n```"
	cut := cutTo(s, budget)
	if strings.Count(cut, "```")%2 == 1 {
		// Room for the closing fence is taken only where there is a block to close.
		if cut = cutTo(s, budget-len(fence)); strings.Count(cut, "```")%2 == 1 {
			cut += fence
		}
	}
	return cut
}

// cutRunes is s at most n characters, ending `…` where it was cut.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n < 1 {
		return ""
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:n-1]), " \t\n") + "…"
}

// ── the text ────────────────────────────────────────────────────────────────

// textQ is a question as the text says it: what it asks, quoted (lead); what became of it
// (head); and what was said with that (tail). The text cuts the lead and the tail where it does
// not fit, and keeps the head whole.
type textQ struct{ lead, head, tail string }

// String is the question as a message says it: what it asks, then what became of it on a line
// of its own.
func (t textQ) String() string {
	o := t.head + t.tail
	switch {
	case t.lead == "":
		return o
	case o == "":
		return t.lead
	}
	return t.lead + "\n" + o
}

// fitText is a message's text, cut to what `chat.update` takes, and NOT FROM ITS END: the readers
// of the text are those with no buttons, and its last line is how they know what to type, which
// cutting the end would drop with the later questions of a message about several. So the
// writer's text is cut first, ending `…`; then what each question asks and what was said with
// its answer, to an even share; and the line on how to answer last, down to the options' ids
// alone (answerIDs), which always stay.
//
// WHAT BECAME OF A QUESTION STAYS WHOLE: the verdict, who gave it and the resolver (textQ.head).
// The question comes first in the message, so a long one would otherwise take the room, and the
// answer would be what is cut.
//
// THE IDS OF THE QUESTIONS stand on a line of their own, before the line on how to answer: the
// blocks carry them in a footer, and a message drawn without blocks would show them nowhere, while
// whoever debugs from an id searches Slack for it, which reads the text. They are kept whole,
// and cut between ids only where nothing else is left to cut.
func fitText(writer string, qs []textQ, ids []string, answer, answerIDs string) string {
	idLine := code(ids)
	join := func(w string, qs []textQ, idLine, a string) string {
		parts := []string{w}
		for _, q := range qs {
			if s := q.String(); s != "" {
				parts = append(parts, s)
			}
		}
		for _, p := range []string{idLine, a} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		return strings.Join(parts, "\n")
	}
	full := join(writer, qs, idLine, answer)
	if slackLen(full) <= textMax {
		return full
	}
	// The writer's text, cut to what the rest leaves.
	if room := textMax - slackLen(join("", qs, idLine, answer)); room >= 1 {
		return join(cutClosed(writer, room), qs, idLine, answer)
	}
	// The writer's text down to `…`, and what the questions ask and what was said with their
	// answers sharing what is left. A lead cut to nothing takes its line break with it, so each
	// is counted for one more.
	writer = "…"
	bare := make([]textQ, len(qs))
	var pieces []string
	leads := 0
	for i, q := range qs {
		bare[i] = textQ{head: q.head}
		if q.lead != "" {
			pieces = append(pieces, q.lead)
			leads++
		}
		if q.tail != "" {
			pieces = append(pieces, q.tail)
		}
	}
	if room := textMax - slackLen(join(writer, bare, idLine, answer)) - leads; room < 2*len(pieces) {
		answer = answerIDs
	}
	if over := slackLen(join(writer, bare, idLine, answer)) - textMax; over > 0 {
		idLine = cutIDs(ids, slackLen(idLine)-over)
	}
	room := textMax - slackLen(join(writer, bare, idLine, answer)) - leads
	cut := share(pieces, room)
	out := make([]textQ, len(qs))
	for i, q := range qs {
		out[i] = textQ{head: q.head}
		if q.lead != "" {
			out[i].lead, cut = cut[0], cut[1:]
		}
		if q.tail != "" {
			out[i].tail, cut = cut[0], cut[1:]
		}
	}
	text := join(writer, out, idLine, answer)
	if slackLen(text) > textMax {
		text = cutTo(text, textMax) // only where the heads alone would not fit
	}
	return text
}

// cutIDs is the ids as code, as many whole as fit budget, ending `…` where any were left out.
func cutIDs(ids []string, budget int) string {
	out := ""
	for _, id := range ids {
		next := "`" + id + "`"
		if out != "" {
			next = out + ", " + next
		}
		if slackLen(next+", …") > budget {
			if out == "" {
				return cutTo("…", budget)
			}
			return out + ", …"
		}
		out = next
	}
	return out
}

// footer is the ids of the questions a message asks about, in a context block, its last: small
// grey text, where whoever answers does not need to read it and whoever looks for the question
// finds it. One for the message, since one for each question would spend the blocks; spread over
// elements where one does not hold them, and cut ending `…` past what the block holds.
func footer(ids []string) block {
	var els []any
	cur := ""
	for _, id := range ids {
		c := "`" + cutRunes(id, sectionMax-8) + "`"
		if cur != "" && utf8.RuneCountInString(cur)+len(", ")+utf8.RuneCountInString(c) > sectionMax-len(", …") {
			els = append(els, mrkdwn(cur))
			cur = ""
			if len(els) == contextMax {
				els[len(els)-1].(*textObj).Text += ", …"
				return block{Type: "context", Elements: els}
			}
		}
		if cur != "" {
			cur += ", "
		}
		cur += c
	}
	if cur != "" {
		els = append(els, mrkdwn(cur))
	}
	return block{Type: "context", Elements: els}
}

// share cuts lines to fit room between them: each gets an even share, and what a short line does
// not use goes to the longer ones.
func share(lines []string, room int) []string {
	out := append([]string(nil), lines...)
	order := make([]int, len(lines))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return slackLen(lines[order[a]]) < slackLen(lines[order[b]]) })
	left := len(lines)
	for _, i := range order {
		each := 0
		if left > 0 && room > 0 {
			each = room / left
		}
		out[i] = cutClosed(lines[i], each)
		room -= slackLen(out[i])
		left--
	}
	return out
}

// ── the sections ────────────────────────────────────────────────────────────

// sections cuts text into pieces a section holds, at the end of a line, so the small gap Slack
// leaves between two sections falls where a break already was. A code block is not cut unless it
// is itself longer than a section, and then it is closed and opened again across the cut. A
// line longer than a section is cut at a space.
func sections(text string) []string {
	text = strings.TrimRight(text, "\n")
	// The units a cut may fall between: a line, or a whole code block.
	type unit struct {
		lines []string
		code  bool
	}
	var units []unit
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		if strings.Count(lines[i], "```")%2 == 1 {
			u := unit{lines: []string{lines[i]}, code: true}
			for i+1 < len(lines) {
				i++
				u.lines = append(u.lines, lines[i])
				if strings.Count(lines[i], "```")%2 == 1 {
					break
				}
			}
			units = append(units, u)
			continue
		}
		units = append(units, unit{lines: []string{lines[i]}})
	}

	var out []string
	var cur []string
	size := 0
	flush := func() {
		if s := strings.Join(cur, "\n"); strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
		cur, size = nil, 0
	}
	add := func(piece string) {
		n := utf8.RuneCountInString(piece)
		if size > 0 && size+1+n > sectionMax {
			flush()
		}
		if size > 0 {
			size++
		}
		cur = append(cur, piece)
		size += n
	}
	for _, u := range units {
		whole := strings.Join(u.lines, "\n")
		if utf8.RuneCountInString(whole) <= sectionMax {
			add(whole)
			continue
		}
		if !u.code {
			for _, piece := range cutLine(whole, sectionMax) {
				add(piece)
			}
			continue
		}
		// A code block longer than a section: closed at the cut and opened again after it.
		flush()
		const fence = "```"
		var part []string
		n := 0
		for _, l := range u.lines {
			// A plain cut: this path closes and opens the block across its cuts itself.
			for _, piece := range cutPlain(l, sectionMax-2*len(fence)-2) {
				m := utf8.RuneCountInString(piece)
				if n > 0 && n+1+m+1+len(fence) > sectionMax {
					out = append(out, strings.Join(part, "\n")+"\n"+fence)
					part, n = []string{fence}, len(fence)
				}
				if n > 0 {
					n++
				}
				part = append(part, piece)
				n += m
			}
		}
		if len(part) > 0 {
			out = append(out, strings.Join(part, "\n"))
		}
	}
	flush()
	return out
}

// cutLine is one line cut into pieces of at most max characters, at a space where there is one,
// and otherwise not inside an escape (`&lt;`) or a run of backticks. A quoted line's pieces are
// each quoted, and a code span the cut falls inside is closed and opened again across it.
func cutLine(line string, max int) []string {
	const fence = "```"
	prefix := ""
	if strings.HasPrefix(line, "> ") {
		prefix = "> "
	}
	bodies := cutPlain(line, max-len(prefix)-2*len(fence))
	if len(bodies) <= 1 {
		return bodies // not cut, so nothing to quote again or to close
	}
	var out []string
	open := false
	for i, b := range bodies {
		piece := b
		if open {
			piece = fence + piece
		}
		if strings.Count(piece, fence)%2 == 1 {
			piece += fence
			open = true
		} else {
			open = false
		}
		if i > 0 {
			piece = prefix + piece
		}
		out = append(out, piece)
	}
	return out
}

// cutPlain is one line cut into pieces of at most room characters, at a space where there is
// one, and otherwise not inside an escape (`&lt;`) or a run of backticks: the pieces alone, with
// nothing quoted or closed.
func cutPlain(line string, room int) []string {
	var bodies []string
	r := []rune(line)
	for len(r) > room {
		at := room
		for i := room; i > room/2; i-- {
			if r[i] == ' ' {
				at = i
				break
			}
		}
		if at == room {
			// No space: not inside an escape, nor between the backticks of a fence.
			for j := at - 1; j > 0 && j >= at-5; j-- {
				if r[j] == ';' {
					break
				}
				if r[j] == '&' {
					at = j
					break
				}
			}
			for at > 1 && r[at-1] == '`' {
				at--
			}
		}
		bodies = append(bodies, strings.TrimRight(string(r[:at]), " "))
		r = r[at:]
		for len(r) > 0 && r[0] == ' ' {
			r = r[1:]
		}
	}
	if len(r) > 0 {
		bodies = append(bodies, string(r))
	}
	return bodies
}

// ── words as text ───────────────────────────────────────────────────────────

// escape is words somebody typed, made to show as what they are, text: `&`, `<` and `>`, which is
// all Slack asks. Unescaped, `<!channel>` in somebody's words is an @channel that notifies the
// channel, and `<@U…>` a mention (tried). Formatting such as `*b*` still applies, which is
// harmless.
func escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// quote is words as a quote, `>` before each line and no space after it: Slack keeps such a space
// on every line after the first (tried).
func quote(words string) string {
	lines := strings.Split(words, "\n")
	for i, l := range lines {
		lines[i] = ">" + l
	}
	return strings.Join(lines, "\n")
}
