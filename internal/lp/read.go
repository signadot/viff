package lp

import (
	"bufio"
	"encoding/json"
	"os"
	"sort"
	"strings"
)

// TestMark ends the By of a change made from a _test.go file: a test putting
// a state there by hand, as against the code under test making it.
const TestMark = " [test]"

// ByTest reports whether by names a change made from a test file.
func ByTest(by string) bool { return strings.HasSuffix(by, TestMark) }

// Run is what one test reported about one thing, in order.
type Run struct {
	Test, Key string
	Under     string // what holds it, where the code said (Under)
	Events    []Event
}

// Trace is what the code reported over a run of its tests.
type Trace struct {
	Runs []Run
	Said []Event // the discharges made
}

// ReadTrace reads what a run of the code reported (LP_OUT) and sorts it by
// test and by thing.
func ReadTrace(path string) (Trace, error) {
	f, err := os.Open(path)
	if err != nil {
		return Trace{}, err
	}
	defer f.Close()
	var all []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return Trace{}, err
		}
		all = append(all, e)
	}
	if err := sc.Err(); err != nil {
		return Trace{}, err
	}
	return Sort(all), nil
}

// Sort sorts events by test and by thing, as ReadTrace does of a file's.
func Sort(all []Event) Trace {
	sort.SliceStable(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	at := map[[2]string]int{}
	var runs []Run
	var said []Event
	for _, e := range all {
		if e.Kind == "discharge" || e.Kind == "todo" {
			said = append(said, e)
			continue
		}
		k := [2]string{e.Test, e.Key}
		i, ok := at[k]
		if !ok {
			i = len(runs)
			at[k] = i
			runs = append(runs, Run{Test: e.Test, Key: e.Key})
		}
		runs[i].Events = append(runs[i].Events, e)
	}
	// What becomes of a holder happens to what it holds: its coming to be and
	// its going, from when the held thing first appears.
	life := map[[2]string][]Event{}
	for _, r := range runs {
		for _, e := range r.Events {
			if e.Kind == "new" || e.Kind == "gone" {
				life[[2]string{r.Test, r.Key}] = append(life[[2]string{r.Test, r.Key}], e)
			}
		}
	}
	for i := range runs {
		r := &runs[i]
		holders := map[string]bool{}
		for _, e := range r.Events {
			if e.Kind == "under" {
				json.Unmarshal(e.Value, &r.Under)
				holders[r.Under] = true
			}
		}
		for h := range holders {
			for _, e := range life[[2]string{r.Test, h}] {
				if e.Seq > r.Events[0].Seq {
					r.Events = append(r.Events, e)
				}
			}
		}
		sort.SliceStable(r.Events, func(a, b int) bool { return r.Events[a].Seq < r.Events[b].Seq })
	}
	return Trace{Runs: runs, Said: said}
}
