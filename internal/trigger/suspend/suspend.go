package suspend

// A SUSPENSION is one record naming a charter (or every charter), a rule of it (or all), and a
// subject (or every subject), and it covers the work about that subject in every form: a rule
// starts no firing about it, a task about it holds, a question about it is withdrawn, a hook's
// launch is parked. docs/control.md describes it, and docs/control.md#suspending says what it
// does to rules; this file is the record and the table an engine asks.
//
// The table is one per scope and written by one writer — the route that also writes the store,
// in the same order — so it is never fed by a watch that could race that writer.

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
)

// Every is the wildcard a suspension spells for "every charter", "every rule" and "every
// subject", and a subject's wildcard for one segment.
const Every = "*"

// Recursive is how a suspension's id spells a charter named with everything beneath it.
const Recursive = ".**"

// SuspensionRef names the record of one suspension.
func Ref(id string) entity.Ref {
	return entity.ViffRef(charter.System, charter.SuspensionKind, id)
}

// IsSuspension reports whether an address is a suspension's record.
func Is(r entity.Ref) bool {
	return r.ChildOf(entity.ViffRoot, charter.System, charter.SuspensionKind)
}

// Suspension is one record: what it covers, the scope it was made in, and who holds it.
type Suspension struct {
	// Charter is an installed charter's address, "" for baseline's, or Every for every charter.
	Charter string
	// Recursive names the charter at Charter and every charter beneath it.
	Recursive bool
	// Rule is a rule's name in the charter, or Every.
	Rule string
	// Subject is the path the suspension holds work about, as a rule's subject is a path: a
	// segment of Every reaches any name there. `*` is the path every address is under.
	Subject string
	// Scope is the scope the suspension was made in, "" for baseline, as a rule record's.
	Scope string
	// Held is who holds it, by principal. A suspension stands while anybody does.
	Held map[string]Holder

	charter    []string    // parsed
	charterAll bool        // Every
	subject    []string    // parsed steps, Every where a segment is open
	subjectM   match.Match // the selector the steps read as
}

// Holder is one party's hold on a suspension: why, since when, and the store revision the hold
// was written at, which is what the listing measures movement under the cover from.
type Holder struct {
	Why        string
	Since      string
	Occurrence int64
	// Rules is the rules this holder's hold is on, each by its key (RuleKey), in order: the
	// rules the suspension's charter side named that stood when the hold was submitted and
	// that the holder might then suspend. A server that runs rules as records writes it, and
	// its reconciler reads nothing else of the charter side (Lists): a rule installed later
	// is not held, and nobody's permission is asked again. nil on a hold written without it.
	Rules []string
}

// RuleKey names a rule for a holder's list: its charter's address and its name. A new revision
// of the rule has the same key.
func RuleKey(at, rule string) string { return at + ids.AtSep + rule }

// Lists reports whether some holder's hold is on the rule (Holder.Rules).
func (s Suspension) Lists(at, rule string) bool {
	key := RuleKey(at, rule)
	for _, h := range s.Held {
		if slices.Contains(h.Rules, key) {
			return true
		}
	}
	return false
}

// SubjectMatch is the subjects the suspension names, as a selector.
func (s Suspension) SubjectMatch() match.Match { return s.subjectM }

