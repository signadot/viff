package slack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/entity"
)

// A card: an input's `ui`, a json-render spec, drawn by the card service (web/cards) and shown in
// place of the writer's text.
//
// THE CARD IS THE WRITER'S, AND THE BUTTONS THAT ANSWER ARE NOT. The writer is often a model. What
// answers a question is laid from the options on its record (layout), under the card, and a card
// that holds a button of its own that carries something is refused (presses): a click is known by
// what its button carries (click.go), so such a card could write "Hold" on `proceed`.
//
// A CARD ONLY EVER ADDS. The text is sent beside it, and stands in its place where it cannot be
// drawn, where Slack refuses it, and where the message has no room for it. The status then says why
// (cardErrorField), which is for its writer.

// The status's fields about a card: why it is not shown, or not as drawn; the fingerprint of the
// message without it, which says whether a message needs redrawing while the service is down; and the
// digest of the `ui` that the card shown was drawn of, which says whether that is still the card.
const cardErrorField, bareField, cardField = "cardError", "postedBare", "postedCard"

// earlier leads a cardError about a card that stands and is not of the input's `ui` as it now is.
const earlier = "the card shown is of an earlier ui: "

// cardProblem is why a card is not shown. EVERYONE MAY READ A STATUS, and a card may say what they may
// not read, so why is this program's own words, and what the service or Slack said goes to the log.
type cardProblem struct {
	why  string
	down bool // it may pass, so the card is asked for again, and what a message shows is left
}

// String is why, and "" for a card that is shown.
func (p *cardProblem) String() string {
	if p == nil {
		return ""
	}
	return p.why
}

var (
	noCards    = &cardProblem{why: "this iod draws no cards (-cards)"}
	cardsDown  = &cardProblem{why: "the card service does not answer", down: true}
	failedOn   = &cardProblem{why: "the card service failed on the card"}
	refusedOne = &cardProblem{why: "Slack refused the card as it was drawn"}
)

// Cards is the card service.
type Cards struct {
	url string
	cl  *http.Client
	now func() time.Time

	mu sync.Mutex
	// drawn is what each spec came to, by digest: a pass runs every few seconds over inputs that
	// seldom change.
	drawn map[[sha256.Size]byte]*drawnCard
	swept time.Time
	// apart is how long it last was between two passes that wanted a card, which says how lately one that
	// is still wanted was asked for (first).
	apart time.Duration
	// A SERVICE THAT DOES NOT ANSWER IS LEFT ALONE UNTIL retry, and for longer each time: a pass says
	// one message after another, and one that waited for every card would keep the answer to an
	// unrelated question waiting with it.
	retry time.Time
	pause time.Duration
}

// drawnCard is what one spec came to, or what is known of it so far.
type drawnCard struct {
	card
	problem *cardProblem
	used    time.Time
	settled bool // it is not asked for again
	// A CARD THE SERVICE CANNOT LIVE THROUGH IS LEFT ALONE FOR LONGER THAN THE SERVICE IS: fails
	// counts the times the service was well and did not answer about this one, and retry is when to
	// ask again. While the service is left alone one card at a time is asked for, and those that have
	// never failed come first (first), so that however many it dies of, a new one is drawn.
	fails int
	retry time.Time
}

// card is a drawn card: in Slack's newer blocks, and in those Slack has always had, for where it
// refuses the newer ones.
type card struct{ blocks, plain []block }

const (
	firstPause, longestPause = 10 * time.Second, time.Minute
	firstWait, longestWait   = time.Minute, 5 * time.Minute
	// failsOf is how many times a card that the service answers it failed on is asked for.
	failsOf = 3
	// keepDrawn is how long a card no pass asks for is kept.
	keepDrawn = 10 * time.Minute
	// answerMax is the most the service answers, in bytes (web/cards/server.mjs).
	answerMax = 1 << 20
)

// probe is a card that any service draws, asked for to tell a service that is down from a card it fails
// on.
var probe = []byte(`{"spec": {"root": "card", "elements": {"card": {"type": "Card", "props": {"title": "Is the card service well?"}, "children": []}}}}`)

// NewCards is the card service at url.
func NewCards(url string) *Cards {
	return &Cards{url: strings.TrimSuffix(url, "/"), cl: &http.Client{Timeout: 5 * time.Second}, now: time.Now,
		drawn: map[[sha256.Size]byte]*drawnCard{}}
}

// specOf is the card an input asks for, as the service takes it; nil where it asks for none.
func specOf(input *ir.Node) ([]byte, error) {
	ui := ir.Uncomment(entity.Get(input, "ui"))
	if ui == nil || ui.Type == ir.NullType {
		return nil, nil
	}
	return json.Marshal(map[string]any{"spec": entity.ToObj(ui)})
}

