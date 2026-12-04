package viffd

import (
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// A rule is (charter address, name): the root's `review` and a package's `review` about one
// subject ask two questions, not one question two waiters have joined.
func TestSameNamedRulesInTwoChartersAskTwoQuestions(t *testing.T) {
	srv := serverWith(t, runnerdtest.Scripted, entitytest.Store(t))
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	withoutTheDocketDefault(t, srv)

	subject := entity.RefAt("demo", "pr", "1")
	entitytest.Set(t, srv.Store, subject, entity.Obj{"stage": "open"}.Payload())
	rule := `{
		name: review,
		condition: {subject: {path: "demo.pr.*", value: {stage: open}}},
		gates: [{name: ok, mode: ask}],
		action: {patch: {stage: reviewing}},
	}`
	addRule(t, ts, rule)
	if code, msg := declareReads(t, ts.URL, "notes", "demo"); code != 201 {
		t.Fatalf("declaring reads = %d: %s", code, msg)
	}
	// A package may only read a subject outside its address, so its review derives inside it,
	// which puts the rule in a level below what it derives.
	for _, def := range []string{
		`{name: prs, level: 0, match: {path: "demo"}}`,
		`{name: notes, level: 10, match: {path: "notes"}}`,
		strings.Replace(strings.Replace(rule, "patch: {stage: reviewing}",
			`derive: [{path: "notes.reviewed", value: {seen: yes}}]`, 1), "name: review,", "name: review, stratum: prs,", 1),
	} {
		if code, msg := installAt(t, ts.URL, "notes", def); code != 201 {
			t.Fatalf("installing the package = %d: %s", code, msg)
		}
	}

	var ids []string
	deadline := time.After(waitLong)
	for len(ids) < 2 {
		ids = ids[:0]
		ents, _ := entity.BelowErr(entity.As(srv.Store, entity.SystemDefault), nil, 1, entity.ViffRoot, mirror.AskSystem)
		for _, e := range ents {
			if entity.Str(entity.Get(e.Payload, mirror.FromField), "rule") == "review" && entity.Str(e.Payload, "subject") == subject.String() {
				ids = append(ids, entity.Str(entity.Get(e.Payload, mirror.FromField), "at")+" "+e.Ref.Name())
			}
		}
		select {
		case <-deadline:
			t.Fatalf("questions about %s from the two reviews = %v, want two", subject, ids)
		case <-time.After(5 * time.Millisecond):
		}
	}
	sort.Strings(ids)
	if len(ids) != 2 || !strings.HasPrefix(ids[0], " ") || !strings.HasPrefix(ids[1], "notes ") {
		t.Fatalf("questions = %v; want one from the root's review and one from the package's", ids)
	}
}
