package static_test

import (
	"sort"
	"strings"
	"testing"

	"go.viff.dev/viff/internal/lp/static"
	"go.viff.dev/viff/internal/lp/static/addr"
	"go.viff.dev/viff/internal/lp/static/finding"
	"go.viff.dev/viff/internal/lp/static/load"
	"go.viff.dev/viff/internal/lp/static/rule"
)

// TestLease reads testdata/lease, where what should be found is known in
// advance (see the comment on package lease), through every stage.
func TestLease(t *testing.T) {
	r, err := static.Read(static.Options{Dir: "testdata/lease", Tags: "proof", Patterns: []string{"./..."}, Addr: addr.Default})
	if err != nil {
		t.Fatal(err)
	}
	voc, sum, findings, breaches := r.Vocabulary, r.Summary, r.Findings, r.Breaches

	if len(voc.Facts) != 3 || len(voc.Steps) != 4 || len(voc.Builders) != 1 {
		t.Errorf("declared: %d facts, %d steps, %d builders; want 3, 4, 1", len(voc.Facts), len(voc.Steps), len(voc.Builders))
	}

	// What each step's code may change.
	may := map[string]string{}
	for _, s := range sum.Steps {
		var cs []string
		for _, c := range s.Changes {
			if c.Fact == nil {
				cs = append(cs, "(somewhere)")
			} else {
				cs = append(cs, c.Fact.Name()+"="+c.Value.String())
			}
		}
		sort.Strings(cs)
		may[s.Step.Name()] = strings.Join(cs, " ")
	}
	for step, want := range map[string]string{
		"Take":   "Held=? Holder=? Holder=true",
		"Drop":   "(somewhere) Held=?",
		"Renew":  "Holder=?", // by a branch shared with Take
		"Expire": "",         // the world's: no code takes it
	} {
		if may[step] != want {
			t.Errorf("%s may change %q; want %q", step, may[step], want)
		}
	}

	// Where the three accounts disagree.
	var got []string
	for _, f := range findings {
		got = append(got, f.Step.Name()+": "+map[finding.Kind]string{
			finding.CodeChangesMore: "code changes ", finding.ModelChangesMore: "only the model changes ",
			finding.WritesSomewhere: "writes somewhere", finding.RecordedOutside: "recorded outside ",
		}[f.Kind]+f.Fact)
	}
	sort.Strings(got)
	want := []string{"Drop: only the model changes Holder", "Drop: writes somewhere",
		"Renew: code changes Holder", "Renew: only the model changes Held"}
	if strings.Join(got, "; ") != strings.Join(want, "; ") {
		t.Errorf("findings: %q; want %q", got, want)
	}

	// A change under no step.
	if len(sum.Loose) != 1 || sum.Loose[0].Fact.Name() != "Holder" || load.Name(sum.Loose[0].Func()) != "lease.(*Keeper).Forget" {
		t.Errorf("changes under no step: %d; want Holder in Forget", len(sum.Loose))
	}

	// The rule broken.
	if len(breaches) != 1 || breaches[0].Rule != rule.CalledDirectly {
		t.Errorf("rules not kept: %v; want one breach of rule 2", breaches)
	}
}