// NewSuspension reads the parts of a suspension into their one spelling, so two spellings of one
// address are one record: addresses are parsed and rendered by segment, never compared as
// strings, since a string comparison would let a respelling fail open.
//
// The record spells every part: every charter and every subject are Every, an empty charter is
// baseline's, and an empty subject is refused. A flag left out on the command line is filled in
// before it gets here (viffd's selectionOf), since an empty charter already means baseline's.
func New(charter, rule, subject string, recursive bool) (Suspension, error) {
	s := Suspension{Recursive: recursive}
	switch charter {
	case Every:
		if recursive {
			return Suspension{}, fmt.Errorf("charter %q: every charter has nothing beneath it to add", charter)
		}
		s.Charter, s.charterAll = Every, true
	case "":
		if recursive {
			return Suspension{}, fmt.Errorf("baseline's charter and everything beneath it is every "+
				"charter, which is spelled %q", Every)
		}
	default:
		if strings.Contains(charter, Every) {
			return Suspension{}, fmt.Errorf("charter %q: a charter is named by its address, and "+
				"everything beneath one by recursive — a wildcard inside an address names no place "+
				"whose owner could stand behind it", charter)
		}
		st, err := match.ParseAt(charter)
		if err != nil {
			return Suspension{}, fmt.Errorf("charter %q: %w", charter, err)
		}
		s.charter = st.Path()
		s.Charter = strings.Join(s.charter, ".")
	}
	switch rule {
	case "", Every:
		s.Rule = Every
	default:
		if err := ids.ValidName(rule); err != nil {
			return Suspension{}, fmt.Errorf("rule: %w", err)
		}
		s.Rule = rule
	}
	steps, m, err := subjectSelector(subject)
	if err != nil {
		return Suspension{}, err
	}
	s.subject, s.subjectM = steps, m
	s.Subject = joinSelector(steps)
	return s, nil
}

// subjectSelector reads a suspension's subject as the flow selector it is (ParseExpr), and the
// steps its one spelling is rendered from. A trailing `*` asks for the depth, and stays. A payload
// predicate has no string spelling, and would let an ordinary write take the subject out of the
// match and so lift the suspension.
func subjectSelector(subject string) ([]string, match.Match, error) {
	if strings.TrimSpace(subject) == "" {
		return nil, nil, fmt.Errorf("a suspension names its subject: an address, or %q for every subject", Every)
	}
	m, err := match.ParseExpr(subject)
	if err != nil {
		return nil, nil, fmt.Errorf("subject %q: %w", subject, err)
	}
	if m.HasPredicate() {
		return nil, nil, fmt.Errorf("subject %q: a suspension's subject has no payload predicate", subject)
	}
	// NAMES AND `*`, because the table renders its subject back as steps and a match over a
	// segment has no step spelling. The one way to write one today is a quoted `"*"` or `".."`,
	// which names a node whose name is those characters.
	for _, seg := range m.SegNodes() {
		if _, ok := entity.PathLiteral(seg); ok || match.IsAnySeg(seg) {
			continue
		}
		return nil, nil, fmt.Errorf("subject %q: a suspension's subject is names and `*`, and a "+
			"name that would read as one of those has no spelling here", subject)
	}
	steps, err := entity.ExprSegs(strings.TrimSpace(subject))
	if err != nil {
		return nil, nil, fmt.Errorf("subject %q: %w", subject, err)
	}
	return steps, m, nil
}

// joinSelector renders a selector's steps, an open segment bare and every other quoted as an
// address needs it.
func joinSelector(steps []string) string {
	parts := make([]string, len(steps))
	for i, st := range steps {
		if st == Every {
			parts[i] = Every
			continue
		}
		parts[i] = entity.JoinSegs([]string{st})
	}
	return strings.Join(parts, ".")
}

// ID is the record's id: `<charter>:<rule>@<subject>`, the spelling a task id shares
// (ownerOf), baseline's charter being the empty one and a recursive charter `<address>.**`.
func (s Suspension) ID() string {
	charter := s.Charter
	if s.Recursive {
		charter += Recursive
	}
	return charter + ids.AtSep + s.Rule + ids.ChainSep + s.Subject
}

// Payload is the record as it is written, holders included.
func (s Suspension) Payload() entity.Payload {
	p := entity.Obj{"charter": s.Charter, "rule": s.Rule, "subject": s.Subject}
	if s.Recursive {
		p["recursive"] = true
	}
	if s.Scope != "" {
		p[charter.ScopeField] = s.Scope
	}
	held := entity.Obj{}
	for who, h := range s.Held {
		held[who] = h.payload()
	}
	p["held"] = held
	return p.Payload()
}

