package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"go.viff.dev/viff/pkg/io/linear"
)

// A LINEAR PAGE READ ON FROM WHERE THE TASK LAST SAW ITS `after`. Linear's comment ids are uuids,
// so a page cannot be found by them as GitHub's is; and a page of `part: comments` past an id
// was made from a walk of every comment page. A task's hints (readHints) remember, for each
// comment a read returned, the cursor its page was read from, and for each page the cursor of
// the one Linear lists before it. Linear lists comments newest first, so those made after a
// comment are on its page, before it, and on the pages before that: the read goes back from its
// page towards the first until it holds enough. Every hint is checked: the comment must be on
// the page read (or a neighbour), the page in the newest-first order, and each page reached must
// end where the next one begins, so no comment made since falls between two of them. Where any
// check fails the read walks every page, as it did. So does a hinted cursor Linear refuses (an
// old cursor it no longer takes, a comment it no longer finds): a hint is a place to look first,
// and Linear's refusal of it says nothing of the issue, which the walk answers for itself. A
// failure of the call (a 500) stays the read's error, as for any read.

// linearKey is a hint's key for an issue: `at` and a comment id, the cursor of its page; `before`
// and a cursor, the cursor of the page listed before it.
func linearKey(identifier, kind, of string) string {
	return "linear\x00" + strings.ToUpper(identifier) + "\x00" + kind + "\x00" + of
}

// rememberLinear records where the comments of pages were, and, where they are consecutive (a
// walk's), the page before each.
func rememberLinear(h *readHints, identifier string, pages []linear.CommentPage, consecutive bool) {
	for k, pg := range pages {
		for _, id := range pg.IDs {
			h.put(linearKey(identifier, "at", id), pg.After)
		}
		if consecutive && k > 0 {
			h.put(linearKey(identifier, "before", pg.After), pages[k-1].After)
		}
	}
}

// newestFirst is whether comments, as Linear listed them, run from the newest.
func newestFirst(cs []linear.IssueComment) bool {
	for k := 1; k < len(cs); k++ {
		if cs[k].At > cs[k-1].At {
			return false
		}
	}
	return true
}

// linearPageByHints is `part: comments` from past a.after, read from where the task's hints say
// a.after was. ok is false where the hints do not hold (none, a comment not on its page or a
// neighbour, an order or a gap that is not as they say), and the caller walks every page.
func linearPageByHints(ctx context.Context, auth, base string, hc *http.Client, identifier string, a readArgs) (out string, ok bool, err error) {
	h := a.hints
	at, has := h.get(linearKey(identifier, "at", a.after))
	if !has {
		return "", false, nil
	}
	type page struct {
		i    linear.Issue
		next string
	}
	read := map[string]page{}
	fetch := func(cursor string) (page, error) {
		if pg, ok := read[cursor]; ok {
			return pg, nil
		}
		i, next, err := linear.ReadIssueFrom(ctx, auth, base, hc, identifier, cursor)
		if err != nil {
			return page{}, err
		}
		rememberLinear(h, identifier, i.CommentPages, false)
		read[cursor] = page{i, next}
		return read[cursor], nil
	}
	// The page the hint names, then its neighbours: the one listed before it, and the one past it.
	candidates := []string{at}
	if before, ok := h.get(linearKey(identifier, "before", at)); ok && at != "" {
		candidates = append(candidates, before)
	}
	var cur string
	var pg page
	idx := -1
	for k := 0; k < len(candidates) && idx < 0; k++ {
		if pg, err = fetch(candidates[k]); err != nil {
			return failedHint(err)
		}
		cur = candidates[k]
		idx = slices.IndexFunc(pg.i.Comments, func(c linear.IssueComment) bool { return c.ID == a.after })
		if k == 0 && idx < 0 && pg.next != "" {
			candidates = append(candidates, pg.next)
			h.put(linearKey(identifier, "before", pg.next), at)
		}
	}
	if idx < 0 || !newestFirst(pg.i.Comments) {
		return "", false, nil
	}
	// Those made after it, oldest first: before it on its page, then each page before that.
	var items []item
	for k := idx - 1; k >= 0; k-- {
		items = append(items, linearItem(pg.i.Comments[k]))
	}
	title := pg.i
	enough := enoughFor(a.budget, a.limit)
	for cur != "" && !enough(items) {
		before, ok := h.get(linearKey(identifier, "before", cur))
		if !ok {
			return "", false, nil
		}
		prev, err := fetch(before)
		if err != nil {
			return failedHint(err)
		}
		if prev.next != cur || !newestFirst(prev.i.Comments) {
			// Comments made since moved the pages: what lies between them is not where it was.
			return "", false, nil
		}
		for k := len(prev.i.Comments) - 1; k >= 0; k-- {
			items = append(items, linearItem(prev.i.Comments[k]))
		}
		cur, title = before, prev.i
	}
	comments := part{noun: "comment(s)", by: "comment", name: "comments", items: items, total: -1}
	if cur != "" {
		comments.beyond = -1
	}
	head := fmt.Sprintf("%s %s (%s) %s", title.Identifier, title.Title, linearState(title), title.URL)
	return head + "\n" + comments.page(a.after, a.budget-len(head)-1, a.limit), true, nil
}

// failedHint is what a hinted fetch's error makes of the read: a Refusal is the hint's, and the
// caller walks every page, whose own answer stands; any other error is the read's.
func failedHint(err error) (string, bool, error) {
	if linear.IsRefusal(err) {
		return "", false, nil
	}
	return "", false, err
}
