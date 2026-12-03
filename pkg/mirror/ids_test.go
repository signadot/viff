package mirror

import (
	"strings"
	"testing"
)

// TestQuestionIDsRoundTripThroughTheirRun: the docket's spelling of a question carries its run
// right after the first `~`, and stripping it gives back what the asker minted, whatever that
// was — a task's `~2`, a supervisor's `~d3`, a turn's `~t5`, a call_agent child's `~1~2`, a rule
// gate's `~<hash>` — so the runner holding it is handed exactly the id it raised.
func TestQuestionIDsRoundTripThroughTheirRun(t *testing.T) {
	for _, id := range []string{
		"t~2", "t~d3", "t~t5", "p.agent~1~2",
		"mirror.trigger.r.g~a1b2c3d4", "mirror.trigger.r.g~a1b2c3d4-2",
	} {
		owner, rest, _ := strings.Cut(id, "~")
		q := QualifyID(id, 4821)
		if want := owner + "~r4821." + rest; q != want {
			t.Errorf("QualifyID(%q, 4821) = %q, want %q", id, q, want)
		}
		if got := RunnerID(q); got != id {
			t.Errorf("RunnerID(%q) = %q, want %q", q, got, id)
		}
		if got := RunnerID(id); got != id {
			t.Errorf("RunnerID(%q) = %q: an id the mirror never qualified must come back as it is", id, got)
		}
		if got := QualifyID(id, 0); got != id {
			t.Errorf("QualifyID(%q, 0) = %q: a run of 0 qualifies nothing", id, got)
		}
	}
	if got := QualifyID("no-tilde", 4821); got != "no-tilde" {
		t.Errorf("QualifyID(no-tilde) = %q: an id with no `~` is no task's question", got)
	}
	for _, id := range []string{"t~r.2", "t~rx.2", "t~r12", "t~r1a.2"} {
		if got := RunnerID(id); got != id {
			t.Errorf("RunnerID(%q) = %q: only `r<digits>.` is a run", id, got)
		}
	}
}
