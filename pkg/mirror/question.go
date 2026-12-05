package mirror

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/task"
)

// A gate question is published as an ask of its own, `mirror.ask.<id>`, rather than as a field
// on whatever raised it: every question is an ask, on the one docket asks stand on (ask.go).
//
// Two things force that. A trigger gate is posed by a FIRING, before anything spawns — there is
// no task:instance to hang it on, and if the gate is denied there never will be. And a
// call_agent child raises its own questions from its own Task, which is never mirrored at
// all. Both are the same shape: the record needs somewhere to live, and "whose it is" does not
// answer that.
//
// The id is the question's own (`<task>~d<n>`, where viff minted it), and its `from` says who
// raised it, so a predicate selects one run's questions by `from: {task: …}` whatever the id.
// QuestionRef addresses one question: the ask it is.
func QuestionRef(id string) entity.Ref { return AskRef(id) }

// RuleRef addresses the record of one rule of the charter installed at an address:
// `mirror.trigger.rule.<at>:<name>`, and the bare name for baseline. It is spelled here and
// used by the trigger package, rather than the other way round, because a question is co-owned
// by the rule that posed it and the mirror is what writes that down — and mirror cannot import
// trigger.
func RuleRef(at, name string) entity.Ref {
	return entity.ViffRef("trigger", "rule", RecordID(at, name))
}

// RecordID is the id a charter's durable records carry: the name alone for baseline, and
// `<at>:<name>` for a charter installed at an address, so two packages may share a name.
func RecordID(at, name string) string {
	if at == "" {
		return name
	}
	return at + ":" + name
}

// poseRecord writes the question's own record, once: the system's, under what posed it — the task,
// or the rule of the charter that asked — and holding out what the default on
// `mirror.ask` says, or the gate's own answerers when it named them, or the resolver's
// answerers when a resolver owns it. The resolver is on the record FROM THE WRITE THAT MAKES IT:
// a record that held the default out first and was narrowed to the resolver afterwards is a
// question every person may settle for as long as the second write takes, and for good when it
// fails.
//
// AN OWNER RECORD, though the question is the system's like the node above it and the elision
// would have written none: what reaches a question is decided on its record, so that a grant
// held out above — the docket's open default — stops here, and a gate held out to oscar is
// held out to oscar. The link under is what lets the task's owner, or the charter's, answer
// what their own work asked, with the question standing at its own address.
func poseRecord(store entity.Store, q task.GateQuestion, taskID string) error {
	var origin entity.Ref
	switch {
	case taskID != "":
		origin = Ref(taskID)
	case q.Origin != "":
		origin = RuleRef(q.At, q.Origin)
	}
	ref := QuestionRef(q.ID)
	answers := entity.Canonical(q.Answerers)
	// NOT THROWN AWAY. A question whose record did not land stands with none, and one with none
	// is answered by whoever the docket's row admits — every person — so a store refusing this
	// one write would turn a gate held out to five named people into one anybody settles, for
	// good and with nothing to show for it. Tried a few times, since a store under load refuses
	// a write now and then, and then said, to a caller that does not pose without it.
	// A PERSON'S ASK IS ITS ASKER'S RECORD, written by the verb with who reads it and who answers
	// it (viffd postAsk). Posing it writes the question's fields onto that record and leaves the
	// record as the verb wrote it: re-established as the docket's, the ask would stop being its
	// asker's, and its asker could no longer withdraw it.
	if owner, err := ownerOnRecord(store, ref); err != nil {
		return err
	} else if owner != "" && !entity.IsSystem(owner) {
		return nil
	}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = poseRecordOnce(store, ref, origin, q.Subject, answers); err == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
	}
	return err
}

// poseRecordOnce is one try at poseRecord, every read in it included: the default it copies is
// read from the mirror, and a mirror that did not answer is the same store refusing.
//
// WHO MAY ANSWER BELONGS TO THE ASKING, not to the id. A question that stood orphaned — its
// waiter gone with nobody having decided it, at a restart or under a suspension — is asked again
// under its own id when the firing comes back to it, so where the question standing is not
// pending, this is a new asking and the record is rewritten to say who answers it
// (entity.Reestablish). Where it stands pending it is the same asking reported a second time — a
// local run posts from the registry and again from the frame — and the record is left as it is:
// a resolver it has been handed to since keeps it.
//
// AN ASK ABOUT SOMETHING IS READ AND ANSWERED AS THAT THING IS (9ce3bva0, D3): whoever may read
// its subject reads it, and where it names nobody, whoever may write its subject answers it —
// `audience:<subject>` in both — since a question says what it is about, and a docket reader who
// may not read the subject would learn it there. Where it names answerers they answer, each able
// to read the subject (CheckAudience, before it is posed). An ask about nothing is the docket's.
func poseRecordOnce(store entity.Store, ref, origin entity.Ref, subject string, answers []string) error {
	var grants []entity.Grant
	answering := AnsweringReaders(store, subject, answers)
	if audience := subjectAudience(subject); audience != nil {
		to := map[entity.Level][]string{entity.Read: append(audience, answering...), entity.ReadWrite: audience}
		if len(answers) > 0 {
			to[entity.ReadWrite] = answers
		}
		grants = []entity.Grant{{At: ref.Segs(), To: to}}
	} else if len(answers) > 0 {
		levels, err := entity.DefaultFor(store, ref)
		if err != nil {
			return err
		}
		to := map[entity.Level][]string{entity.ReadWrite: answers}
		if reads := append(slices.Clone(levels[entity.Read]), answering...); len(reads) > 0 {
			to[entity.Read] = reads
		}
		grants = []entity.Grant{{At: ref.Segs(), To: to}}
	}
	standing, ok, err := store.Get(ref)
	if err != nil {
		return err
	}
	if ok && entity.Str(standing.Payload, "status") == QuestionPending {
		return entity.Establish(store, ref, entity.SystemDocket, origin, grants)
	}
	return entity.Reestablish(store, ref, entity.SystemDocket, origin, grants)
}

// Parties is whom an ask is put to, as the nodes their `answer` grants stand on (entity.Answer):
// each principal it names at `viff.for.<principal>`, a group standing for its members as they
// are when it is asked; or, where it names nobody, what it is about. A whole kind, a place acting
// and an address's audience are nobody a resolver answers for, and name no party.
func Parties(store entity.Store, subject string, answerers []string) []entity.Ref {
	var out []entity.Ref
	for _, n := range expandGroups(store, answerers) {
		if g, err := entity.ParsePrincipal(n); err == nil && g.Kind != entity.ViaKind {
			out = append(out, entity.ForRef(g.String()))
		}
	}
	if len(answerers) == 0 && subject != "" {
		if ref, err := entity.ParseAddr(subject); err == nil {
			out = append(out, ref)
		}
	}
	return out
}

// AnsweringReaders is the `read` an ask holds out to the resolvers serving it: `answering:` each
// of its parties (9ce3bva0, S2).
func AnsweringReaders(store entity.Store, subject string, answerers []string) []string {
	var out []string
	for _, p := range Parties(store, subject, answerers) {
		out = append(out, entity.Answering(p))
	}
	return out
}

// subjectAudience is what a question is about, as a grantee: none for a question about nothing,
// or about something that is no one place.
func subjectAudience(subject string) []string {
	if subject == "" {
		return nil
	}
	ref, err := entity.ParseAddr(subject)
	if err != nil {
		return nil
	}
	return []string{entity.Audience(ref)}
}