func (h Holder) payload() entity.Payload {
	o := entity.Obj{"why": h.Why, "since": h.Since}
	if h.Occurrence != 0 {
		o["occurrence"] = h.Occurrence
	}
	if h.Rules != nil {
		rules := make([]any, len(h.Rules))
		for i, r := range h.Rules {
			rules[i] = r
		}
		o["rules"] = rules
	}
	return o.Payload()
}

// HolderPayload is one holder as the record carries it under `held.<principal>`.
func HolderPayload(h Holder) entity.Payload { return h.payload() }

// SuspensionOf reads a record back.
func Of(p entity.Payload) (Suspension, error) {
	s, err := New(entity.Str(p, "charter"), entity.Str(p, "rule"), entity.Str(p, "subject"),
		recursiveOf(p))
	if err != nil {
		return Suspension{}, err
	}
	s.Scope = entity.Str(p, charter.ScopeField)
	s.Held = map[string]Holder{}
	for who, h := range entity.Fields(entity.Get(p, "held")) {
		hold := Holder{Why: entity.Str(h, "why"), Since: entity.Str(h, "since"),
			Occurrence: mirror.OccurrenceOf(h)}
		if list := ir.Uncomment(entity.Get(h, "rules")); list != nil && list.Type == ir.ArrayType {
			hold.Rules = []string{}
			for _, v := range list.Values {
				if v != nil && v.Type == ir.StringType {
					hold.Rules = append(hold.Rules, v.String)
				}
			}
		}
		s.Held[who] = hold
	}
	return s, nil
}

// recursiveOf reads a record's `recursive`, false unless it is true.
func recursiveOf(p entity.Payload) bool {
	n := ir.Uncomment(entity.Get(p, "recursive"))
	return n != nil && n.Type == ir.BoolType && n.Bool
}

// Holders is who holds it, sorted.
func (s Suspension) Holders() []string {
	out := make([]string, 0, len(s.Held))
	for who := range s.Held {
		out = append(out, who)
	}
	sort.Strings(out)
	return out
}

// CoversCharter reports whether the suspension names the charter at this address (none for
// baseline's) and the rule by this name in it. A rule of "" — work no rule started, a task run
// by hand — is named only by a suspension of every rule of every charter.
func (s Suspension) CoversCharter(at []string, rule string) bool {
	if rule == "" {
		return s.charterAll && s.Rule == Every
	}
	if s.Rule != Every && s.Rule != rule {
		return false
	}
	switch {
	case s.charterAll:
		return true
	case s.Recursive:
		return entity.Under(s.charter, at, entity.Literal)
	default:
		return slices.Equal(s.charter, at)
	}
}

// CoversSubject reports whether the suspension names this subject, by the selector a flow is
// listed by. Work about no subject is named only by a suspension of every subject.
func (s Suspension) CoversSubject(subj entity.Ref) bool {
	// The subject is a PATH, asked as a rule's subject is: what its path reaches. Work about no
	// subject stands under no path, so no subject names it.
	if subj == (entity.Ref{}) {
		return false
	}
	return s.subjectM.MatchRef(subj)
}

// EverySubject reports whether its subject path reaches every subject — what a whole rule being
// held means. It is a question about the path, answered by containment: whether it contains the
// path of one `*`, which every address is under.
func (s Suspension) EverySubject() bool { return match.Contains(s.subjectM, everySubject) }

// everySubject is the path every address is under: one segment, any name.
var everySubject = match.Match{match.KeyPath: []*ir.Node{ir.FromString(Every)}}

// EveryCharter reports whether it names every charter.
func (s Suspension) EveryCharter() bool { return s.charterAll }

// CharterPlace is the node control over the charter side is asked at, when the suspension names
// one: a package's address, or a baseline rule's own record. A suspension of every charter, or of
// every rule of baseline's, names none.
func (s Suspension) CharterPlace() (entity.Ref, bool) {
	switch {
	case s.charterAll:
		return entity.Ref{}, false
	case len(s.charter) > 0:
		return entity.RefAt(s.charter...), true
	case s.Rule != Every:
		return charter.RuleRef("", s.Rule), true
	}
	return entity.Ref{}, false
}

