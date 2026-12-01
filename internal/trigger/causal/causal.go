package causal

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
)

// Causal provenance: which commits this engine caused, and how far each one stands from the
// write that started it.
//
// The problem it exists to solve is the one hazard convergence names and nothing checks — two
// rules each writing what the other selects on, which runs at the speed of the store until a
// budget stops it. The answer here does not look for the cycle. If a write carries the depth of
// the chain that produced it, a runaway is a chain that keeps growing, and no analysis of what a
// patch might compute or what a predicate might come to satisfy is needed to see it. Nothing has
// to be detected; the counter IS the detection. See docs/cycle-throttle.md.
//
// This file records the chain, checks it, paces what trips, and reports it. A trip holds the
// firing for D (SetTripPace) and then lets it through, so a runaway settles into a dull steady
// rate instead of running at the speed of the store — a trip costs latency rather than the state
// transition, which is the forgiving side to err on. D=0 refuses instead, the harder stop.

// causalTracker is the chain of causes behind the engine's own writes, the cycle throttle that
// reads it, and the firings waiting out a trip. It has its own locks; what it needs of the engine
// is how many rules stand (cap) and somewhere to say what it did.
type Tracker struct {
	mu     sync.Mutex
	causes map[int64]Link
	trips  int // firings refused for running past the depth bound (see throttled)
	// reported holds the chain roots already named in a report, so a runaway that keeps being
	// re-ignited from the same origin is described once rather than at the rate the store
	// accepts writes. Keyed by root and not by trigger: it is the CHAIN that has been
	// explained, and the same pair of rules looping from a different origin is news again.
	reported map[int64]bool

	// pacing holds the subjects with a tripped firing waiting out D, so a write to one of them
	// can tell it the chain broke. It holds only what is WAITING — entries are removed as each
	// firing gives up or proceeds — so it does not grow with the viff.
	pacingMu sync.Mutex
	pacing   map[entity.Ref][]chan struct{}

	Logger *slog.Logger
	Trace  func(format string, a ...any)
	Cap    func() int // the chain's depth bound: how many rules stand
}

// link is one commit's place in a causal chain: how far it stands from the external write that
// started the chain, the firing that wrote it, and the commit that woke that firing.
//
// parent makes the chain walkable, which is what the diagnostic needs — the deliverable of the
// throttle is naming the rules that looped, and a chain of names reconstructed by walking back
// costs nothing per write, where carrying the names forward on every write would copy a growing
// slice at every hop.
type Link struct {
	Depth  int
	Chain  string // the firing's kpath: the trigger name, then any hook/sequence descent
	Parent int64  // the commit that woke the firing that wrote this one; 0 = it began a chain
}

// causal is the store a firing writes through. Everything but Write and Scope delegates to the
// engine's own store, so it is a stamp and not a second store implementation.
type Writes struct {
	entity.Store
	t         *Tracker
	chain     string
	parent    int64
	Principal string // via the rule's record; see Engine.Principal
}

// Write commits through the underlying store and records what the commit descends from.
//
// Only a committed write is recorded, and only one that reported a revision: a refused
// precondition wrote nothing, and entity.Modify retries, so one patch may issue several writes
// of which at most one lands. An unrecorded commit reads as external later, which under-throttles
// rather than over-throttles — the direction to fail in.
//
// The write is stamped with the rule's address before it goes down, where it names no
// principal of its own, so an entity a rule brings into being is owned by whoever owns the
// rule, and not by the system the engine's own store writes as.
func (c Writes) Write(w entity.Write) (bool, int64, error) {
	if w.Principal == "" {
		w.Principal = c.Principal
	}
	committed, rev, err := c.Store.Write(w)
	if committed && rev != 0 {
		c.t.Record(rev, c.chain, c.parent)
	}
	// WHAT THE SYSTEM'S RULE MAKES IN VIFF'S HALF CARRIES THE SYSTEM'S RECORD: the calendar the
	// base charter derives stands beneath a row that holds `child-owner` out to everyone at any
	// depth, and with no record of its own that line reaches inside it
	// (entity.OwnedForSystem).
	if committed && err == nil && w.Value != nil && w.At.Access == "" && w.At.Ref.Reserved() {
		if oerr := entity.OwnedForSystem(c.Store, w.At.Ref, w.Principal); oerr != nil {
			c.t.Logger.Warn("what the system's rule made has no record of its own", "at", w.At.Ref.String(), "err", oerr)
		}
	}
	return committed, rev, err
}

