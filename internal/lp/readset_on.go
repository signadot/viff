//go:build proof

package lp

import (
	"slices"
	"sort"
	"strings"
)

// The reads of a taking. A step of the designs here is one commit, conditional
// on everything the step decided on. The store says each read it serves
// (Read) and, of each write, what it was conditional on (Written.When); so of
// each taking it is known which of its reads its commit was not conditional
// on. Such a read may have changed by the time of the commit.

var (
	looking    = map[int64][][]string{} // by goroutine: what it has read since it began to look
	said       = map[int64][]stands{}
	lookWrites = map[int64][]Written{}       // by goroutine: what it has written since it began to look
	sawn       = map[int64]map[string]bool{} // by goroutine: the facts its code said it read, since it began to look
	unread     = map[string][]string{}       // by step: the facts it said it read, with no read of the store where they stand
	reading    = map[int64]*taking{}         // by goroutine: the taking it is in
	loose      = map[string][]string{}       // by step: the reads its commits were not conditional on
	tight      = map[string]int{}            // by step: how many takings were read
)

// addrs is, for each fact said to stand at an address (At), the address it
// stands at for a key.
var addrs []func(key any) (fact string, segs []string, ok bool)

// At says where in the store a fact stands, for the thing a key names. It is
// the one place the fact and its address are tied: a read, a write or a
// condition at that address, or beneath it, is of the fact.
func At[S any, K, T comparable](f *Fact[S, K, T], addr func(K) []string) {
	mu.Lock()
	defer mu.Unlock()
	addrs = append(addrs, func(key any) (string, []string, bool) {
		k, ok := key.(K)
		if !ok {
			return "", nil, false
		}
		segs := addr(k)
		return f.Name(), segs, segs != nil
	})
}

type stands struct {
	fact string
	segs []string
}

type taking struct {
	step   string
	facts  []stands
	reads  [][]string
	left   map[string]bool
	wrote  bool
	writes []Written
}

// Read is called by the store for every read it serves: the address read.
func Read(segs []string) {
	g := goid()
	mu.Lock()
	defer mu.Unlock()
	if t := reading[g]; t != nil {
		t.reads = append(t.reads, slices.Clone(segs))
	} else if seen, ok := looking[g]; ok {
		looking[g] = append(seen, slices.Clone(segs))
	}
}

// Look says the code starts to look at what it will decide on: the reads this
// goroutine makes from here are those its next taking is judged by. Without
// it, a taking is judged by the reads made since its Begin.
// sawFact notes that the code said it read a fact (Saw, SawAs).
func sawFact(name string) {
	g := goid()
	mu.Lock()
	if sawn[g] == nil {
		sawn[g] = map[string]bool{}
	}
	sawn[g][name] = true
	mu.Unlock()
}

// Unread is, by step, the facts its code said it read (Saw) in takings where
// the store served no read at the place the fact stands. A fact with no
// place said (At, StandsAt) is not listed: nothing can be asked of it.
func Unread() map[string][]string {
	mu.Lock()
	defer mu.Unlock()
	out := map[string][]string{}
	for s, fs := range unread {
		out[s] = slices.Clone(fs)
		sort.Strings(out[s])
	}
	return out
}

// Judge says that what this goroutine read and wrote since it last began to
// look was one taking of a step, about the thing key names. It is for code
// whose steps are not marked from Begin to End: a test that drives the code
// one step at a time says which step each call was.
func Judge(step string, key any) {
	g := goid()
	mu.Lock()
	ws := lookWrites[g]
	delete(lookWrites, g)
	mu.Unlock()
	if len(ws) == 0 {
		Look()
		return
	}
	beginReads(step, key)
	mu.Lock()
	if t := reading[g]; t != nil {
		t.wrote, t.writes = true, ws
	}
	mu.Unlock()
	endReads(true)
}

func Look() {
	g := goid()
	mu.Lock()
	delete(lookWrites, g)
	delete(said, g)
	delete(sawn, g)
	looking[g] = [][]string{}
	mu.Unlock()
}

