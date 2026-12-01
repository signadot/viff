package trigger

import (
	"log/slog"
	"sync"
	"time"

	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/trouble"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// asker puts a rule's gates to their answerers and brings back one verdict (askGates). It
// settles who is asked and by when from the subject, numbers the question on its docket, and
// keeps a question withdrawn while a suspension holds its subject.
//
// What it holds itself is the signal a lift wakes waiting questions by. Of the engine it is given
// only what the fields below name.
type asker struct {
	store    entity.Store
	resolver task.Resolver
	troubles *trouble.Log
	logger   *slog.Logger
	trace    func(format string, a ...any)

	// lifted is closed and replaced whenever a suspension lifts, so a firing waiting on one
	// wakes and asks whether it is still held (awaitLift). Guarded by liftMu.
	liftMu sync.Mutex
	lifted chan struct{}

	owner   func() string                               // the engine's id owner
	scope   func() string                               // the scope a question is asked in
	at      func() string                               // the charter package's address
	selects func(t rules.Trigger, subj entity.Ref) bool // does the rule still select the subject
	settled func(rule string, subj entity.Ref) []string // the suspensions holding a subject's work
	// moveDeadline moves a standing question's clock; nil where nothing can.
	moveDeadline func(scope, id string, at time.Time) error
	// checkAnswerers refuses answerers that cannot carry the gate.
	checkAnswerers func(answerers []string, need int, options []task.Option) error
}

// AN ASK SETTLES ONCE. The id a firing derives for its question (gateID, selectID) names what is
// being decided, and it is where that question is asked — until an answer settles it. A firing
// that comes back afterwards, the subject selected again and the gate asked again, is a new
// question with an id of its own: the answer given stands on the ask it answered, with its
// verdict and its ballots, until that ask's keep removes it (viffd askttl.go). A firing is not
// an edit of the ask before it.
//
// An asking that is still open is JOINED, under the id it stands at: a firing posing while one
// stands pending is the same asking reported twice (task.Registry.Resolve), and one standing
// orphaned lost its waiter without anybody deciding it — a restart, or a suspension that
// withdrew it — so the firing that comes back to it takes up the ballots already cast and the
// clock already running.
//
// The asks of one derived id are the id itself and then `<id>-2`, `<id>-3`, … in the order they
// were asked. The suffix follows the whole id, after task.GateSep, so the id still cuts once to
// its owner there. A new asking takes the number after the highest standing, not the first
// free: asks go after their keep oldest first, so the earliest numbers are the ones free, and
// reusing one would name a new question after an old one while its successors still stand.
// Once none stands the next asking is the derived id again.

// askingID is the id the next asking of the question derived as base goes under: the open one
// among its asks where one stands, and a new one where none does. The error is the docket not
// answering, and then nothing is asked: a guess would either pose over a settled answer or split
// an open question in two.
func (ak *asker) askingID(base string) (string, error) {
	ents, err := entity.BelowErr(ak.store, func(ref entity.Ref) bool {
		_, ok := ids.AskingOrdinal(base, ref.Name())
		return ok
	}, 1, entity.ViffRoot, mirror.AskSystem)
	if err != nil {
		return "", err
	}
	top, open := 0, 0
	for _, ent := range ents {
		n, _ := ids.AskingOrdinal(base, ent.Ref.Name())
		top = max(top, n)
		if !answered(ent.Payload) {
			open = max(open, n)
		}
	}
	switch {
	case open > 0:
		return ids.AskingName(base, open), nil
	case top == 0:
		return base, nil
	default:
		return ids.AskingName(base, top+1), nil
	}
}

// answered reports whether an ask has been decided: answered, or carrying a verdict.
func answered(p entity.Payload) bool {
	return entity.Str(p, "status") == mirror.QuestionAnswered || entity.Str(p, "verdict") != ""
}
