package trigger

import (
	"context"
	"sync"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/apply"
	"go.viff.dev/viff/internal/trigger/condition"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/task"
)

// seqEngine records the ids it spawns, in order, and drives them to completion.
func seqEngine(t *testing.T, store entity.Store) (*Engine, func() []string) {
	t.Helper()
	eng := New(store, task.AutoResolver{})
	var mu sync.Mutex
	var ids []string
	eng.SetSpawner(func(id string, spec launch.Spec) task.Handle {
		mu.Lock()
		ids = append(ids, id)
		mu.Unlock()
		return startHookTask(store, id, spec)
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	eng.ObserveScoped(ctx)
	return eng, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), ids...)
	}
}

func seqFacts(t *testing.T, store entity.Store, ref entity.Ref, trig string) entity.Payload {
	t.Helper()
	e, ok, _ := store.Get(ref)
	if !ok {
		return nil
	}
	return entity.Get(entity.Get(entity.Get(e.Payload, apply.ViffRoot), apply.CharterKey), trig)
}

// The elements run IN ORDER, one task at a time, each id naming its position in the
// charter — which is the whole reason a chain is a kpath rather than a label.
func TestSeqRunsInOrder(t *testing.T) {
	store := entitytest.Store(t)
	eng, spawned := seqEngine(t, store)

	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{
			Seq: []action.Action{
				{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "lint $[subject.ref]"}},
				{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "review $[subject.ref]"}},
				{Patch: entity.Obj{"stage": "reviewed"}.Payload()},
			},
		},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}

	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())
	waitField(t, store, prRef("1"), "stage", "reviewed")

	got := spawned()
	want := []string{"review.seq.0@demo.pr.1", "review.seq.1@demo.pr.1"}
	if len(got) != len(want) {
		t.Fatalf("spawned %v; want exactly %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("spawn %d = %q; want %q (order is the point)", i, got[i], want[i])
		}
	}
}

// A set-only element completes immediately — it starts no task, so nothing will ever
// report its completion. Without the advance loop it would stall the sequence forever.
func TestSeqSetOnlyElementDoesNotStall(t *testing.T) {
	store := entitytest.Store(t)
	eng, _ := seqEngine(t, store)
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "marks",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{Seq: []action.Action{
			{Patch: entity.Obj{"a": 1}.Payload()},
			{Patch: entity.Obj{"b": 2}.Payload()},
			{Patch: entity.Obj{"stage": "through"}.Payload()},
		}},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())
	waitField(t, store, prRef("1"), "stage", "through")
}

// The progress facts are the seam between the two axes: a parallel branch is woken by a
// `when`, and a `when` can only match facts. `done` is published rather than derived because
// a match cannot compare `step` against `steps` — it compares a value to a pattern.
func TestSeqPublishesProgress(t *testing.T) {
	store := entitytest.Store(t)
	eng, _ := seqEngine(t, store)
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{Seq: []action.Action{
			{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "one"}},
			{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "two"}},
		}},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())

	waitFor(t, store, prRef("1"), func(p entity.Payload) bool {
		f := entity.Get(entity.Get(entity.Get(p, apply.ViffRoot), apply.CharterKey), "review")
		d := entity.Get(f, apply.SeqDone)
		return d != nil && d.Bool
	}, "viff.review.done latched")

	f := seqFacts(t, store, prRef("1"), "review")
	if got := entity.Get(f, apply.SeqSteps); got == nil || got.Int64 == nil || *got.Int64 != 2 {
		t.Errorf("steps = %v; want 2 (len(seq), known at install)", got)
	}
	if got := entity.Get(f, apply.SeqStep); got == nil || got.Int64 == nil || *got.Int64 != 2 {
		t.Errorf("step = %v; want 2", got)
	}
	if entity.Str(f, apply.SeqShape) == "" {
		t.Error("no shape hash published; a charter edit under a running sequence would go unnoticed")
	}
	// the author's own fields are untouched — the reserved root is a sibling, not a takeover
	if got := entity.Str(mustGet(t, store, prRef("1")), "stage"); got != "open" {
		t.Errorf("subject's own payload disturbed: stage = %q", got)
	}
}

