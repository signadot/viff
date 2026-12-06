package obligation

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.viff.dev/viff/internal/trigger/design/kind"

	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/entity"
)

// Where the engine's records stand, all the system's, under `mirror.trigger`:
//
//	firing.<id>              a firing obligation record
//	hold.<rule>.<subject>    the hold of a rule on a subject, and what it turned away
//	cursor                   the commit up to which the engine has looked for matches
//
// and what it reads there that others write: `suspension.<id>`, and a revision's cancel mark
// (queue.Rev.NotCancelled). The mark that a position's writes were made is on the subject, at
// `@sys.charter.<rule>.made.<firing>.<position>`, written by the rule.
var (
	firingsAt   = []string{entity.ViffRoot, charter.System, "firing"}
	holdsAt     = []string{entity.ViffRoot, charter.System, "hold"}
	cursorRef   = entity.ViffRef(charter.System, "cursor")
	suspendedAt = entity.ViffRef(charter.System, charter.SuspensionKind)
)

// taskHoldsAt is where an operator's hold on one task of a firing's stands: a mark by the
// task's id, which says who placed it. While it stands the reconciler asks the task's runner
// to hold it and does not ask it to resume; a suspension's lift leaves it. It is removed by
// its lift, or by the commit in which the firing's record leaves the task.
var taskHoldsAt = entity.ViffRef(charter.System, "taskhold")

func taskHoldRef(id string) entity.Ref {
	return entity.RefAt(append(append([]string{}, taskHoldsAt.Segs()...), id)...)
}

// HoldTask places an operator's hold on one task, as the system, saying who asked.
func HoldTask(s entity.Store, id, by string) error {
	_, _, err := s.Write(entity.Write{At: taskHoldRef(id).At(), Value: entity.Obj{"by": by}.Payload()})
	return err
}

// ReleaseTask lifts an operator's hold on one task. Lifting one that does not stand is nothing.
func ReleaseTask(s entity.Store, id string) error {
	_, _, err := s.Write(entity.Write{At: taskHoldRef(id).At()})
	return err
}

// TaskHeld reports whether an operator's hold stands on the task, and who placed it.
func TaskHeld(r entity.Reader, id string) (by string, held bool, err error) {
	e, ok, err := r.Get(taskHoldRef(id))
	if err != nil || !ok {
		return "", false, err
	}
	return entity.Str(e.Payload, "by"), true, nil
}

// Record is a firing obligation record: where a firing is and what it waits on. If it stands,
// something is owed; if not, nothing.
type Record struct {
	Rev     queue.Rev  // the rule revision it fired under; fixed for its life
	Subject entity.Ref //
	Matched int64      // the commit it matched at
	At      Pos        // where it is
	Pending bool       // the writes of At are owed
	Outside []string   // what it is owed at At, by id: a task, or at the gate the gate's asks
	Holding bool       // this firing has the hold
	Why     string     // why a step that was tried did not happen, while that is so
	Ended   string     // the task whose end brought it to At, which a hook reads
	How     Ended      // and how that ended

	read entity.Payload // the record as it was read
}

// ID names the firing: its rule revision, its subject and the commit it matched at.
func (r Record) ID() string { return firingID(r.Rev, r.Subject, r.Matched) }

func firingID(rev queue.Rev, subject entity.Ref, matched int64) string {
	return fmt.Sprintf("%s@%d@%s@%d", ruleToken(rev), rev.N, subject.Token(), matched)
}

// Book is the name a rule's bookkeeping stands under on a subject, @sys.charter.<Book>: the
// marks its firings make there.
func Book(rev queue.Rev) string { return ruleToken(rev) }

// ruleToken names a rule, whatever its revision: its charter's address and its name.
func ruleToken(rev queue.Rev) string {
	segs, _ := entity.PathSegs(rev.At)
	return entity.SegToken(append(append([]string{}, segs...), rev.Rule))
}

// Ref is where the record stands.
func (r Record) Ref() entity.Ref { return firingRef(r.ID()) }

func firingRef(id string) entity.Ref {
	return entity.RefAt(append(append([]string{}, firingsAt...), id)...)
}

// holdRef is where the hold of a rule on a subject stands: per rule name, not per revision, so
// a new revision takes a subject over only when the old one's hold clears.
func holdRef(rev queue.Rev, subject entity.Ref) entity.Ref {
	return entity.RefAt(append(append([]string{}, holdsAt...), ruleToken(rev), subject.Token())...)
}

// TaskID is the id of the task a firing starts at a position. It includes the firing, so two
// firings down in the same hook have two tasks.
func (r Record) TaskID() string {
	pos := strings.NewReplacer("[", ".seq.", "]", "").Replace(string(r.At))
	return fmt.Sprintf("%s%s@%s@%d.%d", ruleToken(r.Rev), pos, r.Subject.Token(), r.Rev.N, r.Matched)
}