// Scope re-wraps rather than delegating, which is the whole reason it is spelled out. The
// embedded Store's Scope would hand back the INNER store, so a scoped write off a causal store
// would silently lose the stamp and read as external — a hole that would open the first time
// anything scoped inside a firing, and would look like the throttle simply not noticing.
func (c Writes) Scope(name string) entity.Store {
	return Writes{Store: c.Store.Scope(name), t: c.t, chain: c.chain, parent: c.parent, Principal: c.Principal}
}

// recordCause places a commit in its chain: one hop further from the external write than the
// commit that caused it.
//
// A parent this engine did not cause is not in the map and reads as depth 0, so its children
// stamp 1. That covers every way a chain can begin — a person writing over the API, a spawned
// task's result arriving through the mirror, a git source reflecting, another engine — with
// no case analysis and no way to be told which is which.
func (ct *Tracker) Record(rev int64, chain string, parent int64) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if ct.causes == nil {
		ct.causes = map[int64]Link{}
	}
	ct.causes[rev] = Link{Depth: ct.causes[parent].Depth + 1, Chain: chain, Parent: parent}
	ct.evictCausesLocked()
}

// maxCauses bounds the chain map. It is a backstop on memory, not a tuning knob: a chain deep
// enough to matter is bounded by the trigger count, and what fills this map is BREADTH — every
// commit the engine writes, however unrelated.
const maxCauses = 4096

// evictCausesLocked drops the oldest half of the map once it passes the bound, so the cost is
// amortized rather than paid per write.
//
// Losing an entry makes a commit read as external, which starts a fresh chain — it
// UNDER-throttles, and never the reverse. The DECISION does not degrade with eviction either,
// because each entry carries its own depth rather than deriving it by walking: only the report's
// walk back over parents can come up short, and it says so rather than presenting a partial
// chain as whole. What that costs in practice is nothing: the commits a live chain needs are the
// most recent ones, and this drops the oldest.
func (ct *Tracker) evictCausesLocked() {
	if len(ct.causes) <= maxCauses {
		return
	}
	revs := make([]int64, 0, len(ct.causes))
	for r := range ct.causes {
		revs = append(revs, r)
	}
	slices.Sort(revs)
	for _, r := range revs[:len(revs)/2] {
		delete(ct.causes, r)
	}
}

// causeFor settles which chain a firing about subj belongs to: the revision it inherits its
// depth from, or 0 to begin a fresh one.
//
// A CHAIN IS PER SUBJECT, and this is where that is enforced rather than assumed. The design
// argues that a repeat of trigger T in a chain is necessarily a repeat on the same subject,
// because the match grammar has no joins and an action writes only its subject — so a write to S
// cannot bring S′ into a trigger's selection. That is true and it is not enough. A firing is
// woken by a COMMIT, not by a subject, and the rule re-selects the whole set at every commit: so
// a trigger acting on member A writes A, and that commit re-evaluates the trigger, which selects
// B — already matching, never brought in by anything — and fires about B off A's commit.
//
// Counted naively that is a repeat of T at depth+1, and a fan-out over n members walks itself up
// to depth n: a burst of 30 external writes tripped 17 times before this existed, which is
// exactly the "width, not depth" case the design says needs no special case. It needs this one.
// Inheriting only when the waking commit CHANGED this subject restores the property the argument
// assumed, and costs nothing that matters: a real loop advances its own subject every lap, which
// is what makes it a loop.
//
// A PACED FIRING BEGINS A FRESH CHAIN, for the check and for its writes alike — decided here, in
// one place, so the two cannot disagree. The token propagates only where the engine hands it
// straight on; everywhere real time enters it does not survive, and a blocking gate is real time
// entering. A person answering an ask paces a cycle exactly as a ticker would, and a cycle
// running at the speed of human approval is a control loop rather than a runaway. (A temporal
// gate whose formula already holds resolves without waiting, and still counts as pacing — which
// under-throttles, the direction to err in.)
func (ct *Tracker) CauseFor(t rules.Trigger, c entity.Commit, subj entity.Ref) int64 {
	if t.Blocks() {
		return 0 // it will wait on a decision: real time, so the chain ends here
	}
	if !ChangedIn(c, subj) {
		return 0 // woken by a change to something else: not this subject's chain
	}
	return c.Rev
}