// The carrier's onDone means "after the WHOLE sequence", which is what makes a sequence a unit
// with its own completion rather than a flat list of hooks.
func TestSeqCarrierOnDoneFiresAfterAll(t *testing.T) {
	store := entitytest.Store(t)
	eng, spawned := seqEngine(t, store)
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{
			Seq: []action.Action{
				{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "one"}},
				{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "two"}},
			},
			OnDone: &action.Action{Patch: entity.Obj{"stage": "sequence-done"}.Payload()},
		},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())
	waitField(t, store, prRef("1"), "stage", "sequence-done")

	// and it fired once, after BOTH elements
	if got := spawned(); len(got) != 2 {
		t.Errorf("spawned %v; want exactly the two elements", got)
	}
}

// Fail-stop: an element that fails runs its own off-ramp and the sequence ends there. The
// element after it must never start — a sequence is an order, not a list of attempts.
func TestSeqFailStops(t *testing.T) {
	store := entitytest.Store(t)
	eng, spawned := seqEngine(t, store)
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{
			Seq: []action.Action{
				{
					Spawn:    &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "this will fail"},
					OnFailed: &action.Action{Patch: entity.Obj{"stage": "rejected"}.Payload()},
				},
				{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "must not run"}},
			},
			OnDone: &action.Action{Patch: entity.Obj{"stage": "must-not-reach"}.Payload()},
		},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())
	waitField(t, store, prRef("1"), "stage", "rejected")

	for _, id := range spawned() {
		if id == "review.seq.1@demo.pr.1" {
			t.Error("the element after a failure ran; a sequence is fail-stop")
		}
	}
	if got := entity.Str(mustGet(t, store, prRef("1")), "stage"); got == "must-not-reach" {
		t.Error("the carrier's onDone fired though the sequence never completed")
	}
}

// Overlap is prevented by an atomic CLAIM, not by a predicate over facts. That distinction is
// what this pins: the claim is taken in the store, so two firings racing through
// `go e.fire(...)` cannot both win it — and it covers the window BETWEEN elements, where no
// task is live and a registry-based check had nothing to say.
func TestSeqClaimExcludesOverlap(t *testing.T) {
	store := entitytest.Store(t)
	eng, _ := seqEngine(t, store)
	ref := prRef("1")

	if !eng.claims.Take("review", ref, nil) {
		t.Fatal("first claim lost; nothing else holds it")
	}
	if eng.claims.Take("review", ref, nil) {
		t.Error("a second claim on a held run won — overlap is possible")
	}
	// a different subject is a different run
	if !eng.claims.Take("review", prRef("2"), nil) {
		t.Error("a claim on another subject was refused")
	}
	eng.claims.Release("review", ref)
	if !eng.claims.Take("review", ref, nil) {
		t.Error("the claim was not released when the run ended")
	}
}

