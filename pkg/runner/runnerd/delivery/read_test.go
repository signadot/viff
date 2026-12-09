package delivery

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// literal is items of the sizes given, oldest first, their ids from first on.
func literal(first int, sizes ...int) []item {
	var out []item
	for i, n := range sizes {
		id := fmt.Sprint(first + i)
		out = append(out, item{id: id, head: fmt.Sprintf("t%04d bo (comment %s)", first+i, id), body: strings.Repeat("x", n)})
	}
	return out
}

// A READ COMPOSES ON ITEM BOUNDARIES: an item that fits is whole, one too big for any page is its
// stub and the walk goes past it, so the discussion beside it is still read (Scott's case, a 30
// KiB bot comment among short ones); a run ends between items and says where; past it up to
// stubsNamed items are named and the rest counted; and nothing written is over the room.
func TestAReadComposerFillsOnItemBoundaries(t *testing.T) {
	// Ten older comments of 1000 bytes, then 100, 30000, 200 and 4000, the newest.
	items := append(literal(1, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000), literal(11, 100, 30000, 200, 4000)...)
	const room = 6000

	w := fill(items, 7, room, 0, stubsNamed, "comment", true)
	text := w.past + w.held
	if len(text) > room {
		t.Errorf("a window of %d bytes in %d", len(text), room)
	}
	if !strings.Contains(text, "\nt0012 bo (comment 12): left out, 30000 bytes; read it whole with comment: 12") {
		t.Errorf("the 30000-byte comment is not its stub:\n%s", text)
	}
	for _, id := range []string{"11", "13", "14"} {
		if !strings.Contains(w.held, "(comment "+id+"): xxx") {
			t.Errorf("comment %s, beside the long one, is not whole", id)
		}
	}
	if w.whole != 4 || w.stubbed != 1 || w.first != "14" || w.last != "10" {
		t.Errorf("the window covers %d whole and %d stubbed, from %s back to %s", w.whole, w.stubbed, w.first, w.last)
	}
	// The nine before them do not fit and are no larger than the room: named, the nearest first
	// as far as the room goes, and the rest, with the 7 never read, counted.
	if w.named == 0 || w.unnamed != 9-w.named+7 || !strings.HasPrefix(w.past, fmt.Sprintf("\nand %d more, older, not named here\n", w.unnamed)) ||
		!strings.Contains(w.past, "(comment 9): left out, 1000 bytes; read it whole with comment: 9") {
		t.Errorf("past the window: %d named, %d counted:\n%s", w.named, w.unnamed, w.past)
	}
	// Oldest first in what it writes, whichever way it walked.
	if i, j := strings.Index(text, "(comment 11)"), strings.Index(text, "(comment 14)"); i < 0 || j < i {
		t.Errorf("the window is not oldest first:\n%s", text)
	}

	// A page from past comment 10: the long one is its stub, the page ends between items and
	// says the last it covered, and with a limit the items past it are named up to stubsNamed.
	p := part{noun: "comment(s) on the issue", by: "comment", name: "comments", total: len(items) + 300}
	rest, ok := itemsAfter(append(items, literal(15, make([]int, 300)...)...), "10")
	if !ok {
		t.Fatal("comment 10 is not among them")
	}
	p.items = rest
	out := p.page("10", room, 4)
	if len(out) > room {
		t.Errorf("a page of %d bytes in %d", len(out), room)
	}
	for _, want := range []string{
		"300 more past comment 14: read on with part: comments, after: 14",
		"(comment 12): left out, 30000 bytes; read it whole with comment: 12",
		"(comment 13): xxx", "(comment 15): left out, 0 bytes; read it whole with comment: 15",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the page lacks %q:\n%s", want, strings.ReplaceAll(out, strings.Repeat("x", 100), "x…"))
		}
	}
	if strings.Contains(out, "(comment 10)") || !strings.HasPrefix(out, "314 comment(s) on the issue, oldest first, from past comment 10: 4 here, comment 11 to comment 14") {
		t.Errorf("the page does not begin past comment 10:\n%.300s", out)
	}
	// Room for every stub: they stop at stubsNamed, and the rest are counted.
	r := fill(p.items, 0, 1<<20, 4, stubsNamed, "comment", false)
	if r.named != stubsNamed || r.unnamed != 300-stubsNamed || !strings.HasSuffix(r.past, fmt.Sprintf("\nand %d more, after those, not named here", 300-stubsNamed)) {
		t.Errorf("past a page with room: %d named, %d counted", r.named, r.unnamed)
	}
	// A part read to its end says so, and names no `after`.
	p.items, p.total = literal(1, 10, 10), 2
	if out := p.page("", room, 0); !strings.HasSuffix(out, "\nthat is the last of them") || strings.Contains(out, "after:") {
		t.Errorf("a whole part:\n%s", out)
	}
}

