// Package card finds the card of a record and writes it as text, for a client that draws no other
// kind: the command line, the tui, an agent over MCP, a chat with no blocks.
//
// A card is a json-render spec, `{root, elements}`, and a record holds it in `ui`. A RECORD THAT IS
// SHOWN BY ANOTHER ONE'S CARD NAMES IT, in `card`, by address: a release says `card:
// release-card.card.v2`, and whoever draws cards is free to be another charter. A question has the
// card of what it is about.
//
// THE CARD IS READ AS WHOEVER LOOKS, through the reader they pass, so a name shows nobody a record
// they may not read. And it is its writer's, often a model: what is written here goes to a terminal,
// so nothing in it may move the cursor, and every line of it stands behind a bar, so that no card can
// draw what looks like the client's own words. A button is never drawn. What answers a question is
// its options, which the client shows itself.
package card

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/entity"
)

const (
	// UIField holds a record's card, and AddrField the address of the record that holds it.
	UIField, AddrField = "ui", "card"

	// These bound what one card draws. An element may be listed many times, itself included, so the
	// size of a spec does not.
	mostElements = 1000
	mostLines    = 500
	mostBytes    = 32 << 10
	// mostRead bounds what is read to draw it, as it is written: a thousand blank lines, or characters
	// that show as nothing, take work and draw nothing.
	mostRead = 256 << 10
	minWidth = 24
	bar      = "│ "
)

// Reader reads the record at an address, as whoever looks.
type Reader func(addr string) (*ir.Node, error)

// Of is the card of rec: its own, or that of the record it names. Nil where it has none.
func Of(rec *ir.Node, read Reader) (*ir.Node, error) {
	if ui := object(entity.Get(rec, UIField)); ui != nil {
		return ui, nil
	}
	at := entity.Str(rec, AddrField)
	if at == "" {
		return nil, nil
	}
	n, err := read(at)
	if err != nil {
		return nil, fmt.Errorf("the card at %s: %w", at, err)
	}
	// One step and no more, so names that go round end here.
	return object(entity.Get(n, UIField)), nil
}

// OfQuestion is the card of what a question is about.
func OfQuestion(q *ir.Node, read Reader) (*ir.Node, error) {
	about := entity.Str(q, "subject")
	if about == "" {
		return nil, nil
	}
	rec, err := read(about)
	if err != nil {
		return nil, nil // what it is about may be gone, or not the reader's to see
	}
	return Of(rec, read)
}

// Tone is what a piece of a card means, for a client that has colours.
type Tone string

const (
	Plain Tone = ""
	Good  Tone = "good"
	Warn  Tone = "warn"
	Bad   Tone = "bad"
	Info  Tone = "info"
	Title Tone = "title"
	Faint Tone = "faint"
)

// marks says a tone where there is no colour.
var marks = map[Tone]string{Good: "✓", Warn: "!", Bad: "✗", Info: "i"}

var steps = map[string]struct {
	mark string
	tone Tone
}{"waiting": {"○", Faint}, "running": {"◐", Warn}, "done": {"✓", Good}, "failed": {"✗", Bad}}

type writer struct {
	els   map[string]*ir.Node
	width int
	paint func(Tone, string) string
	left  int // elements and bytes still to draw
	room  int
	read  int // bytes still to read
	lines []string
	full  bool // something was left out

	scope scope             // what an expression may name (state.go)
	moves map[string]bool   // the elements whose props hold one
	asks  map[string]asking // and what each asks to be shown
	lost  bool              // one of them cannot be worked out
}

// take is s as far as there is still something to read, and charges for it, and for being asked: a
// card may hold a great many of what is empty.
func (w *writer) take(s string) string {
	if w.read--; w.read < 0 {
		return ""
	}
	if len(s) > w.read {
		s = s[:w.read]
		w.read = -1 // and so what holds it is drawn, and nothing after
	} else {
		w.read -= len(s)
	}
	return clean(s)
}

// add writes one line, unless the card has had its room.
func (w *writer) add(l string) {
	if w.room -= len(l) + len(bar) + 1; w.room < 0 || len(w.lines) >= mostLines {
		w.full = true
		return
	}
	w.lines = append(w.lines, l)
}

