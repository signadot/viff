//go:build proof

package lp

import (
	"bytes"
	"encoding/json"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// On reports whether marking is compiled in.
const On = true

var (
	mu      sync.Mutex
	seq     int
	test    string
	over    bool              // the test has ended, and no other has begun
	epoch   int               // how many tests have ended
	born    = map[int64]int{} // for each goroutine seen, the epoch it was first seen in
	enc     *json.Encoder
	tap     func(Event)
	binders []func(Written)
	// Skip is the import path prefixes of code that only carries a change: a
	// change is reported as made by the nearest function outside them.
	Skip = []string{"go.viff.dev/viff/internal/lp."}
)

// BeginTest says which test the events that follow belong to.
func BeginTest(name string) {
	mu.Lock()
	test, over = name, false
	mu.Unlock()
	forget() // what the last test's code still holds is nothing to this one
}

// EndTest says the test is over: its store is about to close, and with it the
// world the code under test was in. What that code does from here on, until
// the next test begins, is done in no world and is not recorded. A model's
// store does not close; code that is still running when a test's does is
// failing its writes for a reason no model has.
//
// Code a test started can outlive it and still be running when the next test
// begins: a goroutine retrying a write to the store that closed. A goroutine
// that was seen in a test that has ended is not recorded in a later one. One
// that had said nothing before its test ended is not known to be old, and is
// recorded under the test it first speaks in: that much of the mix-up stays.
func EndTest() {
	mu.Lock()
	over = true
	epoch++
	mu.Unlock()
}

// Place takes the next place in the order of events, for a write to the store
// about to be made. Once the store has committed a write, anything watching
// may act on it before the writer hears: marked afterwards, the write would
// appear to follow what it caused.
func Place() int {
	mu.Lock()
	defer mu.Unlock()
	seq++
	return seq
}

// Tap sends every event to f, in place of the file LP_OUT names, until the
// func it answers is called. It is how code is watched from inside the
// process that runs it (Drive).
func Tap(f func(Event)) (stop func()) {
	mu.Lock()
	tap = f
	mu.Unlock()
	return func() {
		mu.Lock()
		tap = nil
		mu.Unlock()
	}
}

// Seq is how many events there have been.
func Seq() int {
	mu.Lock()
	defer mu.Unlock()
	return seq
}

// OnWrite registers a package's reading of writes to the store: which
// addresses are which of its facts.
func OnWrite(f func(w Written)) {
	mu.Lock()
	binders = append(binders, f)
	mu.Unlock()
}

// Wrote is called by the store for every write it has committed.
func Wrote(w Written) {
	wroteReads(w)
	mu.Lock()
	bs := binders
	mu.Unlock()
	for _, b := range bs {
		b(w)
	}
}

func emit(place int, kind, name, key string, v any) { emitAs("", "", place, kind, name, key, v) }

// emitIn reports something said of a whole test, about a step or fact of one model.
func emitIn(of, in, kind, name string, v any) { emitAs(of, in, 0, kind, name, "", v) }

// emitOf reports something said of one thing, about a step or fact of one model.
func emitOf(of, kind, name, key string, v any) { emitAs(of, "", 0, kind, name, key, v) }

func emitAs(of, in string, place int, kind, name, key string, v any) {
	by, g := caller(), goid()
	mu.Lock()
	defer mu.Unlock()
	if in != "" {
		defer func(was string) { test = was }(test)
		test = in
	}
	if kind != "discharge" && kind != "todo" { // what is said of a test is said of it whenever it is said
		if over {
			if _, ok := born[g]; !ok {
				born[g] = -1 // first seen between tests: of the one that ended
			}
			return
		}
		if seen, ok := born[g]; !ok {
			born[g] = epoch
		} else if seen != epoch {
			return // left over from a test that has ended
		}
	}
	if tap != nil {
		if place == 0 {
			seq++
			place = seq
		}
		e := Event{Seq: place, G: g, Test: test, Kind: kind, Name: name, Key: key, By: by, Of: of}
		if v != nil {
			e.Value, _ = json.Marshal(v)
		}
		tap(e)
		return
	}
	if enc == nil {
		path := os.Getenv("LP_OUT")
		if path == "" {
			return
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		enc = json.NewEncoder(f)
	}
	if place == 0 {
		seq++
		place = seq
	}
	e := Event{Seq: place, G: g, Test: test, Kind: kind, Name: name, Key: key, By: by, Of: of}
	if v != nil {
		e.Value, _ = json.Marshal(v)
	}
	enc.Encode(e)
}

func caller() string {
	pcs := make([]uintptr, 48)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(4, pcs)])
	var fs []runtime.Frame
	for {
		f, more := frames.Next()
		fs = append(fs, f)
		if !more {
			break
		}
	}
	// A write to the store is made by whoever asked the store for it, not by
	// the reading of it into facts.
	for i, f := range fs {
		if f.Function == "go.viff.dev/viff/internal/lp.Wrote" {
			fs = fs[i+1:]
			break
		}
	}
next:
	for i, f := range fs {
		for _, skip := range Skip {
			if strings.Contains(f.Function, skip) && i < len(fs)-1 {
				continue next
			}
		}
		if strings.HasSuffix(f.File, "_test.go") {
			return f.Function + TestMark
		}
		return f.Function
	}
	return ""
}

// goid is the current goroutine's id, read off its stack header. Nothing in
// the model depends on it; it says which changes fall inside which step.
func goid() int64 {
	var buf [64]byte
	b := buf[:runtime.Stack(buf[:], false)]
	b = bytes.TrimPrefix(b, []byte("goroutine "))
	if i := bytes.IndexByte(b, ' '); i > 0 {
		n, _ := strconv.ParseInt(string(b[:i]), 10, 64)
		return n
	}
	return 0
}
