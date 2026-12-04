package viffd

import (
	"fmt"
	"testing"

	"go.viff.dev/viff/internal/lp"
	"go.viff.dev/viff/internal/trigger/design/kind"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/suspend"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// The flows listing is a function of the records that stand. So it is asked of every state
// the model of a firing can come to, with the records written as that state says and no
// engine running: nothing here waits for anything.
//
// What the model says the listing shows: a row for the task of a firing that is at an action
// and names one, held by a suspension exactly where one covers the firing; and no row else.
func TestTheFlowsListingAtEveryStateOfTheModel(t *testing.T) {
	type seen struct {
		rec, action, named, susp bool
	}
	states := map[seen]bool{}
	for _, s := range lp.Explore(kind.Model()).Reached() {
		states[seen{s.Rec, s.At == kind.Action, s.Out != kind.None, s.Susp}] = true
	}
	// No loop: the store, and the server's views over it.
	srv := NewWithStore(entitytest.Store(t), WithReconciler())
	system := entity.As(srv.Store, entity.SystemDefault)
	rev := queue.Rev{At: "demo", Rule: "long", N: 1}
	subject := entity.RefAt("demo", "pr", "1")
	sus, err := suspend.New("demo", "long", suspend.Every, false)
	if err != nil {
		t.Fatal(err)
	}
	sus.Held = map[string]suspend.Holder{"user:" + ali: {Why: "a test", Rules: []string{suspend.RuleKey(rev.At, rev.Rule)}}}
	every, err := selectionOf(api.FlowSelect{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for st := range states {
		r := obligation.Record{Rev: rev, Subject: subject, Matched: 7, At: obligation.Gate, Holding: true}
		if st.action {
			r.At = ""
		}
		if st.named {
			r.Outside = []string{r.TaskID()}
		}
		// A write is laid over what stands, so the record is removed first.
		if _, _, err := system.Write(entity.Write{At: r.Ref().At(), Value: entity.Removed()}); err != nil {
			t.Fatal(err)
		}
		if st.rec {
			if _, _, err := system.Write(entity.Write{At: r.Ref().At(), Value: obligation.Payload(r)}); err != nil {
				t.Fatal(err)
			}
		}
		if st.susp {
			srv.susp.Put(sus)
		} else {
			srv.susp.Lift(sus.ID())
		}
		rows, err := srv.firingFlows(every, "")
		if err != nil {
			t.Fatal(err)
		}
		n++
		want := 0
		if st.rec && st.action && st.named {
			want = 1
		}
		if len(rows) != want {
			t.Errorf("%+v: %d rows, want %d: %+v", st, len(rows), want, rows)
			continue
		}
		if want == 1 {
			got := rows[0]
			held := len(got.HeldBy) == 1 && got.HeldBy[0] == sus.ID()
			if got.Task != r.TaskID() || got.Charter != "demo:long" || got.Subject != subject.String() || held != st.susp || (!st.susp && len(got.HeldBy) != 0) {
				t.Errorf("%+v: the row %+v", st, got)
			}
		}
	}
	t.Log(fmt.Sprintf("%d states of the model, as the listing can tell them apart", n))
}
