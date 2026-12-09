package delivery

import (
	"context"
	"net/http"
	"strconv"
	"sync"
)

// HOW A READ FINDS ITS PLACE IN A LONG LISTING. GitHub lists an issue's comments, a pull
// request's comments on its diff and its reviews oldest first, and their ids rise in the order
// they were made. So a page of a part `after` an id is found by the ids alone, in about
// log2(pages) requests, rather than by reading the listing from its first page on every call; an
// `after` that is no longer listed (a comment deleted since) is passed by the first item made
// after it, and nothing is lost. A task's hints (readHints) say where each item a read returned
// was, so the next call usually goes straight to its page: a hint is where to look first, checked
// by the ids on the page, and never what the result says.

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
}

func newListing[T any](ctx context.Context, hc *http.Client, token, target string, of func(T) item, hints *readHints) *listing[T] {
	return &listing[T]{ctx: ctx, hc: hc, token: token, target: target, of: of, hints: hints, pages: map[int][]item{}}
}

// page is page p of the listing, from 1.
func (l *listing[T]) page(p int) ([]item, error) {
	if items, ok := l.pages[p]; ok {
		return items, nil
	}
	batch, err := listingPage[T](l.ctx, l.hc, l.token, l.target, p)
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
	if len(items) < readPage {
		l.hints.put(l.target+"\x00end", strconv.Itoa(p))
	}
	return items, nil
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
		return len(items) < readPage, err
	}, l.hint("end"))
}

// count is how many items the listing has, read from its last page.
func (l *listing[T]) count() (int, error) {
	e, err := l.end()
	if err != nil {
		return 0, err
	}
	return (e-1)*readPage + len(l.pages[e]), nil
}

func idOf(it item) int64 {
	n, _ := strconv.ParseInt(it.id, 10, 64)
	return n
}

// past reads the items past the one whose id is after ("" for all of them), until enough of
// them are read or the listing ends: what a page of a part needs. The page they begin on is
// found by the ids (first), from the page the task's hints name for after. upTo is how many
// items come before those read; more is whether the listing goes on past what was read. gone is
// an after that is not listed though items made after it are, which the read passes by;
// found is false for an after with no item past it that is not the last of them either.
func (l *listing[T]) past(after string, enough func([]item) bool) (items []item, upTo int, found, gone, more bool, err error) {
	p, i := 1, 0
	if after != "" {
		a, _ := strconv.ParseInt(after, 10, 64)
		reaches := func(p int) (bool, error) {
			items, err := l.page(p)
			return len(items) == 0 || idOf(items[len(items)-1]) >= a, err
		}
		start := l.hint(after)
		if start > 0 {
			// A page whose ids run from below after to after or past it is where it is.
			hinted, err := l.page(start)
			if err != nil {
				return nil, 0, false, false, false, err
			}
			if len(hinted) > 0 && idOf(hinted[0]) <= a && idOf(hinted[len(hinted)-1]) >= a {
				p = start
			} else if p, err = l.first(reaches, start); err != nil {
				return nil, 0, false, false, false, err
			}
		} else if p, err = l.first(reaches, 0); err != nil {
			return nil, 0, false, false, false, err
		}
		// p is the first page whose last id is after or past it, so after is on it or nowhere.
		cur := l.pages[p]
		for i < len(cur) && idOf(cur[i]) <= a {
			found = found || idOf(cur[i]) == a
			i++
		}
		if !found && i == len(cur) {
			return nil, 0, false, false, false, nil
		}
		gone, found = !found, true
	}
	cur, err := l.page(p)
	if err != nil {
		return nil, 0, false, false, false, err
	}
	upTo = (p-1)*readPage + i
	items = append(items, cur[i:]...)
	for {
		if len(cur) < readPage {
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
		if len(batch) < readPage {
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
	return items, (last - 1) * readPage, nil
}