// Text is a card as lines of at most width, painted by paint where there is one. A part this does not
// know is named rather than left out, so that a card never says less than it holds in silence.
func Text(spec *ir.Node, width int, paint func(Tone, string) string) (string, error) {
	root, els := entity.Str(spec, "root"), object(entity.Get(spec, "elements"))
	if root == "" || els == nil {
		return "", errors.New("a card is {root, elements}")
	}
	if typ := entity.Str(field(els, root), "type"); typ != "Card" {
		return "", errors.New("the root of a card is a Card")
	}
	if paint == nil {
		paint = func(_ Tone, s string) string { return s }
	}
	byID := make(map[string]*ir.Node, len(els.Fields))
	for i, f := range els.Fields {
		if byID[f.String] == nil {
			byID[f.String] = ir.Uncomment(els.Values[i])
		}
	}
	w := &writer{els: byID, width: max(width, minWidth) - ansi.StringWidth(bar), paint: paint, left: mostElements, room: mostBytes, read: mostRead,
		scope: scope{state: object(entity.Get(spec, "state")), index: -1}, moves: map[string]bool{}, asks: map[string]asking{}}
	for id, e := range byID {
		w.moves[id], w.asks[id] = depends(entity.Get(e, "props")), askingOf(e)
	}
	w.element(root)
	for len(w.lines) > 0 && w.lines[len(w.lines)-1] == "" {
		w.lines = w.lines[:len(w.lines)-1]
	}
	if len(w.lines) == 0 {
		return "", errors.New("the card is empty")
	}
	if w.full || w.read < 0 {
		w.lines = append(w.lines, paint(Faint, "(the rest is not shown: the card is too large)"))
	}
	// THE BAR GOES ON LAST, before each line as it is printed, so that nothing above has to have
	// thought of every newline.
	out := strings.Split(strings.Join(w.lines, "\n"), "\n")
	for i, l := range out {
		out[i] = strings.TrimRight(paint(Faint, bar)+l, " ")
	}
	return strings.Join(out, "\n"), nil
}

func (w *writer) element(id string) {
	e := w.els[id]
	p := entity.Get(e, "props")
	for _, n := range []*ir.Node{e, p} { // a member is found by looking through them
		if n != nil {
			w.read -= len(n.Fields)
		}
	}
	if w.left--; w.left < 0 || w.read < 0 {
		w.full = true
	}
	if w.full {
		return
	}
	typ := w.take(entity.Str(e, "type"))
	asks := w.asks[id]
	// Of a list in a list, json-render asks this of the outer one, and a reader would take it to be of the
	// inner: what is shown as failed would be what is not. Its card is refused, and so is this part here.
	w.lost = asks.words || len(asks.each) > 0 && w.scope.index >= 0
	for _, c := range asks.element {
		if !w.holds(c) && !w.lost {
			return
		}
	}
	if w.moves[id] {
		p = w.value(p)
	}
	if w.lost {
		w.say(Faint, "("+typ+" is not shown: it depends on something text cannot work out)")
		return
	}
	str := func(k string) string { return w.scalar(entity.Get(p, k)) }
	// must is what a part says nothing without: a failure that is not known is not no failure.
	must := func(k string) string {
		if s := str(k); s != "" || w.read < 0 {
			return s
		}
		return "(no value)"
	}
	before := len(w.lines)
	switch typ {
	case "Card", "Panel":
		w.say(Title, str("title"))
		w.say(Faint, str("subtitle"))
		w.gap()
		from := len(w.lines)
		w.children(e, id)
		w.unlessNone(typ == "Panel", e, before, from)
	case "Section", "Fields", "Actions", "Stats":
		w.children(e, id)
		w.gap()
	case "Steps":
		w.say(Title, str("title"))
		from := len(w.lines)
		w.children(e, id)
		w.unlessNone(true, e, before, from)
		w.gap()
	case "Step":
		s, ok := steps[str("status")]
		if !ok {
			s.mark = "?"
		}
		w.hang(s.tone, s.mark+" ", must("title"))
		w.hang(Faint, "  ", str("note"))
		w.hang(Faint, "  ", str("url"))
	case "Stat", "Field":
		t := Tone(str("tone"))
		value := must("value")
		if m := marks[t]; m != "" {
			value = m + " " + value
		}
		w.hang(t, must("label")+": ", value)
	case "Callout":
		t := Tone(str("tone"))
		head := str("title")
		if head == "" {
			w.hang(t, marks[t]+" ", must("text"))
		} else {
			w.hang(t, marks[t]+" ", head)
			w.hang(Plain, "  ", must("text"))
		}
		w.gap()
	case "Text":
		t := map[string]Tone{"bold": Title, "muted": Faint}[str("style")]
		w.prose(t, must("content"))
		w.gap()
	case "LinkButton":
		w.hang(Plain, "→ ", str("label"))
		w.hang(Info, "  ", str("url"))
	case "Table":
		var rows [][]string
		if h := w.cells(entity.Get(p, "headers")); len(h) > 0 {
			rows = append(rows, h)
		}
		for _, r := range w.list(entity.Get(p, "rows")) {
			rows = append(rows, w.cells(r))
		}
		w.table(rows)
	case "Chart":
		w.say(Title, str("title"))
		w.table(w.chart(entity.Get(p, "chart")))
	case "Divider":
		w.add(w.paint(Faint, strings.Repeat("─", min(w.width, 40))))
	default:
		// A Button among them: it would look like an answer, and it is none.
		if typ == "" {
			typ = "a part it names and does not hold"
		}
		w.say(Faint, "("+typ+" is not shown as text)")
	}
}