// ErrCannotRead is an answerer who may not read what an ask is about.
var ErrCannotRead = errors.New("may not read what it asks about")

// CheckAudience says whether every answerer an ask names may read what it is about: NOBODY
// ANSWERS AN ASK ABOUT SOMETHING THEY CANNOT READ (9ce3bva0, D3). An ask about nothing, or naming
// nobody, passes — the latter is answered by its subject's own audience, who read it by holding
// write. A group is its members. A whole kind (`user:*`) passes only where what the subject holds
// out to anybody of that kind reads it, which is asked of a principal of the kind nobody is: a
// kind cannot be enumerated, and `.invalid` is reserved never to name anyone (RFC 2606).
func CheckAudience(store entity.Store, subject string, answerers []string) error {
	if subject == "" || len(answerers) == 0 {
		return nil
	}
	ref, err := entity.ParseAddr(subject)
	if err != nil {
		return nil
	}
	var cannot []string
	for _, n := range expandGroups(store, answerers) {
		g, err := entity.ParseGrantee(n)
		if err != nil {
			return fmt.Errorf("answerers: %w", err)
		}
		who := n
		switch {
		case g.Kind == entity.Everyone:
			who = entity.UserKind + ":" + nobody
		case g.ID == entity.Everyone:
			who = g.Kind + ":" + nobody
		case g.Kind == entity.AudienceKind:
			continue // an audience at an address, held to that address's check when it answers
		}
		ok, err := entity.Holds(store, who, entity.Read, ref)
		if err != nil {
			return err
		}
		if !ok {
			cannot = append(cannot, n)
		}
	}
	if len(cannot) > 0 {
		return fmt.Errorf("%s %w %s", strings.Join(cannot, ", "), ErrCannotRead, subject)
	}
	return nil
}

// nobody is the id of a principal no one is, for asking what a whole kind holds.
const nobody = "nobody@viff.invalid"

// expandGroups is names with each group replaced by its members.
func expandGroups(store entity.Store, names []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		if g, err := entity.ParseGrantee(n); err == nil && g.Kind == entity.GroupKind {
			out = append(out, entity.Members(store, g.ID, seen)...)
			continue
		}
		out = append(out, n)
	}
	return out
}

// SaidField holds what people said ABOUT a question without answering it, each entry under its own
// key — the instant it was said — so that two people talking at once cannot lose each other, the
// same reason a stale answer is written under its own key rather than appended to a list.
//
// It is not an answer and can never become one: a say carries no choice, and the record's `verdict`
// is written by one path only. What it is for is the sentence an answerer needs and the question
// does not have — why this is waiting, what somebody is checking, what they would want instead.
const SaidField = "said"

// SayOn records what somebody said about a question. The question need not be pending: a decision
// is talked about afterwards as much as before, and a record that refused the words once it
// settled would lose exactly the ones explaining it.
func SayOn(store entity.Store, id, by, said string) {
	said = strings.TrimSpace(said)
	if said == "" {
		return
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	writeAt(store, QuestionRef(id), entity.Obj{
		SaidField: entity.Obj{at: entity.Obj{"by": by, "text": said}},
	})
}

// A question says its parties in three keys (ENG-1300): who raised it (`from`), whom it is put to
// (`to`), and who settled it (`by`).
//
// `from` is exactly one of `{rule, at}` (a firing's gate: the rule, and the charter it is
// installed at), `{task}` (a task's question) or `{principal}` (anybody who asked or said
// something, verbatim: `user:…`, `agent:…`, `via:…`). FROM.PRINCIPAL CARRIES AUTHORITY: an ask's
// `then` runs as it, an onward ask carries back as it, and its asker does not answer it, so a
// reader of it is access code.
//
// `to` is `{grantees: […]}`, in the grant grammar, or `{task}` for words said to a task, and is
// absent where a question named nobody: what releasing gives the question back to.
const (
	FromField = "from"
	ToField   = "to"
)

// FromRule is a firing's gate question's `from`: the rule, and the charter it is installed at
// where it has one.
func FromRule(rule, at string) entity.Obj {
	from := entity.Obj{"rule": rule}
	if at != "" {
		from["at"] = at
	}
	return from
}

// FromTask is a task's question's `from`.
func FromTask(taskID string) entity.Obj { return entity.Obj{"task": taskID} }

// FromPrincipal is the `from` of an ask, an onward ask or words to a task: who asked or said it.
func FromPrincipal(principal string) entity.Obj { return entity.Obj{"principal": principal} }

// TaskFrom is the task that raised a question, empty for any other.
func TaskFrom(p entity.Payload) string { return entity.Str(entity.Get(p, FromField), "task") }

// PrincipalFrom is who asked or said a question, verbatim, empty for a rule's or a task's.
func PrincipalFrom(p entity.Payload) string {
	return entity.Str(entity.Get(p, FromField), "principal")
}

// TaskTo is the task words were said to, empty for a question put to people.
func TaskTo(p entity.Payload) string { return entity.Str(entity.Get(p, ToField), "task") }

// GranteesTo is whom a question is put to, empty where it named nobody.
func GranteesTo(p entity.Payload) []string { return entity.Strs(entity.Get(p, ToField), "grantees") }

// toGrantees is a question's `to` for the names it is put to, or its removal where it names
// nobody.
func toGrantees(names []string) any {
	if len(names) == 0 {
		return entity.Removed()
	}
	return entity.Obj{"grantees": namesValue(names)}
}

// namesValue is names as a list, canonical, or its removal where there are none.
func namesValue(names []string) any {
	names = entity.Canonical(names)
	if len(names) == 0 {
		return entity.Removed()
	}
	out := make([]any, len(names))
	for i, n := range names {
		out[i] = n
	}
	return out
}

// WaitingOnField is who the question waits on NOW, on the question: every principal who may
// answer it as it stands.
//
// A READER CANNOT WORK THIS OUT. `to` is there only where the gate named somebody, and the
// rest of who may answer — the resolver a question was handed to, the rung that took it after an
// escalation, the docket's own default — is on the question's perms record, which only the system
// may read. So a docket, a charter deriving one message per person, and `viff question` would each
// have to guess, and would each guess differently.
//
// It is the question's own `read-write` line, which is the same fact the answer route checks, with
// groups expanded to the people who act as themselves. `user:*` and the other wildcards stay as
// they are written: a question the docket holds out to every person waits on every person, and
// there is no list of them to write down.
//
// Present tense, so it goes when the question settles: what was asked of whom is `to`, and who
// decided is `by`.
//
// It moves when the question does — posed, bound, handed up, handed back — because those are
// writes to the question. Changing the DEFAULT above a docket of pending questions is not: it is a
// perms change, nothing writes the questions standing under it, and they go on saying the answer
// set they were posed with until each is asked again.
const WaitingOnField = "waitingOn"

// waitingOn is who may answer the question at ref as its record now holds it out, as the field
// carries it. A read that fails answers false, and the caller writes nothing, which leaves
// whatever the record says standing: a question said to wait on nobody is one every reader would
// drop. (A nil written would be `waitingOn: null`, which is data, not "leave it".)
func waitingOn(store entity.Store, ref entity.Ref) (any, bool) {
	names, err := entity.LevelAt(store, ref, entity.ReadWrite)
	if err != nil {
		return nil, false
	}
	if len(names) == 0 {
		// The record says nothing about who answers, so the default above it does.
		levels, err := entity.DefaultFor(store, ref)
		if err != nil {
			return nil, false
		}
		names = levels[entity.ReadWrite]
	}
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		if g, err := entity.ParseGrantee(n); err == nil && g.Kind == entity.GroupKind {
			out = append(out, entity.Members(store, g.ID, seen)...)
			continue
		}
		out = append(out, n)
	}
	return namesValue(out), true
}