// markAt is where the mark stands that the writes of the record's position were made: on the
// subject, keyed by the firing and naming the position.
func (r Record) markAt() entity.Path {
	return r.Subject.At(append(r.marks(), posKey(r.At))...)
}

// TroubleOn is the last trouble a rule had about a subject, read from the subject: the position
// whose writes were skipped, why, and the firing. ok is false where its last write was made.
func TroubleOn(subject entity.Payload, rev queue.Rev) (at Pos, why, firing string, ok bool) {
	t := entity.Get(entity.Get(entity.Get(entity.Get(subject, "@sys"), "charter"), ruleToken(rev)), "trouble")
	if t == nil {
		return "", "", "", false
	}
	if at = Pos(entity.Str(t, "at")); at == "." {
		at = ""
	}
	return at, entity.Str(t, "why"), entity.Str(t, "firing"), true
}

// marks is the path below the subject of every mark this firing makes.
func (r Record) marks() []string {
	return []string{"@sys", "charter", ruleToken(r.Rev), charter.MadeKey, fmt.Sprintf("%d.%d", r.Rev.N, r.Matched)}
}

func posKey(p Pos) string {
	if p == "" {
		return "."
	}
	return string(p)
}

func (r Record) payload() entity.Payload {
	v := entity.Obj{
		"rule":    entity.Obj{"at": r.Rev.At, "name": r.Rev.Rule, "n": r.Rev.N},
		"subject": r.Subject.String(),
		"matched": r.Matched,
		"at":      string(r.At),
		"pending": r.Pending,
		"holding": r.Holding,
	}
	if len(r.Outside) > 0 {
		out := make([]any, len(r.Outside))
		for i, id := range r.Outside {
			out[i] = id
		}
		v["outside"] = out
	}
	if r.Why != "" {
		v["why"] = r.Why
	}
	if r.Ended != "" {
		v["ended"] = r.Ended
	}
	if r.How != Done {
		v["how"] = int64(r.How)
	}
	return v.Payload()
}

func recordOf(p entity.Payload) (Record, error) {
	rule := entity.Get(p, "rule")
	subject, err := entity.ParseAddr(entity.Str(p, "subject"))
	if err != nil {
		return Record{}, fmt.Errorf("a firing obligation record's subject: %w", err)
	}
	o := entity.ToObj(p)
	r := Record{
		Rev:     queue.Rev{At: entity.Str(rule, "at"), Rule: entity.Str(rule, "name"), N: num(entity.ToObj(rule)["n"])},
		Subject: subject, Matched: num(o["matched"]), At: Pos(entity.Str(p, "at")),
		Outside: entity.Strs(p, "outside"), Why: entity.Str(p, "why"), Ended: entity.Str(p, "ended"), How: Ended(num(o["how"])),
		read: p,
	}
	r.Pending, _ = o["pending"].(bool)
	r.Holding, _ = o["holding"].(bool)
	return r, nil
}

