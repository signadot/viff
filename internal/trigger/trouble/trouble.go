package trouble

import (
	"log/slog"
	"sort"
	"sync"
	"time"

	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/pkg/entity"
)

// WHAT WENT WRONG AT A RULE'S FIRINGS, kept for the rule's author.
//
// A rule that did nothing looks the same from outside whether it selected nothing, was denied,
// or tried and failed, and only the last is something its author can fix. The engine knows
// which it was at the moment it happens, and the daemon's log is read by whoever runs the
// daemon. So it is kept here, and shown where the author looks: on the rule in the charter's
// listing, and as a count in the status.
//
// THE LATEST OF EACH KIND PER RULE, with how many times it has happened. One line answers
// "is this rule in trouble, and with what"; a history of every occurrence is the log's.
//
// IN MEMORY, as `fired` is: it is about this engine since it started. A rule taken out of the
// engine takes its trouble with it, so a rule reinstalled with its mistake corrected reads
// clean.

// The kinds of trouble.
const (
	// TroubleFailed is an action that did not do what the rule says: a reference that did not
	// resolve, a patch that would land on a value, a derive that failed, a spawn no doer is
	// eligible for or whose doer cannot be launched under it, a gate's pose that did not expand.
	//
	// A SPAWN THAT STARTED AND FAILED IS NOT HERE. A runner that is not installed, or a driver
	// the runtime does not have, is a task that failed: its record says so, and the rule's
	// `onFailed` hook fires. What is kept here is what leaves no task to say it.
	KindFailed = "failed"
	// TroubleUnread is a commit the rule could not read, and so did not evaluate. The commit
	// is marked seen before it is read (firstSight), so the rule does not look at it again.
	KindUnread = "unread"
)

// Trouble is one kind of trouble a rule is in.
type Record struct {
	Rule string `tony:"field=rule"`
	Kind string `tony:"field=kind"`
	// Chain is the place in the rule that failed — `review`, `review.onDone`,
	// `review.onDenied` — and absent for a commit that was not read, which is the
	// whole rule's.
	Chain string `tony:"field=chain,omitzero"`
	// Subject is what the firing was about, where there was one.
	Subject string `tony:"field=subject,omitzero"`
	// Rev is the commit the rule could not read.
	Rev int64  `tony:"field=rev,omitzero"`
	Why string `tony:"field=why"`
	// At is when it last happened (RFC3339), and Count how many times since the rule was
	// installed or the engine started.
	At    string `tony:"field=at"`
	Count int    `tony:"field=count"`
}

// troubleLog is what went wrong at each rule's firings, the latest of each kind. It is its own
// thing with its own lock: nothing it holds is read to decide a firing.
type Log struct {
	mu     sync.Mutex
	m      map[string]Record
	Logger *slog.Logger
}

// failed records that an action at chain, about subj, did not do what the rule says.
func (l *Log) Failed(chain string, subj entity.Ref, err error) {
	if err == nil {
		return
	}
	t := Record{Rule: ids.ChainRule(chain), Kind: KindFailed, Chain: ids.ChainID(chain), Why: err.Error()}
	if len(subj.Segs()) > 0 {
		t.Subject = subj.String()
	}
	l.note(t)
}

// unread records that rule could not read the viff instance at rev, and did not evaluate the commit.
func (l *Log) Unread(rule string, rev int64, err error) {
	l.note(Record{Rule: rule, Kind: KindUnread, Rev: rev, Why: err.Error()})
}

func (l *Log) note(t Record) {
	t.At = time.Now().UTC().Format(time.RFC3339)
	key := t.Rule + "\x00" + t.Kind
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]Record{}
	}
	t.Count = l.m[key].Count + 1
	l.m[key] = t
	l.mu.Unlock()
	if l.Logger != nil {
		l.Logger.Warn("a rule's firing went wrong", "rule", t.Rule, "kind", t.Kind,
			"chain", t.Chain, "subject", t.Subject, "rev", t.Rev, "why", t.Why, "count", t.Count)
	}
}

// forgetTrouble drops what is kept about a rule that is leaving the engine.
func (l *Log) Forget(rule string) {
	l.mu.Lock()
	for _, kind := range []string{KindFailed, KindUnread} {
		delete(l.m, rule+"\x00"+kind)
	}
	l.mu.Unlock()
}

// Troubles is what has gone wrong at this engine's rules, by rule and then by kind.
func (l *Log) List() []Record {
	l.mu.Lock()
	out := make([]Record, 0, len(l.m))
	for _, t := range l.m {
		out = append(out, t)
	}
	l.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rule != out[j].Rule {
			return out[i].Rule < out[j].Rule
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

// TroubleCounts is how many firings have failed, and how many commits went unread, across this
// engine's rules as they stand.
func (l *Log) Counts() (failed, unread int) {
	for _, t := range l.List() {
		switch t.Kind {
		case KindFailed:
			failed += t.Count
		case KindUnread:
			unread += t.Count
		}
	}
	return failed, unread
}