// StandsAt says where a fact stands for now, where that is not made from the
// key alone: the record of a task a firing names, whose id the firing's own
// record carries. It holds for the taking this goroutine is looking for.
func StandsAt[S any, K, T comparable](f *Fact[S, K, T], segs []string) {
	g := goid()
	mu.Lock()
	said[g] = append(said[g], stands{f.Name(), slices.Clone(segs)})
	mu.Unlock()
}

func beginReads(step string, key any) {
	g := goid()
	mu.Lock()
	as := addrs
	seen := looking[g]
	extra := said[g]
	delete(looking, g)
	delete(said, g)
	mu.Unlock()
	t := &taking{step: step, left: map[string]bool{}, reads: seen, facts: extra}
	for _, a := range as {
		if fact, segs, ok := a(key); ok {
			t.facts = append(t.facts, stands{fact, segs})
		}
	}
	mu.Lock()
	reading[g] = t
	mu.Unlock()
}

// named is the fact a read is of: the one whose address it is at or beneath,
// the deepest where several are. A read of no fact is named by its address.
func (t *taking) named(read []string) string {
	best, depth := "", -1
	for _, f := range t.facts {
		if len(f.segs) <= len(read) && len(f.segs) > depth && slices.Equal(f.segs, read[:len(f.segs)]) {
			best, depth = f.fact, len(f.segs)
		}
	}
	if depth < 0 {
		return "no fact: " + strings.Join(read, ".")
	}
	return best
}

// wroteReads sets a commit's conditions beside what its taking read so far.
func wroteReads(w Written) {
	g := goid()
	mu.Lock()
	defer mu.Unlock()
	t := reading[g]
	if t == nil {
		if _, ok := looking[g]; ok {
			lookWrites[g] = append(lookWrites[g], w)
		}
		return
	}
	t.wrote = true
	t.writes = append(t.writes, w)
}

// covered: the read is of the place written, or of a place a condition is
// about or one beneath it.
func covered(read []string, w Written) bool {
	for _, c := range append([][]string{w.Segs}, w.When...) {
		if len(c) <= len(read) && slices.Equal(c, read[:len(c)]) {
			return true
		}
	}
	return false
}

func endReads(taken bool) {
	g := goid()
	mu.Lock()
	defer mu.Unlock()
	t := reading[g]
	delete(reading, g)
	decided := sawn[g]
	delete(sawn, g)
	if t == nil || !taken || !t.wrote {
		return
	}
	tight[t.step]++
	// A read is held where some commit of the taking was conditional on it. It matters where
	// the code decided on it: where it said it read the fact, or where the read is of no fact.
	was := map[string]bool{}
	for _, r := range t.reads {
		name := t.named(r)
		was[name] = true
		held := false
		for _, w := range t.writes {
			held = held || covered(r, w)
		}
		if !held && (len(decided) == 0 || decided[name] || strings.HasPrefix(name, "no fact: ")) {
			t.left[name] = true
		}
	}
	// A fact the code said it read, that stands somewhere, and no read was served there.
	for name := range decided {
		placed := false
		for _, f := range t.facts {
			placed = placed || f.fact == name
		}
		if placed && !was[name] && !slices.Contains(unread[t.step], name) {
			unread[t.step] = append(unread[t.step], name)
		}
	}
	for r := range t.left {
		if !slices.Contains(loose[t.step], r) {
			loose[t.step] = append(loose[t.step], r)
		}
	}
}

// Unconditioned is, by step, the places its code read and its commit was
// not conditional on, over the takings so far; and how many takings of each
// step were read.
func Unconditioned() (map[string][]string, map[string]int) {
	mu.Lock()
	defer mu.Unlock()
	out, n := map[string][]string{}, map[string]int{}
	for s, rs := range loose {
		out[s] = slices.Clone(rs)
		sort.Strings(out[s])
	}
	for s, k := range tight {
		n[s] = k
	}
	return out, n
}