// about is the one line the question's subject offers about ITSELF, copied onto the question so
// that a reader who cannot read the subject can still say what is being decided.
//
// A CONVENTION rather than a schema (`06476112`): an entity that wants to be decidable carries a
// `says`, and one that carries none is read bare rather than refused. Copied HERE, where the
// question is posed, because a presenter — a docket, Slack, a resolver — may hold no grant on the
// subject while the system posing the question does, and because one read at posing serves every
// reader afterwards.
//
// A line, not a paragraph: a docket line and a chat message each show one, and a `says` that runs
// long is cut rather than allowed to bury what it is attached to.
func about(store entity.Store, subject string) any {
	if subject == "" {
		return entity.Removed()
	}
	ref, err := entity.ParseAddr(subject)
	if err != nil {
		return entity.Removed()
	}
	e, ok, err := store.Get(ref)
	if err != nil || !ok {
		return entity.Removed()
	}
	said, _, _ := strings.Cut(strings.TrimSpace(entity.Str(e.Payload, "says")), "\n")
	if said == "" {
		return entity.Removed()
	}
	if r := []rune(said); len(r) > aboutMax {
		said = strings.TrimSpace(string(r[:aboutMax])) + "…"
	}
	return said
}

// aboutMax is how much of a subject's `says` a question carries: enough for a sentence.
const aboutMax = 140

// answerersValue is the gate's named answerers as the question carries them, REMOVED where it
// named nobody so that an asking that names none does not inherit the last one's.
// LabelsField is what an ask says about itself for whoever watches asks (task.GateQuestion.Labels):
// a label's name to its value.
const LabelsField = "labels"

// labelsValue is labels as a record writes them, removed where there are none.
func labelsValue(labels map[string]string) any {
	if len(labels) == 0 {
		return entity.Removed()
	}
	o := entity.Obj{}
	for k, v := range labels {
		o[k] = v
	}
	return o
}

// LabelsOf reads an ask's labels, nil where it has none. Only viff writes them, as strings.
func LabelsOf(p entity.Payload) map[string]string {
	fs := entity.Fields(entity.Get(p, LabelsField))
	if len(fs) == 0 {
		return nil
	}
	out := make(map[string]string, len(fs))
	for k, v := range fs {
		if v = ir.Uncomment(v); v != nil && v.Type == ir.StringType {
			out[k] = v.String
		}
	}
	return out
}

// Question status, monotonic: a question is posed once and settles once.
const (
	QuestionPending  = "pending"
	QuestionAnswered = "answered"
	// QuestionOrphaned is a question that SETTLED WITHOUT A DECISION: nothing is waiting on
	// the answer any more, so nothing will read one. It settles rather than being deleted, for
	// the reason an answered one does — what was asked, and why it was never decided, is the
	// trail.
	//
	// The name says "the asker is gone" and that was once the only way to get here: a task
	// that died with a previous viff. It is no longer, and the difference matters to whoever
	// was going to answer. A task's loop now WITHDRAWS a standing question when an operator
	// intervenes — a say that redirects the run, a pause about to suspend it — and there the
	// asker is alive and somebody chose this. Same settling; not the same news.
	//
	// So `why` carries which it was, and a reader who needs to tell them apart reads that
	// rather than the status. A separate `withdrawn` status would be the alternative and is
	// deliberately not taken: it is a value a charter could match on, so it is a wire change,
	// and nothing yet needs to FILTER on the distinction — only to read it.
	QuestionOrphaned = "orphaned"
)

// PostQuestion publishes a posed question. `task` is the run that raised it, empty for a
// firing's gate and a person's ask. Its `from` is the task, or the rule, where one raised it; a
// person's ask is posed onto the record its verb wrote, whose `from` names who asked.
//
// The derived effects are published as three flat lists rather than as the Effect structs.
// A charter matches on values, so `effects: {verbs: [write]}` has to be sayable without
// knowing the shape of a Go struct, and the three lists are what a gate predicate already
// speaks in (`GateMatch.Verbs`, `.Resources`, `.Paths`).
func PostQuestion(store entity.Store, p task.Pending, taskID string) (posed bool) {
	return postQuestion(store, p, taskID, "")
}

// PostFiringQuestion publishes the ask a firing obligation record poses, with the firing on it
// (FiringField) in the write that poses it. Nothing waits on such an ask in memory, so the field
// is what an answer finds it by: written after, an answer that arrives between the two writes
// finds a pending question that nobody is waiting on, and is told there is none.
func PostFiringQuestion(store entity.Store, p task.Pending, firing string) (posed bool) {
	return postQuestion(store, p, "", firing)
}

func postQuestion(store entity.Store, p task.Pending, taskID, firing string) (posed bool) {
	q := p.Question
	rec := entity.Obj{
		"id":      q.ID,
		"gate":    q.Gate,
		"status":  QuestionPending,
		"posedAt": time.Now().UTC().Format(time.RFC3339),
	}
	switch {
	case taskID != "":
		rec[FromField] = FromTask(taskID)
	case q.Origin != "":
		rec[FromField] = FromRule(q.Origin, q.At)
	}
	if firing != "" {
		rec[FiringField] = firing
	}
	// Which edit of a person's ask this is, where it is one: what an answer names (Tally).
	if q.Edit != 0 {
		rec["edit"] = q.Edit
	}
	// Absent rather than empty, for the reason the gate listing already compacts: a missing
	// key is visible, an empty one is camouflage. A bare `viff task run` is about nothing,
	// and a relayed gate legitimately carries no rule and no mode.
	for k, v := range map[string]string{
		// What is being decided, in words, when the gate wrote any (trigger.Gate.Pose) — the
		// one field on the record written for a person to read rather than for a reader to
		// match on. `reason` says which rule asked, and stands for a question that has none.
		"pose":    q.Pose,
		"subject": q.Subject,
		"spawns":  q.Spawns,
		"reason":  q.Reason,
		"tool":    p.Tool,
		// The action in one line: what is being decided, where `tool` says only who proposed
		// it and `effects` what verb it derives to. The one field an answerer reads first.
		"action": p.Action,
	} {
		if v != "" {
			rec[k] = v
		}
	}
	// The step the question is about, and its fields: which repository, which ref, which path.
	if q.Step.Name != "" {
		rec["step"] = q.Step.Name
		if f := stepFields(q.Step.Fields); f != nil {
			rec["fields"] = f
		}
	}
	rec[ToField] = toGrantees(q.Answerers)
	rec[LabelsField] = labelsValue(q.Labels)
	rec["about"] = about(store, q.Subject)
	// Always written, default included, so the record says what can be chosen without a
	// reader having to know what a question with no options means. The tally reads it back.
	rec["options"] = optionList(q.OptionsOrDefault())
	if q.Deadline != nil && (q.Deadline.Within != "" || q.Deadline.At != "") {
		// `within` and `default` are the question's; `at`, the instant, is stamped by
		// whoever arms the clock (StampDeadline), once, so a re-pose finds it rather than
		// sliding it. It is not written here, and a merge leaves a standing one alone — a
		// dated question included, whose date is stamped by the arming like any other and
		// moved only by MoveDeadline.
		d := entity.Obj{}
		if q.Deadline.Within != "" {
			d["within"] = q.Deadline.Within
		}
		if q.Deadline.Default != "" {
			d["default"] = q.Deadline.Default
		}
		rec["deadline"] = d
	}
	// THE RECORD BEFORE THE QUESTION. A question with no record of its own is answered by
	// whoever the docket's row admits — every person — so written the other way round there is
	// a moment, for every question that names its answerers, in which anybody who sees it on the
	// docket answers it: a stranger's vote counted toward a gate that needs three of five named
	// people. An owner record normally FOLLOWS the write it records, because a record
	// standing for a node whose write then failed makes the next creator there not its owner;
	// that cannot happen here, where the id is this question's alone and the record is the
	// system's, and a record for a question that never landed holds out nothing to nobody.
	if err := poseRecord(store, q, taskID); err != nil {
		// Closed, and loud: nobody is asked until it is posed again, which is a gate that waits
		// rather than one that anybody settles.
		fmt.Fprintf(os.Stderr, "viff: question %s is NOT posed — who may answer it could not be "+
			"written, so nobody is asked until it is posed again: %v\n", q.ID, err)
		return false
	}
	// AFTER the record of who may answer, and read back from it: an asking that named nobody is
	// held out by the default above, and one posed again while it stands pending keeps whatever
	// resolver it has been handed to since.
	if on, ok := waitingOn(store, QuestionRef(q.ID)); ok {
		rec[WaitingOnField] = on
	}
	clearPriorAnswer(store, QuestionRef(q.ID), rec)
	writeAt(store, QuestionRef(q.ID), rec)
	return true
}

