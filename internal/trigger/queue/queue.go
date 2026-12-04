// Package queue is the charter requests and the heads (docs/platform/engine.md): a request is
// recorded before it is judged, one processor takes requests in the order they arrived, a rule
// is installed as revisions that never change, and a charter's head names the revisions that
// stand.
//
// It has no engine. What the engine needs of it is three reads and one condition: the rules
// standing at a commit (Standing), a rule revision's content and owner (Content), whether a
// revision is done (Done), and the requirement that a revision is not cancelled (NotCancelled).
// What it needs of the engine is one function, how far it has looked and how much it has to
// do (Queue.Pace).
//
// Every change is one conditional commit:
//
//	Add      a request's record at n: n-1 stands and n does not
//	process  the heads a request changes, its answer, and `processed` = n: `processed` is n-1,
//	         and every cancel mark read is as it was read
//	Cancel   a rule revision's mark: its request's answer stands and says applied
package queue

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"go.viff.dev/viff/pkg/entity"
)

// Where the records stand, all in viff's half and the system's.
var (
	requests  = []string{entity.ViffRoot, "trigger", "request"}
	heads     = []string{entity.ViffRoot, "trigger", "head"}
	cancels   = []string{entity.ViffRoot, "trigger", "cancel"}
	queueRef  = entity.ViffRef("trigger", "queue")
	cancelRef = entity.ViffRef("trigger", "cancel")
)

// Kind is what a request asks.
type Kind string

const (
	Apply     Kind = "apply"     // these charters, at this address
	Remove    Kind = "remove"    // one rule or one level of the charter at this address
	Uninstall Kind = "uninstall" // every charter at or under this address, or the one at it alone
)

// Charter is what an apply carries for one address: rules and levels by name, each as its
// author wrote it, and the charter's declaration. The queue reads none of them; it compares
// them, and a check does the reading.
type Charter struct {
	Rules   map[string]entity.Payload
	Levels  map[string]entity.Payload
	Declare entity.Payload // nil leaves the declaration that stands
	// Schedules are the schedules the charter declares, by name. They are the schedule
	// daemon's records and no head keeps them: the request carries them to what writes
	// those records in the commit that applies it (Queue.Beside).
	Schedules map[string]entity.Payload
}

// Request is one thing asked of the charters.
type Request struct {
	Kind Kind
	At   string // the address it applies at; "" is the root's charter
	// Apply.
	Charters map[string]Charter // by address, each At or under it
	Prune    bool               // rules, levels and charters under At that Charters does not mention leave their heads
	// Remove: one of them.
	Rule, Level string
	// Uninstall.
	// Cancel: every rule revision that stood in a charter an uninstall takes down, or that a
	// pruning apply leaves out, is cancelled. A rule a prune takes off a charter the request
	// still names is removed and not cancelled, as a removed rule is.
	Cancel bool
	// Task is the task whose tools made an apply request, "" for one a person or the system
	// made, and Within what that task could hand on when it did. The queue reads neither: it
	// keeps them with the request, which is beside every rule revision the request creates
	// (InstalledBy), and a rule applied again with another stamp, or none, is a new revision.
	Task   string
	Within entity.Payload
	Only   bool // the charter at this address alone: one under it is a charter of its own
	// Expires is the expiry the charter at At declared when its uninstall was asked for, for an
	// uninstall made because that instant passed. The queue does not read it; what reads the
	// declaration refuses the request where the charter no longer declares it (Queue.Beside).
	Expires string
}

// Rev names a rule revision, `review@12` of the charter at an address: the content request 12
// carried for the rule.
type Rev struct {
	At   string
	Rule string
	N    int64
}

func (r Rev) String() string {
	if r.At == "" {
		return fmt.Sprintf("%s@%d", r.Rule, r.N)
	}
	return fmt.Sprintf("%s.%s@%d", r.At, r.Rule, r.N)
}

// Ref is where the revision's content stands, inside the request that carried it. The place
// acts as whoever asked (Principal), since a request's record is sealed for them.
func (r Rev) Ref() entity.Ref {
	return entity.RefAt(append(append([]string{}, requests...), seg(r.N), "charters", key(r.At), "rules", r.Rule)...)
}

// Principal is who the revision acts as: a principal of its own, which the permissions resolve
// to whoever asked for the request that carried it.
func (r Rev) Principal() string { return entity.Via(r.Ref()) }

