package firing

import (
	"context"
	"fmt"
	"sync"

	"go.viff.dev/viff/internal/trigger/causal"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/task"
)

// flight is one (trigger, subject) firing under way, and the questions it has in front of people
// right now. A suspension that lands withdraws them (withdraw), and the firing, still holding its
// flight, waits for the lift and asks again.
type Flight struct {
	Rule    string
	Subject entity.Ref

	mu    sync.Mutex
	poses map[int]context.CancelCauseFunc
	next  int
	// withdrawn is the suspensions its question stands withdrawn by, until it is asked again.
	withdrawn []string
	// again is the latest firing about this subject that arrived while this one ran and was woken
	// by a change to something ELSE (a `when`, a condition read). It is fired when this
	// one ends, if the rule still selects the subject then (endFlight). nil is none.
	again *Occasion
}

// setWithdrawn records what the firing's question stands withdrawn by; nil once asked again.
func (f *Flight) SetWithdrawn(ids []string) {
	f.mu.Lock()
	f.withdrawn = ids
	f.mu.Unlock()
}

// posing registers the cancel of one question being asked, until done is called.
func (f *Flight) Posing(cancel context.CancelCauseFunc) (done func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.poses == nil {
		f.poses = map[int]context.CancelCauseFunc{}
	}
	n := f.next
	f.next++
	f.poses[n] = cancel
	return func() {
		f.mu.Lock()
		delete(f.poses, n)
		f.mu.Unlock()
	}
}

// withdraw takes every question the firing is asking off the docket, with cause as the reason.
func (f *Flight) Withdraw(cause error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, cancel := range f.poses {
		cancel(cause)
	}
}

// verdict is what a rule's gates said of one firing: the one thing its action and its onDenied
// are chosen by.
type Verdict struct {
	// asked is false where a question could not be put at all — its docket, its answerers or its
	// deadline could not be settled — and the firing does nothing.
	Asked bool
	// proceed is every gate passed. False with denied nil is a firing gone moot: a question
	// withdrawn, or a subject that left the selection while it stood.
	Proceed bool
	// passed is the gates that passed, in the rule's order, as the action's spawn is told of them.
	Passed []launch.Passed
	// denied is the first gate that refused, by the rule's order (`denied` in onDenied), nil where
	// none did.
	Denied map[string]any
}

// occasion is what an action needs to know about the firing it is running for. It exists
// because two revisions live here that are easy to conflate, and conflating them is a real bug
// rather than a tidiness question:
//
//	parent — the causal PARENT, for the throttle: the commit this firing's writes descend from.
//	         It is deliberately 0 when the firing begins a fresh chain — a gate paced it, or the
//	         waking commit did not change this subject (see causeFor).
//	commit — the commit that CAUSED this firing. Never zeroed for pacing: a gated firing still
//	         happened because of one particular commit, and that commit is the state the rule
//	         was evaluated against, which is what subject.value must be read at and what
//	         subject.commit names.
//
// Before this they were one field and `parent` won, so a firing held at a gate reported no
// causing commit at all.
type Occasion struct {
	// ev is the CHANGE, carried for a completion hook, whose references read the task's
	// payload rather than the subject's (see refSource). Zero for a subject-dispatched firing,
	// where the change is a doorbell and nothing reads it.
	Event entity.Event
	// commit is the causing commit, with its per-entity changes — so a subject that was itself
	// changed by it yields its payload at C for free, and only a fan-out member that did NOT
	// change costs a read at a revision.
	Commit entity.Commit
	Parent int64
	// snap is the firing's snapshot of the viff instance at that commit, taken at most once and shared
	// by everything in the action that needs one. A pointer, because an occasion is copied
	// down the action tree and the whole point is that the copies agree.
	//
	// One per FIRING rather than one per reference: Store.AsOf answers by replaying the log to
	// that commit, so an action with three path reads would otherwise pay three replays to learn
	// three things about one world — and, worse, could learn them about three different ones if
	// the replays were not pinned to the same revision. They are, so this is about cost; and the
	// cost is real: see within.
	Snap *SnapCache
	// within is the places that snapshot holds — firingWithin, computed from the rule. Empty
	// reads the whole viff instance, which is what a rule reading a place it cannot name leaves as the
	// only safe answer.
	Within [][]string
	// reader is the store this firing reads through: the engine's, as the rule that is
	// firing, so what a reference resolves to is what the rule's owner may read. nil reads as
	// the engine itself.
	Reader entity.Store
	// passed is the gates this firing passed, set once they all have and before its action is
	// applied: what the rule's own spawn carries as launch.Spec.Passed. Empty for a completion
	// hook and for a sequence's steps, which no gate was asked about when they start.
	Passed []launch.Passed
	// denied is the refusal this occasion's action is the consequence of (deniedRecord), set for
	// a rule's onDenied and nil for everything else. It is what that action's own patch and
	// spawn read as `denied`; its sequence's steps and its spawn's hooks start later, off a
	// task's end, and do not carry it.
	Denied map[string]any
	// begun says the work this occasion is part of is counted as work that may launch (begin),
	// by whoever started it, until that returns: an action applied under it does not ask again.
	Begun bool
}