// DeadlineOf reads a record's deadline: the duration it was posed with, the option it settles
// on, and the instant it was armed against, empty until StampDeadline has run.
func DeadlineOf(p entity.Payload) (within, dflt, at string) {
	d := entity.Get(p, "deadline")
	return entity.Str(d, "within"), entity.Str(d, "default"), entity.Str(d, "at")
}

// StampDeadline fixes the instant a question's deadline fires, once. A stamp already standing
// is honoured and returned, so a re-pose after a restart arms against the instant the question
// was first given rather than a fresh one — elapsed wall time counts. The effective stamp is
// read back after the write, which is what makes two armings of one question agree.
//
// ONLY ON A QUESTION THAT STANDS. A write beneath an address brings the address into being, so a
// stamp on a question that was never posed would pose it: a node with a deadline and nothing
// else, no record saying who may answer it, on the docket for anybody.
func StampDeadline(store entity.Store, id string, at time.Time) (string, error) {
	ref := QuestionRef(id)
	want := at.UTC().Format(time.RFC3339Nano)
	_, _, err := store.Write(entity.Write{
		At:    ref.At("deadline"),
		Value: entity.Obj{"at": want}.Payload(),
		When: []entity.Require{
			{At: ref.At(), Pattern: entity.Present()},
			{At: ref.At("deadline", "at"), Absent: true},
		},
	})
	if err != nil {
		return "", err
	}
	e, ok, err := store.Get(ref)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("question %s is not posed: there is nothing to put a deadline on", id)
	}
	if _, _, got := DeadlineOf(e.Payload); got != "" {
		return got, nil
	}
	return want, nil
}

// MoveDeadline moves a PENDING question's deadline to at, and reports whether it moved. A question
// that has settled keeps the clock it settled under — what it records is what happened — so the
// move is conditional on the record still saying pending, and the store decides at the commit.
// The caller arms a timer for the new instant; one armed for the old instant finds the record
// moved and does nothing (a settle re-reads the instant before it acts).
func MoveDeadline(store entity.Store, id string, at time.Time) (bool, error) {
	ref := QuestionRef(id)
	moved, _, err := store.Write(entity.Write{
		At:    ref.At("deadline", "at"),
		Value: entity.Val(at.UTC().Format(time.RFC3339Nano)),
		When:  []entity.Require{{At: ref.At(), Pattern: entity.Obj{"status": QuestionPending}.Payload()}},
	})
	return moved, err
}

// optionList renders options as the record carries them: `[{id, need}]`, in order.
func optionList(opts []task.Option) []any {
	out := make([]any, 0, len(opts))
	for _, o := range opts {
		// THE NEED THAT COUNTS: below one reads as one (task.Need), so a producer that left it
		// empty is recorded as the one ballot that settles it, not as a need of none.
		need, _ := task.Need([]task.Option{o}, o.ID)
		om := entity.Obj{"id": o.ID, "need": need}
		if o.Says != "" {
			om["says"] = o.Says
		}
		out = append(out, om)
	}
	return out
}

// OptionsOf reads a record's options, the default two for a record that names none — which
// is every record posted before options existed, and a relayed record whose only writer was
// a frame.
func OptionsOf(p entity.Payload) []task.Option {
	f := ir.Uncomment(entity.Get(p, "options"))
	if f == nil || f.Type != ir.ArrayType {
		return task.DefaultOptions()
	}
	var out []task.Option
	for _, el := range f.Values {
		id := entity.Str(el, "id")
		if id == "" {
			continue
		}
		out = append(out, task.Option{ID: id, Need: intField(el, "need"), Says: entity.Str(el, "says")})
	}
	if len(out) == 0 {
		return task.DefaultOptions()
	}
	return out
}

// Tally counts the ballots on a record by the option they chose.
//
// ONLY THE BALLOTS CAST FOR THE ASK AS IT STANDS COUNT. A person's ask asked again drops the
// ballots of its earlier edit, and one that races the drop lands naming the edit it answered,
// which is not this one; a question nobody edits has no edit, and every ballot on it counts.
func Tally(p entity.Payload) map[string]int {
	out := map[string]int{}
	edit := intField(p, "edit")
	for _, b := range entity.Fields(entity.Get(p, "ballots")) {
		if intField(b, "edit") != edit {
			continue
		}
		if c := entity.Str(b, "choice"); c != "" {
			out[c]++
		}
	}
	return out
}

// Reword writes what a waiting ask now asks, as the next edit: the fields its asker changed, with
// the ballots cast before dropped. Conditional on the ask still waiting at the edit it was changed
// from, so a change never lands on an ask that settled or moved on in between. Whom it waits on is
// read again once its answerers are settled (WaitOnAgain).
func Reword(store entity.Store, id string, from int, rec entity.Obj) (bool, error) {
	ref := QuestionRef(id)
	rec["ballots"] = entity.Removed()
	committed, _, err := store.Write(entity.Write{
		At:    ref.At(),
		Value: rec.Payload(),
		When:  []entity.Require{{Pattern: entity.Obj{"status": QuestionPending, "edit": from}.Payload()}},
	})
	return committed, err
}

// WaitOnAgain reads whom a question waits on again from its record, after who may answer it
// changed.
func WaitOnAgain(store entity.Store, id string) {
	ref := QuestionRef(id)
	if on, ok := waitingOn(store, ref); ok {
		writeAt(store, ref, entity.Obj{WaitingOnField: on})
	}
}

// EditOf is which edit of a person's ask a record stands at, and 0 for one nobody edits.
func EditOf(p entity.Payload) int { return intField(p, "edit") }

