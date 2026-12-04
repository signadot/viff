package lp

import "encoding/json"

// Event is one thing the code reported: a fact changed, or a step began or ended.
type Event struct {
	Seq   int             `json:"seq"`
	G     int64           `json:"g"`              // the goroutine that reported it
	Test  string          `json:"test,omitempty"` // the test that was running (Begin)
	Kind  string          `json:"kind"`           // set | begin | end
	Name  string          `json:"name"`           // the fact, or the step
	Key   string          `json:"key"`            // which one: a task's id
	Value json.RawMessage `json:"value,omitempty"`
	By    string          `json:"by"`           // the function that reported it
	Of    string          `json:"of,omitempty"` // for a discharge: whose model the step or fact is of
}

// Written is one committed write to the store, as the store tells it to the
// packages that own addresses in it (OnWrite).
type Written struct {
	Place   int                      // where it stands among the events (Place)
	Segs    []string                 // the address written at
	Removed bool                     // it removed what stood there
	When    [][]string               // the addresses the write was conditional on
	Field   func(name string) string // a field of what was written; "" is the value itself
}