// SubjectPlace is the node control over the subject side is asked at when the suspension is
// written: the selector's literal head, the segments before its first open one. A selector open
// from its first segment names none. What it covers is asked again at each concrete subject.
func (s Suspension) SubjectPlace() (entity.Ref, bool) {
	var head []string
	for _, st := range s.subject {
		if strings.Contains(st, Every) {
			break
		}
		head = append(head, st)
	}
	if len(head) == 0 {
		return entity.Ref{}, false
	}
	return entity.RefAt(head...), true
}

// Within reports whether everything s covers, o covers too: what a lift says when the pair it
// lifted is still held by something wider. It answers by the spellings, so a glob inside a
// segment covers only the same glob; false is "not shown to", never "not covered".
func (s Suspension) Within(o Suspension) bool {
	switch {
	case o.charterAll:
	case s.charterAll:
		return false
	case o.Recursive:
		if !entity.Under(o.charter, s.charter, entity.Literal) {
			return false
		}
	default:
		if s.Recursive || !slices.Equal(o.charter, s.charter) {
			return false
		}
	}
	if o.Rule != Every && o.Rule != s.Rule {
		return false
	}
	// Everything s's subject path reaches, o's reaches too: path containment, as a stratum asks it.
	return match.Contains(o.subjectM, s.subjectM)
}

// CharterFlag is the charter side as `--charter` spells it: the address, and `:<rule>` when it
// names one rule. Baseline's charter is the empty address, so all its rules are `:`.
func (s Suspension) CharterFlag() string {
	switch {
	case s.Rule != Every:
		return s.Charter + ids.AtSep + s.Rule
	case s.Charter == "":
		return ids.AtSep
	}
	return s.Charter
}

// ParseCharterFlag splits `--charter <address>[:<rule>]` on its last colon, since a rule's name
// holds none: `viff-dev.drift:claim`, `:claim` for baseline's rule, `:` for all of baseline's
// rules, and an address alone for every rule of the charter there.
func ParseCharterFlag(s string) (charter, rule string) {
	if i := strings.LastIndex(s, ids.AtSep); i >= 0 {
		return s[:i], s[i+1:]
	}
	return s, Every
}

// Suspensions is one scope's table: the suspensions in force, held in memory and written only by
// the route that writes their records. Until it has loaded it answers suspended for everything,
// since a table that failed open on a restart would resume what somebody stopped on purpose.
type Table struct {
	mu      sync.RWMutex
	loaded  bool
	entries map[string]Suspension
	// draining is the suspensions being lifted: still refusing new firings while what they held
	// is released (Lift).
	draining map[string]bool
	engines  []Listener
}

// NewSuspensions is an empty table that has not loaded.
func NewTable() *Table {
	return &Table{entries: map[string]Suspension{}, draining: map[string]bool{}}
}

// Listener is an engine the table tells of a change, so that what the change covers is held or
// let go there: its live tasks, its parked launches, its standing questions, and the rules it
// arms again.
type Listener interface {
	// SuspensionsLoaded: the table has loaded, so nothing is held for want of it any longer.
	SuspensionsLoaded()
	// Suspended: a suspension was put, and what it covers is to be held.
	Suspended()
	// Lifting: a suspension is being lifted, and what only it held is to be let go.
	Lifting()
	// Lifted: the suspension is gone, and the rules it covered are to be looked at again.
	Lifted(s Suspension)
}

// Attach has the table tell l of its changes.
func (t *Table) Attach(l Listener) {
	t.mu.Lock()
	t.engines = append(t.engines, l)
	t.mu.Unlock()
}

// Detach drops an engine from the table, when the engine stops.
func (t *Table) Detach(e Listener) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, x := range t.engines {
		if x == e {
			t.engines = append(t.engines[:i], t.engines[i+1:]...)
			return
		}
	}
}

// Load fills the table from the records its scope's store holds, and marks it loaded.
func (t *Table) Load(records []Suspension) {
	t.mu.Lock()
	for _, s := range records {
		t.entries[s.ID()] = s
	}
	t.loaded = true
	engines := t.attached()
	t.mu.Unlock()
	// What the table held while it had not loaded, it releases now: every rule it skipped is
	// armed again, since nothing recorded which.
	for _, e := range engines {
		e.SuspensionsLoaded()
	}
}