// intField reads an integer field, 0 when absent or not a number. The record is written by
// this package with an int, and read back through the store as a number node.
func intField(p entity.Payload, field string) int {
	f := ir.Uncomment(entity.Get(p, field))
	if f == nil || f.Type != ir.NumberType {
		return 0
	}
	if f.Int64 != nil {
		return int(*f.Int64)
	}
	if f.Float64 != nil {
		return int(*f.Float64)
	}
	n, _ := strconv.Atoi(f.Number)
	return n
}

// CastBallot records one ballot that does NOT settle the question, and reports the tally for
// its choice as read back after the write. The settling ballot is not written here: it rides
// the settle itself (AnswerQuestion), so that the ballot which reaches a threshold and the
// record saying so are one write.
//
// Read back rather than counted forward, because two ballots can land at once, each read the
// record before the other wrote, and each count one short. The write merges both; the read
// after it sees both; and whichever caller reads the threshold reached goes on to settle. A
// caller that read it too may find the settle already taken, which is the ordinary race two
// answerers have always had, and it is told so.
func CastBallot(store entity.Store, id string, res task.Resolution) (count int, err error) {
	ref := QuestionRef(id)
	_, _, err = store.Write(entity.Write{
		At:    ref.At("ballots"),
		Value: entity.Obj{res.By: ballot(res)}.Payload(),
	})
	if err != nil {
		return 0, err
	}
	e, ok, err := store.Get(ref)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, nil
	}
	return Tally(e.Payload)[res.Chosen()], nil
}

// ballot is one answerer's entry under `ballots`: what they chose, when, what they said, the party
// it came through where one did (a resolver for them, an io relaying them), and how they were
// authenticated.
// Keyed by who, so an answerer who changes their mind replaces their own ballot rather than
// casting two, and two answerers cannot lose each other's.
func ballot(res task.Resolution) entity.Obj {
	rec := entity.Obj{
		"choice": res.Chosen(),
		"at":     time.Now().UTC().Format(time.RFC3339),
	}
	if len(res.Steer) > 0 {
		rec["say"] = anyStrings(res.Steer)
	}
	if res.Edit != 0 {
		rec["edit"] = res.Edit
	}
	if res.Via != "" {
		rec["via"] = res.Via
	}
	if res.Authenticated != "" {
		rec["authenticated"] = res.Authenticated
	}
	return rec
}

