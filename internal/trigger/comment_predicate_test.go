package trigger

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/action"
	"go.viff.dev/viff/internal/trigger/edge"
	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/refs"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/task"
)

// A COMMENT MUST NOT CHANGE WHAT A RULE DOES, and it did: a `!get-path` written under one was
// invisible to both walks that have to see it, and the rule silently never fired.
//
// A head comment above a list element makes that element (or the list) a CommentType node
// holding the real one. `eachPathRead` and `expandInto` both switched on Object/Array and
// stopped at the wrapper, so a read under a comment was neither counted among what the rule
// READS — leaving its subtree out of the snapshot the condition is evaluated against — nor
// EXPANDED, leaving `!get-path` in the document that was handed to tony.Match, which does not
// know that operator. A predicate that cannot be evaluated is a non-match, so the rule selected
// nothing, at every commit, forever, with nothing said anywhere.
//
// It cost a live drive of the merge train and a long hunt (git-issue 5dfazxf5h12krxvtg9n0): the
// same predicate fired in a test with no comments and never fired in the file it was written in.
// In a codebase whose charters are more comment than rule, that is the worst possible place for
// a walk to stop.
func TestACommentDoesNotHideAReadFromTheWalks(t *testing.T) {
	const let = "- !let\n  let: [{tip: !get-path {at: \"git.head.viff\", path: sha}}]\n  in: {sha: .[tip]}\n"
	for _, tc := range []struct{ name, src string }{
		{"no comment", "!and\n- !has-path branches\n" + let},
		{"a comment above the read", "!and\n- !has-path branches\n# why this clause is here\n" + let},
		{"a comment above an earlier clause", "!and\n# why this clause is here\n- !has-path branches\n" + let},
		{"comments above both", "!and\n# one\n- !has-path branches\n# two\n" + let},
	} {
		n, err := codec.ParseNode([]byte(tc.src), codec.Tony)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		specs, err := refs.ReadTargets(n)
		if err != nil || len(specs) != 1 {
			t.Errorf("%s: the walk found %d reads (err %v) — the rule's snapshot would not hold "+
				"what it reads", tc.name, len(specs), err)
		}
		out := n.DeepCopy()
		err = refs.AnswerReads(out, edge.ConditionEnv(),
			func(*ir.Node, launch.Binding) (entity.Payload, error) { return ir.FromString("aaa111"), nil })
		if err != nil {
			t.Errorf("%s: expand: %v", tc.name, err)
			continue
		}
		var s strings.Builder
		if err := codec.EncodeNode(&s, out, codec.Tony); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(s.String(), "get-path") {
			t.Errorf("%s: the read was left in the predicate, which tony.Match cannot evaluate:\n%s",
				tc.name, s.String())
		}
	}
}

// And the whole way through: a rule whose condition reads another entity, with the comments a
// charter author would actually write around it, selects and fires.
func TestARuleWithCommentsAroundItsReadFires(t *testing.T) {
	store := entitytest.Store(t)
	eng := New(store, task.AutoResolver{})
	setPayload(t, store, entity.RefAt("git", "head", "viff"), `{repo: viff, sha: aaa111}`)
	// The id an engine writes, colons and all — the shape the live charter's subjects have.
	subj := entity.RefAt("viff-dev", "merge", "train", "train-cut@git.head.viff@aaa111")
	setPayload(t, store, subj, `{sha: aaa111, branches: [one]}`)

	if err := eng.AddTrigger(mustParseCharter(t, `
- name: run
  condition:
    subject:
      path: "viff-dev.merge.train.*"
      value: !and
      # PRESENT AND NON-EMPTY, in that order.
      - !has-path branches
      - !not {branches: []}
      # UNDECIDED, which is the absence of `+"`decided`"+`.
      - !not.has-path decided
      # AND ABOUT THE MAIN THAT IS ACTUALLY THERE: the address carries the sha, so a new main
      # is a new train and a new question.
      - !let
        let: [{tip: !get-path {at: "git.head.viff", path: sha}}]
        in: {sha: .[tip]}
  action:
    patch: {hit: yes}
`)); err != nil {
		t.Fatalf("install: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.ObserveScoped(ctx)
	setPayload(t, store, subj, `{sha: aaa111, branches: [one], touched: 1}`)

	for i := 0; i < 150; i++ {
		if e, _, _ := store.Get(subj); entity.Str(e.Payload, "hit") != "" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the rule never selected: a comment in its predicate is still hiding the read")
}

// THE SAME BLINDNESS, IN THE CHECK THAT KEEPS A CASCADE FINITE. `readsOnly` walks a derive's
// content looking for what it may not read — `subject.commit` above all, which is a
// function of WHEN the firing happened and so makes a derive write something new on every lap.
// It stopped at a comment wrapper too, so writing a comment above the field turned the check off
// and the derive installed.
func TestACommentDoesNotHideAReference(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"plain", "{at: .[subject.commit]}"},
		{"under a head comment", "# why this is here\n{at: .[subject.commit]}"},
		{"the field under a comment", "{ok: 1\n# why this is here\nat: .[subject.commit]}"},
	} {
		n, err := codec.ParseNode([]byte(tc.src), codec.Tony)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got := action.ReadsOnly(n, true, refs.RefSubject); !strings.Contains(got, "subject.commit") {
			t.Errorf("%s: the content check found %q, so a derive carrying the firing's occasion "+
				"would install", tc.name, got)
		}
	}
}

// AND IN THE LEAF RENDERER, which is what a fan-out's `key` and a keyed
// derive's address are all made of. A comment-wrapped scalar answered "no text at all", and each
// of those callers reads that as a failed firing — so a note written above a value could stop a
// rule from being able to name its own subject.
func TestACommentDoesNotHideAScalar(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"plain", "{a: hello}", "hello"},
		{"the value under a comment", "{a: \n# why\n  hello}", "hello"},
		{"the document under a comment", "# why\n{a: hello}", "hello"},
	} {
		n, err := codec.ParseNode([]byte(tc.src), codec.Tony)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		got, ok := match.ScalarText(ir.Get(ir.Uncomment(n), "a"))
		if !ok || got != tc.want {
			t.Errorf("%s: scalarText = %q, %v — a firing that needs this text fails", tc.name, got, ok)
		}
	}
}
