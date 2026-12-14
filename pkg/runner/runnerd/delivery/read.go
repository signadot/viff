package delivery

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// THE READS OF A PULL REQUEST, A GITHUB ISSUE AND A LINEAR ISSUE are composed here, under one
// rule: A RESULT NAMES OR COUNTS EVERY ITEM IT DOES NOT HOLD, AND EVERY CUT SAYS THE CALL THAT
// RETURNS THE REST. A read is composed to its doer's budget (Task.ResultBudget), and what does
// not fit is a stub line, the item's id and size and the call that reads it whole, never a body
// cut in place; past stubsNamed stub lines, or what the budget leaves room for, the rest are
// counted, and the part's call reads them. Each read takes the same arguments beside its step's, none of them a step
// field, so what gives a task the read gives it every part:
//
//   - `part`: omitted, the overview (the fields, then each part, as much of it as fits, the newest
//     first); `description`, the description alone; `comments`, the comments a page at a time,
//     oldest first; on a pull request also `reviews`, `diff-comments` (those on lines of its
//     diff), `threads` (the same comments by thread, with whether each is resolved), `files`,
//     `commits` and `checks`, a page at a time the same way. `diff` is refused as a later part:
//     the runner never diffs, and a later change gives the diff on the task's own checkout.
//   - `after`: a part's page from past the item with this id, one the last result named.
//   - `before`: a part's page of the items just before the item with this id, in the part's order
//     (oldest first; a pull request's files in GitHub's order, its checks by name).
//   - `limit`: the most items a page holds; the budget alone where it is 0.
//   - `comment`, `review`, `commit`: one comment, review or commit's message whole, by its id.
//   - `offset`: one body (the description, a comment, a review, a commit's message) from this
//     byte on, for a body larger than a result.

// stubsNamed is how many of the items a part's page or window does not hold it still names, each
// on a stub line with its id and size, the nearest to the page first; the rest are counted, and
// the part's call reads them.
const stubsNamed = 100

// readParts is what each read gives now as a `part`, and the parts a later change of the runner
// gives, which are refused by name rather than read as nothing.
var readParts = map[string]struct{ gives, later []string }{
	OpGitHubReadPR:    {gives: []string{"description", "comments", "reviews", "diff-comments", "threads", "files", "commits", "checks"}, later: []string{"diff"}},
	OpGitHubIssueRead: {gives: []string{"description", "comments"}, later: []string{"links"}},
	OpLinearIssueRead: {gives: []string{"description", "comments"}, later: []string{"links"}},
}

// laterWhy is what the refusal of a later part says of what brings it, where it is more than
// that a later change does.
var laterWhy = map[string]string{
	"diff": "a later change gives the diff on the task's own checkout. The overview and part: files give the commits to diff it by there",
}

// bodies are the parts that are one body, read on by `offset` and not by an item's id.
var bodies = map[string]string{"description": "the description is one body: read on in it with `offset`"}

// readArgs is what a read is asked for beside its step: see the rule above.
type readArgs struct {
	part, after, before, comment, review, commit string
	limit, offset                                int
	// budget is the bytes the result is composed to (Task.ResultBudget).
	budget int
	// hints is where the task's reads last saw the items they returned (Task.hints), nil for
	// none: where a read looks first for its place in a long listing.
	hints *readHints
	// checkout is what the task's checkout holds of a pull request's branches, as the runner
	// recorded it: nil where there is no checkout to say anything of.
	checkout *prCheckout
}

// ReadRefusal is why a read's arguments do not make one read, "" where they do: a part the read
// does not give, an id that is none, a number that is none or below 0, or arguments that do not
// go together. fields are the arguments as text, as a request carries them; a field given
// nothing ("", or a 0 number) is not given. The task's tool asks it before any step is decided,
// and the runner asks again before it asks about the step, so nobody is asked about a call that
// is then refused.
func ReadRefusal(op string, fields map[string]string) string {
	_, why := readArgsOf(op, fields)
	return why
}