// AN OVERVIEW SHARES ITS BUDGET MAX-MIN FAIRLY: a part that needs less than an equal share is held
// whole, and the rest share what it leaves, each on item boundaries within its share.
func TestAnOverviewSharesItsBudgetFairly(t *testing.T) {
	if got := fmt.Sprint(fairShare([]int{2000, 20000, 20000}, 12000)); got != "[2000 5000 5000]" {
		t.Errorf("the shares: %s", got)
	}
	mk := func(name string, n, each int) part {
		var sizes []int
		for range n {
			sizes = append(sizes, each)
		}
		return part{noun: "comment(s) " + name, by: "comment", name: "comments", items: literal(1, sizes...), total: n}
	}
	small, a, b := mk("small", 4, 450), mk("a", 20, 970), mk("b", 20, 970)
	var sections []section
	for _, p := range []part{small, a, b} {
		need := headRoom
		for _, it := range p.items {
			need += len(it.whole())
		}
		sections = append(sections, section{need: need, render: func(share int) (string, bool) { return p.window(share, 0) }})
	}
	fixed := strings.Repeat("f", 1000)
	out := overview(append([]section{{fixed: fixed}}, sections...), 13000)
	if len(out) > 13000 {
		t.Errorf("an overview of %d bytes in 13000", len(out))
	}
	parts := strings.Split(out, "\n4 comment(s) small")
	if len(parts) != 2 {
		t.Fatalf("no small part:\n%s", out)
	}
	smallText, rest, _ := strings.Cut("\n4 comment(s) small"+parts[1], "\n20 comment(s) a")
	aText, bText, _ := strings.Cut("\n20 comment(s) a"+rest, "\n20 comment(s) b")
	bText = "\n20 comment(s) b" + bText
	if strings.Contains(smallText, "left out") || strings.Count(smallText, ": xxx") != 4 {
		t.Errorf("the small part is not whole:\n%s", smallText)
	}
	for name, text := range map[string]string{"a": aText, "b": bText} {
		held := strings.Count(text, ": xxx")
		if len(text) < 4000 || len(text) > 6000 || held < 3 || held > 5 {
			t.Errorf("part %s: %d bytes, %d held whole, want about 5000:\n%.300s", name, len(text), held, text)
		}
		if !strings.Contains(text, "read them all in order with part: comments") {
			t.Errorf("part %s does not say what reads the rest: %.300s", name, text)
		}
	}
}

// A BODY LARGER THAN A RESULT IS READ ON BY OFFSET: each piece at a character's edge, saying which
// bytes it is and the offset that reads on, and the pieces together are the body.
func TestABodyIsReadOnByOffset(t *testing.T) {
	body := strings.Repeat("é", 3000) + "\nand\nmore"
	var got strings.Builder
	from := 0
	for range 10 {
		out, refused := bodyAt("The description, as its author wrote it", "the description", body, from, 2000)
		if refused != "" || len(out) > 2000 || !utf8.ValidString(out) {
			t.Fatalf("from %d: %q, %d bytes", from, refused, len(out))
		}
		head, text, _ := strings.Cut(out, "\n    ")
		got.WriteString(strings.ReplaceAll(text, "\n    ", "\n"))
		_, next, more := strings.Cut(head, "; the rest with offset: ")
		if !more {
			break
		}
		fmt.Sscan(next, &from)
	}
	if got.String() != body {
		t.Errorf("the pieces are not the body: %d bytes of %d", got.Len(), len(body))
	}
	if _, refused := bodyAt("x", "the description", body, 99999, 2000); refused != fmt.Sprintf("offset 99999 is past the end of the description, which is %d bytes", len(body)) {
		t.Errorf("an offset past the end: %q", refused)
	}
}

// A READ'S ARGUMENTS ARE REFUSED PLAINLY where they do not make one read, the same way for the
// tool and the runner, before anything is asked.
func TestAReadsArgumentsAreCheckedBeforeAnythingIsAsked(t *testing.T) {
	for _, tc := range []struct {
		op     string
		fields map[string]string
		says   string
	}{
		{OpGitHubReadPR, map[string]string{"part": "threads"}, `this read does not give the part "threads" yet: a later change of the runner brings it. The parts it gives: description, comments`},
		{OpGitHubIssueRead, map[string]string{"part": "links"}, `this read does not give the part "links" yet`},
		{OpGitHubIssueRead, map[string]string{"part": "reviews"}, `this read has no part "reviews". The parts it gives: description, comments`},
		{OpGitHubIssueRead, map[string]string{"after": "3040"}, "`after` reads on in a part"},
		{OpGitHubIssueRead, map[string]string{"part": "comments", "after": "the second one"}, "`after` is the id of the item to read on past, as a result named it, a number, and \"the second one\" is none"},
		{OpGitHubIssueRead, map[string]string{"limit": "-1"}, "`limit` is the most items a page holds, a whole number from 0, and \"-1\" is none"},
		{OpGitHubIssueRead, map[string]string{"limit": "many"}, "`limit` is the most items a page holds"},
		{OpGitHubIssueRead, map[string]string{"part": "comments", "offset": "10"}, "`offset` reads on in one body"},
		{OpGitHubIssueRead, map[string]string{"comment": "800", "part": "comments"}, "a read is of one thing: `comment` reads one whole, and `part` reads a part"},
		{OpGitHubReadPR, map[string]string{"comment": "800", "review": "5"}, "a read is of one thing: give `comment` or `review`, not both"},
		{OpGitHubReadPR, map[string]string{"review": "5", "limit": "3"}, "`limit` is the most items a page holds, and `review` reads one whole"},
		{OpGitHubIssueRead, map[string]string{"comment": "x"}, "`comment` is a comment's id, a number, and \"x\" is none"},
		{OpLinearIssueRead, map[string]string{"comment": "a b"}, "`comment` is a comment's id, and \"a b\" is none"},
		{OpGitHubIssueRead, map[string]string{"part": "description", "offset": "10"}, ""},
		{OpGitHubReadPR, map[string]string{"review": "5", "offset": "10"}, ""},
		{OpLinearIssueRead, map[string]string{"part": "comments", "after": "5f1c-aa", "limit": "5"}, ""},
		{OpGitHubIssueRead, map[string]string{"limit": "0", "offset": "0"}, ""},
	} {
		if got := ReadRefusal(tc.op, tc.fields); tc.says == "" && got != "" || !strings.HasPrefix(got, tc.says) {
			t.Errorf("%s %v: %q, want %q", tc.op, tc.fields, got, tc.says)
		}
	}
}
