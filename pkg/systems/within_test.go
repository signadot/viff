package systems

import (
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"
)

// AN ENVIRONMENT WITHIN ANOTHER reaches no system the other does not, and each block of a
// system lies whole within one of the other's: its attributes the other's values, its verbs
// given there, its shapes within the other's.
func TestAnEnvironmentWithinAnother(t *testing.T) {
	outer := Environment{Systems: Systems{
		"git":     {{Attributes: map[string]string{"repo": "github.com/signadot/viff", "from": "main"}, Verbs: map[string][]Shape{"fetch": {{}}, "push": {{"ref": ir.FromString("^refs/heads/viff/").WithTag("!regexp")}}}}},
		"network": {{Attributes: map[string]string{"mode": "open"}}},
	}}
	for name, c := range map[string]struct {
		inner Environment
		says  string // "" for within
	}{
		"the same": {outer, ""},
		"less": {Environment{Systems: Systems{
			"network": {{Attributes: map[string]string{"mode": "open"}}},
		}}, ""},
		"a narrower push": {Environment{Systems: Systems{
			"git": {{Attributes: map[string]string{"repo": "github.com/signadot/viff", "from": "main"}, Verbs: map[string][]Shape{"push": {{"ref": ir.FromString("refs/heads/viff/auto/*").WithTag("!glob")}}}}},
		}}, ""},
		"a system the outer does not reach": {Environment{Systems: Systems{
			"commands": {{Verbs: map[string][]Shape{"run": {{}}}}},
		}}, "reaches no commands"},
		"another repository": {Environment{Systems: Systems{
			"git": {{Attributes: map[string]string{"repo": "github.com/signadot/cli", "from": "main"}, Verbs: map[string][]Shape{"fetch": {{}}}}},
		}}, "repo github.com/signadot/cli is beyond"},
		"a verb the outer does not give": {Environment{Systems: Systems{
			"network": {{Attributes: map[string]string{"mode": "open"}, Verbs: map[string][]Shape{"connect": {{}}}}},
		}}, "gives no `connect`"},
		"a wider push": {Environment{Systems: Systems{
			"git": {{Attributes: map[string]string{"repo": "github.com/signadot/viff", "from": "main"}, Verbs: map[string][]Shape{"push": {{"ref": ir.FromString("^refs/heads/").WithTag("!regexp")}}}}},
		}}, "within no shape"},
	} {
		err := c.inner.Within(outer)
		switch {
		case c.says == "" && err != nil:
			t.Errorf("%s: %v, want within", name, err)
		case c.says != "" && err == nil:
			t.Errorf("%s: within, want refused for %q", name, c.says)
		case c.says != "" && !strings.Contains(err.Error(), c.says):
			t.Errorf("%s: refused for another reason: %v", name, err)
		}
	}
}

// AN ENVIRONMENT LESS A VERB gives every other verb its blocks gave, a block that named none
// included, and a system whose blocks gave only that verb is not reached at all.
func TestAnEnvironmentLessAVerb(t *testing.T) {
	all := Environment{Systems: Systems{"viff": {{}}, "network": {{Attributes: map[string]string{"mode": "open"}}}}}
	less := all.Without("viff", "charter-install")
	if len(all.Systems["viff"][0].Verbs) != 0 {
		t.Fatal("Without changed the environment it was given")
	}
	if err := (Environment{Systems: Systems{"viff": {{Verbs: map[string][]Shape{"data-get": {{}}, "charter-remove": {{}}}}}}}).Within(less); err != nil {
		t.Errorf("the other verbs: %v", err)
	}
	for name, inner := range map[string]Environment{
		"every verb":     {Systems: Systems{"viff": {{}}}},
		"the verb alone": {Systems: Systems{"viff": {{Verbs: map[string][]Shape{"charter-install": {{}}}}}}},
	} {
		if err := inner.Within(less); err == nil || !strings.Contains(err.Error(), "charter-install") {
			t.Errorf("%s: %v, want refused for charter-install", name, err)
		}
	}
	if err := (Environment{Systems: Systems{"network": {{Attributes: map[string]string{"mode": "open"}}}}}).Within(less); err != nil {
		t.Errorf("another system: %v", err)
	}
	// A block that does not give the verb stands as written: the network's mode gives no verb.
	if got := all.Without("network", "tcp-client").Systems["network"]; len(got) != 1 || got[0].Attributes["mode"] != "open" {
		t.Errorf("less a verb it does not give, the network is %v", got)
	}
	only := Environment{Systems: Systems{"viff": {{Verbs: map[string][]Shape{"charter-install": {{}}}}}}}
	if _, ok := only.Without("viff", "charter-install").Systems["viff"]; ok {
		t.Error("a system that gave only the verb is still reached")
	}
}

