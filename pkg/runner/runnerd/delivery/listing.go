package delivery

import (
	"context"
	"net/http"
	"strconv"
	"sync"
)

// HOW A READ FINDS ITS PLACE IN A LONG LISTING. GitHub lists an issue's comments, a pull
// request's comments on its diff and its reviews oldest first. The ids of the comments (issue
// comments and comments on the diff) rise in the order they are listed in, so a page of those
// `after` an id is found by the ids alone, in about log2(pages) requests, rather than by reading
// the listing from its first page on every call; and an `after` no longer listed (a comment
// deleted since) is passed by the first item made after it, and nothing is lost. A review's id
// is given when it is started and its place in the listing when it is submitted, so a review
// kept pending is listed after reviews with larger ids, more than a page after: reviews are
// found by their place, never by comparing ids (byID false), and a review is no longer among
// them only when every page has been looked at. Where a page of comments is found out of id
// order all the same, the read looks for its `after` as for a review. A task's hints
// (readHints) say where each item a read returned was, so the next call usually goes straight
// to its page: a hint is where to look first, checked by the ids on the page, and never what
// the result says.

// readHints is where a task's reads last saw each item they returned: at GitHub, the page of
// its listing; at Linear, the cursor its page was read from. Kept by the runner for one task
// (Serve), bounded, and only a place to look first: a read confirms every hint by the ids it
// finds there, and falls back to searching where the hint is wrong.
type readHints struct {
	mu sync.Mutex
	at map[string]string
}

// hintsMost is how many hints a task keeps; past it they are dropped, all at once, and the next
// read searches as a task's first does.
const hintsMost = 1 << 14

func newReadHints() *readHints { return &readHints{at: map[string]string{}} }

// put remembers v for key. A nil readHints (a task served with none) remembers nothing.
func (h *readHints) put(key, v string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.at) >= hintsMost {
		clear(h.at)
	}
	h.at[key] = v
}

// get is what put remembered for key.
func (h *readHints) get(key string) (string, bool) {
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.at[key]
	return v, ok
}

// listing is one of a read's GitHub listings, oldest first, each page of it read at most once by
// one read and remembered in the task's hints.
type listing[T any] struct {
	ctx    context.Context
	hc     *http.Client
	token  string
	target string
	of     func(T) item
	hints  *readHints
	pages  map[int][]item
	// per is how many items a page of it holds, readPage unless the listing says otherwise.
	per int
	// matches is whether an item's id is the one a read named, where that is not their being
	// equal: a commit named by the first digits of its id.
	matches func(id, named string) bool
	// byID is whether the listing's ids rise in the order it lists them, so a place in it is
	// found by comparing ids: true of comments, false of reviews.
	byID bool
	// disordered is whether a page read was found not to be in id order, within itself or
	// against a page beside it: a listing taken to be byID that is not, which is then
	// searched by place.
	disordered bool
}

// newListing is the listing at target. byID says its ids rise in the order it lists them: GitHub's
// issue comments and comments on a diff, and not a pull request's reviews.
func newListing[T any](ctx context.Context, hc *http.Client, token, target string, of func(T) item, hints *readHints, byID bool) *listing[T] {
	return &listing[T]{ctx: ctx, hc: hc, token: token, target: target, of: of, hints: hints, pages: map[int][]item{}, byID: byID, per: readPage}
}

// page is page p of the listing, from 1.
func (l *listing[T]) page(p int) ([]item, error) {
	if items, ok := l.pages[p]; ok {
		return items, nil
	}
	batch, err := listingPage[T](l.ctx, l.hc, l.token, l.target, p, l.per)
	if err != nil {
		return nil, err
	}
	items := make([]item, 0, len(batch))
	for _, x := range batch {
		it := l.of(x)
		items = append(items, it)
		l.hints.put(l.target+"\x00"+it.id, strconv.Itoa(p))
	}
	l.pages[p] = items
	l.checkOrder(p)
	if len(items) < l.per {
		l.hints.put(l.target+"\x00end", strconv.Itoa(p))
	}
	return items, nil
}

// checkOrder marks the listing disordered where page p, read, is not in id order, within itself
// or against the pages beside it read so far.
func (l *listing[T]) checkOrder(p int) {
	cur := l.pages[p]
	for k := 1; k < len(cur); k++ {
		if idOf(cur[k]) <= idOf(cur[k-1]) {
			l.disordered = true
		}
	}
	if before := l.pages[p-1]; len(before) > 0 && len(cur) > 0 && idOf(before[len(before)-1]) >= idOf(cur[0]) {
		l.disordered = true
	}
	if next := l.pages[p+1]; len(next) > 0 && len(cur) > 0 && idOf(cur[len(cur)-1]) >= idOf(next[0]) {
		l.disordered = true
	}
}

