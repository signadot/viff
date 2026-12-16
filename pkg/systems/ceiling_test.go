package systems

import (
	"slices"
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony/encode"
	"github.com/signadot/tony-format/go-tony/gomap"
	"github.com/signadot/tony-format/go-tony/ir"
	"github.com/signadot/tony-format/go-tony/parse"
)

func readCeiling(t *testing.T, text string) Ceiling {
	t.Helper()
	node, err := parse.Parse([]byte(text))
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	var c Ceiling
	if err := gomap.FromTonyIR(node, &c); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return c
}

const gitCeiling = `
- repo: !or [!regexp "^github\\.com/signadot/", github.com/acme/app]
  fetch: {}
  push:
  - {ref: !regexp "^refs/heads/viff/"}
  - {ref: !glob "refs/heads/release/*", force: false}
- repo: github.com/viff/viff
  fetch: {}
  push: {ref: refs/heads/main}
`

// A CEILING READS AS A CONFIG WRITES IT, an attribute as a pattern, alternatives as `!or`, and is
// checked against its document.
func TestACeilingReadsAndIsChecked(t *testing.T) {
	c := readCeiling(t, gitCeiling)
	if err := c.Check("git"); err != nil {
		t.Fatal(err)
	}
	if len(c) != 2 || len(c[0].Attributes["repo"].Values) != 2 || c[1].Attributes["repo"].String != "github.com/viff/viff" {
		t.Fatalf("read as %+v", c)
	}
	back := encode.MustString(c.Node())
	if !strings.Contains(back, "repo: github.com/viff/viff") || !strings.Contains(back, "!or") {
		t.Errorf("written back as:\n%s", back)
	}
	for text, want := range map[string]string{
		`{repo: x/y, fetch: {}, branch: main}`:              `no attribute or verb "branch"`,
		`{repo: [], fetch: {}}`:                             "an empty list allows nothing",
		`{repo: !glob "github.com/a/*", push: []}`:          "an empty list allows nothing",
		`{repo: !glob "github.com/a/*", fetch: main}`:       "a verb takes a shape",
		`{repo: !glob "github.com/a/*", push: {ref: main}}`: "push[0].ref",
		`{repo: "$[subject.ref]", fetch: {}}`:               "binds nothing",
		`{repo: [acme/app, acme/docs], fetch: {}}`:          "alternatives are written `!or",
		`{repo: "signadot/**", fetch: {}}`:                  "!regexp",
	} {
		if err := readCeiling(t, text).Check("git"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want it refused saying %q", text, err, want)
		}
	}
	if err := readCeiling(t, `{mode: !or [none, allow], tcp-client: [{host: !glob "*.github.com"}]}`).Check("network"); err != nil {
		t.Errorf("a network ceiling: %v", err)
	}
	if err := readCeiling(t, `{mode: !or [none, sometimes]}`).Check("network"); err == nil {
		t.Error("a mode the document has not")
	}
}

