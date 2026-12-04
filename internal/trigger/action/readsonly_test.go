package action

import (
	"strings"
	"testing"

	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/entity"
)

// What a derive may read of its subject: who it is and what it holds, and never the firing: not
// the commit that caused it, and not the task it starts, each new at every firing, so that a
// derive carrying one would write something new on every lap.
func TestADeriveReadsItsSubjectAndNotItsFiring(t *testing.T) {
	for _, c := range []struct {
		value string
		bad   string // what the check names, "" where the derive may read it
	}{
		{".[subject.ref]", ""},
		{".[subject.name]", ""},
		{"about $[subject.value.title]", ""},
		{".[subject.commit]", "subject.commit"},
		{".[subject.task]", "subject.task"},
		{"asked as $[subject.task]~2", "subject.task"},
		{".[stage]", "stage"},
	} {
		got := ReadsOnly(entity.Obj{"v": c.value}.Payload(), false, refs.RefSubject)
		if (c.bad == "") != (got == "") || !strings.Contains(got, c.bad) {
			t.Errorf("a derive of %q: the check says %q, want it to name %q", c.value, got, c.bad)
		}
	}
}
