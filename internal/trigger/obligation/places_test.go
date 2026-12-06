package obligation

import (
	"slices"
	"testing"

	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
)

// A firing's key says its record again: the rule revision and the subject it is made from come
// back as they went in, for a subject in the world's half and one in viff's own, and for a
// name with a dot in it.
func TestAKeySaysItsFiring(t *testing.T) {
	for _, subject := range []entity.Ref{
		entity.RefAt("demo", "pr", "1"),
		entity.RefAt("demo", "v1.2", "a b"),
		entity.ViffRef("task", "instance", "review@demo.pr.1@12.4480"),
	} {
		r := Record{Rev: queue.Rev{At: "repos.viff.drift", Rule: "review", N: 12}, Subject: subject, Matched: 4480}
		k := keyOf(r)
		got, ok := subjectOf(k)
		if !ok || got != subject || !slices.Equal(got.Segs(), subject.Segs()) {
			t.Errorf("the subject %v comes back from its key as %v, %v", subject.Segs(), got.Segs(), ok)
		}
		if revOf(k) != r.Rev {
			t.Errorf("the revision %v comes back as %v", r.Rev, revOf(k))
		}
	}
}