// readArgsOf reads a read's arguments, or why they are not one read (ReadRefusal).
func readArgsOf(op string, f map[string]string) (readArgs, string) {
	parts, ok := readParts[op]
	if !ok {
		return readArgs{}, fmt.Sprintf("%s takes no read's arguments", op)
	}
	// `after` and `before` are taken as given, never trimmed: a file's path is its id in part:
	// files, and one may begin or end with a space.
	a := readArgs{part: strings.TrimSpace(f["part"]), after: f["after"], before: f["before"],
		comment: strings.TrimSpace(f["comment"]), review: strings.TrimSpace(f["review"]), commit: strings.TrimSpace(f["commit"])}
	pr := op == OpGitHubReadPR
	for _, only := range []struct{ name, v string }{{"review", a.review}, {"commit", a.commit}} {
		if only.v != "" && !pr {
			return a, fmt.Sprintf("this read takes no `%s`", only.name)
		}
	}
	for _, n := range []struct {
		name, of string
		to       *int
	}{{"limit", "the most items a page holds", &a.limit}, {"offset", "a byte of a body to read on from", &a.offset}} {
		v := strings.TrimSpace(f[n.name])
		if v == "" {
			continue
		}
		i, err := strconv.Atoi(v)
		if err != nil || i < 0 {
			return a, fmt.Sprintf("`%s` is %s, a whole number from 0, and %q is none", n.name, n.of, v)
		}
		*n.to = i
	}
	if a.part != "" && !slices.Contains(parts.gives, a.part) {
		if slices.Contains(parts.later, a.part) {
			brings := cmp.Or(laterWhy[a.part], "a later change of the runner brings it")
			return a, fmt.Sprintf("this read does not give the part %q yet: %s. The parts it gives: %s",
				a.part, brings, strings.Join(parts.gives, ", "))
		}
		return a, fmt.Sprintf("this read has no part %q. The parts it gives: %s", a.part, strings.Join(parts.gives, ", "))
	}
	for _, id := range []struct{ name, v, part string }{{"comment", a.comment, ""}, {"review", a.review, ""}, {"after", a.after, a.part}, {"before", a.before, a.part}} {
		if id.v == "" {
			continue
		}
		if _, isBody := bodies[id.part]; (id.name == "after" || id.name == "before") && (id.part == "" || isBody) {
			continue // refused below, saying what `after` or `before` is given with
		}
		if ok, kind := readID(op, id.part, id.v); !ok {
			what := "a comment's id"
			switch id.name {
			case "review":
				what = "a review's id"
			case "after":
				what = "the id of the item to read on past, as a result named it"
			case "before":
				what = "the id of the item to read back from, as a result named it"
			}
			if kind != "" {
				what += ", " + kind
			}
			return a, fmt.Sprintf("`%s` is %s, and %q is none", id.name, what, id.v)
		}
	}
	if a.commit != "" && !commitPrefix(a.commit) {
		return a, fmt.Sprintf("`commit` is a commit's id, 7 to 40 of its hex digits, and %q is none", a.commit)
	}
	var wholes []string
	for _, w := range []struct{ name, v string }{{"comment", a.comment}, {"review", a.review}, {"commit", a.commit}} {
		if w.v != "" {
			wholes = append(wholes, w.name)
		}
	}
	whole := ""
	switch {
	case len(wholes) > 1:
		return a, fmt.Sprintf("a read is of one thing: give `%s` or `%s`, not both", wholes[0], wholes[1])
	case len(wholes) == 1:
		whole = wholes[0]
	}
	body, isBody := bodies[a.part]
	switch {
	case whole != "" && a.part != "":
		return a, fmt.Sprintf("a read is of one thing: `%s` reads one whole, and `part` reads a part; give one of them", whole)
	case a.after != "" && a.before != "":
		return a, "a page reads one way: give `after` or `before`, not both"
	case a.after != "" && a.part == "":
		return a, "`after` reads on in a part, past an item it named: give it with " + pagedParts(parts.gives)
	case a.before != "" && a.part == "":
		return a, "`before` reads back in a part, from an item it named: give it with " + pagedParts(parts.gives)
	case a.after != "" && isBody:
		return a, "`after` reads on past an item, and " + body
	case a.before != "" && isBody:
		return a, "`before` reads back past an item, and " + body
	case a.limit != 0 && whole != "":
		return a, fmt.Sprintf("`limit` is the most items a page holds, and `%s` reads one whole: read on in it with `offset`", whole)
	case a.limit != 0 && isBody:
		return a, "`limit` is the most items a page holds, and " + body
	case a.offset != 0 && whole == "" && !isBody:
		with := "`part: description` or `comment`"
		if pr {
			with = "`part: description`, `comment`, `review` or `commit`"
		}
		return a, "`offset` reads on in one body: give it with " + with
	}
	return a, ""
}