// AS WRITTEN, an attribute still to be bound is within where some value of it could be; bound,
// it is held to its value.
func TestAnEnvironmentWithinAnotherAsWritten(t *testing.T) {
	outer := Environment{Systems: Systems{"git": {{Attributes: map[string]string{"repo": "github.com/signadot/*", "from": "main"}}}}}
	written := Environment{Systems: Systems{"git": {{Attributes: map[string]string{"repo": "$[repo]", "from": "main"}}}}}
	if err := written.WithinAsWritten(outer); err != nil {
		t.Errorf("as written: %v", err)
	}
	if err := written.Within(outer); err == nil {
		t.Error("`$[repo]` bound as itself is within github.com/signadot/*")
	}
	other := Environment{Systems: Systems{"git": {{Attributes: map[string]string{"repo": "github.com/other/$[repo]", "from": "main"}}}}}
	if err := other.WithinAsWritten(outer); err == nil {
		t.Error("another owner before the `$` is within, as written")
	}
}

// AN EMPTY BLOCK HOLDS WHAT IT GIVES. An environment a task must lie within is read as what it
// gives, not as a ceiling: its empty block gives no `merge-pr` and a `review-pr` that comments,
// so a block naming a merge or an approval is beyond it, and a task given neither hands on
// neither.
func TestWithinAnEmptyBlockHoldsOnlyWhatItGives(t *testing.T) {
	outer, err := readEnv(t, `systems: {github: [{repo: acme/app}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if outer.Gives("github.merge-pr") {
		t.Fatal("an empty block gives merge-pr")
	}
	for _, c := range []struct{ inner, beyond string }{
		{`systems: {github: [{repo: acme/app}]}`, ""},
		{`systems: {github: [{repo: acme/app, create-pr: {}}]}`, ""},
		{`systems: {github: [{repo: acme/app, review-pr: {event: comment}}]}`, ""},
		{`systems: {github: [{repo: acme/app, merge-pr: {}}]}`, "merge-pr"},
		{`systems: {github: [{repo: acme/app, review-pr: {}}]}`, "review-pr"},
		{`systems: {github: [{repo: acme/app, review-pr: {event: approve}}]}`, "review-pr"},
	} {
		inner, err := readEnv(t, c.inner)
		if err != nil {
			t.Fatal(err)
		}
		err = inner.Within(outer)
		switch {
		case c.beyond == "" && err != nil:
			t.Errorf("%s is beyond an empty block: %v", c.inner, err)
		case c.beyond != "" && (err == nil || !strings.Contains(err.Error(), c.beyond)):
			t.Errorf("%s within an empty block: %v, want a refusal naming %s", c.inner, err, c.beyond)
		}
	}
	// One that names the merge holds it.
	named, err := readEnv(t, `systems: {github: [{repo: acme/app, create-pr: {}, merge-pr: {base: !not main}}]}`)
	if err != nil {
		t.Fatal(err)
	}
	inner, err := readEnv(t, `systems: {github: [{repo: acme/app, merge-pr: {base: feature}}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := inner.Within(named); err != nil {
		t.Errorf("a merge into feature is beyond a block naming merges into anything but main: %v", err)
	}
}
