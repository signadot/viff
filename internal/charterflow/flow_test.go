package charterflow

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/charterfile"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
)

func read(t *testing.T, text string) *Flow {
	t.Helper()
	docs, err := charterfile.CheckDocs(text, codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Read(docs)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// drawn is a flow's edges, each as "from -on-> to [if]".
func drawn(f *Flow) []string {
	var out []string
	for _, e := range f.Edges {
		s := e.From + " -" + e.On + "-> " + e.To
		if e.If != "" {
			s += " [" + e.If + "]"
		}
		out = append(out, s)
	}
	return out
}

func TestAReleaseReadsAsItRuns(t *testing.T) {
	text, err := os.ReadFile("testdata/release.tony")
	if err != nil {
		t.Fatal(err)
	}
	got := drawn(read(t, string(text)))
	const q = "release:mirror.trigger."
	for _, want := range []string{
		"#start:release:Every Thursday at 15:00 UTC --> release:weekly#rule",
		"release:weekly#rule --> release.prepare",
		"release.prepare -done-> release.prepare.onDone",
		"release.prepare.onDone -failed-> release.thaw",
		"release.prepare.onDone.onDone -done-> " + q + "tag.approve",
		q + "tag.approve -no-> release.thaw",
		"release.tag -done-> " + q + "schema.approve [build.schema is changes]",
		"release.tag -done-> " + q + "ship.approve [build.schema is same]",
		"release.schema -done-> " + q + "ship.approve",
		q + "ship.approve -yes-> release.deploy",
		"release.deploy -failed-> " + q + "rollback.approve",
		"release.deploy -done-> " + q + "accept.validated",
		"release.deploy -done-> release:went-bad#rule [argocd.production.app.argocd.shop: health is Degraded]",
		q + "accept.validated -no-> " + q + "rollback.approve",
		q + "accept.validated -yes-> release.thaw",
		q + "accept.validated -yes-> release.notes",
		"release.notes -done-> release.notes.onDone",
		"release.notes.onDone -done-> release.notes.onDone.onDone",
		"release.rollback -failed-> release.thaw",
		"release.thaw -done-> release:#end:stage: closed · thaw: done",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("no edge %s", want)
		}
	}
	// Nothing goes from the tag straight to production, nor back to the start.
	for _, e := range got {
		if strings.HasPrefix(e, "release:weekly") && !strings.HasSuffix(e, "> release.prepare") {
			t.Errorf("a new release starts anywhere but at the start: %s", e)
		}
		if strings.HasPrefix(e, "release.tag ") && strings.Contains(e, "release.deploy") {
			t.Errorf("a release reaches production with nobody asked: %s", e)
		}
		if strings.HasSuffix(e, "> release.prepare") && !strings.HasPrefix(e, "#start") && !strings.HasPrefix(e, "release:weekly") {
			t.Errorf("a release that is under way is prepared again: %s", e)
		}
	}
}

func TestWhatOneRuleWritesLeadsToAnother(t *testing.T) {
	charter := func(writes, asks string) string {
		return "at: x\nstrata: [{name: s, level: 1, match: {path: \"x.r\"}}]\nrules:\n" +
			"- name: a\n  stratum: s\n  condition: {subject: {path: \"x.r.*\", value: {stage: one, kind: big}}}\n  action: {patch: " + writes + "}\n" +
			"- name: b\n  stratum: s\n  condition: {subject: {path: \"x.r.*\", value: " + asks + "}}\n  action: {patch: {stage: end}}\n"
	}
	for _, tc := range []struct{ name, writes, asks, want string }{
		{"the value it asks for", "{stage: two}", "{stage: two}", "yes"},
		{"another value", "{stage: two}", "{stage: three}", "no"},
		{"a value another field keeps", "{stage: two}", "{stage: two, kind: big}", "yes"},
		{"a value another field cannot have", "{stage: two}", "{stage: two, kind: small}", "no"},
		{"a field nobody has said", "{stage: two}", "{stage: two, size: 3}", "size is 3"},
		{"a value worked out at the firing", "{stage: .[subject.value.next]}", "{stage: two}", "stage is two"},
		{"one of several", "{stage: two}", "{stage: !or [two, three]}", "yes"},
		{"none of several", "{stage: four}", "{stage: !or [two, three]}", "no"},
		{"a field that is there", "{stage: two}", "{stage: null}", "yes"},
		{"a field that must not be there", "{stage: two}", "!not {stage: null}", "no"},
		{"a field taken away", "{stage: !delete null}", "!not {stage: null}", "yes"},
		{"another kind of number", "{stage: 2}", "{stage: 2.0}", "no"},
		{"nothing it asks about", "{note: hello}", "{stage: one}", "no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := "no"
			for _, e := range read(t, charter(tc.writes, tc.asks)).Edges {
				if e.From == "x:a#rule" && e.To == "x:b#rule" {
					got = cmp(e.If, "yes")
				}
			}
			if got != tc.want {
				t.Errorf("%s then %s: %s, want %s", tc.writes, tc.asks, got, tc.want)
			}
		})
	}
}