// pagedParts is the parts of items a read pages, as a refusal names them: `part: comments`, or
// the part that named the item where there are several.
func pagedParts(gives []string) string {
	var out []string
	for _, p := range gives {
		if _, body := bodies[p]; !body {
			out = append(out, "`part: "+p+"`")
		}
	}
	if len(out) == 1 {
		return out[0]
	}
	return "the part that named it (" + strings.Join(out, ", ") + ")"
}

// readID is whether id reads as the id of an item of part (a comment or a review where part is
// "") at op's tracker, and the kind of id it is, as a refusal names it. At Linear an id with no
// space in it (a uuid), which only Linear can tell is one; at GitHub a number for a comment or a
// review, a thread's node id (no space in it), a file's path (no NUL in it), 7 to 40 hex digits
// of a commit's id, or a check's `run-<number>` or `status-<number>`.
func readID(op, part, id string) (bool, string) {
	if op == OpLinearIssueRead {
		return id != "" && !strings.ContainsFunc(id, unicode.IsSpace), ""
	}
	switch part {
	case "threads":
		return id != "" && !strings.ContainsFunc(id, unicode.IsSpace), "a thread's id"
	case "files":
		return id != "" && !strings.ContainsRune(id, 0), "a file's path"
	case "commits":
		return commitPrefix(id), "7 to 40 hex digits of a commit's id"
	case "checks":
		_, ok := checkID(id)
		return ok, "a check's `run-<number>` or `status-<number>`"
	}
	return isNumber(id), "a number"
}

