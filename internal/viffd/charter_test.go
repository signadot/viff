package viffd

import (
	"testing"
	"time"

	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/condition"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// matchAt is a match over the nodes at a kinded path, narrowed by a payload predicate when value
// is non-nil — the Go spelling of `{path: "demo.pr.*", value: {stage: open}}`.
func matchAt(path string, value map[string]any) match.Match {
	m, err := match.ParseExpr(path)
	if err != nil {
		panic(err)
	}
	if value != nil {
		m["value"] = value
	}
	return m
}

// A restart comes back running the charter it went down with. Start reinstalls the rules
// standing in the viff instance, so the second server observes what the first was told to.
//
// Two servers over ONE logd is the restart: the first one's memory is gone, and only what
// the store holds crosses the gap.
func TestStartRestoresTheCharter(t *testing.T) {
	addr := entitytest.Addr(t)
	first := serverWith(t, runnerdtest.Scripted, entitytest.StoreAt(t, addr))
	if err := first.Eng.AddTrigger(rules.Trigger{
		Name: "review",
		Condition: condition.Condition{
			Subject: matchAt("demo.pr.*", map[string]any{"stage": "open"}),
		},
		Action: action.Action{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}

	store := entitytest.StoreAt(t, addr)
	second := serverWith(t, runnerdtest.Scripted, store)
	second.Start(t.Context())

	if got := userRules(second.Eng); len(got) != 1 || got[0].Name != "review" {
		t.Fatalf("charter after restart = %v; want the rule the first server was given", got)
	}
	// And it is a live rule, not just a listed one: the restored charter observes.
	ref := entity.RefAt("demo", "pr", "1")
	entitytest.Set(t, store, ref, entity.Obj{"stage": "open"}.Payload())
	deadline := time.After(2 * time.Second)
	for {
		if e, ok, _ := store.Get(ref); ok && entity.Str(e.Payload, "stage") == "reviewed" {
			return
		}
		select {
		case <-deadline:
			e, _, _ := store.Get(ref)
			t.Fatalf("%s did not advance after the restart; have %v", ref, e.Payload)
		case <-time.After(5 * time.Millisecond):
		}
	}
}
