package viffd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
)

func get(t *testing.T, ts *httptest.Server, path string) (int, string) {
	t.Helper()
	resp := getAs(t, ali, ts.URL+path)
	return resp.StatusCode, readBody(t, resp)
}

// oneLine is a document's text with its white space run together.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// WHAT A SERVER THAT RUNS RULES AS RECORDS SAYS OF ITS CHARTERS is read from the charters'
// heads and what the reconciler has said, and from no engine: the listing with each rule's
// trouble and the address's schedules, one rule or one level by name, where a name that is
// not at an address is, and the status's census, count of firings and count of failures.
func TestWhatARecordsServerSaysOfItsCharters(t *testing.T) {
	_, ts, system := recordsServer(t)
	// The base charter's clock fires at each minute of the wall clock, and the status counts
	// it: a count is right from what the test's rules fired up to that and one more for each
	// minute that began since here. One run in eight crossed a minute and counted one over.
	began := time.Now().Truncate(time.Minute)
	firedIs := func(got int64, want int64) bool {
		ticks := int64(time.Now().Truncate(time.Minute).Sub(began) / time.Minute)
		return got >= want && got <= want+ticks
	}
	// good fires about demo.pr.1, which the server's start wrote, and goes right. bad fires
	// about demo.odd.2 and cannot work its patch out: it would land on a list. Neither reads
	// what the other writes, so each fires once (a rule is asked again about every subject
	// it selects at each commit that changes something it reads: bind.Rules.Matched).
	if _, _, err := entity.As(system, "user:"+ali).Write(entity.Write{At: entity.RefAt("demo", "odd", "2").At(),
		Value: entity.Obj{"stage": "odd", "list": []any{1, 2}}.Payload()}); err != nil {
		t.Fatal(err)
	}
	if code, body := install(t, ts, "", `at: demo
strata:
- {name: work, level: 0, match: {path: demo.pr}}
schedules:
- {name: nightly, every: 24h}
rules:
- {name: good, condition: {subject: {path: "demo.pr.*", value: {stage: open}}}, action: {patch: {stage: seen}}}
- {name: bad, condition: {subject: {path: "demo.odd.*", value: {stage: odd}}}, action: {patch: {list: {first: 1}}}}
---
at: demo.sub
rules:
- {name: under, condition: {subject: {path: "demo.sub.*", value: {a: todo}}}, action: {patch: {a: done}}}
`); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	eventually(t, "the two firings over", func() bool {
		st := statusOf(t, ts)
		return st.Firings != nil && st.Firings.Failed == 1 && entity.Str(mustGet(t, system, entity.RefAt("demo", "pr", "1")), "stage") == "seen"
	})

	// The status: one firing left its gate and went right, one left it and failed; the census.
	st := statusOf(t, ts)
	if !firedIs(int64(st.Fired), 2) || st.Firings == nil || st.Firings.Failed != 1 || st.Firings.Unread != 0 {
		t.Errorf("status: fired %d, firings %+v; want 2 fired, 1 failed", st.Fired, st.Firings)
	}
	census, err := codec.NodeBytes(st.Charter, codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	demo := entity.Get(entity.Get(st.Charter, "children"), "demo")
	if num(t, demo, "rules") != 2 || num(t, demo, "strata") != 1 || num(t, entity.Get(entity.Get(demo, "children"), "sub"), "rules") != 1 ||
		num(t, entity.Get(entity.Get(demo, "children"), "sub"), "strata") != 0 {
		t.Errorf("the census: %s; want demo with 2 rules and 1 level, and demo.sub with 1 rule", census)
	}

	// The listing: bad's trouble on bad and on nothing else, and the schedule.
	code, listing := get(t, ts, "/charter?at=demo&depth=0&format=tony")
	if code != http.StatusOK {
		t.Fatalf("the listing = %d %s", code, listing)
	}
	node, err := codec.ParseNode([]byte(listing), codec.Tony)
	if err != nil {
		t.Fatalf("the listing %q: %v", listing, err)
	}
	listed := map[string]entity.Payload{}
	for _, rule := range entity.Get(node, "rules").Values {
		listed[entity.Str(rule, "name")] = rule
	}
	if len(listed) != 2 || entity.Get(listed["good"], "trouble") != nil {
		t.Errorf("the listing's rules: %s; want good and bad, and no trouble on good", oneLine(listing))
	}
	troubles := entity.Get(listed["bad"], "trouble")
	if troubles == nil || len(troubles.Values) != 1 {
		t.Fatalf("bad's trouble in the listing: %s; want one entry", oneLine(listing))
	}
	went := troubles.Values[0]
	if entity.Str(went, "kind") != "failed" || entity.Str(went, "chain") != "bad" || entity.Str(went, "subject") != `demo.odd."2"` ||
		entity.Str(went, "why") == "" || num(t, went, "count") != 1 || entity.Get(went, "rule") != nil {
		t.Errorf("bad's trouble: %s", oneLine(listing))
	}
	if sched := entity.Get(node, "schedules"); sched == nil || len(sched.Values) != 1 || entity.Str(sched.Values[0], "id") != "demo:nightly" {
		t.Errorf("the listing's schedules: %s; want nightly", oneLine(listing))
	}
	if levels := entity.Get(node, "strata"); levels == nil || len(levels.Values) != 1 || entity.Str(levels.Values[0], "name") != "work" {
		t.Errorf("the listing's levels: %s; want work", oneLine(listing))
	}

	// One rule or one level by name, at its address and nowhere else.
	if code, body := get(t, ts, "/charter/good?at=demo&format=tony"); code != http.StatusOK ||
		!strings.Contains(oneLine(body), "name: good") || !strings.Contains(oneLine(body), "stage: seen") || strings.Contains(body, "bad") {
		t.Errorf("the rule good at demo = %d %s", code, oneLine(body))
	}
	if code, body := get(t, ts, "/charter/work?at=demo&format=tony"); code != http.StatusOK || !strings.Contains(oneLine(body), "name: work") ||
		!strings.Contains(oneLine(body), "level: 0") {
		t.Errorf("the level work at demo = %d %s", code, oneLine(body))
	}
	for _, path := range []string{"/charter/nosuch?at=demo", "/charter/good?at=demo.sub", "/charter/under?at=demo", "/charter/good?at=elsewhere"} {
		if code, body := get(t, ts, path); code != http.StatusNotFound {
			t.Errorf("%s = %d %s, want not found", path, code, body)
		}
	}
	if code, body := get(t, ts, "/charter/under?at=demo.sub&format=tony"); code != http.StatusOK || !strings.Contains(oneLine(body), "name: under") {
		t.Errorf("the rule under at demo.sub = %d %s", code, oneLine(body))
	}

	// A name reached for at an address that does not hold it: where it is.
	if code, body := get(t, ts, "/charter?path=demo.rules.under"); code != http.StatusNotFound ||
		!strings.Contains(body, `demo.sub has a rule called "under"`) {
		t.Errorf("under reached for at demo = %d %s; want not found, naming demo.sub", code, body)
	}
	if code, body := get(t, ts, "/charter?path=demo.sub.strata.work"); code != http.StatusNotFound ||
		!strings.Contains(body, `demo has a level called "work"`) {
		t.Errorf("work reached for at demo.sub = %d %s; want not found, naming demo", code, body)
	}
	if code, body := get(t, ts, "/charter?path=demo.rules.nosuch"); code != http.StatusNotFound || strings.Contains(body, "called") {
		t.Errorf("a name nothing holds = %d %s; want not found, naming nowhere", code, body)
	}

	// A rule installed again with its mistake corrected is a new revision, and reads clean.
	if code, body := install(t, ts, "?at=demo", `{name: bad, condition: {subject: {path: "demo.odd.*", value: {stage: odd}}}, action: {patch: {stage: fixed}}}`); code != http.StatusCreated {
		t.Fatalf("the corrected install = %d %s", code, body)
	}
	eventually(t, "the corrected rule firing", func() bool {
		return entity.Str(mustGet(t, system, entity.RefAt("demo", "odd", "2")), "stage") == "fixed"
	})
	if _, listing := get(t, ts, "/charter?at=demo&depth=0&format=tony"); strings.Contains(listing, "trouble") {
		t.Errorf("the listing after the correction still says trouble: %s", oneLine(listing))
	}
	if st := statusOf(t, ts); st.Firings != nil || !firedIs(int64(st.Fired), 3) {
		// The marks say which rule fired about which subject, and at which commit it matched.
		marks := func(at ...string) string {
			return oneLine(fmt.Sprint(entity.ToObj(entity.Get(entity.Get(mustGet(t, system, entity.RefAt(at...)), "@sys"), "charter"))))
		}
		t.Errorf("status after the correction: fired %d, firings %+v; want 3 fired and none failed\nthe marks on demo.odd.2: %s\nthe marks on demo.pr.1: %s",
			st.Fired, st.Firings, marks("demo", "odd", "2"), marks("demo", "pr", "1"))
	}

	// An address with schedules and no rule has its node in the tree; and a rule that a
	// suspension holds whole is counted suspended in the census, where it stands and nowhere
	// else.
	if code, body := install(t, ts, "", "at: demo.only\nschedules:\n- {name: tick, every: 24h}\n"); code != http.StatusCreated {
		t.Fatalf("the schedules' install = %d %s", code, body)
	}
	_, tree := get(t, ts, "/charter?format=tony")
	whole, err := codec.ParseNode([]byte(tree), codec.Tony)
	if err != nil {
		t.Fatalf("the tree %q: %v", tree, err)
	}
	only := entity.Get(entity.Get(entity.Get(entity.Get(whole, "children"), "demo"), "children"), "only")
	if sched := entity.Get(only, "schedules"); sched == nil || len(sched.Values) != 1 || entity.Str(sched.Values[0], "id") != "demo.only:tick" ||
		len(entity.Get(only, "rules").Values) != 0 {
		t.Errorf("the tree at demo.only: %s; want the schedule tick and no rules", oneLine(tree))
	}
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:good", why: a test}`); code != http.StatusOK {
		t.Fatalf("the suspension answered %d: %s", code, body)
	}
	// One about a single subject holds no rule whole, and is not counted.
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:bad", subject: demo.odd.2, why: a test}`); code != http.StatusOK {
		t.Fatalf("the suspension about one subject answered %d: %s", code, body)
	}
	top := statusOf(t, ts).Charter
	demo = entity.Get(entity.Get(top, "children"), "demo")
	if held := entity.Get(demo, "suspended"); held == nil || len(held.Values) != 1 || held.Values[0].String != "good" ||
		entity.Get(entity.Get(entity.Get(demo, "children"), "sub"), "suspended") != nil || entity.Get(top, "suspended") != nil {
		b, _ := codec.NodeBytes(top, codec.Tony)
		t.Errorf("the census under a suspension of demo:good: %s; want good suspended at demo and nothing elsewhere", oneLine(string(b)))
	}
}