// digestOf is a short digest of the card an input asks for, for its status. It is of the spec and not
// of the drawing, so that it is known while nothing draws.
func digestOf(input *ir.Node) string {
	spec, err := specOf(input)
	if err != nil || spec == nil {
		return ""
	}
	sum := sha256.Sum256(spec)
	return hex.EncodeToString(sum[:8])
}

// draw is the card of an input, none where it asks for none. What is wrong with one is logged where the
// service is asked, and so not on every pass.
func (c *Cards) draw(ctx context.Context, input *ir.Node, log func(string, ...any)) (card, *cardProblem) {
	spec, err := specOf(input)
	switch {
	case err == nil && spec == nil:
		return card{}, nil
	case c == nil:
		return card{}, noCards
	case err != nil:
		return card{}, &cardProblem{why: "the card is not JSON"}
	}
	key := sha256.Sum256(spec)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	d := c.drawn[key]
	if d == nil {
		d = &drawnCard{problem: cardsDown}
		c.drawn[key] = d
	} else {
		c.apart = now.Sub(d.used)
	}
	d.used = now
	if d.settled || now.Before(d.retry) || now.Before(c.retry) || d.fails > 0 && c.first(now) {
		return d.card, d.problem
	}
	doubted := c.pause > 0
	c.mu.Unlock()
	got, problem, detail, its := c.askWell(ctx, spec, doubted)
	if problem != nil {
		log("slack out: a card is said as its text: %s: %v", problem.why, detail)
	}
	c.mu.Lock()
	now = c.now()
	d.card, d.problem, d.settled = got, problem, true
	if problem == cardsDown || problem == failedOn {
		if its {
			d.fails++
			d.retry = now.Add(min(firstWait<<min(d.fails-1, 10), longestWait))
		}
		if d.settled = problem == failedOn && d.fails >= failsOf; !d.settled {
			d.problem = &cardProblem{why: problem.why, down: true}
		}
	}
	if problem == cardsDown {
		c.pause = min(max(2*c.pause, firstPause), longestPause)
		c.retry = now.Add(c.pause)
	} else { // it answered
		c.pause, c.retry = 0, time.Time{}
	}
	if now.Sub(c.swept) > keepDrawn {
		maps.DeleteFunc(c.drawn, func(_ [sha256.Size]byte, d *drawnCard) bool { return now.Sub(d.used) > keepDrawn })
		c.swept = now
	}
	return d.card, d.problem
}

// askWell is ask, and whether what went wrong is the card's own fault. AN OUTAGE IS NO CARD'S: a service
// in doubt is asked for the probe before a card is sent, and one that fails on a card is asked for it
// after, so what a long outage leaves behind is no card that waits its own wait.
func (c *Cards) askWell(ctx context.Context, spec []byte, doubted bool) (_ card, _ *cardProblem, detail error, its bool) {
	if doubted {
		if _, problem, detail := c.ask(ctx, probe); problem != nil {
			return card{}, cardsDown, detail, false
		}
	}
	got, problem, detail := c.ask(ctx, spec)
	if problem == failedOn {
		if _, p, d := c.ask(ctx, probe); p != nil {
			return card{}, cardsDown, d, false
		}
	}
	return got, problem, detail, !unreached(detail)
}

// first is whether a card that has never failed waits to be asked for. One that no pass has wanted for
// a pass or two does not count: its input may be gone.
func (c *Cards) first(now time.Time) bool {
	for _, d := range c.drawn {
		if !d.settled && d.fails == 0 && now.Sub(d.used) <= max(longestPause, min(2*c.apart, keepDrawn)) {
			return true
		}
	}
	return false
}

// unreached is whether err is of finding nobody to ask.
func unreached(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// ask has the service draw spec. detail is for the log alone.
func (c *Cards) ask(ctx context.Context, spec []byte) (_ card, _ *cardProblem, detail error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"/slack", bytes.NewReader(spec))
	if err != nil {
		return card{}, cardsDown, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.cl.Do(req)
	if err != nil {
		return card{}, cardsDown, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, answerMax+1))
	if err != nil {
		return card{}, cardsDown, err
	}
	var out struct {
		Blocks []json.RawMessage `json:"blocks"`
		Plain  []json.RawMessage `json:"plain"`
		Error  string            `json:"error"`
		At     string            `json:"at"`
	}
	refused := func(why string) (card, *cardProblem, error) {
		return card{}, &cardProblem{why: why}, errors.New(cutRunes(out.Error, 1000))
	}
	if len(body) > answerMax {
		return refused("the card is too large")
	}
	decodes := json.Unmarshal(body, &out)
	switch {
	case resp.StatusCode == http.StatusUnprocessableEntity && elementID.MatchString(out.At):
		return refused("the card service refused the card, at its element " + out.At)
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return refused("the card service refused the card")
	case resp.StatusCode == http.StatusInternalServerError:
		return card{}, failedOn, errors.New(cutRunes(out.Error, 1000))
	case resp.StatusCode != http.StatusOK || decodes != nil:
		return card{}, cardsDown, fmt.Errorf("it answered %s, and no card", resp.Status)
	case len(out.Blocks) == 0:
		return refused("the card draws nothing")
	}
	for _, b := range slices.Concat(out.Blocks, out.Plain) {
		var v any
		if json.Unmarshal(b, &v) != nil || presses(v) {
			return refused("the card holds a button that is not a link")
		}
	}
	return card{blocks: ready(out.Blocks), plain: ready(out.Plain)}, nil, nil
}

