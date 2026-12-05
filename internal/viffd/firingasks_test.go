package viffd

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

const me = "user:" + tester

// askingGates is a rule on demo.pr.* with these gates, which patches the stage on a yes and
// says who refused on a no.
func askingGates(gates string) string {
	return `condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
gates: ` + gates + `
action:
  patch: {stage: approved}
onDenied:
  patch: {stage: rejected, gate: .[denied.gate], by: .[denied.by], option: .[denied.option]}
`
}

// gatedWorld is a world with one subject, demo.pr.1, open, and one rule over it.
func gatedWorld(t *testing.T, rule string) (*firingWorld, *httptest.Server) {
	t.Helper()
	w := newFiringWorld(t)
	ts := httptest.NewServer(w.srv.Handler())
	t.Cleanup(ts.Close)
	w.open("1")
	w.apply("demo", map[string]string{"review": rule})
	return w, ts
}

func (w *firingWorld) open(pr string) {
	w.t.Helper()
	if _, _, err := entity.As(w.system, me).Write(entity.Write{At: entity.RefAt("demo", "pr", pr).At(),
		Value: entity.Obj{"stage": "open", "approvers": me}.Payload()}); err != nil {
		w.t.Fatal(err)
	}
}

// asks is the asks firings pose, by gate.
func (w *firingWorld) asks() map[string]entity.Entity {
	w.t.Helper()
	ents, err := entity.BelowErr(w.system, nil, 1, entity.ViffRoot, mirror.AskSystem)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]entity.Entity{}
	for _, e := range ents {
		if entity.Str(e.Payload, mirror.FiringField) != "" {
			out[entity.Str(e.Payload, "gate")+" "+e.Ref.Name()] = e
		}
	}
	return out
}

// ask waits, walking, until the one ask of that gate has that status, and answers it.
func (w *firingWorld) ask(fresh bool, gate, status string) entity.Entity {
	w.t.Helper()
	var got entity.Entity
	w.until(fresh, 0, "the ask of "+gate+" "+status, func() bool {
		n := 0
		for k, e := range w.asks() {
			if strings.HasPrefix(k, gate+" ") && entity.Str(e.Payload, "status") == status {
				got, n = e, n+1
			}
		}
		return n == 1
	})
	return got
}

func (w *firingWorld) gone(fresh bool) {
	w.t.Helper()
	w.until(fresh, 0, "the firing gone", func() bool {
		recs, err := obligation.Records(w.system)
		return err == nil && len(recs) == 0
	})
}

// answerAsk answers an ask over the server's own route, as the tester, and says how it was taken.
func answerAsk(t *testing.T, ts *httptest.Server, id, choice string) int {
	t.Helper()
	resp := postTony(t, ts.URL+answerPath(id), api.Resolve{Choice: choice, By: me})
	defer resp.Body.Close()
	return resp.StatusCode
}