func num(t *testing.T, p entity.Payload, field string) int64 {
	t.Helper()
	n := entity.Get(p, field)
	if n == nil || n.Int64 == nil {
		return -1
	}
	return *n.Int64
}

// The status counts the tasks the firings have in hand and what the suspensions hold among
// them, and words said to what a charter or a subject selects reach a firing's task as words
// said to it by its id do.
func TestTheStatusAndASayReachAFiringsTask(t *testing.T) {
	_, ts, system, id := running(t)
	if st := statusOf(t, ts); st.Flows.Tasks != 1 || st.Flows.Subjects != 1 || st.Suspensions != nil {
		t.Fatalf("status with one task in hand: flows %+v, suspensions %+v", st.Flows, st.Suspensions)
	}

	// said is the asks called say that are to the task.
	said := func() (n int) {
		for _, e := range entity.Below(system, func(entity.Ref) bool { return true }, 1, mirror.AskRef("x").Segs()[:len(mirror.AskRef("x").Segs())-1]...) {
			if entity.Str(e.Payload, "name") == "say" && entity.Str(entity.Get(e.Payload, mirror.ToField), "task") == id {
				n++
			}
		}
		return n
	}
	affected := func(body string) int64 {
		var out api.Steered
		if err := codec.Unmarshal([]byte(body), &out, codec.Tony); err != nil {
			t.Fatalf("reading %q: %v", body, err)
		}
		return int64(out.Affected)
	}
	// By its id: the task is reached, and being a script it takes no words, so the say is
	// refused and its ask stands, dropped. That ask is how a say that reached it is told here.
	if code, body := flowDo(t, ts, "say", `{task: "`+id+`", text: by its id}`); code != http.StatusConflict {
		t.Fatalf("words said to a script by its id answered %d: %s, want a conflict", code, body)
	}
	if said() != 1 {
		t.Fatalf("after words said by its id, %d asks to the task, want 1", said())
	}
	// By what selects it: it is reached the same, one more ask each time, and none took them.
	for i, sel := range []string{`charter: "demo:long"`, `subject: demo.pr.1`, `charter: demo, recursive: true`} {
		code, body := flowDo(t, ts, "say", `{`+sel+`, text: by selection}`)
		if code != http.StatusOK || affected(body) != 0 {
			t.Fatalf("words said to %s answered %d: %s, want none affected", sel, code, body)
		}
		if said() != 2+i {
			t.Fatalf("after words said to %s, %d asks to the task, want %d", sel, said(), 2+i)
		}
	}
	// A selection that covers no firing reaches nothing.
	for _, sel := range []string{`charter: "demo:other"`, `subject: demo.pr.2`} {
		if code, body := flowDo(t, ts, "say", `{`+sel+`, text: to nobody}`); code != http.StatusOK || affected(body) != 0 {
			t.Errorf("words said to %s answered %d %s, want nothing affected", sel, code, body)
		}
	}
	if said() != 4 {
		t.Errorf("after words said to nobody, %d asks to the task, want 4 still", said())
	}

	// Under a suspension that covers the firing: one in force, holding its one task.
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:long", why: a test}`); code != http.StatusOK {
		t.Fatalf("the suspension answered %d: %s", code, body)
	}
	st := statusOf(t, ts)
	if st.Suspensions == nil || *st.Suspensions != (api.SuspensionCount{Count: 1, Tasks: 1, Subjects: 1}) {
		t.Errorf("status under the suspension: %+v, want one in force holding one task about one subject", st.Suspensions)
	}
	// One that covers nothing in hand is in force and holds nothing more.
	if code, body := flowDo(t, ts, "suspend", `{charter: "demo:long", subject: demo.pr.2, why: a test}`); code != http.StatusOK {
		t.Fatalf("the second suspension answered %d: %s", code, body)
	}
	if st := statusOf(t, ts); st.Suspensions == nil || *st.Suspensions != (api.SuspensionCount{Count: 2, Tasks: 1, Subjects: 1}) {
		t.Errorf("status under two suspensions: %+v, want two in force and the one task counted once", st.Suspensions)
	}

	// A second rule's task about the same subject, held too: two tasks, about one subject.
	// (long left the subject's stage started, which is what this one selects.)
	if code, body := install(t, ts, "?at=demo", `{name: other, condition: {subject: {path: "demo.pr.*", value: {stage: started}}}, action: {spawn: {script: "sleep 300"}, onDone: {patch: {stage: checked}}}}`); code != http.StatusCreated {
		t.Fatalf("the second rule's install answered %d: %s", code, body)
	}
	eventually(t, "the second rule's firing with its task", func() bool {
		recs, err := obligation.Records(system)
		n := 0
		for _, r := range recs {
			if r.At != obligation.Gate && len(r.Outside) == 1 {
				n++
			}
		}
		return err == nil && n == 2
	})
	if code, body := flowDo(t, ts, "suspend", `{charter: demo, recursive: true, why: a test}`); code != http.StatusOK {
		t.Fatalf("the suspension of the charter answered %d: %s", code, body)
	}
	if st := statusOf(t, ts); st.Suspensions == nil || *st.Suspensions != (api.SuspensionCount{Count: 3, Tasks: 2, Subjects: 1}) {
		t.Errorf("status with two rules' tasks about one subject held: %+v, want three in force, two tasks, one subject", st.Suspensions)
	}
	if st := statusOf(t, ts); st.Flows.Tasks != 2 || st.Flows.Subjects != 1 {
		t.Errorf("status with two rules' tasks about one subject: flows %+v, want two tasks about one subject", st.Flows)
	}
}

