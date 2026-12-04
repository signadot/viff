package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What an install has to say is printed to whoever ran it, under the line that says what was
// installed: a rule that is legal and asks its question again. A rule naming a stratum that is
// not there is not held for it: the request is refused, naming the rule and the stratum, and
// nothing of the file is installed.
func TestCharterAddPrintsWhatTheInstallHasToSay(t *testing.T) {
	serve(t)
	asks := `- name: asks-again
  condition:
    subject: {path: "demo.task.*", value: {stage: open}}
  gates:
  - {name: approval, mode: ask}
  action:
    patch: {stage: reviewed}
`
	waits := `- name: waits
  stratum: sdcl
  condition:
    subject: {path: "demo.pr.*", value: {stage: open}}
  action:
    patch: {stage: reviewed}
`
	f := filepath.Join(t.TempDir(), "charter.tony")
	if err := os.WriteFile(f, []byte(waits+asks), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := runCLI(t, "charter", "-a", "-f", f)
	if err == nil || !strings.Contains(err.Error(), "rule waits cannot stand: sdcl") || !strings.Contains(err.Error(), "nothing was installed") {
		t.Fatalf("a rule naming a stratum that is not there = %v, want a refusal naming the rule and the stratum", err)
	}
	if out, _ := runCLI(t, "charter"); strings.Contains(out, "asks-again") {
		t.Fatalf("the rule beside the refused one was installed:\n%s", out)
	}
	if err := os.WriteFile(f, []byte(asks), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "charter", "-a", "-f", f)
	if err != nil {
		t.Fatalf("charter -a: %v\n%s", err, out)
	}
	for _, want := range []string{
		"baseline: installed 1 trigger(s)",
		"note: rule asks-again: gate \"approval\" blocks",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the install did not say %q:\n%s", want, out)
		}
	}
}

// A CHARTER WITH A TTL SAYS WHEN IT GOES: the install says the instant, and the listing writes
// the ttl in the file, which installs back as written, and the instant on stderr, beside it.
func TestACharterWithATTLSaysWhenItGoes(t *testing.T) {
	serve(t)
	f := filepath.Join(t.TempDir(), "charter.tony")
	if err := os.WriteFile(f, []byte(`at: demo.watch
ttl: 72h
rules:
- name: look
  condition:
    subject: {path: "demo.watch.pr.*", value: {stage: open}}
  action:
    patch: {stage: seen}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "charter", "-a", "-f", f)
	if err != nil || !strings.Contains(out, "ttl: it is removed at ") {
		t.Fatalf("charter -a (%v) did not say when it goes:\n%s", err, out)
	}
	out, errOut, err := runCLIStreams(t, "charter", "demo", "watch")
	if err != nil || !strings.Contains(out, "ttl: 72h") || strings.Contains(out, "expires") {
		t.Fatalf("the file (%v) is not the ttl as written:\n%s", err, out)
	}
	if !strings.Contains(errOut, "note: demo watch: its ttl ends at ") {
		t.Errorf("the listing does not say when it goes:\n%s", errOut)
	}
	back := filepath.Join(t.TempDir(), "back.tony")
	if err := os.WriteFile(back, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	if again, err := runCLI(t, "charter", "-a", "-f", back); err != nil || !strings.Contains(again, "ttl: it is removed at ") {
		t.Errorf("the file read back did not install as it was (%v):\n%s", err, again)
	}
}