// A rule's gate, walked by the reconciler over the server's docket. The ask is a record as a
// gate's question is today, saying which firing poses it; nobody waits on it in memory; an
// answer over the server's route settles it in one write, and the walk reads the answer: a yes
// runs the action, a no runs onDenied, which reads who refused. Run with one engine, and with a
// new engine at every round.
func TestARealRulesGateIsAskedOnTheDocketAndItsAnswerRead(t *testing.T) {
	for _, c := range []struct {
		choice string
		want   map[string]any
	}{
		{"proceed", map[string]any{"stage": "approved", "approvers": me}},
		{"deny", map[string]any{"stage": "rejected", "approvers": me, "gate": "approval", "by": me, "option": "deny"}},
	} {
		for _, fresh := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a new engine every round: %v", c.choice, fresh), func(t *testing.T) {
				w, ts := gatedWorld(t, askingGates(`[{name: approval, pose: "merge $[subject.name] at $[stage]?", answerers: ["`+me+`"]}]`))
				q := w.ask(fresh, "approval", mirror.QuestionPending)
				recs, _ := obligation.Records(w.system)
				if len(recs) != 1 {
					t.Fatalf("%d firings stand, want one", len(recs))
				}
				p := entity.ToObj(q.Payload)
				for k, want := range map[string]any{"gate": "approval", "subject": `demo.pr."1"`, "pose": "merge 1 at open?",
					mirror.FiringField: recs[0].ID(), "status": mirror.QuestionPending} {
					if p[k] != want {
						t.Errorf("the ask's %s is %v, want %v", k, p[k], want)
					}
				}
				if w.srv.Reg.WaiterCount(q.Ref.Name()) != 0 {
					t.Error("something waits on the ask in memory")
				}
				if got := w.subject("demo.pr.1")["stage"]; got != "open" {
					t.Fatalf("the subject is at %v before the answer", got)
				}
				if code := answerAsk(t, ts, q.Ref.Name(), c.choice); code != http.StatusNoContent {
					t.Fatalf("the answer was taken as %d, want 204", code)
				}
				after := questionDoc(t, w.srv, q.Ref.Name())
				if after["status"] != mirror.QuestionAnswered || after["verdict"] != c.choice || after["by"] != me {
					t.Errorf("the ask after its answer: %v", after)
				}
				if f, _ := after["followed"].(map[string]any); f["verdict"] != c.choice || f["by"] != me {
					t.Errorf("the ask's claim: %v", after["followed"])
				}
				// A second answer is refused and changes nothing; the same again is that answer.
				other := map[string]string{"proceed": "deny", "deny": "proceed"}[c.choice]
				if code := answerAsk(t, ts, q.Ref.Name(), other); code != http.StatusConflict {
					t.Errorf("another answer was taken as %d, want 409", code)
				}
				if got := questionDoc(t, w.srv, q.Ref.Name()); got["verdict"] != c.choice {
					t.Errorf("another answer changed the verdict to %v", got["verdict"])
				}
				w.gone(fresh)
				got := w.subject("demo.pr.1")
				if fmt.Sprint(got) != fmt.Sprint(c.want) {
					t.Errorf("the subject is %v, want %v", got, c.want)
				}
			})
		}
	}
}

// Two gates: both are asked together; one refusal does not end the firing while the other is
// open; and onDenied is told of the first gate that refused in the rule's order, not the first
// to answer.
func TestOnDeniedIsToldOfTheFirstGateInTheRulesOrder(t *testing.T) {
	w, ts := gatedWorld(t, askingGates(`[{name: first, mode: ask, answerers: ["`+me+`"]}, {name: second, mode: ask, answerers: ["`+me+`"]}]`))
	first, second := w.ask(false, "first", mirror.QuestionPending), w.ask(false, "second", mirror.QuestionPending)
	answerAsk(t, ts, second.Ref.Name(), "deny")
	e := w.engine()
	for i := 0; i < 5; i++ {
		if _, err := e.Once(0); err != nil {
			t.Fatal(err)
		}
	}
	if recs, _ := obligation.Records(w.system); len(recs) != 1 || recs[0].At != obligation.Gate {
		t.Fatalf("after one refusal with an ask open, the firing is %v; want it at the gate", recs)
	}
	if got := questionDoc(t, w.srv, first.Ref.Name())["status"]; got != mirror.QuestionPending {
		t.Fatalf("the other ask is %v, want it still pending", got)
	}
	answerAsk(t, ts, first.Ref.Name(), "deny")
	w.gone(false)
	if got := w.subject("demo.pr.1"); got["stage"] != "rejected" || got["gate"] != "first" {
		t.Errorf("the subject is %v, want rejected by the gate first", got)
	}
}