// AN ENVIRONMENT'S BLOCK IS WITHIN THE CEILING when one ceiling block holds it whole: its
// attributes within the patterns, its verbs given, each shape within one of the ceiling's, field
// by field; a shape leaving open a field the ceiling names is beyond it. The block is bound, so a
// `$` in a value is part of it: install stands a charter's `$` in before it checks.
func TestABlockIsWithinTheCeiling(t *testing.T) {
	c := readCeiling(t, gitCeiling)
	block := func(text string) Block {
		t.Helper()
		e, err := readEnv(t, `systems: {git: `+text+`}`)
		if err != nil {
			t.Fatal(err)
		}
		return e.Systems["git"][0]
	}
	for text, want := range map[string]string{
		`{repo: signadot/app, fetch: {}}`:                                           "",
		`{repo: signadot/app, push: {ref: !glob "refs/heads/viff/auto/*"}}`:         "",
		`{repo: signadot/app, push: {ref: "refs/heads/release/1.0", force: false}}`: "",
		`{repo: github.com/acme/app, fetch: {}}`:                                    "",
		`{repo: viff/viff, push: {ref: refs/heads/main}}`:                           "",
		`{repo: $[subject.value.repo], fetch: {}}`:                                  "is beyond",
		`{repo: "$a/../..", fetch: {}}`:                                             "is beyond",
		`{repo: "github.com/signadot/$[subject.value.name]", fetch: {}}`:            "",
		`{repo: other/app, fetch: {}}`:                                              "repo github.com/other/app is beyond",
		`{repo: "github.com/other/$[subject.value.name]", fetch: {}}`:               "is beyond",
		`{repo: signadot/app, push: {ref: refs/heads/main}}`:                        "push {ref: refs/heads/main} is within no shape",
		`{repo: signadot/app, push: {ref: "refs/heads/release/1.0"}}`:               "within no shape", // force left open
		`{repo: signadot/app, push: {}}`:                                            "within no shape", // the bare verb
		`{repo: signadot/app, push: {ref: !regexp "^refs/heads/"}}`:                 "within no shape", // wider
	} {
		err := c.Contains("git", block(text))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", text, err, want)
		}
	}
	// As a charter writes it, at install, a `$` attribute is within where some binding of it
	// could be.
	for text, want := range map[string]string{
		`{repo: $[subject.value.repo], fetch: {}}`:                       "",
		`{repo: "github.com/signadot/$[subject.value.name]", fetch: {}}`: "",
		`{repo: "github.com/other/$[subject.value.name]", fetch: {}}`:    "is beyond",
	} {
		err := c.ContainsAsWritten("git", block(text))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("as written, %s: %v, want %q", text, err, want)
		}
	}
	// The refusal names the block the environment's is for, not the one for another repository.
	if err := c.Contains("git", block(`{repo: signadot/app, push: {ref: refs/heads/main}}`)); err == nil ||
		!strings.HasPrefix(err.Error(), "[0]: ") || strings.Contains(err.Error(), "viff/viff") {
		t.Errorf("the nearest block alone: %v", err)
	}
	// An attribute a block bounds, with no default, is beyond it where the environment's is unsaid.
	from := readCeiling(t, `{repo: !glob "signadot/*", from: main, fetch: {}}`)
	if err := from.Contains("git", block(`{repo: signadot/app, fetch: {}}`)); err == nil || !strings.Contains(err.Error(), "its from is unsaid") {
		t.Errorf("an unsaid from under a ceiling bounding it: %v", err)
	}
	net := readCeiling(t, `{mode: !or [none, allow], tcp-client: [{host: !glob "*.github.com"}]}`)
	for text, want := range map[string]string{
		`{mode: allow, tcp-client: {host: api.github.com}}`: "",
		`{mode: none}`: "",
		`{}`:           "", // the document's default, none
		`{mode: open}`: "mode open is beyond !or [none, allow]",
		`{mode: allow, tcp-client: {host: pypi.org}}`: "within no shape",
	} {
		e, err := readEnv(t, `systems: {network: `+text+`}`)
		if err != nil {
			t.Fatal(err)
		}
		err = net.Contains("network", e.Systems["network"][0])
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("network %s: %v, want %q", text, err, want)
		}
	}
}

