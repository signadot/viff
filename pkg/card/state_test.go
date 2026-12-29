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
		w := &writer{read: mostRead, scope: scope{state: entity.Get(all, "state"), index: -1}, left: mostElements, room: mostBytes, width: 80,
			paint: func(_ Tone, s string) string { return s }, moves: map[string]bool{}, els: map[string]*ir.Node{}}
		// A part that says what it was given, and not how it looks.
		var got []string
		x := entity.Get(els, "x")
		draw := func() {
			if v := entity.Get(x, "visible"); v == nil || w.holds(v) {
				got = append(got, w.scalar(w.value(entity.Get(entity.Get(x, "props"), "v"))))
			}
		}
		r := entity.Get(els, "r")
		if by := entity.Get(r, "repeat"); by == nil {
			if v := entity.Get(r, "visible"); v == nil || w.holds(v) {
				draw()
			}
		} else {
			element, each := ofEach(entity.Get(r, "visible"))
			if !slices.ContainsFunc(element, func(c *ir.Node) bool { return !w.holds(c) }) {
				w.repeat(by, each, draw)
			}
		}
		var want []string
		for _, v := range entity.Get(c, "draws").Values {
			want = append(want, v.String)
		}
		if !slices.Equal(got, want) {
			t.Errorf("draws %q, want %q\nr: %v\nx: %v", got, want, entity.ToObj(r), entity.ToObj(x))
		}
	}
}

func TestACardMayDependOnItsState(t *testing.T) {
	got, err := Text(parse(t, `{"root": "c", "state": {"v": "v2", "risky": false, "n": 3, "tests": [{"name": "unit", "ok": true}, {"name": "e2e", "ok": false}]}, "elements": {
		"c": {"type": "Card", "props": {"title": {"$template": "Release ${/v}: ${/n} changes"}}, "children": ["w", "s", "b"]},
		"w": {"type": "Callout", "props": {"tone": "bad", "text": "Look out"}, "visible": {"$state": "/risky"}},
		"s": {"type": "Steps", "props": {"title": "Tests"}, "children": ["t"], "repeat": {"statePath": "/tests"}},
		"t": {"type": "Step", "props": {"title": {"$item": "name"}, "status": {"$cond": {"$item": "ok"}, "$then": "done", "$else": "failed"}}},
		"b": {"type": "Text", "props": {"content": {"$bindState": "/v"}}}}}`), 80, nil)
	want := "│ Release v2: 3 changes\n│\n│ Tests\n│ ✓ unit\n│ ✗ e2e\n│\n│ (Text is not shown: it depends on something text cannot work out)"
	if err != nil || got != want {
		t.Errorf("%v\n%s\nwant\n%s", err, got, want)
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