// changedIn reports whether the commit changed the node at ref: written at it, beneath it, or
// replaced or removed above it (entity.Commit.Changed). A commit's Changes are answered at the
// patterns its observer asked about, which need not be this subject's, so the commit is asked
// about the subject's own path.
//
// Answering no was not a near miss. Every firing about a derived entity began a FRESH chain, so
// the causal report named the level crossing as an origin, and the throttle — which walks back
// parents to see a loop — could not see one that ran through a derive.
func ChangedIn(c entity.Commit, ref entity.Ref) bool { return c.Changed(ref) }

// throttled reports whether a firing off this parent would extend its chain past the point where
// it must have repeated a trigger — and records the trip.
//
// THE TEST IS d > N, NOT d >= N, and the difference is the whole margin a converging rule needs.
// A commit at depth d was written by the d-th firing in its chain, so a firing off it is the
// (d+1)-th, and with N triggers installed that firing must repeat one exactly when d+1 > N. The
// tighter d >= N therefore looks right — it refuses the first firing that cannot be a fresh
// trigger — and it is wrong, because a repeat is not per se a fault.
//
// The ordinary converging rule is a repeat. A rule whose write leaves its subject still selected
// fires a second time, writes the same value, produces NO COMMIT, and the chain dies there — that
// is the documented way a vacuous `on` settles (see evaluate, and docs/change-events.md). Under
// d >= N with a single trigger installed, that healthy second firing is refused and reported as a
// runaway. It cost nothing behaviourally, since the firing was a no-op either way; it cost the
// report, which is the actual deliverable, and a throttle that cries wolf on convergence is worse
// than none.
//
// d > N excludes it exactly, because DEPTH COUNTS COMMITS. A converging rule commits once and
// never reaches depth 2; a runaway commits every lap. So the bound distinguishes them without
// having to know which is which — at the cost of letting a chain run one hop past the repeat,
// which is one no-op write.
//
// A fresh chain has depth 0 and the cap is at least 1, so it never trips.
func (ct *Tracker) Throttled(t rules.Trigger, subj entity.Ref, parent int64) bool {
	depth := ct.DepthOf(parent)
	if depth == 0 {
		return false // this firing begins a chain
	}
	cap := ct.Cap()
	if depth <= cap {
		return false
	}
	names, root, complete := ct.WalkChain(parent)
	ct.mu.Lock()
	ct.trips++
	if ct.reported == nil {
		ct.reported = map[int64]bool{}
	}
	first := !ct.reported[root]
	ct.reported[root] = true
	ct.mu.Unlock()
	if !first {
		// Same chain, reported already. A runaway that keeps being re-ignited from the same
		// root would otherwise write the same paragraph at the rate the store accepts writes,
		// which is the original failure in a different file.
		ct.Trace("chain from rev %d tripped again at %s on %s", root, t.Name, subj)
		return true
	}
	// INFO, not Warn. A cycle that trips is a charter doing something the model allows and the
	// throttle then paces — recursion inside a stratum is exactly what a level ordering permits
	// (stratum.go), and a loop through the world is the shape a person would draw on a
	// whiteboard. What the report is FOR is telling someone which rules were firing each other,
	// not telling them something is broken; a charter can loop deliberately and run this way for
	// as long as it likes. Warn is for the things an operator has to act on — a write that did
	// not land, a rule held for a stratum that never arrives.
	ct.Logger.Info("cycle: rules kept firing each other past the point where one must have repeated",
		"cycle", strings.Join(append(names, t.Name), " → "),
		"subject", subj.String(), "depth", depth, "cap", cap,
		"from", root, "complete", complete)
	return true
}

