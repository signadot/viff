package flowview

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/signadot/tony-format/go-tony/ir"

	"go.viff.dev/viff/internal/charterflow"
	"go.viff.dev/viff/internal/trigger/ids"
	"go.viff.dev/viff/pkg/charterfile"
	"go.viff.dev/viff/pkg/client"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
)

const release = "../charterflow/testdata/release.tony"

func ask(h http.Handler, host, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Host = host
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestThePageIsForThisMachineAlone(t *testing.T) {
	h := Handler(&Source{File: release})
	for host, want := range map[string]int{"127.0.0.1:9799": 200, "localhost:9799": 200, "evil.example": 403, "localhost.evil.example": 403} {
		for _, path := range []string{"/", "/view"} {
			if got := ask(h, host, path).Code; got != want {
				t.Errorf("%s asked as %s: %d, want %d", path, host, got, want)
			}
		}
	}
}

// The page walks these lists, so an empty one is sent as a list and not as null.
func TestAFileHasNoRuns(t *testing.T) {
	var got map[string]json.RawMessage
	if err := json.Unmarshal(ask(Handler(&Source{File: release}), "localhost", "/view").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if string(got["runs"]) != "[]" || string(got["live"]) != "false" {
		t.Errorf("runs %s, live %s", got["runs"], got["live"])
	}
}

// Whoever writes a charter names its options, so a command holds them as words and nothing else.
func TestACommandIsReadBackAsItsWords(t *testing.T) {
	words := []string{"/a b/viff", "a'b", "$(x)", "", "deny; touch /tmp/x", "user:me@example.com", "x\ny"}
	out, err := exec.Command("sh", "-c", `for w in `+command(words...)+`; do printf '%s\0' "$w"; done`).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"); strings.Join(got, "|") != strings.Join(words, "|") {
		t.Errorf("read back as %q", got)
	}
}

const twoSteps = `at: x
strata: [{name: s, level: 1, match: {path: "x"}}]
rules:
- {name: a, stratum: s, condition: {subject: {path: "x.r.*", value: {stage: one}}}, action: {patch: {stage: ran}, spawn: {script: one}, onDone: {patch: {stage: two}}}}
- {name: b, stratum: s, condition: {subject: {path: "x.r.*", value: {stage: two}}}, gates: [{name: g, pose: "Go?"}], action: {patch: {stage: went}, spawn: {script: two}}}
`

func flowOf(t *testing.T, text string) *charterflow.Flow {
	t.Helper()
	docs, err := charterfile.CheckDocs(text, codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	f, err := charterflow.Read(docs)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestASecondTimeRoundLeavesTheFirstBehind(t *testing.T) {
	tr := newTrail(flowOf(t, twoSteps))
	put := func(id, at, status string) { tr.put("x.r.1", id, ids.ChainSep, step{Status: status, At: stamp(at)}) }
	put("x.a@x.r.1@1.10", "2026-01-01T00:00:01Z", "done")
	put("x.b@x.r.1@1.20", "2026-01-01T00:00:02Z", "done")
	put("x.a@x.r.1@1.30", "2026-01-01T00:00:03.12Z", "done")
	put("x.a@x.r.1@1.40", "2026-01-01T00:00:03.123Z", "running")
	got := tr.runs()
	if len(got) != 1 || got[0].Steps["x.a"].Status != "running" {
		t.Fatalf("%+v", got)
	}
	if st, ok := got[0].Steps["x.b"]; ok {
		t.Errorf("a step of the time before is shown: %+v", st)
	}
}

// A question's time is kept to the second and a task's is not, so one asked by a quick task looks
// older than it. One that waits is shown whenever it was asked.
func TestAQuestionThatWaitsIsShown(t *testing.T) {
	for _, status := range []string{"pending", "yes"} {
		tr := newTrail(flowOf(t, twoSteps))
		tr.put("x.r.1", "x.a@x.r.1@1.10", ids.ChainSep, step{Status: "done", At: stamp("2026-01-01T00:00:01Z")})
		tr.put("x.r.1", "x.a@x.r.1@1.30", ids.ChainSep, step{Status: "done", At: stamp("2026-01-01T00:00:05.7Z")})
		tr.put("x.r.1", "x:mirror.trigger.b.g~1", "~", step{Status: status, At: stamp("2026-01-01T00:00:05Z")})
		if got := tr.runs(); got[0].Steps["x:mirror.trigger.b.g"].Status != status {
			t.Errorf("%s: %+v", status, got[0].Steps)
		}
	}
}

// In a circle each step is before and after the other, so the latest of each is kept.
func TestACircleKeepsItsSteps(t *testing.T) {
	tr := newTrail(flowOf(t, `at: x
strata: [{name: s, level: 1, match: {path: "x"}}]
rules:
- {name: a, stratum: s, condition: {subject: {path: "x.r.*", value: {stage: one}}}, action: {patch: {stage: ran}, spawn: {script: one}, onDone: {patch: {stage: two}}}}
- {name: b, stratum: s, condition: {subject: {path: "x.r.*", value: {stage: two}}}, action: {patch: {stage: ran}, spawn: {script: two}, onDone: {patch: {stage: one}}}}
`))
	for i, id := range []string{"x.a@s@1.1", "x.b@s@1.2", "x.a@s@1.3", "x.b@s@1.4"} {
		tr.put("s", id, ids.ChainSep, step{Status: "done", At: stamp("2026-01-01T00:00:0" + string(rune('0'+i)) + "Z")})
	}
	if got := tr.runs(); len(got) != 1 || len(got[0].Steps) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestABusyCharterHidesNoOther(t *testing.T) {
	tr := newTrail(flowOf(t, twoSteps+"---\n"+strings.ReplaceAll(twoSteps, "at: x\n", "at: q\n")))
	for i := range keptRuns + 10 {
		tr.put(entity.RefAt("x", "r", string(rune('a'+i%26))+string(rune('a'+i/26))).String(), "x.a@s@1.1", ids.ChainSep, step{Status: "done", At: "2026-02"})
	}
	tr.put("x.r.quiet", "q.a@s@1.1", ids.ChainSep, step{Status: "done", At: "2026-01"})
	got := tr.runs()
	if len(got) != keptRuns+1 || got[len(got)-1].Subject != "x.r.quiet" {
		t.Errorf("%d runs, the last %s", len(got), got[len(got)-1].Subject)
	}
}

// What a viff answers, drawn: the charter with no address too, an answer's command, and one read of
// viff however many pages ask.
func TestARunningViff(t *testing.T) {
	charter := charterNode(t, strings.Replace(twoSteps, "at: x\n", "at: \"\"\n", 1))
	var reads atomic.Int32
	viff := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		w.Header().Set("Content-Type", "application/tony")
		switch r.URL.Path + "?" + r.URL.Query().Get("at") {
		case "/charter?":
			w.Write([]byte(charter))
		case "/state?mirror.task.instance":
			w.Write([]byte(`{"a@x.r.1@1.10": {status: done, flow: x.r.1, startedAt: "2026-01-01T00:00:01.5Z", ended: "2026-01-01T00:00:01.9Z"}}`))
		case "/state?mirror.ask":
			w.Write([]byte(`{"mirror.trigger.b.g~1a2b": {status: pending, subject: x.r.1, pose: "Go?", posedAt: "2026-01-01T00:00:01Z", options: [{id: proceed}, {id: "deny; x"}]}}`))
		case `/state?x.r."1"`:
			w.Write([]byte(`{stage: two, outcome: null}`))
		default:
			t.Errorf("asked for %s", r.URL)
		}
	}))
	defer viff.Close()
	addr := strings.TrimPrefix(viff.URL, "http://")
	h := Handler(&Source{Client: client.New(addr, ""), From: addr, Viff: []string{"viff", "--addr", addr}})
	w := ask(h, "localhost", "/view?run=x.r.1")
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	var got view
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Runs) != 1 || got.Runs[0].Steps["a"].Status != "done" || len(got.Runs[0].Facts) != 2 {
		t.Fatalf("runs %+v", got.Runs)
	}
	st := got.Runs[0].Steps["mirror.trigger.b.g"]
	if len(st.Answers) != 2 || st.Answers[1].Command != "viff --addr "+addr+" question 'mirror.trigger.b.g~1a2b' --answer 'deny; x'" {
		t.Errorf("answers %+v", st.Answers)
	}
	before := reads.Load()
	ask(h, "localhost", "/view")
	if reads.Load() != before {
		t.Error("a second page read viff again at once")
	}
}

// charterNode is the tree GET /charter answers for one charter file at the root.
func charterNode(t *testing.T, text string) string {
	t.Helper()
	docs, err := charterfile.CheckDocs(text, codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	doc := codec.Unwrap(docs[0])
	tree := &ir.Node{Type: ir.ObjectType}
	for i, k := range doc.Fields {
		if k.String != "at" {
			tree.Fields, tree.Values = append(tree.Fields, k), append(tree.Values, doc.Values[i])
		}
	}
	tree.Fields, tree.Values = append(tree.Fields, ir.FromString("writes")), append(tree.Values, ir.FromString("x"))
	b, err := codec.NodeBytes(tree, codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