func (r Rev) mark() entity.Ref {
	return entity.RefAt(append(append([]string{}, cancels...), seg(r.N), key(r.At), r.Rule)...)
}

// NotCancelled is the condition that the revision is not cancelled, for a commit made under it.
func (r Rev) NotCancelled() entity.Require { return entity.Require{At: r.mark().At(), Absent: true} }

// Outcome is what became of a request.
type Outcome string

const (
	Applied  Outcome = "applied"
	Rejected Outcome = "rejected"
)

// Answer is a request's, once it is processed.
type Answer struct {
	Outcome Outcome
	Why     string // why it was rejected
}

// Head is a charter's head as it stands: the rule revision each rule name names, the levels,
// the declaration, and what the charter says of the requests made at it.
type Head struct {
	Rules             map[string]int64
	Levels            map[string]entity.Payload
	Declare           entity.Payload
	Revision          int64  // the last request applied at this address
	LastError         string // why the last request rejected at this address was rejected
	LastErrorRevision int64
}

func seg(n int64) string { return strconv.FormatInt(n, 10) }

// key is an address as one name: the head of `viff-dev.drift` is one record, and knows nothing
// of the one at `viff-dev`. The root's charter has no address, and is named ".".
func key(at string) string {
	if at == "" {
		return "."
	}
	return at
}

func unkey(k string) string {
	if k == "." {
		return ""
	}
	return k
}

func requestRef(n int64) entity.Ref {
	return entity.RefAt(append(append([]string{}, requests...), seg(n))...)
}

func headRef(at string) entity.Ref {
	return entity.RefAt(append(append([]string{}, heads...), key(at))...)
}

// under reports whether address a is at or under address b.
func under(a, b string) bool {
	return b == "" || a == b || strings.HasPrefix(a, b+".")
}

// Init makes the places the queue keeps its records in stand, with `processed` at 0 where the
// queue is new, and holds the cancel marks out to every rule revision to read: a commit made
// under a revision is conditional on its mark being absent, and a condition is a read. It is
// the system's, and is made again at every start with nothing changed where they stand.
func Init(system entity.Store) error {
	if _, _, err := system.Write(entity.Write{At: queueRef.At(), Value: entity.Obj{"processed": int64(0)}.Payload(),
		When: []entity.Require{entity.Created()}}); err != nil {
		return fmt.Errorf("the charter queue: %w", err)
	}
	every := entity.Via(entity.RefAt(append(append([]string{}, requests...), entity.Everyone)...))
	if _, _, err := system.Write(entity.Write{At: cancelRef.At(), Value: entity.Obj{}.Payload(),
		When:   []entity.Require{entity.Created()},
		Grants: []entity.Grant{{At: cancelRef.Segs(), To: map[entity.Level][]string{entity.Read: {every}}}},
	}); err != nil && !errors.Is(err, entity.ErrStands) {
		return fmt.Errorf("the cancel marks: %w", err)
	}
	return nil
}

// Processed is how far the processor has got: the last request answered.
func Processed(r entity.Reader) (int64, error) {
	e, ok, err := r.Get(queueRef)
	if err != nil || !ok {
		return 0, err
	}
	return num(entity.Get(e.Payload, "processed")), nil
}

// ProcessedIs is the condition that the processor has got exactly as far as n: no request has
// been answered since the heads were read at n, so they stand as read.
func ProcessedIs(n int64) entity.Require {
	return entity.Require{At: queueRef.At(), Pattern: entity.Obj{"processed": n}.Payload()}
}

// Add puts a request in the queue for by, and answers its revision. It is one commit: the
// record at n is created, sealed for by, if n-1 stands and n does not. Of two that try for the
// same n one lands, and the other tries n+1.
//
// Nothing is checked but that somebody asks: whether by may do what they ask is decided when
// the queue reaches the request.
func Add(system entity.Store, by string, req Request) (int64, error) {
	if by == "" {
		return 0, errors.New("a charter request names who asks: its rules act as them")
	}
	v, err := req.payload()
	if err != nil {
		return 0, err
	}
	n, err := Processed(system)
	if err != nil {
		return 0, err
	}
	for n++; ; n++ {
		if _, ok, err := system.Get(requestRef(n)); err != nil {
			return 0, err
		} else if ok {
			continue
		}
		var when []entity.Require
		if n > 1 {
			when = append(when, entity.Require{At: requestRef(n - 1).At(), Pattern: entity.Present()})
		}
		ok, _, err := entity.CreateSealed(system, requestRef(n), by, v, []entity.Grant{}, when...)
		if err != nil {
			return 0, err
		}
		if ok {
			return n, nil
		}
		// Not landed: n stands now, or n-1 did not (the walk above was passed by another).
		if n, err = Processed(system); err != nil {
			return 0, err
		}
	}
}