// walkChain reconstructs a chain from its most recent commit back to where the engine's record
// of it starts: the firings that wrote it, oldest first, the revision it began at, and whether
// the walk reached a genuine beginning rather than running out of map.
//
// THIS IS THE DELIVERABLE. Pacing a runaway leaves it running politely forever; what an operator
// can act on is the list of rules that were firing each other, and this names the cycle that
// HAPPENED rather than one a static graph says might. It is also why link carries a parent: the
// names are reconstructed by walking back, at a cost paid once per trip, rather than by copying
// a growing slice onto every write.
//
// complete is false when the walk stopped because an ancestor had been evicted. Saying so
// matters — a partial chain presented as whole would name the wrong rule as the one that started
// it, and the first name is the one a reader will go and look at.
func (ct *Tracker) WalkChain(from int64) (names []string, chainRoot int64, complete bool) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	rev, root := from, from
	for range maxCauses { // the map is bounded, so a cycle in it cannot spin this
		l, ok := ct.causes[rev]
		if !ok {
			break // evicted, or the chain began here
		}
		names = append(names, l.Chain)
		root = rev
		if l.Depth <= 1 {
			// Depth 1 IS the beginning: its parent had depth 0, which is the external write —
			// a person, a task completing, a mirror — that started this off. Testing the
			// parent for absence instead would report every healthy chain as truncated, since
			// an external commit is by definition not in the map.
			complete = true
			break
		}
		rev = l.Parent
	}
	slices.Reverse(names)
	return names, root, complete
}

// DefaultTripPace is D unless something says otherwise: the interval a tripped chain settles at.
//
// One firing per second is a rate an operator can watch scroll past and a store can absorb
// without noticing, which is what "polite steady state" has to mean — a looping charter should
// cost a dull background hum while somebody reads the report naming the rules, not a hammering
// and not a stall.
//
// It was chosen against a measured floor: on the substrate as it stood, a charter's worth of live
// subtree watches sustained order tens of writes per second, which left a paced chain at a few
// percent of capacity and a tenth of this interval at all of it. That floor is substrate-specific
// and moves — logd's throughput is being worked on — so the number is deliberately not derived
// from it, and config.tripDuration exists for the deployment that wants a different one.
const DefaultTripPace = time.Second

// pauseFor waits D before letting a tripped firing proceed, and reports whether it should.
//
// It aborts when THE CHAIN BREAKS UNDER IT — when the subject is written by anything else while
// we hold the firing. That write has already re-evaluated the rule, so proceeding would act on a
// state that has moved, and would do it with a second firing about a subject that already has a
// fresh one. Aborting is not a loss: if the loop is still looping, the write that broke the wait
// raised its own firing.
//
// The wait happens OFF THE DISPATCH PATH, in the firing's own goroutine, and before claimFlight —
// sleeping on the dispatch goroutine would stall every other rule behind one runaway, and holding
// the claim would block the very firing that supersedes this one.
func (ct *Tracker) PauseFor(ctx context.Context, subj entity.Ref, d time.Duration) bool {
	broke := make(chan struct{})
	ct.pacingMu.Lock()
	if ct.pacing == nil {
		ct.pacing = map[entity.Ref][]chan struct{}{}
	}
	ct.pacing[subj] = append(ct.pacing[subj], broke)
	ct.pacingMu.Unlock()
	defer func() {
		ct.pacingMu.Lock()
		defer ct.pacingMu.Unlock()
		rest := ct.pacing[subj][:0]
		for _, c := range ct.pacing[subj] {
			if c != broke {
				rest = append(rest, c)
			}
		}
		if len(rest) == 0 {
			delete(ct.pacing, subj) // the map holds only what is waiting, so it stays small
		} else {
			ct.pacing[subj] = rest
		}
	}()

	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-broke:
		return false
	case <-ctx.Done():
		return false
	}
}

