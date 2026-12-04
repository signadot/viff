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
	reading = map[int64]*taking{}   // by goroutine: the taking it is in
	loose   = map[string][]string{} // by step: the reads its commits were not conditional on
	tight   = map[string]int{}      // by step: how many takings were read
)

type taking struct {
	step  string
	reads [][]string
	left  map[string]bool
	wrote bool
}

// Read is called by the store for every read it serves: the address read.
func Read(segs []string) {
	g := goid()
	mu.Lock()
	defer mu.Unlock()
	if t := reading[g]; t != nil {
		t.reads = append(t.reads, slices.Clone(segs))
	}
}

func beginReads(step string) {
	g := goid()
	mu.Lock()
	reading[g] = &taking{step: step, left: map[string]bool{}}
	mu.Unlock()
}

// wroteReads sets a commit's conditions beside what its taking read so far.
func wroteReads(w Written) {
	g := goid()
	mu.Lock()
	defer mu.Unlock()
	t := reading[g]
	if t == nil {
		return
	}
	t.wrote = true
	for _, r := range t.reads {
		if !covered(r, w) {
			t.left[strings.Join(r, ".")] = true
		}
	}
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
	if t == nil || !taken || !t.wrote {
		return
	}
	tight[t.step]++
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
