package card

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/pkg/entity"
)

// WHAT A STATE COMES TO IS json-render's TO SAY: testdata/expressions.json holds what its
// evaluateStaticSpec (0.24.0) draws of made-up specs, each a Section, repeated or not, of one part that
// says `v`. VIFF_EXPRESSIONS names another such file.
func TestAStateReadsAsJSONRenderReadsIt(t *testing.T) {
	name := "testdata/expressions.json"
	if v := os.Getenv("VIFF_EXPRESSIONS"); v != "" {
		name = v
	}
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	all := parse(t, string(raw))
	cases := entity.Get(all, "cases").Values
	if len(cases) < 80 {
		t.Fatalf("%d cases", len(cases))
	}
	for _, c := range cases {
		els := entity.Get(c, "elements")
		// Drawn by a writer of its own, that says of each part what it was given, and not how it looks.
		w := &writer{read: mostRead, scope: scope{state: entity.Get(all, "state"), index: -1}}
		var got []string
		var draw func(id string)
		draw = func(id string) {
			e := entity.Get(els, id)
			a := askingOf(e)
			if slices.ContainsFunc(a.element, func(c *ir.Node) bool { return !w.holds(c) }) {
				return
			}
			if id == "x" {
				got = append(got, w.scalar(w.value(entity.Get(entity.Get(e, "props"), "v"))))
				return
			}
			kids := func() {
				for _, k := range entity.Get(e, "children").Values {
					draw(k.String)
				}
			}
			if by := entity.Get(e, "repeat"); by != nil {
				w.repeat(by, a.each, kids)
			} else {
				kids()
			}
		}
		draw("c")
		var want []string
		for _, v := range entity.Get(c, "draws").Values {
			want = append(want, v.String)
		}
		if !slices.Equal(got, want) {
			t.Errorf("draws %q, want %q\nr: %v\nx: %v", got, want, entity.ToObj(entity.Get(els, "r")), entity.ToObj(entity.Get(els, "x")))
		}
	}
}

func TestACardMayDependOnItsState(t *testing.T) {
	got, err := Text(parse(t, `{"root": "c", "state": {"v": "v2", "two": 2, "risky": false, "n": 3, "tests": [{"name": "unit", "ok": true}, {"name": "e2e", "ok": false}]}, "elements": {
		"c": {"type": "Card", "props": {"title": {"$template": "Release ${/v}: ${/n} changes"}}, "children": ["w", "s", "b"]},
		"w": {"type": "Callout", "props": {"tone": "bad", "text": "Look out"}, "visible": {"$state": "/risky"}},
		"s": {"type": "Steps", "props": {"title": "Tests"}, "children": ["t"], "repeat": {"statePath": "/tests"}},
		"t": {"type": "Step", "props": {"title": {"$item": "name"}, "status": {"$cond": {"$item": "ok"}, "$then": "done", "$else": "failed"}}},
		"b": {"type": "Text", "props": {"content": {"$bindState": "/v"}}, "visible": {"$state": "/v", "eq": {"$template": "v${/two}"}}}}}`), 80, nil)
	want := "│ Release v2: 3 changes\n│\n│ Tests\n│ ✓ unit\n│ ✗ e2e\n│\n│ v2"
	if err != nil || got != want {
		t.Errorf("%v\n%s\nwant\n%s", err, got, want)
	}
}