func (r Request) payload() (entity.Payload, error) {
	v := entity.Obj{"kind": string(r.Kind), "at": r.At}
	switch r.Kind {
	case Apply:
		cs := entity.Obj{}
		for at, c := range r.Charters {
			if !under(at, r.At) {
				return nil, fmt.Errorf("a request at %q carries a charter for %q, which is not at or under it", r.At, at)
			}
			one := entity.Obj{"rules": named(c.Rules), "levels": named(c.Levels)}
			if c.Declare != nil {
				one["declare"] = entity.Raw(c.Declare)
			}
			if len(c.Schedules) > 0 {
				one["schedules"] = named(c.Schedules)
			}
			cs[key(at)] = one
		}
		v["charters"] = cs
		if r.Prune {
			v["prune"] = true
			if r.Cancel {
				v["cancel"] = true
			}
		}
		if r.Task != "" {
			v["task"] = r.Task
			if r.Within != nil {
				v["within"] = entity.Raw(r.Within)
			}
		}
	case Remove:
		if (r.Rule == "") == (r.Level == "") {
			return nil, errors.New("a remove names one rule or one level")
		}
		if r.Rule != "" {
			v["rule"] = r.Rule
		} else {
			v["level"] = r.Level
		}
	case Uninstall:
		if r.Cancel {
			v["cancel"] = true
		}
		if r.Only {
			v["only"] = true
		}
		if r.Expires != "" {
			v["expires"] = r.Expires
		}
	default:
		return nil, fmt.Errorf("%q is not a kind of charter request: apply, remove or uninstall", r.Kind)
	}
	return v.Payload(), nil
}

// named is documents by name, each written as data: a rule's content is full of operators that
// are the rule's to say, a patch's `!delete` among them, and none is the store's to carry out on
// the request that holds it.
func named(m map[string]entity.Payload) entity.Obj {
	out := entity.Obj{}
	for name, p := range m {
		out[name] = entity.Raw(p)
	}
	return out
}

// request reads request n back: what was asked, who asked, and its answer where it has one.
func request(r entity.Reader, n int64) (req Request, answer *Answer, ok bool, err error) {
	e, ok, err := r.Get(requestRef(n))
	if err != nil || !ok {
		return req, nil, false, err
	}
	p := e.Payload
	req = Request{Kind: Kind(entity.Str(p, "kind")), At: entity.Str(p, "at"), Rule: entity.Str(p, "rule"), Level: entity.Str(p, "level"),
		Prune: truth(entity.Get(p, "prune")), Cancel: truth(entity.Get(p, "cancel")),
		Only: truth(entity.Get(p, "only")), Expires: entity.Str(p, "expires"),
		Task: entity.Str(p, "task"), Within: entity.Get(p, "within")}
	if cs := entity.Fields(entity.Get(p, "charters")); len(cs) > 0 {
		req.Charters = map[string]Charter{}
		for k, c := range cs {
			req.Charters[unkey(k)] = Charter{Rules: entity.Fields(entity.Get(c, "rules")), Levels: entity.Fields(entity.Get(c, "levels")), Declare: entity.Get(c, "declare"),
				Schedules: entity.Fields(entity.Get(c, "schedules"))}
		}
	}
	if a := entity.Get(p, "answer"); a != nil {
		answer = &Answer{Outcome: Outcome(entity.Str(a, "outcome")), Why: entity.Str(a, "why")}
	}
	return req, answer, true, nil
}