// unlessNone takes the title of a part back, to line before, where the parts it was to hold drew nothing
// from line from: a list of what failed is not shown when nothing did.
func (w *writer) unlessNone(may bool, e *ir.Node, before, from int) {
	if may && !w.full && w.read >= 0 && len(w.lines) == from && len(w.list(entity.Get(e, "children"))) > 0 {
		w.lines = w.lines[:before]
	}
}

func (w *writer) children(e *ir.Node, id string) {
	if by := object(entity.Get(e, "repeat")); by != nil {
		w.repeat(by, w.asks[id].each, func() { w.each(e) })
		return
	}
	w.each(e)
}

// each draws the children of e once.
func (w *writer) each(e *ir.Node) {
	for _, c := range w.list(entity.Get(e, "children")) {
		if w.full {
			return
		}
		if c != nil && c.Type == ir.StringType {
			w.element(c.String)
		}
	}
}

func (w *writer) gap() {
	if n := len(w.lines); n > 0 && w.lines[n-1] != "" {
		w.add("")
	}
}

func (w *writer) say(t Tone, s string) { w.hang(t, "", s) }

// hang writes s after lead, and what does not fit under where s began. A lead that leaves no room for
// that is written as part of it.
func (w *writer) hang(t Tone, lead, s string) {
	if s == "" {
		return
	}
	lead = oneLine(lead)
	in := ansi.StringWidth(lead)
	if in > w.width/2 {
		s, lead, in = lead+s, "", 0
	}
	for i, l := range wrap(s, w.width-in) {
		if w.full {
			return
		}
		before := strings.Repeat(" ", in)
		if i == 0 {
			before = lead
		}
		if strings.HasSuffix(lead, ": ") { // a label is not what has the tone
			w.add(before + w.paint(t, l))
		} else {
			w.add(w.paint(t, before+l))
		}
	}
}

// wrap is s in lines of at most width. ansi.Wrap alone runs over near a hyphen.
func wrap(s string, width int) []string {
	return strings.Split(ansi.Hardwrap(ansi.Wrap(s, width, ""), width, true), "\n")
}

func oneLine(s string) string { return strings.ReplaceAll(s, "\n", " ") }

// prose writes markdown as a person reads it: no marks of emphasis, and code as it stands.
func (w *writer) prose(t Tone, s string) {
	code := false
	for l := range strings.SplitSeq(s, "\n") {
		if w.full {
			return
		}
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			code = !code
			continue
		}
		if code {
			for _, part := range strings.Split(ansi.Hardwrap(l, w.width-2, true), "\n") {
				w.add(w.paint(diffTone(l), "  "+part))
			}
			continue
		}
		plain := strings.ReplaceAll(l, "**", "")
		plain = emphasis.ReplaceAllString(link.ReplaceAllString(plain, "$1 ($2)"), "$1$2$3")
		switch {
		case plain == "":
			w.gap()
		case strings.HasPrefix(l, "**") && strings.HasSuffix(l, "**"), strings.HasPrefix(l, "#"):
			w.say(Title, strings.TrimLeft(plain, "# "))
		case strings.HasPrefix(l, "- "), strings.HasPrefix(l, "* "):
			w.hang(t, "• ", plain[2:])
		default:
			w.say(t, plain)
		}
	}
}

// A link as its words and its address, and words in italics as words.
var (
	link     = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
	emphasis = regexp.MustCompile(`(^|[\s(])[*_]([^*_\s](?:[^*_]*[^*_\s])?)[*_]($|[\s).,:;])`)
)

