package io_test

import (
	"context"
	"testing"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	viffio "go.viff.dev/viff/pkg/io"
)

// oneAnswer is a source that answers with one reflection.
type oneAnswer struct {
	root string
	rn   viffio.Reflection
}

func (o oneAnswer) Root() string { return o.root }
func (o oneAnswer) Reflect(context.Context, entity.Ref) (viffio.Reflection, error) {
	return o.rn, nil
}

// A source is the single writer of what it reflects, and not of `@sys` on it: that key is the
// one part of an entity that is not its author's (entity.ReservedRoot). A rule keeps its
// bookkeeping about a subject there, and a pass that reflects the subject again, changed or
// not, leaves it standing.
func TestAReflectionLeavesTheReservedPartStanding(t *testing.T) {
	s := entitytest.Store(t)
	ref := entity.RefAt("demo", "pr", "7")
	var first viffio.Reflection
	first.Add(ref, entity.Obj{"stage": "open", "draft": true})
	if err := viffio.NewReflector(oneAnswer{"demo", first}, s, 0).Reconcile(context.Background(), entity.Ref{}); err != nil {
		t.Fatal(err)
	}
	mark := entity.Obj{entity.ReservedRoot: entity.Obj{"charter": entity.Obj{"review": entity.Obj{"made": "f1"}}}}
	if _, _, err := s.Write(entity.Write{At: ref.At(), Value: mark.Payload()}); err != nil {
		t.Fatal(err)
	}
	made := func() bool {
		e, ok, err := s.Get(ref)
		if err != nil || !ok {
			t.Fatalf("get: %v %v", ok, err)
		}
		p := e.Payload
		for _, k := range []string{entity.ReservedRoot, "charter", "review", "made"} {
			p = entity.Get(p, k)
		}
		return p != nil
	}
	for _, c := range []struct {
		why string
		p   entity.Obj
	}{
		{"unchanged", entity.Obj{"stage": "open", "draft": true}},
		{"changed, with a field gone", entity.Obj{"stage": "merged"}},
	} {
		var rn viffio.Reflection
		rn.Add(ref, c.p)
		wrote := -1
		rf := viffio.NewReflector(oneAnswer{"demo", rn}, s, 0).OnPass(func(p viffio.Pass) { wrote = p.Wrote })
		if err := rf.Reconcile(context.Background(), entity.Ref{}); err != nil {
			t.Fatal(err)
		}
		if !made() {
			t.Errorf("%s: the pass removed what stood under %s", c.why, entity.ReservedRoot)
		}
		if c.why == "unchanged" && wrote != 0 {
			t.Errorf("unchanged: the pass wrote %d, want 0: what stands under %s is not a difference", wrote, entity.ReservedRoot)
		}
	}
	e, _, _ := s.Get(ref)
	if entity.Get(e.Payload, "draft") != nil || entity.Str(e.Payload, "stage") != "merged" {
		t.Errorf("the source's own fields were not replaced: %v", entity.ToObj(e.Payload))
	}
}