// WHAT A READER WOULD TAKE FOR THE OTHER THING is said to be missing, or left out.
func TestAStateDoesNotMislead(t *testing.T) {
	const cannot = " is not shown: it depends on something text cannot work out)"
	for elements, want := range map[string]string{
		`"x": {"type": "Text", "props": {"content": {"$template": "Failing: ${/failing}"}}}`: "Failing: a, b",
		`"x": {"type": "Text", "props": {"content": {"$template": "a ${} b ${/failing}"}}}`:  "a ${} b a, b",
		`"x": {"type": "Text", "props": {"content": {"$computed": "f"}}}`:                    "(Text" + cannot,
		`"x": {"type": "Section", "repeat": {"statePath": "/svc"}, "children": ["y"]}, "t": {"type": "Text", "props": {"content": {"$item": "name"}}},
			"y": {"type": "Section", "repeat": {"statePath": {"$item": "tests"}}, "visible": {"$item": "ok", "not": true}, "children": ["t"]}`: "e2e",
		`"x": {"type": "Text", "visible": {}, "props": {"content": "x"}}`:                                                                   "(Text" + cannot,
		`"x": {"type": "Stat", "props": {"label": "Failures", "value": {"$state": "/gone"}}}`:                                               "Failures: (no value)",
		`"x": {"type": "Steps", "props": {"title": "Failing"}, "repeat": {"statePath": "/none"}, "children": ["s"]}, "s": {"type": "Step"}`: "",
	} {
		got, err := Text(parse(t, `{"root": "c", "state": {"failing": ["a", "b"], "none": [], "svc": [{"ok": false, "tests": [{"name": "load", "ok": true}]}, {"ok": true, "tests": [{"name": "unit", "ok": true}, {"name": "e2e", "ok": false}]}]},
			"elements": {"c": {"type": "Card", "props": {"title": "It"}, "children": ["x"]}, `+elements+`}}`), 80, nil)
		if want = strings.TrimSpace("│ It\n│\n│ " + want); want == "│ It\n│\n│" {
			want = "│ It"
		}
		if err != nil || got != want {
			t.Errorf("%s: %v\n%s\nwant\n%s", elements, err, got, want)
		}
	}
}

// A STATE MAKES NO CARD LARGER THAN A CARD MAY BE, nor slower to draw.
func TestAStateIsBoundedToo(t *testing.T) {
	list := "[" + strings.TrimSuffix(strings.Repeat("0,", 3000), ",") + "]"
	long := `"` + strings.Repeat("x", 200<<10) + `"`
	for name, spec := range map[string]string{
		"a list in a list":         `"state": {"l": ` + list + `}, "elements": {"c": {"type": "Card", "repeat": {"statePath": "/l"}, "children": ["s"]}, "s": {"type": "Section", "repeat": {"statePath": "/l"}, "children": ["t"]}, "t": {"type": "Text", "props": {"content": "x"}}}`,
		"none of a long list":      `"state": {"l": ` + list + `}, "elements": {"c": {"type": "Card", "repeat": {"statePath": "/l"}, "children": ["s"]}, "s": {"type": "Section", "repeat": {"statePath": "/l"}, "visible": {"$item": "", "eq": 1}, "children": []}}`,
		"long words often":         `"state": {"long": ` + long + `}, "elements": {"c": {"type": "Card", "children": ["t"]}, "t": {"type": "Text", "props": {"content": {"$template": "` + strings.Repeat("${/long}", 5000) + `"}}}}`,
		"a template not used":      `"elements": {"c": {"type": "Card", "props": {"title": "x"}, "children": ["` + strings.Repeat(`t", "`, 900) + `t"]}, "t": {"type": "Divider", "props": {"x": {"$template": "` + strings.Repeat("${", 90_000) + `"}}}}`,
		"a long condition":         `"state": {"l": ` + list + `}, "elements": {"c": {"type": "Card", "repeat": {"statePath": "/l"}, "children": ["t"]}, "t": {"type": "Section", "visible": {"$value": {"$template": "` + strings.Repeat("${/a}", 40_000) + `"}, "eq": 1}}}`,
		"a long path":              `"state": {}, "elements": {"c": {"type": "Card", "props": {"title": "x"}, "children": ["` + strings.Repeat(`t", "`, 900) + `t"]}, "t": {"type": "Section", "visible": {"$state": "` + strings.Repeat("~1", 90_000) + `"}}}`,
		"a part that holds itself": `"state": {}, "elements": {"c": {"type": "Card", "visible": true, "props": {"title": "x"}, "children": ["c", "c"]}}`,
	} {
		start := time.Now()
		got, err := Text(parse(t, `{"root": "c", `+spec+`}`), 80, nil)
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s: drawn in %v", name, took)
		}
		if len(got) > mostBytes+1<<10 || err == nil && !strings.HasSuffix(got, "too large)") {
			t.Errorf("%s: %v, %d bytes, ending %q", name, err, len(got), got[max(0, len(got)-60):])
		}
	}
}

// A path too long to name anything is words, and the one after it is still found.
func TestATemplateWithALongPath(t *testing.T) {
	long := "${" + strings.Repeat("c", longestPath+1) + "} "
	if before, path, after, ok := named(long + "${/v}."); before != long || path != "/v" || after != "." || !ok {
		t.Errorf("%q, %q, %q, %v", before, path, after, ok)
	}
}
