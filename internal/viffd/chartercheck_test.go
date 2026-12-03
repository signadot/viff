package viffd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/match"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
)

const checkedPackage = `at: repos.r.hello
strata:
- {name: low, level: 0, match: {path: repos.r.hello.low}}
- {name: high, level: 1, match: {path: repos.r.hello.high}}
rules:
- name: lift
  stratum: low
  condition: {subject: {path: "repos.r.hello.low.*"}}
  action:
    derive:
    - {path: repos.r.hello.high, id: seen, value: {seen: true}}
`

// checkAt posts docs to the charter check at an address, as user, and reads its answer. query is
// any more of the check's query, as runners=to-come.
func checkAt(t *testing.T, ts *httptest.Server, at, docs string, query ...string) api.CharterCheck {
	t.Helper()
	q := "?at=" + at + "&format=tony"
	for _, kv := range query {
		q += "&" + kv
	}
	resp := postAs(t, "user:"+tester, ts.URL+"/charter/check"+q, "application/tony", docs)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("check = %s: %s", resp.Status, body)
	}
	var out api.CharterCheck
	if err := codec.Unmarshal([]byte(body), &out, codec.Tony); err != nil {
		t.Fatalf("reading %q: %v", body, err)
	}
	return out
}

// THE CHARTER CHECK SAYS WHAT AN INSTALL WOULD DO, AND DOES NONE OF IT. A tree that would
// install says `installs` and what it adds; nothing is installed by asking; once it is
// installed, a change says what it changes and what the prune would take; a tree that would be
// refused says `refused` with the install's own words.
func TestTheCharterCheckSaysWhatAnInstallWouldDo(t *testing.T) {
	srv := testServer(t)
	srv.Start(t.Context())
	describeLocal(t, srv, offering()) // the local runner: scripts only, as a keyless `viff up`'s
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	got := checkAt(t, ts, "repos.r", checkedPackage)
	if got.Verdict != "installs" || len(got.Packages) != 1 || got.Packages[0].At != "repos.r.hello" ||
		strings.Join(got.Packages[0].Added, ",") != "rules.lift,strata.high,strata.low" {
		t.Fatalf("a tree that would install: %+v", got)
	}
	if _, ok := srv.standingPackage(mustAt(t, "repos.r.hello")); ok {
		t.Fatal("the check installed the package, or made an engine for it")
	}

	installCharter(t, ts, "", checkedPackage)
	changed := strings.Replace(checkedPackage, "value: {seen: true}", "value: {seen: yes}", 1)
	other := "---\nat: repos.r.other\nrules:\n- {name: note, condition: {subject: {path: \"repos.r.other.*\"}}, action: {patch: {noted: true}}}\n"
	got = checkAt(t, ts, "repos.r", changed+other)
	if got.Verdict != "installs" || len(got.Packages) != 2 {
		t.Fatalf("a change: %+v", got)
	}
	for _, p := range got.Packages {
		switch p.At {
		case "repos.r.hello":
			if strings.Join(p.Changed, ",") != "rules.lift" || len(p.Added) != 0 || len(p.Removed) != 0 {
				t.Errorf("the changed package: %+v", p)
			}
		case "repos.r.other":
			if strings.Join(p.Added, ",") != "rules.note" {
				t.Errorf("the new package: %+v", p)
			}
		}
	}
	// A tree that leaves hello out would prune it.
	if got := checkAt(t, ts, "repos.r", other[len("---\n"):]); got.Verdict != "installs" || strings.Join(got.Pruned, ",") != "repos.r.hello" {
		t.Errorf("a tree leaving a package out: %+v", got)
	}

	// Refused, in the install's words: a derive sideways.
	sideways := strings.Replace(checkedPackage, "path: repos.r.hello.high, id: seen", "path: repos.r.hello.low, id: seen", 1)
	if got := checkAt(t, ts, "repos.r", sideways); got.Verdict != "refused" || !strings.Contains(got.Refusal, "lift") {
		t.Fatalf("a sideways derive: %+v", got)
	}
	// And outside the address the tree is checked at.
	if got := checkAt(t, ts, "repos.elsewhere", checkedPackage); got.Verdict != "refused" {
		t.Fatalf("a package outside the address: %+v", got)
	}
	// And a spawn whose agent no runner offers, which the install refuses: the check said
	// `installs` for it, and the install it spoke for was refused.
	spawns := "at: repos.r.work\nrules:\n- name: work\n  condition: {subject: {path: \"repos.r.work.*\", value: {stage: todo}}}\n" +
		"  action:\n    spawn: {agent: {name: claude}, prompt: go}\n    onDone: {patch: {stage: done}}\n"
	if got := checkAt(t, ts, "repos.r", checkedPackage+"---\n"+spawns); got.Verdict != "refused" ||
		!strings.Contains(got.Refusal, "no runner offers the agent claude") {
		t.Fatalf("a spawn no runner offers: %+v", got)
	}
	// Asked to vet as a restore places a rule, for a viff instance whose runners are not up yet, the
	// check holds it for a runner instead, and says so.
	if got := checkAt(t, ts, "repos.r", checkedPackage+"---\n"+spawns, "runners=to-come"); got.Verdict != "installs" ||
		len(got.Packages) != 2 || strings.Join(got.Packages[1].Held, ",") != "work" {
		t.Fatalf("a spawn no runner offers, its runner to come: %+v", got)
	}
	resp := postAs(t, "user:"+tester, ts.URL+"/charter/check?at=repos.r&runners=sometime", "application/tony", checkedPackage)
	if body := readBody(t, resp); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "checked or to-come") {
		t.Fatalf("runners=sometime = %s: %s; want it refused", resp.Status, body)
	}
	// And an outbox to no io.
	sends := "at: repos.r.out\nreads: []\nsends: [{from: o, to: slack.Nowhere.out}]\n"
	if got := checkAt(t, ts, "repos.r", checkedPackage+"---\n"+sends); got.Verdict != "refused" || !strings.Contains(got.Refusal, "no io's out place") {
		t.Fatalf("an outbox to no io: %+v", got)
	}
}