func num(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// Get reads the record of a firing by its id. ok is false where none stands.
func Get(r entity.Reader, id string) (Record, bool, error) {
	e, ok, err := r.Get(firingRef(id))
	if err != nil || !ok {
		return Record{}, false, err
	}
	rec, err := recordOf(e.Payload)
	return rec, err == nil, err
}

// Records is every firing obligation record that stands.
func Records(r entity.Reader) ([]Record, error) {
	es, err := entity.ListAtErr(r, firingsAt, len(firingsAt)+1, nil)
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(es))
	for _, e := range es {
		rec, err := recordOf(e.Payload)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// Carried reports whether a firing obligation record carries a rule revision: what
// queue.Done asks last.
func Carried(r entity.Reader, rev queue.Rev) (bool, error) {
	recs, err := Records(r)
	for _, rec := range recs {
		if rec.Rev == rev {
			return true, nil
		}
	}
	return false, err
}

// hold is what the engine keeps of a rule about a subject, in one record: the firing that has
// the hold, or nobody; the match the hold turned away, which is owed one look when it is given
// up; and the latest commit taken for the two, which is what keeps a commit from being taken
// twice. A take is conditional on this record and on the cursor as read, which it does not
// write: the cursor is where the engine looks from, and is passed after the takes.
type hold struct {
	Firing  string     // the id of the firing that has it; "" is nobody
	Taken   int64      // the latest commit taken for this rule and subject; 0 once the cursor is past it
	Owed    int64      // the commit of the latest match turned away; 0 is none
	OwedN   int64      // the revision that stood at that commit
	Rev     queue.Rev  // the rule (its revision is not the hold's)
	Subject entity.Ref //
	stands  bool
	read    entity.Payload
}

func readHold(r entity.Reader, ref entity.Ref) (hold, error) {
	e, ok, err := r.Get(ref)
	if err != nil || !ok {
		return hold{}, err
	}
	return holdOf(e.Payload)
}

func holdOf(p entity.Payload) (hold, error) {
	o := entity.ToObj(p)
	subject, err := entity.ParseAddr(entity.Str(p, "subject"))
	if err != nil {
		return hold{}, fmt.Errorf("a hold's subject: %w", err)
	}
	rule := entity.Get(p, "rule")
	return hold{Firing: entity.Str(p, "firing"), Taken: num(o["taken"]), Owed: num(o["owed"]), OwedN: num(o["owedN"]),
		Rev: queue.Rev{At: entity.Str(rule, "at"), Rule: entity.Str(rule, "name")}, Subject: subject, stands: true, read: p}, nil
}

// asRead is the condition that the hold is exactly as it was read.
func (h hold) asRead(ref entity.Ref) entity.Require {
	if !h.stands {
		return entity.Require{At: ref.At(), Absent: true}
	}
	return entity.Require{At: ref.At(), Pattern: entity.Exactly(h.read)}
}

// value is the hold as it is written: whole, or removed where it names nobody, owes nothing
// and says of no commit that it is taken.
func (h hold) value() any {
	if h.Firing == "" && h.Owed == 0 && h.Taken == 0 {
		return entity.Removed()
	}
	v := entity.Obj{"rule": entity.Obj{"at": h.Rev.At, "name": h.Rev.Rule}, "subject": h.Subject.String()}
	if h.Firing != "" {
		v["firing"] = h.Firing
	}
	if h.Owed != 0 {
		v["owed"], v["owedN"] = h.Owed, h.OwedN
	}
	if h.Taken != 0 {
		v["taken"] = h.Taken
	}
	return entity.Raw(v.Payload())
}

// Cursor is the commit up to which the engine has looked for matches.
func Cursor(r entity.Reader) (int64, error) {
	e, ok, err := r.Get(cursorRef)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, errors.New("the engine has no cursor: it has not been started here")
	}
	return num(entity.ToObj(e.Payload)["at"]), nil
}

// tx is one commit by the system across its records: values at places, and conditions.
type tx struct {
	root entity.Obj
	when []entity.Require
	took []kind.Key // the firings whose records the commit makes (takeInto)
}

func (t *tx) put(at entity.Path, v any) {
	if t.root == nil {
		t.root = entity.Obj{}
	}
	segs := at.Ref.Segs()
	cur := t.root
	for _, s := range segs[:len(segs)-1] {
		next, ok := cur[s].(entity.Obj)
		if !ok {
			next = entity.Obj{}
			cur[s] = next
		}
		cur = next
	}
	last := segs[len(segs)-1]
	if add, ok := v.(entity.Obj); ok {
		if was, ok := cur[last].(entity.Obj); ok {
			for k, x := range add {
				was[k] = x
			}
			return
		}
	}
	cur[last] = v
}

func (t *tx) require(rs ...entity.Require) { t.when = append(t.when, rs...) }

func (t *tx) commit(system entity.Store) (bool, int64, error) {
	return system.Write(entity.Write{At: entity.Path{}, Value: t.root.Payload(), When: t.when})
}

// suspensions is the place every suspension stands under, as it was read, whole.
type suspensions struct {
	read   entity.Payload
	stands bool
	each   []suspend.Suspension
}

func readSuspensions(s entity.Store) (suspensions, error) {
	node, ok, err := s.ReadAt(suspendedAt.Segs())
	if err != nil || !ok {
		return suspensions{}, err
	}
	out := suspensions{read: node, stands: true}
	for id, p := range entity.Fields(node) {
		sus, err := suspend.Of(p)
		if err != nil {
			return suspensions{}, fmt.Errorf("the suspension %s: %w", id, err)
		}
		out.each = append(out.each, sus)
	}
	return out, nil
}

// asRead is the condition that the suspensions are exactly what was read: the whole value
// compared, or absent if nothing has ever stood there. Unchanged is not enough: it is a match,
// and does not see one added.
func (s suspensions) asRead() entity.Require {
	if !s.stands {
		return entity.Require{At: suspendedAt.At(), Absent: true}
	}
	return entity.Require{At: suspendedAt.At(), Pattern: entity.Exactly(s.read)}
}

// cover reports whether a suspension covers the firing: some holder's hold is on its rule, and
// the suspension names its subject. The rules a hold is on were worked out when it was
// submitted (suspend.Holder.Rules), with what its holder might then suspend; nothing of that
// is asked again here, and a rule installed since is not covered.
func (s suspensions) cover(r Record) bool {
	for _, sus := range s.each {
		if sus.Lists(r.Rev.At, r.Rev.Rule) && sus.CoversSubject(r.Subject) {
			return true
		}
	}
	return false
}

// Payload is a record as it is written: for a test of what reads records, which writes them
// as a model says they may stand.
func Payload(r Record) entity.Payload { return r.payload() }