// A subject that stops matching while its ask stands: the ask is withdrawn, saying why, in the
// commit that removes the firing; nothing is written on the subject; and an answer afterwards
// is refused and decides nothing.
func TestAnAskWhoseSubjectLeftIsWithdrawnAndTakesNoAnswer(t *testing.T) {
	w, ts := gatedWorld(t, askingGates(`[{name: approval, mode: ask, answerers: ["`+me+`"]}]`))
	q := w.ask(false, "approval", mirror.QuestionPending)
	if _, _, err := entity.As(w.system, me).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At("stage"), Value: entity.Val("closed")}); err != nil {
		t.Fatal(err)
	}
	w.gone(false)
	got := questionDoc(t, w.srv, q.Ref.Name())
	if got["status"] != mirror.QuestionOrphaned || !strings.Contains(fmt.Sprint(got["why"]), "no longer selects") || got["suspended"] != nil {
		t.Errorf("the ask is %v, want withdrawn for good, saying the rule no longer selects its subject", got)
	}
	if code := answerAsk(t, ts, q.Ref.Name(), "proceed"); code == http.StatusNoContent {
		t.Error("an answer on a withdrawn ask was taken")
	}
	if after := questionDoc(t, w.srv, q.Ref.Name()); after["status"] != mirror.QuestionOrphaned || after["followed"] != nil {
		t.Errorf("the withdrawn ask after an answer: %v", after)
	}
	if got := w.subject("demo.pr.1"); got["stage"] != "closed" {
		t.Errorf("the subject is %v, want it left as it was written", got)
	}
}

// A suspension over a rule whose ask stands: the ask is withdrawn as the suspension's, keeping
// its clock; an answer meanwhile is refused; at the lift it is put again under the same id with
// the time it had left; and its answer then runs the action.
func TestASuspensionWithdrawsAnAskAndTheLiftPutsItAgain(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("a new engine every round: %v", fresh), func(t *testing.T) {
			w, ts := gatedWorld(t, askingGates(`[{name: approval, answerers: ["`+me+`"], deadline: {within: 1h, default: deny}}]`))
			q := w.ask(fresh, "approval", mirror.QuestionPending)
			id := q.Ref.Name()
			var before time.Time
			w.until(fresh, 0, "the ask's clock stamped", func() bool {
				e, _, err := w.system.Get(q.Ref)
				if err != nil {
					t.Fatal(err)
				}
				_, _, at := mirror.DeadlineOf(e.Payload)
				before, _ = time.Parse(time.RFC3339Nano, at)
				return !before.IsZero()
			})
			sus, err := suspend.New("demo", "review", suspend.Every, false)
			if err != nil {
				t.Fatal(err)
			}
			sus.Held = map[string]suspend.Holder{me: {Why: "a test", Rules: []string{suspend.RuleKey("demo", "review")}}}
			entitytest.Set(t, w.system, suspend.Ref(sus.ID()), sus.Payload())
			held := w.ask(fresh, "approval", mirror.QuestionOrphaned)
			if held.Ref.Name() != id || entity.Get(held.Payload, mirror.SuspendedField) == nil {
				t.Fatalf("the ask under the suspension: %v", entity.ToObj(held.Payload))
			}
			if code := answerAsk(t, ts, id, "proceed"); code == http.StatusNoContent {
				t.Error("an answer on an ask withdrawn by a suspension was taken")
			}
			time.Sleep(1100 * time.Millisecond) // so the time left is seen to be carried, to the second
			if _, _, err := w.system.Write(entity.Write{At: suspend.Ref(sus.ID()).At()}); err != nil {
				t.Fatal(err)
			}
			again := w.ask(fresh, "approval", mirror.QuestionPending)
			if again.Ref.Name() != id || entity.Get(again.Payload, mirror.SuspendedField) != nil {
				t.Fatalf("the ask after the lift: %s %v, want %s put again", again.Ref.Name(), entity.ToObj(again.Payload), id)
			}
			_, _, at := mirror.DeadlineOf(again.Payload)
			after, _ := time.Parse(time.RFC3339Nano, at)
			if moved := after.Sub(before); moved < time.Second || moved > 30*time.Second {
				t.Errorf("the clock moved by %v over a suspension of about a second; want it moved by the time suspended", moved)
			}
			if code := answerAsk(t, ts, id, "proceed"); code != http.StatusNoContent {
				t.Fatalf("the answer after the lift was taken as %d", code)
			}
			w.gone(fresh)
			if got := w.subject("demo.pr.1")["stage"]; got != "approved" {
				t.Errorf("the subject is at %v, want approved", got)
			}
		})
	}
}