// Answered is request n's answer, and false while it has none: it is not processed yet, or
// there is no such request.
// PrunedBy is what request n took out because it pruned, as its answer says: the charters it
// still gives first, by address, each with what went out of it by name, and then the charters
// it left out, uninstalled. Nothing where the request is not answered, was rejected, or pruned
// nothing.
func PrunedBy(r entity.Reader, n int64) ([]Pruned, error) {
	e, ok, err := r.Get(requestRef(n))
	if err != nil || !ok {
		return nil, err
	}
	var kept, gone []Pruned
	for k, one := range entity.Fields(entity.Get(entity.Get(e.Payload, "answer"), "pruned")) {
		pr := Pruned{At: unkey(k), Uninstalled: truth(entity.Get(one, "uninstalled"))}
		for name := range entity.Fields(entity.Get(one, "removed")) {
			pr.Removed = append(pr.Removed, name)
		}
		sort.Strings(pr.Removed)
		if pr.Uninstalled {
			gone = append(gone, pr)
		} else {
			kept = append(kept, pr)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].At < kept[j].At })
	sort.Slice(gone, func(i, j int) bool { return gone[i].At < gone[j].At })
	return append(kept, gone...), nil
}

func Answered(r entity.Reader, n int64) (Answer, bool, error) {
	_, a, ok, err := request(r, n)
	if err != nil || !ok || a == nil {
		return Answer{}, false, err
	}
	return *a, true, nil
}

// Content is what a rule revision says and who it acts as: the content its request carried for
// the rule, and whoever asked. Neither changes. ok is false where no request carried it.
func Content(s entity.Store, rev Rev) (content entity.Payload, owner string, ok bool, err error) {
	req, _, there, err := request(s, rev.N)
	if err != nil || !there {
		return nil, "", false, err
	}
	content, ok = req.Charters[rev.At].Rules[rev.Rule]
	if !ok {
		return nil, "", false, nil
	}
	owner, err = entity.OwnerOf(s, requestRef(rev.N))
	return content, owner, err == nil, err
}

// InstalledBy is the task whose tools made the request that created a rule revision, and what
// that task could hand on then: "" and nil for a revision a person or the system made.
func InstalledBy(r entity.Reader, rev Rev) (task string, within entity.Payload, err error) {
	req, _, there, err := request(r, rev.N)
	if err != nil || !there {
		return "", nil, err
	}
	return req.Task, req.Within, nil
}

// Heads is every charter's head as r has it, by address.
func Heads(r entity.Reader) (map[string]Head, error) {
	out := map[string]Head{}
	es, err := entity.ListAtErr(r, heads, len(heads)+1, nil)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		p := e.Payload
		h := Head{Rules: map[string]int64{}, Levels: entity.Fields(entity.Get(p, "levels")), Declare: entity.Get(p, "declare"),
			Revision: num(entity.Get(p, "revision")), LastError: entity.Str(p, "lastError"), LastErrorRevision: num(entity.Get(p, "lastErrorRevision"))}
		for name, n := range entity.Fields(entity.Get(p, "rules")) {
			h.Rules[name] = num(n)
		}
		if h.Levels == nil {
			h.Levels = map[string]entity.Payload{}
		}
		out[unkey(e.Ref.Name())] = h
	}
	return out, nil
}

// cancelled is every rule revision marked cancelled, as r has it.
func cancelled(r entity.Reader) (map[Rev]bool, error) {
	out := map[Rev]bool{}
	es, err := entity.ListAtErr(r, cancels, len(cancels)+3, nil)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		segs := e.Ref.Segs()
		if len(segs) != len(cancels)+3 {
			continue
		}
		n, err := strconv.ParseInt(segs[len(cancels)], 10, 64)
		if err != nil {
			continue
		}
		out[Rev{At: unkey(segs[len(cancels)+1]), Rule: segs[len(cancels)+2], N: n}] = true
	}
	return out, nil
}