func mustAt(t *testing.T, at string) match.Subtree {
	t.Helper()
	st, err := match.ParseAt(at)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// checkAs is checkAt by whoever is named.
func checkAs(t *testing.T, ts *httptest.Server, as, at, docs string, query ...string) api.CharterCheck {
	t.Helper()
	q := "?at=" + at + "&format=tony"
	for _, kv := range query {
		q += "&" + kv
	}
	resp := postAs(t, as, ts.URL+"/charter/check"+q, "application/tony", docs)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("check = %s: %s", resp.Status, body)
	}
	var out api.CharterCheck
	if err := codec.Unmarshal([]byte(body), &out, codec.Tony); err != nil {
		t.Fatalf("reading %q: %v", body, err)
	}
	return out
}

func changes(p api.CharterCheckPackage) string {
	return "added " + strings.Join(p.Added, ",") + "; changed " + strings.Join(p.Changed, ",") + "; removed " + strings.Join(p.Removed, ",") +
		"; held " + strings.Join(p.Held, ",")
}

// WHERE RULES RUN AS RECORDS THE CHECK SAYS WHAT THE QUEUE WOULD DO, AND DOES NONE OF IT: the
// answers of TestTheCharterCheckSaysWhatAnInstallWouldDo, to the same questions, and then
// what is the queue's own: a tree that changes nothing, a rule and a level the prune would
// take and one it would change, a change that is not the asker's to make, and that a refusal
// is in the words the install is then refused with.
func TestTheCharterCheckSaysWhatTheQueueWouldDo(t *testing.T) {
	srv, ts, system := recordsServer(t)
	const bob = "user:bob@example.com"
	rev := func() int64 { return system.(interface{ Rev() int64 }).Rev() }
	// still waits until the server has stopped writing what its start and an install set off,
	// and answers the head: a commit after it is then the check's.
	still := func() int64 {
		t.Helper()
		for range 100 {
			at := rev()
			time.Sleep(300 * time.Millisecond)
			if rev() == at {
				return at
			}
		}
		t.Fatal("the store does not come to rest")
		return 0
	}
	// A user's first request to a server is followed by a commit of the permissions', whatever
	// it asks; a read gets that behind us, so that a commit after it would be the check's.
	readBody(t, getAs(t, ali, ts.URL+"/charter?at=demo&depth=0"))
	head := still()

	got := checkAs(t, ts, ali, "repos.r", checkedPackage)
	if got.Verdict != "installs" || len(got.Packages) != 1 || got.Packages[0].At != "repos.r.hello" ||
		changes(got.Packages[0]) != "added rules.lift,strata.high,strata.low; changed ; removed ; held " || len(got.Pruned) != 0 {
		t.Fatalf("a tree that would install: %+v", got)
	}
	if now := rev(); now != head {
		t.Fatalf("the check made %d commits", now-head)
	}
	if _, ok := srv.standingPackage(mustAt(t, "repos.r.hello")); ok {
		t.Fatal("the check made an engine for the package")
	}

	if code, body := install(t, ts, "", checkedPackage); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	// A charter installed under the address and uninstalled again leaves a head with nothing
	// in it, which no check below says a prune would take.
	if code, body := install(t, ts, "", "at: repos.r.was\nrules:\n- {name: note, condition: {subject: {path: \"repos.r.was.*\"}}, action: {patch: {noted: true}}}\n"); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	if code, body := remove(t, ali, ts.URL+"/charter?at=repos.r.was"); code != http.StatusNoContent {
		t.Fatalf("uninstall = %d %s", code, body)
	}
	head = still()
	// The tree as it stands changes nothing.
	if got := checkAs(t, ts, ali, "repos.r", checkedPackage); got.Verdict != "installs" || len(got.Packages) != 1 ||
		changes(got.Packages[0]) != "added ; changed ; removed ; held " || len(got.Pruned) != 0 {
		t.Fatalf("the tree as it stands: %+v", got)
	}
	changed := strings.Replace(checkedPackage, "value: {seen: true}", "value: {seen: yes}", 1)
	other := "---\nat: repos.r.other\nrules:\n- {name: note, condition: {subject: {path: \"repos.r.other.*\"}}, action: {patch: {noted: true}}}\n"
	got = checkAs(t, ts, ali, "repos.r", changed+other)
	if got.Verdict != "installs" || len(got.Packages) != 2 || got.Packages[0].At != "repos.r.hello" || got.Packages[1].At != "repos.r.other" ||
		changes(got.Packages[0]) != "added ; changed rules.lift; removed ; held " ||
		changes(got.Packages[1]) != "added rules.note; changed ; removed ; held " || len(got.Pruned) != 0 {
		t.Fatalf("a change and a new package: %+v", got)
	}
	// A tree that leaves hello out would prune it.
	if got := checkAs(t, ts, ali, "repos.r", other[len("---\n"):]); got.Verdict != "installs" || strings.Join(got.Pruned, ",") != "repos.r.hello" {
		t.Errorf("a tree leaving a package out: %+v", got)
	}
	// A tree whose package leaves a rule out, moves a level and adds one: the prune takes the
	// rule, and the levels are said as they would change.
	levels := "at: repos.r.hello\nstrata:\n- {name: low, level: 0, match: {path: repos.r.hello.low}}\n" +
		"- {name: high, level: 2, match: {path: repos.r.hello.high}}\n- {name: mid, level: 1, match: {path: repos.r.hello.mid}}\n"
	if got := checkAs(t, ts, ali, "repos.r", levels); got.Verdict != "installs" || len(got.Packages) != 1 ||
		changes(got.Packages[0]) != "added strata.mid; changed strata.high; removed rules.lift; held " {
		t.Errorf("a rule left out and levels changed: %+v", got)
	}
	// A tree whose package keeps one level and nothing else: the prune takes the rule and the
	// other level. One that names the package and gives it nothing takes everything in it,
	// and the package is not also said to be pruned: the tree names it.
	if got := checkAs(t, ts, ali, "repos.r", "at: repos.r.hello\nstrata:\n- {name: low, level: 0, match: {path: repos.r.hello.low}}\n"); got.Verdict != "installs" ||
		len(got.Packages) != 1 || changes(got.Packages[0]) != "added ; changed ; removed rules.lift,strata.high; held " || len(got.Pruned) != 0 {
		t.Errorf("a tree keeping one level: %+v", got)
	}
	if got := checkAs(t, ts, ali, "repos.r", "at: repos.r.hello\nrules: []\n"); got.Verdict != "installs" || len(got.Packages) != 1 ||
		changes(got.Packages[0]) != "added ; changed ; removed rules.lift,strata.high,strata.low; held " || len(got.Pruned) != 0 {
		t.Errorf("a tree naming the package and giving it nothing: %+v", got)
	}
	// A package under an address that is somebody else's is refused, in the words the
	// install is then refused with.
	under := "at: repos.r.hello.under\nstrata:\n- {name: l, level: 0, match: {path: repos.r.hello.under.x}}\n"
	notBobs := checkAs(t, ts, bob, "repos.r.hello.under", under)
	if notBobs.Verdict != "refused" || notBobs.Refusal == "" {
		t.Errorf("a package under somebody else's address: %+v", notBobs)
	}
	if resp := postAs(t, bob, ts.URL+"/charter?prune=repos.r.hello.under", "application/tony", under); resp.StatusCode != http.StatusForbidden {
		t.Errorf("the install the check spoke for answered %s, want it forbidden", resp.Status)
	} else if body := readBody(t, resp); !strings.Contains(body, notBobs.Refusal) {
		t.Errorf("the install is refused with %q, and the check said %q", body, notBobs.Refusal)
	}
	// A change to a rule that is somebody else's is not the asker's to make.
	if got := checkAs(t, ts, bob, "repos.r", changed); got.Verdict != "refused" || len(got.Packages) != 0 {
		t.Errorf("somebody else changing the rule: %+v", got)
	}

	// Refused, in the install's words: a derive sideways.
	sideways := strings.Replace(checkedPackage, "path: repos.r.hello.high, id: seen", "path: repos.r.hello.low, id: seen", 1)
	if got := checkAs(t, ts, ali, "repos.r", sideways); got.Verdict != "refused" || !strings.Contains(got.Refusal, "lift") {
		t.Fatalf("a sideways derive: %+v", got)
	}
	// And outside the address the tree is checked at.
	if got := checkAs(t, ts, ali, "repos.elsewhere", checkedPackage); got.Verdict != "refused" || !strings.Contains(got.Refusal, "not at or under") {
		t.Fatalf("a package outside the address: %+v", got)
	}
	// And a spawn whose agent no runner offers: refused, with what the install is then
	// refused with.
	spawns := "at: repos.r.work\nrules:\n- name: work\n  condition: {subject: {path: \"repos.r.work.*\", value: {stage: todo}}}\n" +
		"  action:\n    spawn: {agent: {name: nobody}, prompt: go}\n    onDone: {patch: {stage: done}}\n"
	refused := checkAs(t, ts, ali, "repos.r", checkedPackage+"---\n"+spawns)
	if refused.Verdict != "refused" || !strings.Contains(refused.Refusal, "no runner offers the agent nobody") {
		t.Fatalf("a spawn no runner offers: %+v", refused)
	}
	if code, body := install(t, ts, "?prune=repos.r", checkedPackage+"---\n"+spawns); code != http.StatusBadRequest || !strings.Contains(body, refused.Refusal) {
		t.Errorf("the install the check spoke for answered %d %q, want it refused with the check's words %q", code, body, refused.Refusal)
	}
	// Asked for a server whose runners are not up yet, the check lets it by and says it waits.
	if got := checkAs(t, ts, ali, "repos.r", checkedPackage+"---\n"+spawns, "runners=to-come"); got.Verdict != "installs" || len(got.Packages) != 2 ||
		changes(got.Packages[0]) != "added ; changed ; removed ; held " || changes(got.Packages[1]) != "added rules.work; changed ; removed ; held work" {
		t.Fatalf("a spawn no runner offers, its runner to come: %+v", got)
	}
	// With runners to come everything else is still refused.
	if got := checkAs(t, ts, ali, "repos.r", sideways+"---\n"+spawns, "runners=to-come"); got.Verdict != "refused" || !strings.Contains(got.Refusal, "lift") {
		t.Errorf("a sideways derive, runners to come: %+v", got)
	}
	// And a rule that would wait for a level its charter does not declare: nothing waits for
	// that here, runners to come or not.
	nowhere := strings.Replace(checkedPackage, "stratum: low", "stratum: nowhere", 1)
	if got := checkAs(t, ts, ali, "repos.r", nowhere, "runners=to-come"); got.Verdict != "refused" || !strings.Contains(got.Refusal, "nowhere") {
		t.Errorf("a rule of a level not declared, runners to come: %+v", got)
	}
	// And an outbox to no io.
	sends := "at: repos.r.out\nreads: []\nsends: [{from: o, to: slack.Nowhere.out}]\n"
	if got := checkAs(t, ts, ali, "repos.r", checkedPackage+"---\n"+sends); got.Verdict != "refused" || !strings.Contains(got.Refusal, "no io's out place") {
		t.Fatalf("an outbox to no io: %+v", got)
	}
	if now := rev(); now != head+3 {
		// The refused install's: its request's seal, its request, and its answer.
		t.Errorf("the checks and one refused install made %d commits, want the install's 3", now-head)
	}
	if _, ok := srv.standingPackage(mustAt(t, "repos.r.hello")); ok {
		t.Error("a check made an engine for the package")
	}
}