// attached is the engines asking this table, copied under its lock so they are told of a change
// after it is released.
func (t *Table) attached() []Listener {
	return append([]Listener(nil), t.engines...)
}

// Unload forgets the table's suspensions and holds everything until the next Load: what a restore
// does first, since the records it is about to read are the only account of what is suspended.
func (t *Table) Unload() {
	t.mu.Lock()
	t.entries = map[string]Suspension{}
	t.loaded = false
	t.mu.Unlock()
}

// Loaded reports whether the table has loaded.
func (t *Table) Loaded() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.loaded
}

// Get is one suspension by id.
func (t *Table) Get(id string) (Suspension, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	s, ok := t.entries[id]
	return s, ok
}

// List is every suspension in force, by id.
func (t *Table) List() []Suspension {
	t.mu.RLock()
	out := make([]Suspension, 0, len(t.entries))
	for _, s := range t.entries {
		out = append(out, s)
	}
	t.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID() < out[j].ID() })
	return out
}

// Put records a suspension — new, or with its holders changed — once its record is written, and
// has every engine asking the table hold what it now covers.
func (t *Table) Put(s Suspension) {
	t.mu.Lock()
	t.entries[s.ID()] = s
	engines := t.attached()
	t.mu.Unlock()
	for _, e := range engines {
		e.Suspended()
	}
}

// Lift releases a suspension once its record is deleted, IN ORDER, since releasing everything at
// once would let a rule see its subject in the state a hook left it in, with the task that hook
// was about to start not yet live, and start one of its own:
//
//  1. the entry is marked draining, so new firings about its work are still refused;
//  2. what it held is released — tasks it paused resume, parked launches start in order,
//     withdrawn questions are asked again with the time they had left;
//  3. the entry is removed;
//  4. the rules it covered are armed again, so each acts on the world as it stands now, the path
//     an install and a restart take.
//
// A wide lift is a restart's worth of evaluation, at a moment an operator chose.
func (t *Table) Lift(id string) {
	t.mu.Lock()
	s, ok := t.entries[id]
	if !ok {
		t.mu.Unlock()
		return
	}
	t.draining[id] = true
	engines := t.attached()
	t.mu.Unlock()
	for _, e := range engines {
		e.Lifting()
	}
	t.mu.Lock()
	delete(t.entries, id)
	delete(t.draining, id)
	t.mu.Unlock()
	for _, e := range engines {
		e.Lifted(s)
	}
}

// notLoaded is what holds everything while a table has not loaded, named as a suspension would be.
const NotLoaded = "the suspensions have not loaded"

// covering is the suspensions naming (at, rule, subject) — or, for whole, naming the rule about
// every subject — and whether the table has loaded; settled leaves out the ones being lifted.
// Copied out under the read lock, so a caller asking who may hold them never holds the table
// while it asks.
func (t *Table) Covering(at []string, rule string, subj entity.Ref, whole, settled bool) (bool, []Suspension) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if !t.loaded {
		return false, nil
	}
	var out []Suspension
	for id, s := range t.entries {
		if settled && t.draining[id] {
			continue
		}
		if !s.CoversCharter(at, rule) {
			continue
		}
		if whole && !s.EverySubject() {
			continue
		}
		if !whole && !s.CoversSubject(subj) {
			continue
		}
		out = append(out, s)
	}
	return true, out
}

// SuspendedError is the cause a question is withdrawn with: the suspensions holding the work it
// is about. The docket renders it as the question's `why`.
type Error struct{ IDs []string }

// Suspends says this withdrawal holds the work to ask it again (task.Suspends).
func (Error) Suspends() bool { return true }

func (err Error) Error() string {
	return "withdrawn while " + strings.Join(err.IDs, ", ") + " suspends the work it is about; " +
		"it is asked again when that lifts"
}