// The claim lives under `task`, which the engine holds out of the default match set — so taking one cannot wake the trigger that took it. Machinery must not be reactive
// fuel; this is the same guard reflected tasks already ride.
func TestSeqClaimIsNotReactiveFuel(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, task.AutoResolver{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	eng.Start(ctx) // root dispatch, so a bare `{}` match is installable at all
	// A `when` of {} matches every change it is ALLOWED to — it names no path, so the guard
	// is what decides. The subject is one named entity, since the question here is only whether
	// a claim write wakes anything at all.
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "watchall",
		Condition: condition.Condition{Subject: mm(`demo.pr."1"`), When: match.MatchWhen(match.Match{})},
		Action:    action.Action{Patch: entity.Obj{"seen": true}.Payload()},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	eng.claims.Take("review", prRef("1"), nil)
	time.Sleep(150 * time.Millisecond) // give a dispatch, if one were coming, time to arrive
	// the claim entity exists…
	if _, ok, _ := store.Get(mirror.ClaimRef(ids.SpawnID("", "review", prRef("1")))); !ok {
		t.Fatal("claim not written")
	}
	// …and nothing reacted to it
	if f := eng.Fired(); f != 0 {
		t.Errorf("a trigger fired on a claim write (fired=%d); machinery ignited on its own machinery", f)
	}
}

// Repeating is a separate question from overlapping, and now a separate mechanism: `done`
// says a sequence at this shape already finished. Editing the sequence changes the shape and
// frees it.
func TestSeqDoneIsARepeatPolicy(t *testing.T) {
	store := entitytest.Store(t)
	eng, _ := seqEngine(t, store)
	ref := prRef("1")
	tr := rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{Seq: []action.Action{
			{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "one"}},
			{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "two"}},
		}, OnDone: &action.Action{Patch: entity.Obj{"stage": "done"}.Payload()}},
	}
	if err := eng.AddTrigger(tr); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	shape := apply.SeqShapeHash(tr.Action.Seq)

	if eng.apply.SeqConcluded("review", ref, shape) {
		t.Error("an untouched subject reads as already done")
	}
	if err := eng.writer.PatchSubject("review", 0, ref, ref, entity.Obj{
		apply.ViffRoot: entity.Obj{apply.CharterKey: entity.Obj{"review": entity.Obj{apply.SeqStep: 2, apply.SeqDone: true, apply.SeqShape: shape}}},
	}.Payload()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if !eng.apply.SeqConcluded("review", ref, shape) {
		t.Error("a completed sequence does not read as done")
	}
	if eng.apply.SeqConcluded("review", ref, "a-different-shape") {
		t.Error("a completed run still settles a DIFFERENT sequence; an edit should free it")
	}
}

// A run that STOPPED is as concluded as one that finished, and it says so in the store.
//
// A stopped run is kept from running again by its recorded conclusion and not by its claim.
// What is pinned here is the pair: the claim comes BACK, and the sequence still does not re-run.
func TestSeqStoppedRunReleasesItsClaim(t *testing.T) {
	store := entitytest.Store(t)
	eng, spawned := seqEngine(t, store)
	ref := prRef("1")
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action: action.Action{Seq: []action.Action{
			{
				Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "this will fail"},
				// An off-ramp that does NOT advance the subject, so nothing but the run's own
				// record can be what stops it running again.
				OnFailed: &action.Action{Patch: entity.Obj{"note": "failed"}.Payload()},
			},
			{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "must not run"}},
		}},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	entitytest.Set(t, store, ref, entity.Obj{"stage": "open"}.Payload())
	waitField(t, store, ref, "note", "failed")

	// The claim is back. It is a MECHANISM for exclusion, and there is nothing left to exclude.
	// Every later firing on the subject (the off-ramp's own writes fire it) takes the claim for
	// the moment it decides under it, as startSeq must, and gives it back; so it is free at some
	// instant rather than stably free, and what a leak looks like is a claim that never is.
	claim := mirror.ClaimRef(ids.SpawnID("", "review", ref))
	held := true
	for range 100 {
		if _, held, _ = store.Get(claim); !held {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if held {
		t.Errorf("%s is still held after the run stopped: fail-stop by leak, and the next "+
			"restart would free it", claim)
	}
	// And the conclusion is a FACT, which is what stops the re-run now.
	if got := entity.Str(seqFacts(t, store, ref, "review"), apply.SeqEnded); got != string(task.Failed) {
		t.Errorf("@sys.charter.review.%s = %q, want %q", apply.SeqEnded, got, task.Failed)
	}

	// Stir the subject: it still matches, the claim is free, and it must still not re-run.
	before := len(spawned())
	entitytest.Set(t, store, ref, entity.Obj{"stage": "open", "n": 1}.Payload())
	time.Sleep(300 * time.Millisecond)
	if now := spawned(); len(now) != before {
		t.Errorf("a stopped sequence ran again: %v", now)
	}
	// Editing the sequence is the one thing that frees it — the same escape hatch a completed
	// run has, and the only one that does not involve restarting anything.
	if eng.apply.SeqConcluded("review", ref, "a-different-shape") {
		t.Error("a stopped run still settles a DIFFERENT sequence")
	}
}

// Two triggers sequencing the same subject keep their own progress: the reserved root is
// per-trigger, and a patch merges rather than replacing the key it touches. This is the case
// that made `patch` a prerequisite for `seq`.
func TestSeqProgressPerTriggerDoesNotClobber(t *testing.T) {
	store := entitytest.Store(t)
	eng, _ := seqEngine(t, store)
	for _, name := range []string{"alpha", "beta"} {
		if err := eng.AddTrigger(rules.Trigger{
			Name:      name,
			Condition: condition.Condition{Subject: prSubject("open")},
			Action:    action.Action{Seq: []action.Action{{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "work"}}}},
		}); err != nil {
			t.Fatalf("AddTrigger %s: %v", name, err)
		}
	}
	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())

	waitFor(t, store, prRef("1"), func(p entity.Payload) bool {
		v := entity.Get(entity.Get(p, apply.ViffRoot), apply.CharterKey)
		for _, n := range []string{"alpha", "beta"} {
			d := entity.Get(entity.Get(v, n), apply.SeqDone)
			if d == nil || !d.Bool {
				return false
			}
		}
		return true
	}, "both triggers' sequences finished, both recorded")
}