// An ask's clock settles it where nobody answers: by its default, as the deadline's answer.
func TestAnAsksDeadlineSettlesItByItsDefault(t *testing.T) {
	w, _ := gatedWorld(t, askingGates(`[{name: approval, answerers: ["`+me+`"], deadline: {within: 300ms, default: proceed}}]`))
	q := w.ask(false, "approval", mirror.QuestionPending)
	w.gone(false)
	if got := w.subject("demo.pr.1")["stage"]; got != "approved" {
		t.Errorf("the subject is at %v, want approved by the deadline's default", got)
	}
	if got := questionDoc(t, w.srv, q.Ref.Name()); got["status"] != mirror.QuestionAnswered || got["by"] != task.ByDeadline {
		t.Errorf("the ask: %v, want answered by the deadline", got)
	}
}

// A gate that reads whom it asks from the subject, where the subject names nobody who can be
// asked: the ask is written withdrawn, saying why; the gate comes to no yes and no refusal;
// neither the action nor onDenied runs.
func TestAGateThatCanAskNobodyRunsNothing(t *testing.T) {
	w := newFiringWorld(t)
	if _, _, err := entity.As(w.system, me).Write(entity.Write{At: entity.RefAt("demo", "pr", "1").At(),
		Value: entity.Obj{"stage": "open", "approvers": []any{}}.Payload()}); err != nil {
		t.Fatal(err)
	}
	w.apply("demo", map[string]string{"review": askingGates(`[{name: approval, answerersFrom: approvers}]`)})
	q := w.ask(false, "approval", mirror.QuestionOrphaned)
	if why := entity.Str(q.Payload, "why"); !strings.Contains(why, "names nobody") {
		t.Errorf("the ask says %q, want that the subject names nobody", why)
	}
	w.gone(false)
	if got := w.subject("demo.pr.1")["stage"]; got != "open" {
		t.Errorf("the subject is at %v, want it left open", got)
	}
}