// elementID is an element's id that is fit to repeat: a name, and not words.
var elementID = regexp.MustCompile(`^[\w-]{1,40}$`)

// theRest stands at the end of a card that is cut.
var theRest = block{ready: json.RawMessage(`{"type": "context", "elements": [{"type": "mrkdwn", "text": "The rest of this card is not shown: it is too large."}]}`)}

// over draws the card above d, as with lays it out, as far as a message has room for it. THE CARD GIVES
// WAY TO THE BUTTONS: the questions are what somebody is waiting on. Slack does not count the blocks inside
// a card's own, such as a panel's (tried: 45 blocks and 5 panels of 10).
func (c card) over(d drawn, problem *cardProblem, with func([]block) drawn) drawn {
	d.cardErr = problem
	for _, head := range [][]block{c.plain, c.blocks} {
		if len(head) == 0 {
			continue
		}
		w, cut := with(head), (*cardProblem)(nil)
		if keep := fits(head, w.blocks); keep < len(head) {
			// As much of the card as there is room for, and a line that says that it is not all.
			if keep == 0 {
				d.cardErr = &cardProblem{why: "the questions leave no room for the card in what Slack takes in a message"}
				continue
			}
			w, cut = with(append(head[:keep:keep], theRest)), &cardProblem{why: "the end of the card is not shown: it is more than Slack takes in a message"}
		}
		w.cardErr = cut
		less := d
		w.without = &less
		d = w
	}
	return d
}

// fits is how many of the card's blocks there is room for in a message of all these: every one, or as many
// as leave room for theRest.
func fits(head, all []block) int {
	n, size := len(all), 0
	for _, b := range all {
		size += weight(b)
	}
	if n <= blocksMax && size <= sizeMax {
		return len(head)
	}
	n, size = n+1, size+weight(theRest)
	keep := len(head)
	for ; keep > 0 && (n > blocksMax || size > sizeMax); keep-- {
		n, size = n-1, size-weight(head[keep-1])
	}
	return keep
}

// sizeMax is the most that a message's blocks weigh. Slack took 223,000 and refused 256,000 (tried).
const sizeMax = 220_000

// weight is how long b is as Slack counts it: its JSON with each character that is not ASCII written as
// \uXXXX, and a slash as two (tried: 58,000 characters of Chinese are refused). web/cards counts the same.
func weight(b block) int {
	js, err := marshal(b)
	if err != nil {
		return 0 // and the send says so
	}
	n := 0
	for _, r := range string(js) {
		switch {
		case r >= 0x10000:
			n += 12
		case r >= 0x80:
			n += 6
		case r == '/':
			n += 2
		default:
			n++
		}
	}
	return n
}

// presses says whether a drawn block holds a button that does more than open a link.
func presses(v any) bool {
	switch v := v.(type) {
	case []any:
		return slices.ContainsFunc(v, presses)
	case map[string]any:
		if v["type"] == "button" {
			url, _ := v["url"].(string)
			_, carries := v["value"]
			return url == "" || carries
		}
		for _, x := range v {
			if presses(x) {
				return true
			}
		}
	}
	return false
}

// ready is blocks somebody else drew, sent as they are.
func ready(bs []json.RawMessage) []block {
	out := make([]block, len(bs))
	for i, b := range bs {
		out[i] = block{ready: b}
	}
	return out
}

// send says d by say, and answers what of it Slack took: the whole; or where it refuses the blocks
// of a card, the same with the card in older blocks; or else without the card. A workspace that
// lacks a newer block costs the card its looks, and nobody the message nor its buttons.
func (d drawn) send(log func(string, ...any), say func(drawn) error) (drawn, error) {
	err := say(d)
	for d.without != nil && blocksRefused(err) {
		log("slack out: %s: %v", refusedOne.why, err)
		d = *d.without
		d.cardErr = refusedOne
		err = say(d)
	}
	return d, err
}

// bare is d without its card.
func (d drawn) bare() drawn {
	for d.without != nil {
		d = *d.without
	}
	return d
}

// blocksRefused reports whether Slack would not have a message for its blocks, or for how long it is.
func blocksRefused(err error) bool {
	return err != nil && slices.ContainsFunc([]string{"invalid_blocks", "msg_blocks_too_long", "msg_too_long", "msg_too_large"},
		func(why string) bool { return strings.Contains(err.Error(), why) })
}