// navigate is what makes a chain a lookup key into the charter rather than a label — the
// property both sequence-advance and (later) finding a resumed task's hooks rest on.
func TestNavigate(t *testing.T) {
	tr := rules.Trigger{
		Name: "review",
		Action: action.Action{
			Seq: []action.Action{
				{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "zero"}},
				{
					Spawn:    &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "one"},
					OnFailed: &action.Action{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "one-failed"}},
				},
			},
			OnDone: &action.Action{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "after"}},
		},
	}
	for chain, want := range map[string]string{
		"review":                 "",
		"review.seq[0]":          "zero",
		"review.seq[1]":          "one",
		"review.seq[1].onFailed": "one-failed",
		"review.onDone":          "after",
	} {
		got, ok := rules.Navigate(tr, chain)
		if !ok {
			t.Errorf("navigate(%q) failed", chain)
			continue
		}
		if want == "" {
			continue // the root action itself has no spawn here
		}
		if got.Spawn == nil || got.Spawn.Prompt != want {
			t.Errorf("navigate(%q) = %+v; want the action spawning %q", chain, got.Spawn, want)
		}
	}
	for _, bad := range []string{
		"other.seq[0]",       // a different trigger
		"review.seq[9]",      // past the end — a charter that shrank under a live chain
		"review.seq",         // the list, not an element
		"review.onCancelled", // a hook that is not declared
		"review[0]",          // an index with no seq before it
	} {
		if _, ok := rules.Navigate(tr, bad); ok {
			t.Errorf("navigate(%q) resolved; want a miss", bad)
		}
	}
}

// The two chain renderings round-trip. The id form exists because brackets are shell-hostile,
// and it is lossless only because Action's field set is closed: a numeric segment is an index
// exactly where `seq` precedes it.
func TestChainRenderingsRoundTrip(t *testing.T) {
	for _, canonical := range []string{
		"review",
		"review.onDone",
		"review.seq[0]",
		"review.seq[12].onFailed",
		"review.onDone.onFailed",
	} {
		id := ids.ChainID(canonical)
		if back := ids.ChainKPath(id); back != canonical {
			t.Errorf("chainKPath(chainID(%q)) = %q", canonical, back)
		}
		if got := seqChainSegments(id); got {
			t.Logf("%s -> %s", canonical, id)
		}
	}
	// the id form is paste-safe, which is the reason it exists at all
	const globs = `*?[]{}()~!$&;'"<>|`
	for _, canonical := range []string{"review.seq[0]", "review.seq[12].onFailed"} {
		id := ids.ChainID(canonical)
		for _, r := range globs {
			if containsRune(id, r) {
				t.Errorf("id %q carries %q, which a shell reads as punctuation", id, r)
			}
		}
	}
}