// A firing after an ask has settled asks a new one, under the next number; and what a firing's
// gates passed is read off its own asks: a gate that does not block as passed without asking,
// and the one that asked by the ballot that let it through.
func TestTheNextFiringAsksAgainAndReadsItsOwnAnswers(t *testing.T) {
	w, ts := gatedWorld(t, `condition:
  subject: {path: "demo.pr.*", value: {stage: open}}
gates: [{name: lint, mode: auto}, {name: approval, mode: ask, answerers: ["`+me+`"]}]
action:
  patch: {stage: approved}
  spawn: {script: "sleep 300"}
`)
	first := w.ask(false, "approval", mirror.QuestionPending)
	answerAsk(t, ts, first.Ref.Name(), "proceed")
	var rec obligation.Record
	w.until(false, 0, "the firing's task started", func() bool {
		recs, _ := obligation.Records(w.system)
		if len(recs) == 1 && recs[0].At != obligation.Gate && len(recs[0].Outside) == 1 {
			rec = recs[0]
		}
		return rec.Subject.Name() != ""
	})
	fa := w.engine().Asks.(*firingAsks)
	passed, err := fa.Passed(rec)
	want := []launch.Passed{{Gate: "lint", How: launch.PassedAuto},
		{Gate: "approval", Question: first.Ref.Name(), Choice: "proceed", How: launch.PassedBallots, By: me, Authenticated: "asserted"}}
	if err != nil || fmt.Sprint(passed) != fmt.Sprint(want) {
		t.Errorf("what the firing passed: %v, %v; want %v", passed, err, want)
	}
	if denied, err := fa.Denied(rec); err != nil || denied != nil {
		t.Errorf("what refused the firing: %v, %v; want nothing", denied, err)
	}
	// The same rule and subject again, in another world's terms a later firing: the name its
	// ask would go under now is the next number.
	base, err := fa.rules.AskBase(rec, "approval")
	if err != nil {
		t.Fatal(err)
	}
	if first.Ref.Name() != base {
		t.Errorf("the first ask is %s, want it under %s", first.Ref.Name(), base)
	}
	if next, err := fa.Name(rec, "approval"); err != nil || next != base+"-2" {
		t.Errorf("the next ask would go under %q, %v; want %s-2", next, err, base)
	}
	// The question said what a yes starts: the task the firing went on to start.
	if got := entity.Str(first.Payload, "spawns"); got != rec.Outside[0] {
		t.Errorf("the ask said a yes starts %q, and it started %s", got, rec.Outside[0])
	}
	// Another firing of the same rule and subject, whose ask, the second, was refused: each
	// firing reads its own asks and not the other's.
	other := rec
	other.Matched++
	entitytest.Set(t, w.system, mirror.AskRef(base+"-2"), entity.Obj{"gate": "approval", "status": mirror.QuestionAnswered,
		mirror.FiringField: other.ID(), "followed": entity.Obj{"verdict": "deny", "by": "user:nan@example.com"}}.Payload())
	if passed, err := fa.Passed(rec); err != nil || fmt.Sprint(passed) != fmt.Sprint(want) {
		t.Errorf("what the first firing passed, with another's ask standing: %v, %v", passed, err)
	}
	if denied, err := fa.Denied(rec); err != nil || denied != nil {
		t.Errorf("what refused the first firing, with another's refusal standing: %v, %v", denied, err)
	}
	if passed, err := fa.Passed(other); err != nil || fmt.Sprint(passed) != fmt.Sprint(want[:1]) {
		t.Errorf("what the refused firing passed: %v, %v; want the gate that does not block alone", passed, err)
	}
	if denied, err := fa.Denied(other); err != nil || denied["gate"] != "approval" || denied["by"] != "user:nan@example.com" || denied["option"] != "deny" {
		t.Errorf("what refused the other firing: %v, %v", denied, err)
	}
	// And the name after that: the third while the second stands settled; the second again
	// while it stands open, pending or withdrawn by a suspension; the third once it is
	// withdrawn for good.
	for _, c := range []struct {
		second entity.Obj
		want   string
	}{
		{entity.Obj{"status": mirror.QuestionPending}, base + "-2"},
		{entity.Obj{"status": mirror.QuestionOrphaned, mirror.SuspendedField: true}, base + "-2"},
		{entity.Obj{"status": mirror.QuestionOrphaned}, base + "-3"},
	} {
		if _, _, err := w.system.Write(entity.Write{At: mirror.AskRef(base + "-2").At(), Value: entity.Raw(c.second.Payload())}); err != nil {
			t.Fatal(err)
		}
		if next, err := fa.Name(rec, "approval"); err != nil || next != c.want {
			t.Errorf("with the second ask %v, the next goes under %q, %v; want %s", c.second, next, err, c.want)
		}
	}
	// An ask says whose it is from the write that creates it.
	fresh := rec
	fresh.Matched += 2
	if made, err := fa.Create(nil, fresh, "approval", base+"-9"); err != nil || !made {
		t.Fatalf("creating an ask: %v, %v", made, err)
	}
	if got := questionDoc(t, w.srv, base+"-9"); got[mirror.FiringField] != fresh.ID() || got["status"] != mirror.QuestionPending {
		t.Errorf("the ask as created: %v, want it pending and naming its firing", got)
	}
	if made, err := fa.Create(nil, fresh, "approval", base+"-9"); err != nil || made {
		t.Errorf("creating it again: %v, %v; want nothing made", made, err)
	}
}