// subjectMoved tells any paced firing about this entity that its subject was written. Called
// from dispatch for every change, so it must stay a map lookup on a map that holds only the
// firings currently waiting — which is at most one per (trigger, subject) mid-trip.
func (ct *Tracker) SubjectMoved(ref entity.Ref) {
	ct.pacingMu.Lock()
	waiters := ct.pacing[ref]
	delete(ct.pacing, ref)
	ct.pacingMu.Unlock()
	for _, c := range waiters {
		close(c)
	}
}

// subjectsMoved tells every paced firing whose subject this commit wrote that it is stale. It
// asks the commit about each subject's own path rather than reading a list of changes at some
// depth: what a commit changed is a question with a path in it.
func (ct *Tracker) SubjectsMoved(c entity.Commit) {
	ct.pacingMu.Lock()
	subjects := make([]entity.Ref, 0, len(ct.pacing))
	for ref := range ct.pacing {
		subjects = append(subjects, ref)
	}
	ct.pacingMu.Unlock()
	for _, ref := range subjects {
		if c.Changed(ref) {
			ct.SubjectMoved(ref)
		}
	}
}

// tripCount reports how many firings have been refused for running past the bound.
func (ct *Tracker) TripCount() int {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return ct.trips
}

// depthOf reports how far a commit stands from the external write that started its chain: 0 for
// a commit this engine did not cause, 1 for one written by a firing that an external write woke,
// and so on.
//
// The zero answer is load-bearing rather than a fallback. A commit absent from the map IS an
// external cause as far as this engine is concerned, and the firings it wakes should start a
// fresh chain — which is the correct reading of a restart, of a peer's write, and of a write
// this engine made before an eviction dropped it.
func (ct *Tracker) DepthOf(rev int64) int {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return ct.causes[rev].Depth
}

// causeOf returns a commit's place in its chain, and whether this engine caused it at all. It is
// what a walk back over parents reads; depthOf is the same lookup for the caller that only wants
// the number.
func (ct *Tracker) CauseOf(rev int64) (Link, bool) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	l, ok := ct.causes[rev]
	return l, ok
}

// store is base, with every write through it recorded as caused by parent and made under chain,
// as principal.
func (ct *Tracker) Store(base entity.Store, chain string, parent int64, principal string) entity.Store {
	return Writes{Store: base, t: ct, chain: chain, parent: parent, Principal: principal}
}

// links is a copy of the causes held, for a reader that wants to look at all of them.
func (ct *Tracker) Links() map[int64]Link {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	out := make(map[int64]Link, len(ct.causes))
	for r, l := range ct.causes {
		out[r] = l
	}
	return out
}

// seed records a cause as given, and forget drops one: how a test stands a chain up, or loses a
// link of one as eviction would.
func (ct *Tracker) Seed(rev int64, l Link) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if ct.causes == nil {
		ct.causes = map[int64]Link{}
	}
	ct.causes[rev] = l
}

func (ct *Tracker) Forget(rev int64) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	delete(ct.causes, rev)
}

// waiting is how many subjects have a tripped firing waiting out its pace.
func (ct *Tracker) Waiting() int {
	ct.pacingMu.Lock()
	defer ct.pacingMu.Unlock()
	return len(ct.pacing)
}
