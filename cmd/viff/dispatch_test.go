package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/scott-cotton/cli"
)

// A VERB'S USAGE ERROR SHOWS THE VERB'S USAGE. A collection carries its own Run and finds its
// verbs itself (dispatch), so the error a verb's flags raise used to reach the library at the
// collection, which printed the collection's usage: `viff task run -h` listed what `task` takes
// and none of what `run` does.
func TestAVerbsUsageErrorShowsTheVerbsUsage(t *testing.T) {
	out := &bytes.Buffer{}
	cc := &cli.Context{Out: nopCloser{out}, Err: nopCloser{out}, Go: t.Context()}
	task := taskCmd()
	handled, err := dispatch(task, cc, []string{"run", "-h"})
	if !handled {
		t.Fatal("`run` was not dispatched")
	}
	// What goes up is the exit code alone: a usage error would have the collection's usage
	// printed after the verb's.
	var code cli.ExitCodeErr
	if !errors.As(err, &code) || code != 1 || errors.Is(err, cli.ErrUsage) {
		t.Fatalf("dispatch returned %v, want exit code 1 and no usage error", err)
	}
	got := out.String()
	for _, want := range []string{"synopsis: run a task", "run options:", "-attach", "-converse", `unknown option: "h"`} {
		if !strings.Contains(got, want) {
			t.Errorf("the usage shown does not say %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "commands:") {
		t.Errorf("the usage shown is the collection's, with its verbs:\n%s", got)
	}
}