// isNumber is whether id is a GitHub id: a number from 1, spelled as GitHub spells it.
func isNumber(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

// commitPrefix is whether id is 7 to 40 hex digits of a commit's id, in either case.
func commitPrefix(id string) bool {
	if len(id) < 7 || len(id) > 40 {
		return false
	}
	for _, c := range strings.ToLower(id) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// checkID is a check's id read: its kind (`run` or `status`) and its number.
func checkID(id string) (string, bool) {
	kind, n, ok := strings.Cut(id, "-")
	return kind, ok && (kind == "run" || kind == "status") && isNumber(n)
}

// budgetOf is the bytes a task's reads are composed to.
func budgetOf(tk Task) int {
	if tk.ResultBudget > 0 {
		return tk.ResultBudget
	}
	return DefaultResultBudget
}

// written is what somebody wrote, as a read carries it beside the line that says whose it is:
// every line after its first indented, so no line of it starts where the read's own lines do.
func written(body string) string {
	return strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n    ")
}

// item is one thing of a part a read holds whole or names: a comment or a review.
type item struct {
	// id is what reads it whole and what `after` names: a GitHub number spelled out, a Linear id.
	id string
	// head is the line that says whose it is: when, who, and `(comment 800, on a/b.go:12)`.
	head string
	// body is what its author wrote, as they wrote it.
	body string
	// text and short are the item held and named, where it is more than one body (a review
	// thread: its line and its comments, and named, its line and each comment's stub); "" for
	// the item's line and body.
	text, short string
}

// whole is the item as a read holds it: its line, its body indented under it.
func (it item) whole() string {
	if it.text != "" {
		return it.text
	}
	if strings.TrimSpace(it.body) == "" {
		return "\n" + it.head
	}
	return "\n" + it.head + ": " + written(it.body)
}

// stub is the item as a read names it without holding it: its line, its size as its author
// wrote it, and the call that reads it whole. An item with no body (a changed file, a check, a
// review with nothing written) is its line, held or named: there is nothing more to read of it.
func (it item) stub(by string) string {
	if it.short != "" {
		return it.short
	}
	if it.text == "" && strings.TrimSpace(it.body) == "" {
		return it.whole()
	}
	return fmt.Sprintf("\n%s: left out, %d bytes; read it whole with %s: %s", it.head, len(it.body), by, it.id)
}

// run is what fill wrote of a part: the items it covered (held whole, or a stub for one larger
// than the room), those it named past them, and how many it only counted.
type run struct {
	// held is the lines of the items covered, and past those of the items named past them and
	// the count of the rest, each oldest first whichever way the walk went.
	held, past string
	// whole and stubbed are the items covered: held, and named for being too big to hold.
	whole, stubbed int
	// named is the items past those covered that have a stub line; unnamed those counted.
	named, unnamed int
	// first and last are the ids the covered run begins and ends with, in the walk's order.
	first, last string
}

func (r run) covered() int { return r.whole + r.stubbed }

// fill walks items (oldest first, as a part lists them) newest first where newestFirst, as an
// overview windows on a part, and else oldest first, as a page reads on, and writes what fits
// room bytes, ON ITEM BOUNDARIES: an item that fits what is left is held whole; one larger than
// the whole room is too big for any page of it, and is covered by its stub, the walk going on
// past it, so one long comment does not hide the discussion beside it; at the first other
// item that does not fit, or at limit items covered, the run ends. Past it, up to most items are
// named by their stubs, the nearest first, as far as room lets, and the rest are counted with
// beyond, the items further on in the walk's direction that were not read at all.
// older is what the items before the run are called in a newest-first walk: `older`, or for a
// part not in the order its items were made, `earlier`.
func fill(items []item, beyond, room, limit, most int, by, older string, newestFirst bool) run {
	at := func(i int) item {
		if newestFirst {
			return items[len(items)-1-i]
		}
		return items[i]
	}
	var r run
	var covered, past []string
	left := room
	i := 0
	for ; i < len(items); i++ {
		if limit > 0 && r.covered() == limit {
			break
		}
		it := at(i)
		if w := it.whole(); len(w) <= left {
			covered, left = append(covered, w), left-len(w)
			r.whole++
		} else if s := it.stub(by); len(w) > room && len(s) <= left {
			covered, left = append(covered, s), left-len(s)
			r.stubbed++
		} else {
			break
		}
		if r.first == "" {
			r.first = it.id
		}
		r.last = it.id
	}
	// What is past the run is named in what is left less the line that counts what is not.
	left -= len(fmt.Sprintf("\nand %d more, after those, not named here", len(items)+beyond))
	for j := i; j < len(items) && r.named < most; j++ {
		s := at(j).stub(by)
		if len(s) > left {
			break
		}
		past, left = append(past, s), left-len(s)
		r.named++
	}
	r.unnamed = len(items) - i - r.named + beyond
	if newestFirst {
		slices.Reverse(past)
		slices.Reverse(covered)
		if r.unnamed > 0 {
			past = append([]string{fmt.Sprintf("\nand %d more, %s, not named here", r.unnamed, older)}, past...)
		}
	} else if r.unnamed > 0 {
		past = append(past, fmt.Sprintf("\nand %d more, after those, not named here", r.unnamed))
	}
	r.held, r.past = strings.Join(covered, ""), strings.Join(past, "")
	return r
}

// headRoom is what a part's lines of its own (its count, where it begins, what reads the rest)
// are allowed of its share before its items are: ids are short, and the lines say little else.
const headRoom = 400

// part is a part of a thing a read holds: its comments of one kind, or its reviews.
type part struct {
	// noun is what the part's items are, counted: `comment(s) on the issue`.
	noun string
	// by is the argument that reads one item whole: `comment`, `review`.
	by string
	// name is the `part` that pages it: every part of items has one, so what an overview leaves
	// out of it is read on by a call it names, however many there are.
	name string
	// items are those of the part the read fetched, oldest first.
	items []item
	// total is how many the part has; beyond is how many of them are past items, older for an
	// overview's window (which fetches the newest) and newer for a page (which reads on). A
	// page that did not read its part to either end knows neither: total is -1 where it is not
	// known, and beyond -1 where only that there are more is.
	total, beyond int
	// gone is a page's after that is no longer among the items (one deleted since a result
	// named it): the page reads on from the first item made after it, and says so.
	gone bool
	// end is what a page that reaches the last item listed says past it, where the listing is not
	// all of them (GitHub lists a pull request's first 3000 files): what is not listed, and the
	// call that reads it.
	end string
	// aside is said on an overview's line of the part: another part that reads the same items.
	aside string
	// order is the order its items are in, as its lines say it, where it is not the order they
	// were made in: a pull request's files are in GitHub's order, its checks by name.
	order string
}

// ordered is the order the part's items are in, as its lines say it.
func (p part) ordered() string {
	return cmp.Or(p.order, "oldest first")
}

// older is what a part's items before others are called: older, where they are in the order they
// were made, and else earlier.
func (p part) older() string {
	if p.order != "" {
		return "earlier"
	}
	return "older"
}

// window is the part as an overview holds it, within share bytes: the newest that fit, the ones
// before them named and counted, and, where they are not all held, the call that reads them.
// Whether it holds every one whole is said, so an overview gives a part that is cut what another
// part leaves.
func (p part) window(share, limit int) (string, bool) {
	if p.total == 0 {
		return "\n0 " + p.noun, true
	}
	r := fill(p.items, p.beyond, share-headRoom, limit, stubsNamed, p.by, p.older(), true)
	if r.whole == p.total {
		return fmt.Sprintf("\n%d %s, %s%s", p.total, p.noun, p.ordered(), p.aside) + r.held, true
	}
	// One breakdown of them all: those here, those named, those counted, and the call for each.
	var b strings.Builder
	fmt.Fprintf(&b, "\n%d %s, %s%s: ", p.total, p.noun, p.ordered(), p.aside)
	if r.covered() > 0 {
		fmt.Fprintf(&b, "the newest %d here, from %s %s", r.covered(), p.by, r.last)
		if r.stubbed > 0 {
			fmt.Fprintf(&b, " (%d of them too long to hold here, each named with the call that reads it whole)", r.stubbed)
		}
	} else {
		b.WriteString("none here, for this read's size")
	}
	if r.named > 0 {
		fmt.Fprintf(&b, ", %d before them named", r.named)
	}
	if r.unnamed > 0 {
		fmt.Fprintf(&b, ", %d %s counted", r.unnamed, p.older())
	}
	fmt.Fprintf(&b, "; read them all in order with part: %s, or on from one named here with part: %s, after: its id", p.name, p.name)
	if r.covered() > 0 {
		fmt.Fprintf(&b, ", or back from the oldest here with part: %s, before: %s", p.name, r.last)
	}
	b.WriteString(r.past + r.held)
	return b.String(), false
}

// section is the part as a section of an overview, holding at most limit items (0, the budget
// alone). A part not read to its oldest needs more than any budget holds.
func (p part) section(limit int) section {
	need := headRoom
	for _, it := range p.items {
		need += len(it.whole())
	}
	if p.beyond > 0 {
		need = math.MaxInt / 4
	}
	return section{need: need, render: func(share int) (string, bool) { return p.window(share, limit) }}
}

// descriptionSection is a description as a section of an overview: whole where it fits its
// share, and else its stub, its size and the part that reads it. None is no section.
func descriptionSection(body string) section {
	if strings.TrimSpace(body) == "" {
		return section{}
	}
	whole := "\nThe description, as its author wrote it:\n    " + written(body)
	stub := fmt.Sprintf("\nThe description: left out, %d bytes; read it with part: description", len(body))
	return section{need: len(whole), single: true, render: func(share int) (string, bool) {
		if len(whole) <= share {
			return whole, true
		}
		return stub, false
	}}
}

// descriptionRead is `part: description`: the description from offset on, under the thing's line.
func descriptionRead(title, body string, a readArgs) (string, string) {
	if strings.TrimSpace(body) == "" {
		return title + "\nno description", ""
	}
	text, refused := bodyAt("The description, as its author wrote it", "the description", body, a.offset, a.budget-len(title)-1)
	if refused != "" {
		return "", refused
	}
	return title + "\n" + text, ""
}

// page is a part read on from past the item after ("" from its first), oldest first, within
// room bytes and limit items: the items covered, and where any are left, the `after` that reads
// on past the last of them, which is the last item the page covered, held or named.
func (p part) page(after string, room, limit int) string {
	var b strings.Builder
	from := "from the first"
	if after != "" {
		from = fmt.Sprintf("from past %s %s", p.by, after)
		if p.gone {
			from += ", which is no longer among them: from the first made after it"
		}
	}
	if p.total >= 0 {
		fmt.Fprintf(&b, "%d ", p.total)
	}
	fmt.Fprintf(&b, "%s, %s, %s", p.noun, p.ordered(), from)
	if len(p.items) == 0 && p.beyond == 0 {
		b.WriteString(": none, that was the last of them")
		return b.String()
	}
	r := fill(p.items, 0, room-headRoom, limit, stubsNamed, p.by, p.older(), false)
	fmt.Fprintf(&b, ": %d here, %s %s to %s %s", r.covered(), p.by, r.first, p.by, r.last)
	if r.stubbed > 0 {
		fmt.Fprintf(&b, ", %d of them too long to hold here and named with the call that reads each whole", r.stubbed)
	}
	b.WriteString(r.held)
	if left := len(p.items) - r.covered() + max(p.beyond, 0); left > 0 || p.beyond < 0 {
		more := strconv.Itoa(left) + " more"
		if p.beyond < 0 {
			more = fmt.Sprintf("more than %d", left)
		}
		fmt.Fprintf(&b, "\n%s past %s %s: read on with part: %s, after: %s", more, p.by, r.last, p.name, r.last)
		b.WriteString(r.past)
		if p.beyond < 0 {
			b.WriteString("\nand more after those, not read here")
		}
	} else {
		b.WriteString("\nthat is the last of them" + p.end)
	}
	return b.String()
}

// back is a part read back from just before the item before, oldest first, within room bytes and
// limit items: the items nearest to before that fit, those older named and counted, and where any
// are older, the `before` that reads further back, which is the oldest item the page covered.
// items are the items before it, oldest first, and beyond how many come before those.
func (p part) back(before string, room, limit int) string {
	var b strings.Builder
	if p.total >= 0 {
		fmt.Fprintf(&b, "%d ", p.total)
	}
	fmt.Fprintf(&b, "%s, %s, just before %s %s", p.noun, p.ordered(), p.by, before)
	if p.gone {
		b.WriteString(", which is no longer among them: from the last made before it")
	}
	if len(p.items) == 0 && p.beyond == 0 {
		b.WriteString(": none, that is the first of them")
		return b.String()
	}
	r := fill(p.items, p.beyond, room-headRoom, limit, stubsNamed, p.by, p.older(), true)
	fmt.Fprintf(&b, ": %d here, %s %s to %s %s", r.covered(), p.by, r.last, p.by, r.first)
	if r.stubbed > 0 {
		fmt.Fprintf(&b, ", %d of them too long to hold here and named with the call that reads each whole", r.stubbed)
	}
	if older := r.named + r.unnamed; older > 0 {
		fmt.Fprintf(&b, "\n%d %s before %s %s: read back with part: %s, before: %s", older, p.older(), p.by, r.last, p.name, r.last)
		b.WriteString(r.past + r.held)
	} else {
		b.WriteString(r.held + "\nthat is the first of them")
	}
	return b.String()
}

// fairShare shares avail bytes among parts that need needs, MAX-MIN FAIRLY: a part that needs
// less than an equal share of what is left gets what it needs, and what it leaves is shared
// equally among the rest, each of which gets that share.
func fairShare(needs []int, avail int) []int {
	shares := make([]int, len(needs))
	open := make([]int, 0, len(needs))
	for i := range needs {
		open = append(open, i)
	}
	for len(open) > 0 {
		each := max(avail, 0) / len(open)
		var still []int
		for _, i := range open {
			if needs[i] <= each {
				shares[i] = needs[i]
				avail -= needs[i]
			} else {
				still = append(still, i)
			}
		}
		if len(still) == len(open) {
			for _, i := range still {
				shares[i] = each
			}
			break
		}
		open = still
	}
	return shares
}

// section is one section of an overview: fixed lines, written whatever the budget (the fields,
// the checks), or a share of the budget (a part, the description) composed by render, which
// says whether the section is whole at that share.
type section struct {
	fixed string
	// need is what the section is whole at; single is a section that is whole or a stub, one body,
	// which more bytes short of its need do not lengthen.
	need   int
	single bool
	render func(share int) (string, bool)
}

// overview writes sections in order within budget bytes: the fixed ones whole, and what they
// leave shared among the others fairly (fairShare). What a section does not use of its share
// goes back to be shared again among those that are cut, so a small part held whole leaves the
// rest to a long one; and once a fair share lets no cut part hold more (each item larger than an
// equal share), what is still left is offered to the cut parts in order, so the budget is not
// left unused where one part could hold another item whole.
func overview(sections []section, budget int) string {
	avail := budget
	var needs, shared []int
	for i, s := range sections {
		if s.render == nil {
			avail -= len(s.fixed)
			continue
		}
		needs = append(needs, s.need)
		shared = append(shared, i)
	}
	shares := fairShare(needs, avail)
	texts := make([]string, len(shared))
	open := make([]bool, len(shared))
	for k := range shared {
		open[k] = true
	}
	// render composes section k at its share, keeps what it used as its share, and closes it
	// where more would not lengthen it.
	render := func(k int) {
		t, whole := sections[shared[k]].render(shares[k])
		texts[k], shares[k] = t, len(t)
		if whole || sections[shared[k]].single {
			open[k] = false
		}
	}
	spare := func() int {
		left := avail
		for _, sh := range shares {
			left -= sh
		}
		return left
	}
	for k := range shared {
		render(k)
	}
	for range 8 {
		var wants, who []int
		for k := range shared {
			if open[k] {
				wants = append(wants, needs[k]-shares[k])
				who = append(who, k)
			}
		}
		left := spare()
		if len(who) == 0 || left <= 0 {
			break
		}
		before := avail - left
		for j, more := range fairShare(wants, left) {
			shares[who[j]] += more
			render(who[j])
		}
		if avail-spare() <= before {
			// Equal shares hold no more: what is left goes to the cut parts in order.
			for _, k := range who {
				if left := spare(); left > 0 {
					shares[k] += left
					render(k)
				}
			}
			break
		}
	}
	var b strings.Builder
	k := 0
	for _, s := range sections {
		if s.render == nil {
			b.WriteString(s.fixed)
			continue
		}
		b.WriteString(texts[k])
		k++
	}
	return b.String()
}

// bodyAt is a body read from byte from, as much of it as fits room bytes as a read carries it
// (indented), cut at a character's edge: lead says whose it is, and where the body is not
// whole, which bytes these are and the offset that reads on. A from past the body's end is a
// refusal naming its size; one inside a character reads from that character.
func bodyAt(lead, what, body string, from, room int) (string, string) {
	if from > 0 && from >= len(body) {
		return "", fmt.Sprintf("offset %d is past the end of %s, which is %d bytes", from, what, len(body))
	}
	if from == 0 {
		if w := lead + ":\n    " + written(body); len(w) <= room {
			return w, ""
		}
	}
	for from > 0 && !utf8.RuneStart(body[from]) {
		from--
	}
	// The lead, with the most its numbers can come to, and then as much of the body as fits.
	left := room - len(lead) - len(fmt.Sprintf(", bytes %d-%d of %d; the rest with offset: %d\n    ", len(body), len(body), len(body), len(body)))
	to := from
	for to < len(body) {
		r, n := utf8.DecodeRuneInString(body[to:])
		cost := n
		if r == '\n' {
			cost += 4
		}
		if cost > left {
			break
		}
		left -= cost
		to += n
	}
	if to == from && from < len(body) {
		return "", fmt.Sprintf("%s is too long for this read to hold any of it", what)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s, bytes %d-%d of %d", lead, from, to, len(body))
	if to < len(body) {
		fmt.Fprintf(&b, "; the rest with offset: %d", to)
	}
	b.WriteString("\n    " + strings.ReplaceAll(body[from:to], "\n", "\n    "))
	return b.String(), ""
}

// itemsBefore is the items before the one whose id is before, and whether before is among them.
func itemsBefore(items []item, before string) ([]item, bool) {
	for i, it := range items {
		if it.id == before {
			return items[:i], true
		}
	}
	return nil, false
}

// itemsAfter is the items past the one whose id is after, "" for all of them, and whether after
// is among them.
func itemsAfter(items []item, after string) ([]item, bool) {
	if after == "" {
		return items, true
	}
	for i, it := range items {
		if it.id == after {
			return items[i+1:], true
		}
	}
	return nil, false
}