// seqIndexOf reads an element chain back into (carrier, index) — the step completion needs to
// know which sequence it belonged to and how far along it was.
func TestSeqIndexOf(t *testing.T) {
	if c, i, ok := ids.SeqIndexOf("review.seq[2]"); !ok || c != "review" || i != 2 {
		t.Errorf(`seqIndexOf("review.seq[2]") = (%q, %d, %v)`, c, i, ok)
	}
	if c, i, ok := ids.SeqIndexOf("review.onDone.seq[0]"); !ok || c != "review.onDone" || i != 0 {
		t.Errorf(`nested carrier = (%q, %d, %v)`, c, i, ok)
	}
	for _, bad := range []string{"review", "review.onDone", "review.seq"} {
		if _, _, ok := ids.SeqIndexOf(bad); ok {
			t.Errorf("seqIndexOf(%q) claimed an element", bad)
		}
	}
}

// The install-time rules, each with the reason it exists.
func TestSeqValidation(t *testing.T) {
	eng := New(entitytest.Store(t), task.AutoResolver{})
	// A subject the action can advance past: these cases are about seq validation, and a
	// charter that would re-spawn forever is a poor example to make them from.
	cond := condition.Condition{Subject: match.Match{"path": pathOf("demo", "pr", "*"),
		"value": map[string]any{"stage": "open"}}}
	cases := []struct {
		name string
		act  action.Action
	}{
		{"spawn and seq together", action.Action{
			Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "x"},
			Seq:   []action.Action{{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "y"}}},
		}},
		{"onDone on a non-last element", action.Action{Seq: []action.Action{
			{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "x"}, OnDone: &action.Action{Patch: entity.Obj{"a": 1}.Payload()}},
			{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "y"}},
		}}},
		{"nested seq via an element", action.Action{Seq: []action.Action{
			{Seq: []action.Action{{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "inner"}}}},
		}}},
		{"nested seq via an element's hook", action.Action{Seq: []action.Action{
			{
				Spawn:    &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "x"},
				OnFailed: &action.Action{Seq: []action.Action{{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "inner"}}}},
			},
		}}},
	}
	for i, c := range cases {
		err := eng.AddTrigger(rules.Trigger{Name: "t" + string(rune('a'+i)), Condition: cond, Action: c.act})
		if err == nil {
			t.Errorf("%s: installed; want rejection", c.name)
		}
	}
	// and a hook on a seq-carrying action is fine — a sequence is something that completes
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "ok",
		Condition: cond,
		Action: action.Action{
			Seq:    []action.Action{{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "x"}}},
			OnDone: &action.Action{Patch: entity.Obj{"stage": "done"}.Payload()},
		},
	}); err != nil {
		t.Errorf("onDone with a seq and no spawn was rejected: %v", err)
	}
}

// The mirror publishes the CANONICAL chain, so a reader (and the flow tree) sees the kpath
// rather than the id's flattened rendering.
func TestSeqMirrorsCanonicalChain(t *testing.T) {
	store := entitytest.Store(t)
	eng, _ := seqEngine(t, store)
	if err := eng.AddTrigger(rules.Trigger{
		Name:      "review",
		Condition: condition.Condition{Subject: prSubject("open")},
		Action:    action.Action{Seq: []action.Action{{Spawn: &launch.Spec{Agent: &runner.Agent{Name: "viff"}, Prompt: "work"}}}},
	}); err != nil {
		t.Fatalf("AddTrigger: %v", err)
	}
	entitytest.Set(t, store, prRef("1"), entity.Obj{"stage": "open"}.Payload())

	ref := mirror.Ref("review.seq.0@demo.pr.1")
	waitFor(t, store, ref, func(p entity.Payload) bool {
		return entity.Str(p, "chain") == "review.seq[0]"
	}, `task entity carries chain "review.seq[0]"`)
}

func containsRune(s string, r rune) bool {
	for _, c := range s {
		if c == r {
			return true
		}
	}
	return false
}

func seqChainSegments(string) bool { return false }