// A STEP IS WITHIN THE CEILING when a block its attributes match gives a shape it matches; one
// beyond is refused saying what the ceiling gives.
func TestAStepBeyondTheCeilingIsRefused(t *testing.T) {
	c := readCeiling(t, gitCeiling)
	push := func(repo, ref, force string) *ir.Node {
		return FieldsDoc("git.push", map[string]string{"repo": repo, "ref": ref, "force": force, "delete": "false", "exists": "true", "own": "true"})
	}
	if _, out := c.Refuses("git.push", push("github.com/signadot/app", "refs/heads/viff/x", "true")); out {
		t.Error("a push within")
	}
	if _, out := c.Refuses("git.push", push("github.com/viff/viff", "refs/heads/main", "false")); out {
		t.Error("main, where its block gives it")
	}
	why, out := c.Refuses("git.push", push("github.com/signadot/app", "refs/heads/main", "false"))
	if !out || !strings.Contains(why, `it gives {ref: !regexp ^refs/heads/viff/}`) {
		t.Errorf("main, where no block gives it: %q %v", why, out)
	}
	if why, out := c.Refuses("git.fetch", FieldsDoc("git.fetch", map[string]string{"repo": "github.com/other/app"})); !out || !strings.Contains(why, "gives no `fetch`") {
		t.Errorf("a repository no block is for: %q %v", why, out)
	}
}