const strata = "strata: [{name: s, level: 1, match: {path: \"x\"}}, {name: t, level: 2, match: {path: \"y\"}}]\nrules:\n"

func TestTheFlowFollowsTheEngine(t *testing.T) {
	const ab = "- {name: b, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: two}}}, action: {patch: {stage: end}}}\n"
	for _, tc := range []struct {
		name, rules string
		want        []string
		not         []string // what no edge may contain
	}{
		{"a circle starts at its first rule",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: one}}}, action: {patch: {stage: two}}}\n" +
				"- {name: b, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: two}}}, action: {patch: {stage: one}}}\n",
			[]string{"#start:x:x.r.*: stage is one --> x:a#rule", "x:a#rule --> x:b#rule", "x:b#rule --> x:a#rule"}, []string{"stage is two --> x:b"}},
		{"a rule that leads to itself alone has a start",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*'}}, action: {patch: {seen: true}}}\n",
			[]string{"#start:x:x.r.* --> x:a#rule"}, nil},
		{"a patch beside a sequence",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: one}}}, action: {patch: {stage: two}, seq: [{spawn: {script: one}}, {spawn: {script: two}}]}}\n" + ab,
			[]string{"x.a.seq.0 --> x:b#rule", "x.a.seq.0 -done-> x.a.seq.1"}, nil},
		{"a patch that is no object",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*', value: 1}}, action: {patch: 2}}\n" +
				"- {name: b, stratum: s, condition: {subject: {path: 'x.r.*', value: 2}}, action: {patch: 3}}\n",
			[]string{"x:a#rule --> x:b#rule", "x:b#rule --> x:#end:done"}, nil},
		{"what another rule waits for beside its subject",
			"- {name: a, stratum: s, condition: {subject: {path: x.r.main}}, action: {patch: {state: green}}}\n" +
				"- {name: b, stratum: s, condition: {subject: {path: 'x.q.*', value: {stage: two}}, when: {path: x.r.main, value: {state: green}}}, action: {patch: {stage: end}}}\n" +
				"- {name: c, stratum: s, condition: {subject: {path: 'x.q.*', value: {stage: two}}, when: {path: x.r.main, value: {state: red}}}, action: {patch: {stage: end}}}\n",
			[]string{"x:a#rule --> x:b#rule [x.q.*: stage is two]"}, []string{"x:a#rule --> x:c"}},
		{"a derive stands under its rule and its subject",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*'}}, action: {derive: [{path: y.d, value: {stage: new}}]}}\n" +
				"- {name: deep, stratum: t, condition: {subject: {path: 'y.d.a.x.r.*', value: !not {seen: null}}}, action: {patch: {seen: true}}}\n" +
				"- {name: any, stratum: t, condition: {subject: {path: 'y.d..', value: {stage: new}}}, action: {patch: {stage: old}}}\n" +
				"- {name: flat, stratum: t, condition: {subject: {path: 'y.d.*'}}, action: {patch: {seen: true}}}\n",
			[]string{"x:a#rule --> x:deep#rule", "x:a#rule --> x:any#rule"}, []string{"x:a#rule --> x:flat"}},
		{"a derive stands under the step that makes it",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: one}}}, gates: [{name: g, pose: Go}], onDenied: {derive: [{path: y.d, value: {n: 1}}]}, action: {patch: {stage: two}, seq: [{spawn: {script: one}}, {derive: [{path: y.d, value: {n: 1}}]}], onDone: {derive: [{path: y.d, value: {n: 1}}]}}}\n" +
				"- {name: denied, stratum: t, condition: {subject: {path: 'y.d.\"a.onDenied\".x.r.*'}}, action: {patch: {seen: true}}}\n" +
				"- {name: second, stratum: t, condition: {subject: {path: 'y.d.\"a.seq.1\".x.r.*'}}, action: {patch: {seen: true}}}\n" +
				"- {name: done, stratum: t, condition: {subject: {path: 'y.d.\"a.onDone\".x.r.*'}}, action: {patch: {seen: true}}}\n" +
				"- {name: none, stratum: t, condition: {subject: {path: 'y.d.a.x.r.*'}}, action: {patch: {seen: true}}}\n",
			[]string{"x:mirror.trigger.a.g -no-> x:denied#rule", "x.a.seq.0 -done-> x:second#rule", "x.a.seq.0 -done-> x:done#rule"}, []string{"-> x:none#rule [", "done-> x:none", "no-> x:none"}},
		{"a field read from the root by an operator below it",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: one}}}, action: {patch: {cap: 1}}}\n" +
				"- {name: b, stratum: s, condition: {subject: {path: 'x.r.*', value: {used: !ge.get-path(root) cap}}}, action: {patch: {used: 0}}}\n",
			[]string{"x:a#rule --> x:b#rule [used matches !ge.get-path(root) cap]"}, nil},
		{"a derive of each element",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*'}}, action: {derive: [{path: y.d, value: !each {over: '.[subject.value.items]', id: '.[item.name]', value: {stage: new}}}]}}\n" +
				"- {name: b, stratum: t, condition: {subject: {path: 'y.d.*', value: {stage: new}}}, action: {patch: {stage: old}}}\n",
			[]string{"x:a#rule --> x:b#rule"}, nil},
		{"a derive into a record another rule fills too",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*'}}, action: {derive: [{path: y.d, id: '.[subject.name]', value: {one: true}}]}}\n" +
				"- {name: b, stratum: t, condition: {subject: {path: 'y.d.*', value: {one: true, two: true}}}, action: {patch: {one: false}}}\n",
			[]string{"x:a#rule --> x:b#rule [two is true]"}, nil},
		{"a latch said with has-path",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*', value: !not.has-path reviewed}}, action: {patch: {reviewed: started}}}\n",
			[]string{"#start:x:New record at x.r.* --> x:a#rule"}, []string{"x:a#rule --> x:a"}},
		{"a field taken away satisfies nothing, a refusal included",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: one}}}, action: {patch: {stage: !delete null}}}\n" +
				"- {name: b, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: !not closed}}}, action: {patch: {stage: closed}}}\n",
			nil, []string{"x:a#rule --> x:b"}},
		{"a field another rule may change while a task runs",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: one}}}, action: {patch: {lint: started}, spawn: {script: lint}, onDone: {patch: {lint: ok}}}}\n" +
				"- {name: b, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: ready, lint: ok}}}, action: {patch: {stage: end}}}\n",
			[]string{"x.a -done-> x:b#rule [stage is ready]"}, nil},
		{"a gate that says only who answers",
			"- {name: a, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: one}}}, gates: [{name: g, answerersFrom: owner}], action: {patch: {stage: end}}}\n",
			[]string{"x:mirror.trigger.a.g -yes-> x:#end:stage: end"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := drawn(read(t, "at: x\n"+strata+tc.rules))
			for _, want := range tc.want {
				if !slices.Contains(got, want) {
					t.Errorf("no edge %s", want)
				}
			}
			for _, not := range tc.not {
				if slices.ContainsFunc(got, func(e string) bool { return strings.Contains(e, not) }) {
					t.Errorf("an edge with %s", not)
				}
			}
			if t.Failed() {
				t.Log(strings.Join(got, "\n"))
			}
		})
	}
}

