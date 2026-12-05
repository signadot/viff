package vet

import (
	"strings"
	"testing"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/internal/trigger/strata"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

const ana = "user:ana@example.com"

func rule(t *testing.T, src string) rules.Trigger {
	t.Helper()
	n, err := codec.ParseNode([]byte(src), codec.Tony)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, src)
	}
	var r rules.Trigger
	if err := codec.FromNode(n, &r); err != nil {
		t.Fatalf("rule: %v\n%s", err, src)
	}
	return r
}

func level(t *testing.T, name string, n int, paths ...string) strata.Stratum {
	t.Helper()
	st := strata.Stratum{Name: name, Level: n}
	for _, p := range paths {
		m, err := match.ParseExpr(p)
		if err != nil {
			t.Fatal(err)
		}
		st.Match = append(st.Match, m)
	}
	return st
}

func at(t *testing.T, addr string) match.Subtree {
	t.Helper()
	st, err := match.ParseAt(addr)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Held, with no engine: what would stand is admitted, a rule whose level the charter does not
// give is held for it by name, and each refusal an install makes is made, with its words. The
// levels are checked as a set, the rules against the levels given, and a rule's reads against
// the charter's address and what it declares.
func TestWhatACharterCheckAnswers(t *testing.T) {
	store := entity.As(entitytest.OpenStore(t), entity.SystemDefault)
	work := level(t, "work", 10, "demo.pr")
	const patching = "name: stage\nstratum: work\ncondition:\n  subject: {path: \"demo.pr.*\"}\naction:\n  patch: {stage: seen}\n"
	reads, err := match.ParseReads([]string{"git.head"})
	if err != nil {
		t.Fatal(err)
	}
	// A rule whose condition reads another place.
	const reading = "name: note\ncondition:\n  when: {path: \"git.head.*\"}\n  subject: {path: \"demo.pr.*\"}\naction:\n  patch: {saw: true}\n"
	for _, c := range []struct {
		name    string
		confine string
		reads   []match.Subtree
		levels  []strata.Stratum
		rules   []string
		refused string // "" is not refused
		held    string // the rule held, and for what: "rule: why"
	}{
		{"a rule in a level the charter has", "demo", nil, []strata.Stratum{work}, []string{patching}, "", ""},
		{"a rule whose level the charter does not have", "demo", nil, nil, []string{patching}, "", "stage: work"},
		{"two levels at one level", "demo", nil, []strata.Stratum{work, level(t, "other", 10, "demo.issue")}, nil, "already holds", ""},
		{"two levels that overlap", "demo", nil, []strata.Stratum{work, level(t, "other", 20, "demo.pr")}, nil, "overlaps", ""},
		{"two levels of one name", "demo", nil, []strata.Stratum{work, level(t, "work", 20, "demo.issue")}, nil, "already exists", ""},
		{"a rule named twice", "demo", nil, []strata.Stratum{work}, []string{patching, patching}, "twice", ""},
		{"a rule that patches a subject outside the charter's address", "other", nil, nil,
			[]string{"name: far\ncondition:\n  subject: {path: \"demo.pr.*\"}\naction:\n  patch: {stage: seen}\n"}, "outside", ""},
		{"a rule that reads what the charter does not declare", "demo", nil, nil, []string{reading}, "does not declare", ""},
		{"the same rule, where the charter declares it", "demo", reads, nil, []string{reading}, "", ""},
		{"the same rule at baseline, which declares nothing", "", nil, nil, []string{reading}, "", ""},
		{"a rule that does nothing", "demo", nil, nil, []string{"name: idle\ncondition:\n  subject: {path: \"demo.pr.*\"}\naction: {}\n"}, "does nothing", ""},
	} {
		var rs []rules.Trigger
		for _, src := range c.rules {
			rs = append(rs, rule(t, src))
		}
		held, err := Held(store, at(t, c.confine), c.reads, ana, c.levels, rs, nil, RunnersChecked)
		switch {
		case c.refused != "":
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("%s: answered %v, %v; want refused: %s", c.name, held, err, c.refused)
			}
			continue
		case err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
			continue
		}
		got := ""
		for name, why := range held {
			got += name + ": " + why
		}
		if got != c.held {
			t.Errorf("%s: held %q, want %q", c.name, got, c.held)
		}
	}
}