// Standing is the rule revisions that stand as r has it, in a fixed order: those a head names
// that are not cancelled. Read from the store it is what stands now; read from a snapshot
// (entity.Store.AsOf, within Slices) it is what stood at that commit, which is what a firing
// matched at that commit is taken under.
func Standing(r entity.Reader) ([]Rev, error) {
	hs, err := Heads(r)
	if err != nil {
		return nil, err
	}
	gone, err := cancelled(r)
	if err != nil {
		return nil, err
	}
	var out []Rev
	for at, h := range hs {
		for rule, n := range h.Rules {
			if rev := (Rev{At: at, Rule: rule, N: n}); !gone[rev] {
				out = append(out, rev)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.At < b.At || a.At == b.At && (a.Rule < b.Rule || a.Rule == b.Rule && a.N < b.N)
	})
	return out, nil
}

// Slices is the places a snapshot must hold for Standing to be read from it.
func Slices() [][]string { return [][]string{slices.Clone(heads), slices.Clone(cancels)} }

// AllCancelled is every rule revision marked cancelled, in one read: for whoever asks about
// many revisions at once, where Cancelled is a read for each.
func AllCancelled(r entity.Reader) (map[Rev]bool, error) { return cancelled(r) }

// Cancelled reports whether a rule revision is marked cancelled.
func Cancelled(r entity.Reader, rev Rev) (bool, error) {
	_, ok, err := r.Get(rev.mark())
	return ok, err
}

// Cancel marks a rule revision cancelled, for by, at once and for good: it is not a request,
// and no request brings the revision back. It is one commit, conditional on the revision's
// request having been applied. It reports whether this mark is the one that stands; false is a
// revision cancelled already.
//
// Only an applied revision is cancelled: one whose request is still queued, was rejected, or
// did not carry the rule is refused, with the reason.
func Cancel(system entity.Store, rev Rev, by string) (bool, error) {
	req, answer, ok, err := request(system, rev.N)
	if err != nil {
		return false, err
	}
	switch {
	case !ok:
		return false, fmt.Errorf("%s: there is no request %d", rev, rev.N)
	case answer == nil:
		return false, fmt.Errorf("%s: request %d is still queued, and is not cancelled; it is followed by another", rev, rev.N)
	case answer.Outcome != Applied:
		return false, fmt.Errorf("%s: request %d was rejected, and its rules never stood", rev, rev.N)
	}
	if _, carried := req.Charters[rev.At].Rules[rev.Rule]; req.Kind != Apply || !carried {
		return false, fmt.Errorf("%s: request %d carried no rule %q for the charter at %q", rev, rev.N, rev.Rule, rev.At)
	}
	committed, _, err := system.Write(entity.Write{At: rev.mark().At(), Value: entity.Obj{"by": by}.Payload(), When: []entity.Require{
		entity.Created(),
		{At: requestRef(rev.N).At(), Pattern: entity.Obj{"answer": entity.Obj{"outcome": string(Applied)}}.Payload()},
	}})
	return committed, err
}

// Done reports whether a rule revision is done: it is retired, no record can be taken under
// it any more, and no firing obligation record carries it. cursor is the commit the engine has
// looked up to, and carried says whether a record carries the revision; carried is asked last,
// after everything else here is read, which is what makes the answer stay true.
//
// No record can be taken under it any more in two cases. It is cancelled: a take is
// conditional on its revision not being cancelled, and a mark is for good. Or the cursor has
// passed the commit that retired it: a record is taken only under the revision that stood at
// the commit matched. The cursor has passed that commit exactly when the revision does not
// stand in the state at the cursor's commit, which is how it is asked. Where history no longer
// reaches the cursor that is an error (entity.ErrReplayTooOld), and not an answer.
func Done(s entity.Store, rev Rev, cursor int64, carried func() (bool, error)) (bool, error) {
	gone, err := Cancelled(s, rev)
	if err != nil {
		return false, err
	}
	if !gone {
		snap, err := s.AsOf(cursor, append(Slices(), requestRef(rev.N).Segs())...)
		if err != nil {
			return false, err
		}
		stood, err := Standing(snap)
		if err != nil || slices.Contains(stood, rev) {
			return false, err
		}
		// Not standing there: retired, if it ever stood. A revision whose request is not
		// applied yet does not stand either, and is not done: it has not begun. And one no
		// request carried is not a revision.
		req, answer, ok, err := request(snap, rev.N)
		if err != nil || !ok {
			return false, err
		}
		if _, had := req.Charters[rev.At].Rules[rev.Rule]; !had || answer == nil || answer.Outcome != Applied {
			return false, nil
		}
	}
	is, err := carried()
	return !is && err == nil, err
}

func num(p entity.Payload) int64 {
	switch v := entity.ToObj(entity.Obj{"n": p}.Payload())["n"].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	}
	return 0
}

func truth(p entity.Payload) bool {
	b, _ := entity.ToObj(entity.Obj{"b": p}.Payload())["b"].(bool)
	return b
}
