package mirror

import (
	"strconv"
	"strings"

	"go.viff.dev/viff/pkg/task"
)

// A TASK'S QUESTION IS THE ASKING: its run and its number (signadot/viff#22).
//
// A runner mints a task's question `<task>~<n>` from a counter that starts at one every launch,
// and a task id names the work, not the run, so a rule firing again about the same subject asks
// `<task>~2` again. On the docket that is a new question, and it gets an id of its own:
// `<task>~r<run>.<n>`, where `<run>` is the occurrence the task's record stands at (RunRef) and
// `<n>` is whatever the runner minted after its `~` — `2`, `d3`, `t5`, or a call_agent child's
// `1~2`.
//
// The run sits INSIDE the `~` segment, after the first `~`, so every owner cut, which cuts at the
// first `~`, still finds the task, and nothing an asker mints is mistaken for it: no runner's
// suffix, nor a rule gate's hex hash, starts with `r`, digits and a dot.
//
// The mirror qualifies an id where a frame names a question (Reflect), viffd where it serves a
// task's stream; everything that faces the runner strips it (RunnerID), and the runners never
// see a run. A reader that wants the run reads the record's `from.run` (RunFrom), never the id.

// QualifyID is a runner's question id as the docket spells it: `r<run>.` inserted right after the
// first `~`. An id with no `~`, or a run of 0, is returned as it is.
func QualifyID(id string, run int64) string {
	if run == 0 {
		return id
	}
	owner, rest, ok := strings.Cut(id, task.GateSep)
	if !ok {
		return id
	}
	return owner + task.GateSep + "r" + strconv.FormatInt(run, 10) + "." + rest
}

// RunnerID is a docket's question id as the runner holding it spells it: the `r<digits>.` that
// stands right after the first `~` removed. Any other id is returned as it is.
func RunnerID(id string) string {
	owner, rest, ok := strings.Cut(id, task.GateSep)
	if !ok || !strings.HasPrefix(rest, "r") {
		return id
	}
	digits, after, ok := strings.Cut(rest[1:], ".")
	if !ok || digits == "" {
		return id
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return id
		}
	}
	return owner + task.GateSep + after
}