func TestOneRecordAtTwoPaths(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"x.r.*", "x.r.1", true}, {"x.r.*", "x.r", false}, {"x.r.*", "x.r.1.y", false}, {"x.r", "y.r", false},
		{"x..", "x", true}, {"x..", "x.r.1", true}, {"x..f", "x.a.b.f", true}, {"x.d.f1", "x.d..finding", false},
		{"x.d.f1", "x..d..f1", true}, {"x..a", "x.b..", true}, {"x..a", "y..", false},
	} {
		a, err := match.ParseExpr(tc.a)
		if err != nil {
			t.Fatal(err)
		}
		b, err := match.ParseExpr(tc.b)
		if err != nil {
			t.Fatal(err)
		}
		if samePlace(a, b) != tc.want || samePlace(b, a) != tc.want {
			t.Errorf("%s and %s: want %v", tc.a, tc.b, tc.want)
		}
	}
}

// Two charters with one schedule each have their own start, and a write in one leads to the other.
func TestTwoCharters(t *testing.T) {
	one := func(at, stage, next string) string {
		return "at: " + at + "\nschedules: [{name: daily, every: 24h}]\nstrata: [{name: s, level: 1, match: {path: \"x\"}}]\nrules:\n" +
			"- {name: tick, stratum: s, condition: {subject: {path: 'mirror.schedule.\"" + at + ":daily\".tick.*'}}, action: {derive: [{path: " + at + "log, value: {a: 1}}]}}\n" +
			"- {name: step, stratum: s, condition: {subject: {path: 'x.r.*', value: {stage: " + stage + "}}}, action: {patch: {stage: " + next + "}}}\n"
	}
	got := drawn(read(t, one("p", "one", "two")+"---\n"+one("q", "two", "three")))
	for _, want := range []string{"#start:p:Every 1 days --> p:tick#rule", "#start:q:Every 1 days --> q:tick#rule", "p:step#rule --> q:step#rule"} {
		if !slices.Contains(got, want) {
			t.Errorf("no edge %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
}

// A task's node is named as the engine names its tasks, for an address it has to rewrite too.
func TestATaskIsNamedAsTheEngineNamesIt(t *testing.T) {
	for _, at := range []string{"x", `team."acme/app"`, `team."v1.2"`} {
		text := "at: '" + at + "'\n" + strata + "- {name: a, stratum: s, condition: {subject: {path: 'x.r.*'}}, action: {spawn: {script: one}, onDone: {seq: [{spawn: {script: two}}]}}}\n"
		segs, err := charterfile.AddrSegs(at)
		if err != nil {
			t.Fatal(err)
		}
		rec := obligation.Record{Rev: queue.Rev{At: at, Rule: "a"}, Subject: entity.RefAt("x", "r", "1")}
		var have []string
		for _, n := range read(t, text).Nodes {
			have = append(have, n.ID)
		}
		for _, pos := range []obligation.Pos{"", ".onDone[0]"} {
			rec.At = pos
			want, _, _ := strings.Cut(rec.TaskID(), "@")
			if !slices.Contains(have, want) {
				t.Errorf("%v: no node %s in %q", segs, want, have)
			}
		}
	}
}

// satisfies says yes or no only where the engine's own match does.
func TestAnAnswerIsTheEngines(t *testing.T) {
	docs := []string{"{}", "{a: 1}", "{a: null}", "{a: two}", "{a: {b: 1}}", "{a: {b: 1}, c: x}", "{a: [1, 2]}", "3", "x"}
	patterns := []string{"null", "{}", "{a: null}", "{a: 1}", "{a: !not 1}", "{a: !not null}", "{a: !not.or [1, two]}", "{a: !or [1, two]}", "!not {a: null}",
		"!not {a: 1}", "!has-path a", "!not.has-path a", "!has-path a.b", "!not.has-path a.b", "{a: {b: 1}}", "{a: {b: null}}", "!and [{a: null}, {c: x}]",
		"!or [{a: 1}, {c: x}]", "{a: !glob \"t*\"}", "{a: !not.glob \"t*\"}", "3", "x", "!or {a: 1, b: 2}", "{a: [1, 2]}"}
	node := func(text string) *ir.Node {
		n, err := codec.ParseNode([]byte(text), codec.Tony)
		if err != nil {
			t.Fatal(text, err)
		}
		return codec.Unwrap(n)
	}
	sure := 0
	for _, d := range docs {
		for _, p := range patterns {
			doc, pattern := node(d), node(p)
			want, err := entity.SafeMatch(doc, pattern)
			if err != nil {
				continue
			}
			v, _ := satisfies(pattern, whole(doc), "")
			if v != maybe {
				sure++
			}
			if v == yes && !want || v == no && want {
				t.Errorf("%s asked of %s: %v, and the engine says %v", p, d, v == yes, want)
			}
			if want { // what a match requires is true of the value it matched
				if v, _ := satisfies(pattern, required(pattern), ""); v == no {
					t.Errorf("%s matches %s, and what it requires does not satisfy it", p, d)
				}
			}
		}
	}
	if sure < 150 {
		t.Errorf("only %d of the answers were sure", sure)
	}
}

func whole(n *ir.Node) *known {
	if n.Type != ir.ObjectType {
		return &known{state: constant, scalar: n}
	}
	out := &known{state: object, whole: true, fields: map[string]*known{}}
	for i, k := range n.Fields {
		out.fields[k.String] = whole(n.Values[i])
	}
	return out
}

// Every charter the repository holds reads, and every edge joins two nodes that are there.
func TestEveryExampleReads(t *testing.T) {
	read := 0
	for _, root := range []string{"../../docs", "../../scripts", "../../deploy", "testdata"} {
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".tony" {
				return err
			}
			text, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			docs, err := charterfile.CheckDocs(string(text), codec.Tony)
			if err != nil {
				return nil // some other document
			}
			f, err := Read(docs)
			if err != nil {
				t.Errorf("%s: %v", path, err)
				return nil
			}
			read++
			have := map[string]bool{}
			for _, n := range f.Nodes {
				have[n.ID] = true
			}
			for _, e := range f.Edges {
				if !have[e.From] || !have[e.To] {
					t.Errorf("%s: %q to %q joins nothing", path, e.From, e.To)
				}
			}
			return nil
		})
	}
	t.Logf("%d files of charters", read)
	if read < 5 {
		t.Errorf("only %d files read", read)
	}
}