func installAnswer(t *testing.T, ts *httptest.Server, query, charter string) []api.InstalledPackage {
	t.Helper()
	code, body := install(t, ts, query, charter)
	var out api.Installed
	if err := codec.Unmarshal([]byte(body), &out, codec.Tony); code != http.StatusCreated || err != nil {
		t.Fatalf("install = %d %s (%v)", code, body, err)
	}
	return out.Installed
}

// An install where rules run as records says of each rule what its author may not have meant,
// as an install does today: a gate whose refusal leaves the subject where it was, and a derive
// that writes a field another rule's patch writes, said of whichever of the two the request
// brought. A rule with nothing to say says nothing, and no rule is held.
func TestAQueuedInstallSaysWhatARuleMayNotMean(t *testing.T) {
	_, ts, _ := recordsServer(t)
	got := installAnswer(t, ts, "?at=demo", `{name: asks-again, condition: {subject: {path: "demo.pr.*", value: {stage: open}}},
		gates: [{name: approval, mode: ask}], action: {patch: {stage: reviewed}}}`)
	if len(got) != 1 || got[0].At != "demo" || got[0].Rules != 1 || len(got[0].Held) != 0 || len(got[0].Notes) != 1 ||
		got[0].Notes[0].Rule != "asks-again" || !strings.Contains(got[0].Notes[0].Note, "onDenied") || !strings.Contains(got[0].Notes[0].Note, `gate "approval" blocks`) {
		t.Fatalf("a gate with no refusal: %+v, want the one note on asks-again", got)
	}
	got = installAnswer(t, ts, "?at=demo", `{name: plain, condition: {subject: {path: "demo.task.*", value: {priority: high}}}, action: {patch: {priority: escalated}}}`)
	if len(got) != 1 || got[0].Rules != 1 || len(got[0].Notes) != 0 || len(got[0].Held) != 0 {
		t.Fatalf("a plain rule: %+v, want nothing said", got)
	}

	// The deriver first: nothing patches what it derives yet. Then the rule that patches the
	// same field at the address the derive covers: the note is the deriver's, said at the
	// install that brought the other.
	levels := func(at string) string {
		return "at: " + at + "\nstrata:\n- {name: low, level: 0, match: {path: " + at + ".src}}\n- {name: high, level: 10, match: {path: " + at + ".item}}\nrules:\n"
	}
	marks := func(at string) string {
		return `{name: marks, stratum: low, condition: {subject: {path: "` + at + `.src.*", value: {kind: pr}}}, action: {derive: [{id: one, path: ` + at + `.item, value: {reviewed: pending}}]}}`
	}
	flow := func(at string) string {
		return `{name: flow, stratum: high, condition: {subject: {path: "` + at + `.item.one", value: {reviewed: pending}}}, action: {patch: {reviewed: done}}}`
	}
	got = installAnswer(t, ts, "", levels("demo")+"- "+marks("demo")+"\n")
	if len(got) != 1 || len(got[0].Notes) != 0 {
		t.Fatalf("a derive nothing else writes: %+v, want nothing said", got)
	}
	got = installAnswer(t, ts, "?at=demo", flow("demo"))
	if len(got) != 1 || len(got[0].Notes) != 1 || got[0].Notes[0].Rule != "flow" ||
		!strings.Contains(got[0].Notes[0].Note, `"marks" derives reviewed at`) || !strings.Contains(got[0].Notes[0].Note, `"flow" patches the same field`) {
		t.Fatalf("a patch over a standing rule's derive: %+v, want the one note, said of flow", got)
	}
	// And the other way round at another address: the patcher stands, the deriver arrives.
	got = installAnswer(t, ts, "", levels("demo.sub")+"- "+flow("demo.sub")+"\n")
	if len(got) != 1 || len(got[0].Notes) != 0 {
		t.Fatalf("a patch nothing derives: %+v, want nothing said", got)
	}
	got = installAnswer(t, ts, "?at=demo.sub", marks("demo.sub"))
	if len(got) != 1 || got[0].At != "demo.sub" || len(got[0].Notes) != 1 || got[0].Notes[0].Rule != "marks" ||
		!strings.Contains(got[0].Notes[0].Note, `"marks" derives reviewed at`) || !strings.Contains(got[0].Notes[0].Note, `"flow" patches the same field`) {
		t.Fatalf("a derive over a standing rule's patch: %+v, want the one note, said of marks", got)
	}
	// Both in one request, and a rule with nothing to say: said once of each of the two.
	got = installAnswer(t, ts, "", levels("demo.both")+"- "+marks("demo.both")+"\n- "+flow("demo.both")+"\n"+
		`- {name: plain, condition: {subject: {path: "demo.both.task.*", value: {priority: high}}}, action: {patch: {priority: escalated}}}`+"\n")
	if len(got) != 1 || got[0].Rules != 3 || len(got[0].Notes) != 2 || got[0].Notes[0].Rule != "marks" || got[0].Notes[1].Rule != "flow" || got[0].Notes[0].Note != got[0].Notes[1].Note {
		t.Fatalf("a derive and a patch in one request: %+v, want the note once of each, in the request's order", got)
	}
}
