package bind

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/codec"
)

func rule(t *testing.T, src string) rules.Trigger {
	t.Helper()
	node, err := codec.ParseNode([]byte(src), codec.Tony)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var tr rules.Trigger
	if err := tr.FromTonyIR(node); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return tr
}

const cond = "condition:\n  subject: {path: \"demo.pr.*\"}\n"

// Each rule's shape, known beforehand.
func TestTheShapeOfARule(t *testing.T) {
	w, ws := &obligation.Action{Writes: true}, func() *obligation.Action { return &obligation.Action{Writes: true, Spawns: true} }
	for _, c := range []struct {
		name, src string
		want      *obligation.Shape
		refused   string
	}{
		{"a rule that only writes", "name: r\n" + cond + "action:\n  patch: {stage: x}\n",
			&obligation.Shape{Action: w}, ""},
		{"a gate with no name is named for its rule; one with a name, by it",
			"name: r\n" + cond + "gates:\n- {mode: ask}\n- {name: security, mode: ask}\naction:\n  patch: {stage: x}\nonDenied:\n  patch: {stage: no}\n",
			&obligation.Shape{Gates: []string{"r", "security"}, Action: w, OnDenied: w}, ""},
		{"a gate that does not block asks nobody, and is no ask of the walk's",
			"name: r\n" + cond + "gates:\n- {name: lint}\n- {name: security, pose: \"ship?\"}\n- {name: style, mode: auto}\naction:\n  patch: {stage: x}\n",
			&obligation.Shape{Gates: []string{"security"}, Action: w}, ""},
		{"a sequence of two with an onDone, and an element's off-ramps",
			"name: r\n" + cond + "action:\n  seq:\n  - patch: {a: 1}\n    spawn: {prompt: one}\n    onCancelled:\n      patch: {a: 0}\n" +
				"  - patch: {b: 1}\n    spawn: {prompt: two}\n    onFailed:\n      patch: {b: 0}\n  onDone:\n    patch: {c: 1}\n    spawn: {prompt: three}\n",
			&obligation.Shape{Action: &obligation.Action{
				Seq: []*obligation.Action{
					{Writes: true, Spawns: true, OnCancelled: w},
					{Writes: true, Spawns: true, OnFailed: w}},
				OnDone: ws()}}, ""},
		{"a spawn with no patch writes nothing", "name: r\n" + cond + "action:\n  spawn: {prompt: go}\n",
			&obligation.Shape{Action: &obligation.Action{Spawns: true}}, ""},
		{"two gates of one name", "name: r\n" + cond + "gates:\n- {}\n- {}\naction:\n  patch: {stage: x}\n",
			nil, "two gates are named"},
		{"an onCancelled that spawns", "name: r\n" + cond + "action:\n  spawn: {prompt: go}\n  onCancelled:\n    spawn: {prompt: clean up}\n",
			nil, "onCancelled only writes"},
		{"an action that carries a sequence and patches too", "name: r\n" + cond + "action:\n  patch: {a: 1}\n  seq:\n  - patch: {b: 1}\n",
			nil, "carries a sequence"},
	} {
		got, err := ShapeOf(rule(t, c.src))
		switch {
		case c.refused != "":
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("%s: %v, want it refused: %s", c.name, err, c.refused)
			}
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case !reflect.DeepEqual(got, c.want):
			t.Errorf("%s: the shape is not the one known", c.name)
		}
	}
}

// Every rule in the documented examples has a shape the walk has a row for: none of them is a
// rule the switch would start refusing. A rule is found as any mapping that says both
// `condition` and `action`.
func TestTheDocumentedExamplesHaveShapes(t *testing.T) {
	var files []string
	_ = filepath.WalkDir("../../../docs/reference/examples", func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".tony") {
			files = append(files, p)
		}
		return nil
	})
	found := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		node, err := codec.ParseNode(b, codec.Tony)
		if err != nil {
			t.Logf("%s: not read as one document: %v", f, err)
			continue
		}
		var walk func(n *ir.Node)
		walk = func(n *ir.Node) {
			if n == nil {
				return
			}
			n = ir.Uncomment(n)
			if ir.Get(n, "condition") != nil && ir.Get(n, "action") != nil {
				var tr rules.Trigger
				if err := tr.FromTonyIR(n); err != nil {
					t.Errorf("%s: a rule does not decode: %v", f, err)
					return
				}
				found++
				if _, err := ShapeOf(tr); err != nil {
					t.Errorf("%s: %v", f, err)
				}
				return
			}
			for _, v := range n.Values {
				walk(v)
			}
		}
		walk(node)
	}
	t.Logf("%d rules in %d files", found, len(files))
	if found == 0 {
		t.Error("no rule was found in the documented examples")
	}
}