// diffTone colours the lines a change adds and removes.
func diffTone(l string) Tone {
	switch {
	case strings.HasPrefix(l, "+"):
		return Good
	case strings.HasPrefix(l, "-"):
		return Bad
	}
	return Plain
}

// table writes rows in columns; or, where they do not fit, each row as lines.
func (w *writer) table(rows [][]string) {
	var wide []int
	for _, r := range rows {
		for i, c := range r {
			if i == len(wide) {
				wide = append(wide, 0)
			}
			wide[i] = max(wide[i], ansi.StringWidth(c))
		}
	}
	total := 2 * max(len(wide)-1, 0)
	for _, n := range wide {
		total += n
	}
	for i, r := range rows {
		if w.full {
			return
		}
		t := Plain
		if i == 0 {
			t = Title
		}
		if total > w.width {
			w.hang(t, "• ", strings.Join(r, " · "))
			continue
		}
		var b strings.Builder
		for j, c := range r {
			b.WriteString(c + strings.Repeat(" ", wide[j]-ansi.StringWidth(c)+2))
		}
		w.add(w.paint(t, strings.TrimRight(b.String(), " ")))
	}
	w.gap()
}

// chart is a chart's numbers, in rows.
func (w *writer) chart(c *ir.Node) [][]string {
	if segs := w.list(entity.Get(c, "segments")); len(segs) > 0 {
		rows := [][]string{{"", "Value"}}
		for _, s := range segs {
			rows = append(rows, []string{oneLine(w.scalar(entity.Get(s, "label"))), oneLine(w.scalar(entity.Get(s, "value")))})
		}
		return rows
	}
	series := w.list(entity.Get(c, "series"))
	head := []string{""}
	values := make([][]string, len(series))
	for i, s := range series {
		head = append(head, oneLine(w.scalar(entity.Get(s, "name"))))
		values[i] = w.cells(entity.Get(s, "values"))
	}
	rows := [][]string{head}
	for i, name := range w.cells(entity.Get(c, "categories")) {
		row := []string{name}
		for _, vs := range values {
			if w.read--; w.read < 0 { // as many as the names times the series, however few are written
				return rows
			}
			v := ""
			if i < len(vs) {
				v = vs[i]
			}
			row = append(row, v)
		}
		rows = append(rows, row)
	}
	return rows
}

func object(n *ir.Node) *ir.Node {
	if n = ir.Uncomment(n); n == nil || n.Type != ir.ObjectType {
		return nil
	}
	return n
}

// field is a member by its whole name: an element's id may hold a dot.
func field(n *ir.Node, name string) *ir.Node {
	for i, f := range n.Fields {
		if f.String == name {
			return ir.Uncomment(n.Values[i])
		}
	}
	return nil
}

// list is what an array holds, as far as there is still something to read.
func (w *writer) list(n *ir.Node) []*ir.Node {
	if n = ir.Uncomment(n); n == nil || n.Type != ir.ArrayType {
		return nil
	}
	if w.read -= len(n.Values); w.read < 0 {
		return nil
	}
	out := make([]*ir.Node, len(n.Values))
	for i, v := range n.Values {
		out[i] = ir.Uncomment(v)
	}
	return out
}

func (w *writer) cells(n *ir.Node) []string {
	var out []string
	for _, v := range w.list(n) {
		out = append(out, oneLine(w.scalar(v)))
	}
	return out
}

func (w *writer) scalar(n *ir.Node) string {
	n = ir.Uncomment(n)
	switch {
	case n == nil:
		return ""
	case n.Type == ir.StringType:
		return w.take(n.String)
	case n.Int64 != nil:
		return strconv.FormatInt(*n.Int64, 10)
	case n.Float64 != nil && !math.IsNaN(*n.Float64):
		return strconv.FormatFloat(*n.Float64, 'f', -1, 64)
	case n.Type == ir.BoolType:
		return strconv.FormatBool(n.Bool)
	}
	return ""
}

// clean is s with nothing a terminal would act on, and nothing a reader does not see: what makes text
// read in another order than it is written, or that hides words from a person and not from a model.
func clean(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(ansi.Strip(s), "\r\n", "\n"), "\t", "    ")
	return strings.Map(func(r rune) rune {
		if r != '\n' && unicode.In(r, unicode.C, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return -1
		}
		return r
	}, s)
}