// hint is the page the task's hints name for key, 0 for none.
func (l *listing[T]) hint(key string) int {
	v, _ := l.hints.get(l.target + "\x00" + key)
	n, _ := strconv.Atoi(v)
	return n
}

// first is the first page from 1 at which holds, at being false and then true as the pages go
// on, looking at start first where it is one: its neighbours next, then doubling from there to
// a page at which holds, and halving back to the first.
func (l *listing[T]) first(at func(p int) (bool, error), start int) (int, error) {
	lo, hi := 1, 0 // the answer is in [lo, hi], hi 0 until a page is found at which it holds
	if start >= 1 {
		ok, err := at(start)
		switch {
		case err != nil:
			return 0, err
		case ok && start == 1:
			return 1, nil
		case ok:
			before, err := at(start - 1)
			if err != nil {
				return 0, err
			}
			if !before {
				return start, nil
			}
			hi = start - 1
		default:
			lo = start + 1
		}
	}
	for p, step := lo, 1; hi == 0; p, step = p+step, step*2 {
		ok, err := at(p)
		if err != nil {
			return 0, err
		}
		if ok {
			hi = p
		} else {
			lo = p + 1
		}
	}
	for lo < hi {
		mid := (lo + hi) / 2
		ok, err := at(mid)
		if err != nil {
			return 0, err
		}
		if ok {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return hi, nil
}

// end is the listing's last page: the first that is not full.
func (l *listing[T]) end() (int, error) {
	return l.first(func(p int) (bool, error) {
		items, err := l.page(p)
		return len(items) < l.per, err
	}, l.hint("end"))
}

// count is how many items the listing has, read from its last page.
func (l *listing[T]) count() (int, error) {
	e, err := l.end()
	if err != nil {
		return 0, err
	}
	return (e-1)*l.per + len(l.pages[e]), nil
}

func idOf(it item) int64 {
	n, _ := strconv.ParseInt(it.id, 10, 64)
	return n
}

// byIDs is where the items past after begin, found by the ids (first) from the page the task's
// hints name for after: page p, from its item i. found is false for an after with no item past
// it that is not the last of them either. Only for a listing whose ids rise in its order; where a
// page it reads shows they do not, the listing is disordered and the caller looks by place.
func (l *listing[T]) byIDs(after string) (p, i int, found bool, err error) {
	a, _ := strconv.ParseInt(after, 10, 64)
	reaches := func(p int) (bool, error) {
		items, err := l.page(p)
		return len(items) == 0 || idOf(items[len(items)-1]) >= a, err
	}
	p = 0
	if start := l.hint(after); start > 0 {
		// A page whose ids run from below after to after or past it is where it is.
		hinted, err := l.page(start)
		if err != nil {
			return 0, 0, false, err
		}
		if len(hinted) > 0 && idOf(hinted[0]) <= a && idOf(hinted[len(hinted)-1]) >= a {
			p = start
		} else if p, err = l.first(reaches, start); err != nil {
			return 0, 0, false, err
		}
	} else if p, err = l.first(reaches, 0); err != nil {
		return 0, 0, false, err
	}
	// p is the first page whose last id is after or past it, so after is on it or nowhere.
	cur := l.pages[p]
	for i < len(cur) && idOf(cur[i]) <= a {
		i++
	}
	return p, i, i < len(cur) || (i > 0 && cur[i-1].id == after), nil
}

// byPlace is where the items past after begin, found by after's place in the listing and never
// by comparing ids: page p, from the item after it, i. It looks at the page the task's hints name
// for after and the pages beside it first, then at every page from the first to the last (the
// first that is not full). found is false only when every page has been looked at.
func (l *listing[T]) byPlace(after string) (p, i int, found bool, err error) {
	on := func(p int) (int, bool) {
		for k, it := range l.pages[p] {
			if it.id == after || l.matches != nil && l.matches(it.id, after) {
				return k + 1, true
			}
		}
		return 0, false
	}
	// The pages read already, which cost nothing, then the hinted page and its neighbours.
	for q := range l.pages {
		if k, ok := on(q); ok {
			return q, k, true, nil
		}
	}
	if start := l.hint(after); start > 0 {
		for _, q := range []int{start, start - 1, start + 1} {
			if q < 1 {
				continue
			}
			if _, err := l.page(q); err != nil {
				return 0, 0, false, err
			}
			if k, ok := on(q); ok {
				return q, k, true, nil
			}
		}
	}
	for q := 1; ; q++ {
		items, err := l.page(q)
		if err != nil {
			return 0, 0, false, err
		}
		if k, ok := on(q); ok {
			return q, k, true, nil
		}
		if len(items) < l.per {
			return 0, 0, false, nil
		}
	}
}

// past reads the items past the one whose id is after ("" for all of them), until enough of
// them are read or the listing ends: what a page of a part needs. The page they begin on is
// found by the ids (byIDs) in a listing in id order, and by after's place (byPlace) in one that
// is not or turns out not to be, from the page the task's hints name for after. upTo is how many
// items come before those read; more is whether the listing goes on past what was read. gone is
// an after that is not listed though items made after it are, which the read passes by, in a
// listing in id order only; found is false for an after with no item past it that is not the
// last of them either, and, in a listing searched by place, for one not among them.
func (l *listing[T]) past(after string, enough func([]item) bool) (items []item, upTo int, found, gone, more bool, err error) {
	p, i := 1, 0
	if after != "" {
		if l.byID {
			if p, i, found, err = l.byIDs(after); err != nil {
				return nil, 0, false, false, false, err
			}
			gone = found && (i == 0 || l.pages[p][i-1].id != after)
		}
		if !l.byID || l.disordered {
			// A listing not in id order: after is found by its place, or is not among them.
			if p, i, found, err = l.byPlace(after); err != nil || !found {
				return nil, 0, false, false, false, err
			}
			gone = false
		}
		if !found {
			return nil, 0, false, false, false, nil
		}
	}
	cur, err := l.page(p)
	if err != nil {
		return nil, 0, false, false, false, err
	}
	upTo = (p-1)*l.per + i
	items = append(items, cur[i:]...)
	for {
		if len(cur) < l.per {
			return items, upTo, true, gone, false, nil
		}
		if enough(items) {
			return items, upTo, true, gone, true, nil
		}
		p++
		if cur, err = l.page(p); err != nil {
			return nil, 0, false, false, false, err
		}
		items = append(items, cur...)
	}
}

// before reads the items just before the one whose id is before, back towards the first until
// enough of them are read or the first is: what a page of a part read back needs. The id is found
// as past finds an after: by the ids in a listing in id order, so one no longer listed (gone) is
// read back from the last item made before it, and by its place in one that is not, where one not
// among them is not found. older is how many items come before those read.
func (l *listing[T]) before(id string, enough func([]item) bool) (items []item, older int, found, gone bool, err error) {
	var p, i int // the items before id end on page p, before its item i
	if l.byID {
		if p, i, found, err = l.byIDs(id); err != nil {
			return nil, 0, false, false, err
		}
		if cur := l.pages[p]; i > 0 && cur[i-1].id == id {
			i--
		} else {
			// Not listed: the items before it are those made before it, from the first made after
			// it back, or from the end of the listing where none was.
			gone = true
		}
		found = true
	}
	if !l.byID || l.disordered {
		if p, i, found, err = l.byPlace(id); err != nil || !found {
			return nil, 0, false, false, err
		}
		i, gone = i-1, false
	}
	items = append(items, l.pages[p][:i]...)
	for ; p > 1 && !enough(items); p-- {
		batch, err := l.page(p - 1)
		if err != nil {
			return nil, 0, false, false, err
		}
		items = append(append([]item{}, batch...), items...)
	}
	return items, (p - 1) * l.per, true, gone, nil
}

// newest reads the listing from page last back, the newest first, until enough items are read
// or its first page is: what an overview's window on the part needs. A listing longer than last
// (items made since it was counted) is read on past it. older is how many items come before
// those read.
func (l *listing[T]) newest(last int, enough func([]item) bool) (items []item, older int, err error) {
	for p := last; ; p++ {
		batch, err := l.page(p)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, batch...)
		if len(batch) < l.per {
			break
		}
	}
	for p := last - 1; p >= 1 && !enough(items); p-- {
		batch, err := l.page(p)
		if err != nil {
			return nil, 0, err
		}
		items = append(append([]item{}, batch...), items...)
		last = p
	}
	return items, (last - 1) * l.per, nil
}