// THE EMPTY CEILING BLOCK ALLOWS EVERY VERB, any call, for the attribute patterns it names:
// Open is it, and it holds an environment's empty block and any shape.
func TestTheEmptyCeilingBlockAllowsTheWholeSystem(t *testing.T) {
	c := readCeiling(t, `{repo: !glob "github.com/acme/*"}`)
	if err := c.Check("git-issue"); err != nil {
		t.Fatal(err)
	}
	e, err := readEnv(t, `systems: {git-issue: {repo: acme/app}, files: {write: {path: !regexp "^docs/"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Contains("git-issue", e.Systems["git-issue"][0]); err != nil {
		t.Errorf("an empty block under an empty ceiling block: %v", err)
	}
	if err := Open().Contains("files", e.Systems["files"][0]); err != nil {
		t.Errorf("a shape under Open: %v", err)
	}
	if _, out := c.Refuses("git-issue.close", FieldsDoc("git-issue.close", map[string]string{"repo": "github.com/acme/app", "issue": "1"})); out {
		t.Error("the empty ceiling block refused a verb")
	}
	scoped := readCeiling(t, `{repo: !glob "github.com/acme/*", fetch: {}, push: {ref: !regexp "^refs/heads/viff/"}}`)
	g, _ := readEnv(t, `systems: {git: {repo: acme/app}}`)
	if err := scoped.Contains("git", g.Systems["git"][0]); err == nil || !strings.Contains(err.Error(), "push {} is within no shape") {
		t.Errorf("an empty git block under a ceiling scoping push: %v", err)
	}
}

// A VERB'S IMPLIED SHAPE: an environment's block that names no verb gives `review-pr` as
// `{event: comment}`, so a block written before a task could approve does not come to give
// approvals; naming `review-pr: {}` gives them. A ceiling's empty block bounds nothing of the verb,
// so a block naming approvals is within an operator's `{repo: …}`, and within Open.
func TestAnEmptyBlockGivesReviewsThatComment(t *testing.T) {
	review := func(event string) *ir.Node {
		return FieldsDoc("github.review-pr", map[string]string{"repo": "github.com/acme/app", "pr": "7", "event": event})
	}
	e, err := readEnv(t, `systems: {git: [{repo: acme/app}], github: [{repo: acme/app}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if !e.Allows("github.review-pr", review("comment")) {
		t.Error("an empty block refuses a review that comments")
	}
	for _, event := range []string{"approve", "request-changes"} {
		if e.Allows("github.review-pr", review(event)) {
			t.Errorf("an empty block gives a review that is %s", event)
		}
	}
	if !e.Allows("github.close-pr", FieldsDoc("github.close-pr", map[string]string{"repo": "github.com/acme/app", "pr": "7"})) {
		t.Error("an empty block refuses another verb whole")
	}
	named, err := readEnv(t, `systems: {git: [{repo: acme/app}], github: [{repo: acme/app, review-pr: {}}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if !named.Allows("github.review-pr", review("approve")) {
		t.Error("a block naming review-pr refuses an approval")
	}
	c := readCeiling(t, `{repo: !glob "github.com/acme/*"}`)
	for name, ceiling := range map[string]Ceiling{"an operator's {repo: …}": c, "Open": Open()} {
		if err := ceiling.Contains("github", named.Systems["github"][0]); err != nil {
			t.Errorf("approvals under %s: %v", name, err)
		}
		if _, out := ceiling.Refuses("github.review-pr", review("approve")); out {
			t.Errorf("%s refuses an approval", name)
		}
	}
}

// AN IMPLIED SHAPE is a shape of its verb: one naming what is no field of it, or a value its
// field's form cannot match, is refused with the document.
func TestAnImpliedShapeIsOneOfItsVerb(t *testing.T) {
	d, _ := Get("github")
	for implied, want := range map[string]string{
		`{verdict: comment}`: "github.review-pr: implied: .verdict: not a field of review-pr",
		`{event: Comment}`:   "github.review-pr: implied: .event:",
	} {
		bad := d
		bad.Verbs = slices.Clone(d.Verbs)
		for i := range bad.Verbs {
			if bad.Verbs[i].Name == "review-pr" {
				n, err := parse.Parse([]byte(implied))
				if err != nil {
					t.Fatal(err)
				}
				bad.Verbs[i].Implied = n
			}
		}
		if err := bad.check(); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v, want %q", implied, err, want)
		}
	}
}

// A NAMED VERB comes with no empty block: `merge-pr` is given by a block that names it and by no
// grant written before it was one. A ceiling's empty block still gives it whole, so Open and an
// operator's `{repo: …}` stay any call.
func TestAnEmptyBlockGivesNoMerges(t *testing.T) {
	merge := FieldsDoc("github.merge-pr", map[string]string{"repo": "github.com/acme/app", "pr": "7", "base": "main", "method": "merge", "own": "true"})
	e, err := readEnv(t, `systems: {git: [{repo: acme/app}], github: [{repo: acme/app}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if e.Allows("github.merge-pr", merge) {
		t.Error("an empty block gives a merge")
	}
	if _, has := e.Systems["github"][0].Given("github")["merge-pr"]; has {
		t.Error("an empty block's verbs name merge-pr")
	}
	if !e.Allows("github.close-pr", FieldsDoc("github.close-pr", map[string]string{"repo": "github.com/acme/app", "pr": "7"})) {
		t.Error("an empty block refuses another verb whole")
	}
	named, err := readEnv(t, `systems: {git: [{repo: acme/app}], github: [{repo: acme/app, merge-pr: {base: !not main}}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if !named.Allows("github.merge-pr", FieldsDoc("github.merge-pr", map[string]string{"repo": "github.com/acme/app", "pr": "7", "base": "feature", "method": "merge", "own": "true"})) {
		t.Error("a block naming merge-pr refuses a merge it gives")
	}
	if named.Allows("github.merge-pr", merge) {
		t.Error("a block naming merge-pr into anything but main gives one into main")
	}
	c := readCeiling(t, `{repo: !glob "github.com/acme/*"}`)
	for name, ceiling := range map[string]Ceiling{"an operator's {repo: …}": c, "Open": Open()} {
		if err := ceiling.Contains("github", named.Systems["github"][0]); err != nil {
			t.Errorf("merges under %s: %v", name, err)
		}
		if _, out := ceiling.Refuses("github.merge-pr", merge); out {
			t.Errorf("%s refuses a merge", name)
		}
	}
}

// A verb is named or has an implied shape, not both: a block that names no verb does not give a
// named one, so there is no shape for it to give it with.
func TestANamedVerbImpliesNothing(t *testing.T) {
	d, _ := Get("github")
	bad := d
	bad.Verbs = slices.Clone(d.Verbs)
	for i := range bad.Verbs {
		if bad.Verbs[i].Name == "review-pr" {
			bad.Verbs[i].Named = true
		}
	}
	if err := bad.check(); err == nil || !strings.Contains(err.Error(), "named and implied") {
		t.Errorf("a named verb with an implied shape: %v", err)
	}
}