// refDenied is the name a rule's onDenied reads its refusal by, and the parts of the record.
const (
	refDenied        = "denied"
	DeniedPartGate   = "gate"
	deniedPartOption = "option"
	deniedPartBy     = "by"
)

// deniedRecord is what `denied` is bound to in a rule's onDenied: the gate that refused, the
// option the question settled on (`deny`, or one of the gate's own that is not `proceed`), and
// who settled it, as the resolution says (task.Resolution.By).
func DeniedRecord(gate string, res task.Resolution) map[string]any {
	return map[string]any{DeniedPartGate: gate, deniedPartOption: res.Chosen(), deniedPartBy: res.By}
}

// bindDenied adds `denied` to what an action's expressions read, where the occasion is a
// refusal's. Set over a payload field of the same name, as `subject` is: in an onDenied the name
// is the refusal's, and the subject's own field is `subject.value.denied`.
func (oc Occasion) BindDenied(b launch.Binding) launch.Binding {
	if oc.Denied != nil {
		b[refDenied] = oc.Denied
	}
	return b
}

// reads is the store the occasion's reads go through.
func (oc Occasion) Reads(base entity.Store) entity.Store {
	if oc.Reader != nil {
		return oc.Reader
	}
	return base
}

// snapCache is a snapshot taken lazily and at most once. A charter that never reads at a
// revision never takes one.
type SnapCache struct {
	once sync.Once
	snap entity.Snapshot
	err  error
}

// snapshot returns the firing's view of the viff instance at the commit that caused it.
func (oc Occasion) Snapshot(base entity.Store) (entity.Snapshot, error) {
	if oc.Commit.Rev == 0 {
		return nil, fmt.Errorf("this firing has no causing commit to read at, so there is no " +
			"revision to be as of. A completion hook reads at the head, the viff instance as it is when " +
			"its task ends")
	}
	if oc.Snap == nil {
		return oc.Reads(base).AsOf(oc.Commit.Rev, oc.Within...) // no cache wired: correct, just unshared
	}
	oc.Snap.once.Do(func() {
		oc.Snap.snap, oc.Snap.err = oc.Reads(base).AsOf(oc.Commit.Rev, oc.Within...)
	})
	return oc.Snap.snap, oc.Snap.err
}

// flightBook is the firings under way, one per (rule, subject): what makes a second firing of a
// rule about a subject wait for the first, and what a suspension finds a standing question by.
type Flights struct {
	mu sync.Mutex
	m  map[string]*Flight
}

// get is the flight of a rule about a subject, nil when none is under way.
func (fb *Flights) Get(rule string, subj entity.Ref) *Flight {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	return fb.m[rule+"\x00"+subj.String()]
}

// claimFlight reserves a (trigger, subject) firing, handing back its flight when it was free.
// release gives it back when the firing ends.
func (fb *Flights) Claim(name string, subj entity.Ref) (*Flight, bool) {
	return fb.ClaimOrDefer(name, subj, nil)
}

// claimOrDefer is claimFlight that, finding the subject already firing, keeps oc to fire when
// that firing ends, where oc was woken by a change to something other than the subject.
//
// A FIRING ARRIVING DURING ANOTHER ABOUT ITS SUBJECT USED TO BE DROPPED, on the argument that the
// running one's write re-selects the subject and the next commit asks again. That holds for a
// change to the subject, which the running firing is usually the author of. It does not hold for
// a change elsewhere — a `when`, or what a condition reads — since nothing commits after it and
// the rule never sees it (git-issue 8z4azhtjh12krmmqqsn0).
//
// The subject's own changes are still dropped. Firing again on them would, for a gated rule,
// ask its question a second time about the write its own answer caused.
func (fb *Flights) ClaimOrDefer(name string, subj entity.Ref, oc *Occasion) (*Flight, bool) {
	key := name + "\x00" + subj.String()
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.m == nil {
		fb.m = map[string]*Flight{}
	}
	if f := fb.m[key]; f != nil {
		if oc != nil && !causal.ChangedIn(oc.Commit, subj) {
			f.mu.Lock()
			if f.again == nil || f.again.Commit.Rev < oc.Commit.Rev {
				later := *oc
				f.again = &later
			}
			f.mu.Unlock()
		}
		return nil, false
	}
	f := &Flight{Rule: name, Subject: subj}
	fb.m[key] = f
	return f, true
}

// flights is every firing under way.
func (fb *Flights) All() []*Flight {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	out := make([]*Flight, 0, len(fb.m))
	for _, f := range fb.m {
		out = append(out, f)
	}
	return out
}

func (fb *Flights) Release(name string, subj entity.Ref) *Occasion {
	key := name + "\x00" + subj.String()
	fb.mu.Lock()
	f := fb.m[key]
	delete(fb.m, key)
	fb.mu.Unlock()
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.again
}

// withdrawnBy is the suspensions the flight's questions stand withdrawn for, empty when they stand.
func (f *Flight) WithdrawnBy() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.withdrawn...)
}

// deferred says whether a later occasion is kept for when the flight ends.
func (f *Flight) Deferred() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.again != nil
}