func anyStrings(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// PostFrameQuestion publishes a question reported as a FRAME, the one post a task's question gets:
// the runner ran the gate and sent back what it chose to report.
//
// A QUESTION ASKED AGAIN IS POSED AGAIN. A frame that poses a question already settled is a new
// asking under an old id, where it came later in the task's stream than the asking that was
// settled, or came from another run of the task (run, its startedAt): it is posed again as
// PostQuestion poses one (clearPriorAnswer), the last round's answer cleared and `askedAgain`
// said. A frame of the same run no later than the one the record was posed from is that asking
// replayed (a mirror resuming below a frame it had already written), and leaves a settled question
// as it stands, as the guard below says.
//
// It writes less than PostQuestion because the frame carries less: derived effects stayed with
// the deriver that produced them, so `effects` is absent here rather than empty. That absence
// is the honest one — nobody classified this action WHERE THE RECORD IS BEING WRITTEN, which
// is different from classifying it to nothing.
//
// A local run posts twice, once from each writer. That is not a conflict: a write merges, so
// the frame's post cannot erase the effects the registry's post already recorded, and every
// field the two share they agree on.
func PostFrameQuestion(store entity.Store, ev task.Event, taskID, run, subject string, answerers []string, labels map[string]string) bool {
	rec := entity.Obj{
		"id":      ev.ID,
		"gate":    ev.Gate,
		"status":  QuestionPending,
		"posedAt": time.Now().UTC().Format(time.RFC3339),
	}
	if len(labels) > 0 {
		rec[LabelsField] = labelsValue(labels)
	}
	// A QUESTION THAT HAS ALREADY SETTLED IS NOT RE-POSED BY A LATE FRAME.
	//
	// A local run posts twice — once from the registry (PostQuestion above) and once from the
	// frame — and the comment above says every field the two share they agree on. They do not
	// agree on `status` once an ANSWER lands between them: this write merges `pending` over
	// `answered` and leaves a record that says both, with a verdict, a `by` and an `answeredAt`
	// sitting under `status: pending`. A person reading the docket then sees a question to
	// decide, already stamped with who decided it.
	//
	// PostQuestion guards this with clearPriorAnswer, which is the RE-ASK case: a genuinely new
	// asking clears the old answer and marks `askedAgain`. This is not that — it is the same
	// asking, reported a second time — so the answer stands and only the fields that would
	// contradict it are dropped.
	//
	// It surfaced as a flaky test (git-issue nkptp9b3h12ksx3kg9n0): under load the answer lands
	// inside the window between the two posts, which on an unloaded machine it never does.
	//
	// SO THE TWO FIELDS THAT CAN CONTRADICT ARE WRITTEN CONDITIONALLY, and the rest is not.
	// `status` and `posedAt` land only while the record does not already say it settled;
	// everything else the frame carries is information no answer contradicts and is written
	// either way. Reading the status here and branching on it is the same race with a smaller
	// window — measured, and it narrowed the flake without closing it — so the store is asked
	// instead.
	//
	// WHAT WAS MEASURED HERE WAS THE GUARD BROKEN. Until 874azhtjh12krn1xqsn0 the store kept only
	// the last of two preconditions about one place, so this write went out as "not orphaned"
	// alone and was admitted over an answer every time, serially, with no lag involved. The
	// residual that was put down to a view lagging the answer was that. Whether the two writers
	// still leave a window now that the guard holds has not been measured; ordering them, rather
	// than each checking, stays on git-issue nkptp9b3h12ksx3kg9n0.
	ref := QuestionRef(ev.ID)
	posed := entity.Obj{"status": rec["status"], "posedAt": rec["posedAt"]}
	delete(rec, "status")
	delete(rec, "posedAt")
	// Which run, and where in its stream, it was posed from, so a later asking can be told from a
	// replay. A record that names no run was posed before runs were recorded, and a frame met there
	// is its replay. Within a run the cursor only rises, so a replay from below cannot lower it and
	// make a later replayed frame look new.
	again, newRun := false, false
	if ev.Cursor > 0 && run != "" {
		cursor := ev.Cursor
		if e, ok, err := store.Get(ref); err == nil && ok {
			priorRun := entity.Str(e.Payload, PosedRunField)
			prior, _ := entity.ToObj(e.Payload)[PosedCursorField].(int64)
			settled := false
			switch entity.Str(e.Payload, "status") {
			case QuestionAnswered, QuestionOrphaned:
				settled = true
			}
			switch {
			case priorRun == "":
				// Posed before runs were recorded, so where is unknown: a frame met here is taken
				// for its replay, the safe side, since taking replays for askings put every
				// settled question of every live task back on the docket. It records run and
				// cursor now, and is told apart from here on.
			case priorRun != run:
				// ANOTHER RUN of the task under the same id: its question counter started over, so
				// this is a different question under an old id, whatever the record says of it.
				again, newRun = true, true
			default:
				again = settled && ev.Cursor > prior
				cursor = max(cursor, prior)
			}
		}
		rec[PosedCursorField], rec[PosedRunField] = cursor, run
	}
	// FROM THE TASK, whatever id the worker raised it under: the task is who asked.
	if taskID != "" {
		rec[FromField] = FromTask(taskID)
	}
	for k, v := range map[string]string{
		"step":    ev.Step,
		"reason":  ev.Text,
		"tool":    ev.Tool,
		"action":  ev.Action,
		"subject": subject,
	} {
		if v != "" {
			rec[k] = v
		}
	}
	if f := stepFields(ev.Fields); f != nil {
		rec["fields"] = f
	}
	rec[ToField] = toGrantees(answerers)
	// What the question offers, as a posed one carries it: the frame's options, or the
	// default two when the worker named none, and its deadline when it named one.
	q := task.GateQuestion{Options: ev.Options}
	rec["options"] = optionList(q.OptionsOrDefault())
	if ev.Deadline != nil && ev.Deadline.Within != "" {
		d := entity.Obj{"within": ev.Deadline.Within}
		if ev.Deadline.Default != "" {
			d["default"] = ev.Deadline.Default
		}
		rec["deadline"] = d
	}
	// The record first, for the reason Pose writes it first: a question standing without one is
	// everybody's to answer.
	if err := poseRecord(store, task.GateQuestion{ID: ev.ID, Answerers: answerers}, taskID); err != nil {
		fmt.Fprintf(os.Stderr, "viff: question %s is NOT posed — who may answer it could not be "+
			"written, so nobody is asked until it is posed again: %v\n", ev.ID, err)
		return false
	}
	writeAt(store, ref, rec)
	// Whom it waits on, read back from the record just written, as PostQuestion does — and with
	// `status`, since a settled question waits on nobody and a late frame must not say otherwise.
	if on, ok := waitingOn(store, ref); ok {
		posed[WaitingOnField] = on
	}
	if again {
		clearPriorAnswer(store, ref, posed)
		if newRun {
			// A NEW ROUND, whatever the status: an answer, ballots or a claim from the last run answered
			// another question, and delivered here (finishSettle) would settle this one with them.
			for _, k := range []string{"verdict", "by", "via", "why", "say", "answeredAt", "ballots", "followed"} {
				posed[k] = entity.Removed()
			}
			if d, ok := rec["deadline"].(entity.Obj); ok {
				d["at"] = entity.Removed()
				posed["deadline"] = d
			}
			// And what the last run's question said that this one does not: the record is merged
			// into, so a field this frame leaves out would otherwise stand from the other question.
			for _, k := range []string{"deadline", "step", "fields", "tool", "action", "reason", "subject"} {
				if _, ok := rec[k]; !ok {
					posed[k] = entity.Removed()
				}
			}
			posed["askedAgain"] = true
		}
		writeAt(store, ref, posed)
		return true
	}
	// Still pending, or not there at all — a relayed question whose only writer is this frame.
	// `!not` over the two settled values rather than an equality on `pending`, so a status this
	// does not know about is not silently treated as re-posable.
	_, _, _ = store.Write(entity.Write{
		At:    ref.At(),
		Value: posed.Payload(),
		When:  []entity.Require{notStatus(QuestionAnswered), notStatus(QuestionOrphaned)},
	})
	return true
}

// PosedCursorField and PosedRunField are where a question was last posed from: the run of its task
// (its startedAt) and the frame's cursor in that run's stream, which tell a later asking of a
// settled question from that asking replayed.
const (
	PosedCursorField = "posedCursor"
	PosedRunField    = "posedRun"
)

// notStatus is the precondition "this record does not say status: s".
//
// Asked of the WHOLE payload rather than of the `status` field, which is what makes it true for
// a record that has no status yet — the relayed case, where this frame is the first writer.
// A field-level `!not` would be a non-match against an absent field and would refuse the very
// write that creates it.
func notStatus(s string) entity.Require {
	return entity.Require{Pattern: entity.Obj{"status": s}.Payload().WithTag("!not")}
}

// AnswerQuestion settles a question. It records rather than deletes: an answered question is
// the evidence trail — who decided, when, and what they were deciding — and a docket that
// forgets is one nobody can audit.
//
// This is written FROM the decision, after the fact. Nothing reads a verdict here and acts on
// it; the answer travelled out-of-band and this is its record. A reaction wired to this field
// would be the command entity the steering invariant forbids.
func AnswerQuestion(store entity.Store, id string, res task.Resolution) {
	rec := answerRecord(res)
	// REMOVED, not absent: a write MERGES, so an answer that was recorded as in-flight would
	// stay in-flight forever unless this says otherwise. Delivery is the news here.
	writeAt(store, QuestionRef(id), rec)
}

// ClaimRecord is a resolution as a question's claim records it (`followed`, api.AskFollowed):
// when, and the answer in the keys the answered record uses, so a reader of either reads one
// shape. The claim is the answer (viffd consequence.go), and what the rows of a person's ask's
// `on` match (viffd askon.go).
func ClaimRecord(res task.Resolution, now time.Time) entity.Obj {
	rec := resolutionKeys(res)
	rec["at"] = now.UTC().Format(time.RFC3339)
	// What the answered record carries elsewhere, and a restart needs to deliver the same
	// resolution: the edit it answered, and how the answerer was authenticated.
	if res.Edit != 0 {
		rec["edit"] = res.Edit
	}
	if res.Authenticated != "" {
		rec["authenticated"] = res.Authenticated
	}
	return rec
}

// resolutionKeys is a resolution in the keys the answered record spells it in: what it settled
// on, who decided, through whom, their reason and their words. The claim and the answer share
// them, so a reader of either reads one shape.
func resolutionKeys(res task.Resolution) entity.Obj {
	rec := entity.Obj{"verdict": res.Chosen()}
	if res.By != "" {
		rec["by"] = res.By
	}
	if res.Via != "" {
		rec["via"] = res.Via
	}
	if res.Note != "" {
		rec["why"] = res.Note
	}
	// What the answerer said alongside the verdict. It rides Steer rather than Note because
	// that is where an answer's prose goes — `viff question approve --say "but not on friday"`
	// is an instruction to the task, and the record of a decision that omitted it would
	// keep the yes and lose the condition on it.
	if len(res.Steer) > 0 {
		rec["say"] = anyStrings(res.Steer)
	}
	return rec
}

// ClaimOf is the resolution a question's claim holds, where one stands: what a restart delivers
// to a question posed again under it.
func ClaimOf(p entity.Payload) (task.Resolution, bool) {
	c := entity.Get(p, "followed")
	if c == nil {
		return task.Resolution{}, false
	}
	res := task.Choose(entity.Str(c, "verdict"), entity.Str(c, "by"))
	res.Via = entity.Str(c, "via")
	res.Note = entity.Str(c, "why")
	res.Authenticated = entity.Str(c, "authenticated")
	res.Edit = intField(c, "edit")
	res.Steer = entity.Strs(c, "say")
	return res, true
}

func answerRecord(res task.Resolution) entity.Obj {
	rec := resolutionKeys(res)
	rec["status"] = QuestionAnswered
	rec["answeredAt"] = time.Now().UTC().Format(time.RFC3339)
	// Who it waited on is a present-tense fact, and it is settled: `by` says who decided,
	// `to` whom the gate named, `ballots` who voted.
	rec[WaitingOnField] = entity.Removed()
	// The settling ballot rides the settle. One write says both that this answerer chose
	// this and that the choice reached its threshold, so no reader can see the one without
	// the other. A settle nobody cast — auto, cancelled, the clock — is not a ballot.
	if res.Cast() {
		rec["ballots"] = entity.Obj{res.By: ballot(res)}
	}
	return rec
}

// OrphanQuestions settles every question a task left open, for a task that has ended.
// Nobody decided them and nobody now can: the asker is gone, and an answer would reach a run
// that is over.
//
// It is a settle, not a delete, for the reason an answered one is: what was asked, and the
// fact that it was never decided, is the trail. `orphaned` is the same word a restart uses
// for the same fact — the party who could have answered no longer exists.
//
// An ask the task raised for its owner (`viff-ask-create`) is not the task's to leave open: it is
// the owner's, viffd waits on it, and it stands after the task.
func OrphanQuestions(store entity.Store, taskID string) {
	for _, ent := range entity.Below(store, func(ref entity.Ref) bool {
		return IsQuestion(ref)
	}, 1, entity.ViffRoot, AskSystem) {
		p := entity.ToObj(ent.Payload)
		if p["status"] != QuestionPending {
			continue
		}
		why := "the task that raised it ended without it being answered"
		switch {
		case TaskFrom(ent.Payload) == taskID && PrincipalFrom(ent.Payload) != "":
			continue // the owner's ask, raised through the task: it stands
		case TaskFrom(ent.Payload) == taskID:
		case TaskTo(ent.Payload) == taskID:
			why = "the task ended before it heard this"
		default:
			continue
		}
		settlePending(store, ent.Ref, entity.Obj{
			"status":     QuestionOrphaned,
			"orphanedAt": time.Now().UTC().Format(time.RFC3339),
			"why":        why,
		})
	}
}

// Heard is what a say settles on when its task takes it.
const Heard = "heard"

// HearSay settles the say ask id as heard by taskID, where it stands waiting and is words to that
// task: the task's say frame echoes the ask it took (runner.SayRequest.Ask).
func HearSay(store entity.Store, id, taskID string) {
	ref := QuestionRef(id)
	e, ok, err := store.Get(ref)
	if err != nil || !ok || TaskTo(e.Payload) != taskID {
		return
	}
	settlePending(store, ref, entity.Obj{
		"status": QuestionAnswered, "verdict": Heard, "answer": Heard, "by": Ref(taskID).String(),
		"answeredAt": time.Now().UTC().Format(time.RFC3339),
	})
}

// DropQuestion settles one question whose asker stopped waiting for it, with `why` saying what
// stopping meant — the task ended, or its loop withdrew the question because an operator
// intervened. Either way there is nobody left to receive an answer.
//
// Same status as a task that ended holding open gates, because it is the same fact from a
// smaller scope: nothing will act on an answer to this. `why` is what separates the two for a
// reader, and it is the reason this takes one — a docket that says only `orphaned` reads as
// "the task died" for a run that is alive and was redirected.
func DropQuestion(store entity.Store, id, why string) { dropQuestion(store, id, why, nil) }

// HoldQuestion is DropQuestion for a suspension's withdrawal: the question is withdrawn to be asked
// again when the suspension lifts, and says so (`suspended`), so it is kept meanwhile rather than
// going as a settled ask does (viffd askttl.go).
func HoldQuestion(store entity.Store, id, why string) {
	dropQuestion(store, id, why, entity.Obj{SuspendedField: true})
}

// SuspendedField marks a question a suspension withdrew, to be asked again when it lifts.
const SuspendedField = "suspended"

func dropQuestion(store entity.Store, id, why string, extra entity.Obj) {
	e, ok, err := store.Get(QuestionRef(id))
	if err != nil || !ok {
		return
	}
	// Only a still-pending one. An answer and a cancellation can cross, and the answer is
	// the fact worth keeping: it says what was decided, where this says only that nobody
	// will decide it now.
	if entity.ToObj(e.Payload)["status"] != QuestionPending {
		return
	}
	rec := entity.Obj{
		"status":     QuestionOrphaned,
		"orphanedAt": time.Now().UTC().Format(time.RFC3339),
	}
	if why != "" {
		// `why` and not `reason`: reason is the gate's own account of why it MATCHED, written
		// when the question was posed, and overwriting it would lose what was being asked in
		// favour of why nobody answered. `why` is where a settling's account already goes —
		// see answerRecord, which puts an answerer's note there.
		rec["why"] = why
	}
	for k, v := range extra {
		rec[k] = v
	}
	settlePending(store, QuestionRef(id), rec)
}

// settlePending writes a settling onto a question ONLY WHILE IT IS STILL PENDING, in the write
// itself. The read the callers make ahead of it is a courtesy that says nothing about the
// moment of the write: a withdrawal and the terminal sweep race, each reads pending, and the
// second to land used to overwrite the first with its own account. The precondition is what
// makes the first settling the one that stands, whichever it is.
func settlePending(store entity.Store, ref entity.Ref, rec entity.Obj) {
	rec[WaitingOnField] = entity.Removed() // nobody: it is settled
	_, _, _ = store.Write(entity.Write{
		At:    ref.At(),
		Value: rec.Payload(),
		When:  []entity.Require{notStatus(QuestionAnswered), notStatus(QuestionOrphaned)},
	})
}

// SettledBy reports who answered a question, and whether it is settled at all. It is the
// discriminator between "somebody beat you to it" and "there is no such question" — two facts
// that were one 404 before the record existed to tell them apart.
//
// A question nobody has answered reports false, as does one that was never posed: from the
// answerer's side those are the same, since neither is a decision they lost.
// The READ's failure is reported rather than folded into "nobody answered": this decides whether
// an answerer is told they lost a race, and an unreadable store saying "you did not" is the one
// wrong answer that cannot be retried into.
func SettledBy(store entity.Store, id string) (string, bool, error) {
	e, ok, err := store.Get(QuestionRef(id))
	if err != nil {
		return "", false, err
	}
	if !ok {
		return "", false, nil
	}
	p := entity.ToObj(e.Payload)
	if p["status"] != QuestionAnswered {
		return "", false, nil
	}
	by, _ := p["by"].(string)
	if by == "" {
		by = "an earlier answer"
	}
	return by, true, nil
}

// Counted reports whether an answer is on a settled record as one of the ballots behind its
// outcome: the record settled on what this answerer chose, and their ballot is there. It is
// the difference between losing a race and being part of the decision that won it.
func Counted(store entity.Store, id string, res task.Resolution) bool {
	e, ok, err := store.Get(QuestionRef(id))
	if err != nil || !ok {
		return false
	}
	p := e.Payload
	if entity.Str(p, "status") != QuestionAnswered || entity.Str(p, "verdict") != res.Chosen() {
		return false
	}
	return entity.Str(entity.Get(entity.Get(p, "ballots"), res.By), "choice") == res.Chosen()
}

// StaleAnswer records an answer that arrived after the question was settled. Losing a race is
// an outcome, not an error: the answerer decided something, and a docket that keeps only the
// winner cannot show that a question was contested.
//
// Each loser is written UNDER ITS OWN key rather than appended to a list, so two of them
// racing cannot lose each other — a merge of distinct keys needs no read-modify-write, and
// there is nothing here to serialize. One answerer who answers late twice overwrites their own
// entry, which is right: it is their answer, and the later one is what they think.
func StaleAnswer(store entity.Store, id string, res task.Resolution) {
	by := res.By
	if by == "" {
		by = "unattributed"
	}
	rec := entity.Obj{
		"verdict": res.Chosen(),
		"at":      time.Now().UTC().Format(time.RFC3339),
	}
	if len(res.Steer) > 0 {
		rec["say"] = anyStrings(res.Steer)
	}
	// WRITTEN AT `stale`, NOT AT `stale.<by>`, because a write does not create the path it
	// descends through: nothing else writes this field, so the first stale answer to a question
	// would be descending through a key that does not stand yet. One step shallower reaches the
	// same document — the record keyed by who gave it, accumulating across answerers — and its
	// own parent is the question's payload, which stands.
	_, _, _ = store.Write(entity.Write{
		At:    QuestionRef(id).At("stale"),
		Value: entity.Obj{by: rec}.Payload(),
	})
}

// stepFields is a step's fields as a record keeps them, nil where it carries none: escaped as data,
// since a field of structure may hold what a match says (an ask's `on`), which a write would
// otherwise read as an operator.
func stepFields(f *ir.Node) entity.Payload {
	f = ir.Uncomment(f)
	if f == nil || f.Type != ir.ObjectType || len(f.Fields) == 0 {
		return nil
	}
	return entity.Raw(f)
}

// clearPriorAnswer prepares a record that is being posed AGAIN under an id that already
// settled. A firing's question comes back under its own id when it stood orphaned — a restart's
// replay, a suspension lifted — and never over an answer: a firing after an answer asks a new
// question under an id of its own (trigger.Engine.askingID). A poser that does post over an
// answer is still read as asking again rather than refused, for the reason below.
//
// Without it the write merges and the record says two things at once: pending, and answered by
// somebody with a verdict and a time. What a person then reads on the docket is a question to
// decide, already stamped with who decided it and what they said. Nil rather than absent,
// because a write merges and saying "that is gone" is the writer's job.
//
// It does NOT refuse the post. The record is a projection of a registry that is genuinely
// waiting for an answer, so a post that declined to write would leave a live question invisible
// on every surface — worse than the thing it fixed. The earlier answer is not lost either: it
// is at the commit that made it, which is what the store is for.
//
// `askedAgain` marks it, because "you have seen this before" is the fact a reader wants and the
// cleared fields can no longer say.
func clearPriorAnswer(store entity.Store, ref entity.Ref, rec entity.Obj) {
	e, ok, err := store.Get(ref)
	if err != nil || !ok {
		return
	}
	// AN ASK ASKED AGAIN IS NOT GOING. Its expiry was the settled round's, and a question that
	// waits again stands until it settles again (viffd askttl.go).
	if entity.Get(e.Payload, "expires") != nil {
		rec["expires"] = entity.Removed()
	}
	// Nor is it held any more: the suspension that withdrew it has lifted.
	if entity.Get(e.Payload, SuspendedField) != nil {
		rec[SuspendedField] = entity.Removed()
	}
	status := entity.Str(e.Payload, "status")
	switch status {
	case QuestionAnswered, QuestionOrphaned:
	default:
		return
	}
	for _, k := range []string{"verdict", "by", "via", "why", "say", "answeredAt"} {
		rec[k] = entity.Removed()
	}
	// The ballots clear only when a ROUND ended: a question that was answered and is posed
	// again is a new question under an old id, and the earlier ballots answered the earlier one. An
	// orphaned record is the same question with its waiter gone — a restart, a withdrawal —
	// and whoever re-poses it joins what was already cast. The deadline's stamp stands for
	// the same reason: the clock started when the question was first asked.
	// THE CLAIM GOES WITH THE ROUND, AS THE BALLOTS DO. A question that was answered and is
	// posed again is a new question under an old id, and the claim that settled the last one
	// (`followed`, viffd consequence.go) is not its answer: cleared, so this asking takes a
	// claim of its own; what the last claim ran stays marked (`ran`), so it is not run again. A PENDING or orphaned question posed again keeps its claim: that is an
	// answer decided and not yet heard, delivered now that something waits on it again.
	if status == QuestionAnswered {
		rec["ballots"] = entity.Removed()
		rec["followed"] = entity.Removed()
		// The INSTANT goes with the round it timed; the terms are this asking's own, written
		// above, and removing the whole deadline would take them with it — a question asked
		// again with `within: 72h` would stand with no deadline at all.
		if d, ok := rec["deadline"].(entity.Obj); ok {
			d["at"] = entity.Removed()
		} else {
			rec["deadline"] = entity.Removed()
		}
	}
	rec["askedAgain"] = true
}

func writeAt(store entity.Store, ref entity.Ref, o entity.Obj) {
	_, _, _ = store.Write(entity.Write{At: ref.At(), Value: o.Payload()})
}

// IsQuestion reports whether an address is a posed question's — see IsTask on why a namespace
// answers this for itself now.
func IsQuestion(ref entity.Ref) bool { return IsAsk(ref) }

// ResumeDeadline gives a question that was withdrawn while it stood the time it had left, from
// now. A withdrawn question stands in front of nobody, so its clock stopped when it was withdrawn
// (`orphanedAt`) and starts again when it is asked again: the deadline is moved to now plus what
// remained. One whose deadline had already passed when it was withdrawn is left as it is, and
// settles when it is asked. Anything but an orphaned record with a stamped deadline is left alone.
func ResumeDeadline(store entity.Store, id string, now time.Time) error {
	e, ok, err := store.Get(QuestionRef(id))
	if err != nil || !ok {
		return err
	}
	if entity.Str(e.Payload, "status") != QuestionOrphaned {
		return nil
	}
	_, _, at := DeadlineOf(e.Payload)
	fires, err1 := time.Parse(time.RFC3339Nano, at)
	withdrawn, err2 := time.Parse(time.RFC3339Nano, entity.Str(e.Payload, "orphanedAt"))
	if err1 != nil || err2 != nil {
		return nil
	}
	left := fires.Sub(withdrawn)
	if left <= 0 {
		return nil
	}
	_, _, err = store.Write(entity.Write{
		At:    QuestionRef(id).At("deadline", "at"),
		Value: entity.Val(now.Add(left).UTC().Format(time.RFC3339Nano)),
	})
	return err
}

// ownerOnRecord is the owner a node's own perms record names, "" where it has none.
func ownerOnRecord(store entity.Store, ref entity.Ref) (string, error) {
	rec, ok, err := store.Get(entity.PermsRef(ref))
	if err != nil || !ok {
		return "", err
	}
	return entity.Str(rec.Payload, entity.OwnerField), nil
}

// FiringField is, on a rule's ask, the firing obligation record that poses it: the ask of a
// firing no process waits on, whose answer the record is read for.
const FiringField = "firing"

// SettleFiringAsk settles an ask that a firing obligation record poses, in one conditional
// write: the resolution as its claim (`followed`) and the account of it (`status: answered`,
// the verdict, who and when) together, if the ask is pending and no claim stands. Nothing
// waits on such an ask in memory, so there is no delivery to make after the claim: whoever
// walks the firing reads the claim. It reports whether the write landed; where it did not, the
// ask was withdrawn, or another answer settled it.
func SettleFiringAsk(store entity.Store, id string, res task.Resolution, now time.Time) (bool, error) {
	ref := QuestionRef(id)
	open := entity.Val("followed").WithTag("!not.has-path")
	rec := answerRecord(res)
	rec["followed"] = ClaimRecord(res, now)
	landed, _, err := store.Write(entity.Write{
		At: ref.At(), Value: rec.Payload(),
		When: []entity.Require{{Pattern: entity.Obj{"status": QuestionPending}.Payload()}, {Pattern: open}},
	})
	return landed, err
}