// What settling a firing's ask answers, asked directly: an ask that is no firing's is not its
// to settle; a pending one takes the first answer; the same answer again is that answer; another
// is told whose stands; and a withdrawn one has nothing left to decide.
func TestSettlingAFiringsAsk(t *testing.T) {
	w := newFiringWorld(t)
	put := func(id string, rec entity.Obj) {
		t.Helper()
		entitytest.Set(t, w.system, mirror.AskRef(id), rec.Payload())
	}
	put("task-ask", entity.Obj{"status": mirror.QuestionPending})
	put("open", entity.Obj{"status": mirror.QuestionPending, mirror.FiringField: "f"})
	put("withdrawn", entity.Obj{"status": mirror.QuestionOrphaned, mirror.FiringField: "f"})
	yes, no := task.Choose(task.Proceed, me), task.Choose("deny", "user:other@example.com")
	if mine, err := w.srv.settleFiringAsk(w.system, "task-ask", yes); mine || err != nil {
		t.Errorf("an ask no firing poses: mine=%v err=%v", mine, err)
	}
	if mine, err := w.srv.settleFiringAsk(w.system, "never-was", yes); mine || err != nil {
		t.Errorf("an ask that is not there: mine=%v err=%v", mine, err)
	}
	if mine, err := w.srv.settleFiringAsk(w.system, "open", yes); !mine || err != nil {
		t.Errorf("the first answer: mine=%v err=%v", mine, err)
	}
	if mine, err := w.srv.settleFiringAsk(w.system, "open", yes); !mine || err != nil {
		t.Errorf("the same answer again: mine=%v err=%v", mine, err)
	}
	var settling *settlingErr
	if mine, err := w.srv.settleFiringAsk(w.system, "open", no); !mine || !errors.As(err, &settling) || settling.By != me {
		t.Errorf("another answer: mine=%v err=%v, want told that %s's stands", mine, err, me)
	}
	if mine, err := w.srv.settleFiringAsk(w.system, "withdrawn", yes); !mine || !errors.Is(err, task.ErrNoSuchDecision) {
		t.Errorf("an answer on a withdrawn ask: mine=%v err=%v", mine, err)
	}
	if got := questionDoc(t, w.srv, "withdrawn"); got["followed"] != nil || got["status"] != mirror.QuestionOrphaned {
		t.Errorf("the withdrawn ask was changed: %v", got)
	}
}

// viff starting again leaves a firing's ask as it stands: its record waits on it, so nothing
// was lost with the process. (A rule's ask that no record poses is still orphaned, as today.)
func TestAStartLeavesAFiringsAskStanding(t *testing.T) {
	w, ts := gatedWorld(t, askingGates(`[{name: approval, mode: ask, answerers: ["`+me+`"]}]`))
	q := w.ask(false, "approval", mirror.QuestionPending)
	entitytest.Set(t, w.system, mirror.AskRef("old-engine-ask"), entity.Obj{"status": mirror.QuestionPending, "gate": "g"}.Payload())
	w.srv.reconcileQuestions()
	if got := questionDoc(t, w.srv, "old-engine-ask")["status"]; got != mirror.QuestionOrphaned {
		t.Fatalf("a rule's ask nothing waits on is %v after the start, want orphaned as today", got)
	}
	if got := questionDoc(t, w.srv, q.Ref.Name())["status"]; got != mirror.QuestionPending {
		t.Fatalf("the firing's ask is %v after the start, want it still pending", got)
	}
	if code := answerAsk(t, ts, q.Ref.Name(), "proceed"); code != http.StatusNoContent {
		t.Fatalf("its answer was taken as %d", code)
	}
	w.gone(false)
	if got := w.subject("demo.pr.1")["stage"]; got != "approved" {
		t.Errorf("the subject is at %v, want approved", got)
	}
}
