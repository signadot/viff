package viffd

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/obligation"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/idptest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"
)

// hookedTaskCharter is a package whose rule spawns as spawn says and whose hooks write how the
// task ended on the subject, with a second rule beside it.
func hookedTaskCharter(spawn string) string {
	return `at: repos.r.task
rules:
- name: build
  condition: {subject: {path: "repos.r.task.pr.*", value: {stage: open}}}
  action:
    patch: {stage: started}
    spawn: ` + spawn + `
    onDone:
      patch: {stage: built}
    onFailed:
      patch: {stage: broken, why: .[err]}
- name: spare
  condition: {subject: {path: "repos.r.task.spare.*"}}
  action:
    patch: {seen: true}
`
}

// firingTaskOf waits for the task a firing about the pull request id started to be launched on
// its runner or refused, and answers which: "running" (or "done"), or "failed" and why. The
// runner here keeps a script running until it is told otherwise.
func firingTaskOf(t *testing.T, srv *Server, id string) (status, why string) {
	t.Helper()
	eventually(t, "the task of the firing about "+id+" launched or refused", func() bool {
		for _, e := range entity.Below(srv.Store, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System) {
			if !e.Ref.Under(entity.ViffRoot, mirror.System, mirror.InstanceKind) || entity.Str(e.Payload, "flow") != "repos.r.task.pr."+id {
				continue
			}
			status, why = entity.Str(e.Payload, "status"), entity.Str(e.Payload, "err")
			return status == "running" || status == "done" || status == "failed"
		}
		return false
	})
	return status, why
}

// A charter a task's tools install, where rules run as records: refused where a spawn of its
// rules reaches beyond the task; its request says the task and what the task could hand on,
// which is beside the rule revisions it creates and shown in the listing; a firing's spawn is
// held within that, after the task has ended and its record is gone; a spawn beyond it is a
// failed task that says why; and the owner installing the same rule over it makes a revision
// held by nothing the task was.
func TestATasksCharterIsHeldWithinTheTaskWhereRulesRunAsRecords(t *testing.T) {
	cluster := idptest.New(t)
	srv := issuing(t, serverWith(t, runnerdtest.Scripted, entitytest.Store(t), WithReconciler()))
	t.Cleanup(srv.stopAllIOs)
	srv.issuer = nil
	srv.Start(t.Context())
	if err := srv.SetAuth(Auth{Iod: AuthIod{Issuer: cluster.URL}}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	if err := srv.SetIssuer(ts.URL, issuerKey(t), "config"); err != nil {
		t.Fatal(err)
	}
	system := entity.As(srv.Store, entity.SystemDefault)
	eventually(t, "the queue's places standing", func() bool { _, err := queue.Processed(system); return err == nil })

	token := cluster.Token(iodAudience, runnerSub, nil)
	face := guardedFace(t, ts.URL, tokenFile(t, t.TempDir(), "gpu", token))
	resp := postTony(t, ts.URL+"/runners", map[string]any{"name": "gpu", "url": face.URL, "subject": runnerSub})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add = %s: %s", resp.Status, readBody(t, resp))
	}
	resp.Body.Close()
	resp = postTony(t, ts.URL+"/tasks", map[string]any{"name": "installer", "spawn": map[string]any{
		"script": "true",
		"environment": map[string]any{"systems": map[string]any{
			"viff":    map[string]any{},
			"network": map[string]any{"mode": "open"},
		}},
	}})
	if resp.StatusCode/100 != 2 {
		t.Fatalf("spawn installer = %s: %s", resp.Status, readBody(t, resp))
	}
	installer := spawned(t, resp).ID
	waitTaskStatus(t, srv, installer, "running")

	head := func() queue.Head {
		t.Helper()
		hs, err := queue.Heads(system)
		if err != nil {
			t.Fatal(err)
		}
		return hs["repos.r.task"]
	}
	for what, c := range map[string]struct{ spawn, want string }{
		"a system the task does not reach": {`{script: "true", environment: {systems: {commands: {run: {}}}}}`,
			"action.spawn.environment.systems.commands"},
		"installing charters": {`{script: "true", environment: {systems: {viff: {}}}}`, "charter-install"},
		"looser autonomy":     {`{script: "true", autonomy: [{then: allow}]}`, "action.spawn.autonomy"},
	} {
		if code, body := carryFor(t, http.MethodPost, ts.URL+"/charter?format=tony", token, installer, hookedTaskCharter(c.spawn)); code != http.StatusForbidden ||
			!strings.Contains(body, c.want) {
			t.Errorf("the task installing a spawn on %s = %d %s, want 403 naming %s", what, code, body, c.want)
		}
	}
	if got := head().Rules; len(got) != 0 {
		t.Fatalf("after the refused installs the head's rules are %v, want none", got)
	}

	file := hookedTaskCharter(`{script: "true", environment: {systems: {network: {mode: open}}}}`)
	if code, body := carryFor(t, http.MethodPost, ts.URL+"/charter?format=tony", token, installer, file); code != http.StatusCreated {
		t.Fatalf("the task's install within it = %d %s", code, body)
	}
	// The check is asked as whoever asks. The task's own check of the file it installed says
	// nothing would change; its owner's, asked without the task, says the rule would, since
	// installed so it would no longer be the task's; and the task's check of a spawn it could
	// not install is refused in the install's words.
	checked := func(code int, body string) api.CharterCheck {
		t.Helper()
		var out api.CharterCheck
		if err := codec.Unmarshal([]byte(body), &out, codec.Tony); code != http.StatusOK || err != nil {
			t.Fatalf("check = %d %s (%v)", code, body, err)
		}
		return out
	}
	if got := checked(carryFor(t, http.MethodPost, ts.URL+"/charter/check?at=repos.r.task&format=tony", token, installer, file)); got.Verdict != "installs" ||
		len(got.Packages) != 1 || changes(got.Packages[0]) != "added ; changed ; removed ; held " {
		t.Errorf("the task's check of what it installed: %+v", got)
	}
	if got := checkAs(t, ts, "user:"+tester, "repos.r.task", file); got.Verdict != "installs" || len(got.Packages) != 1 ||
		changes(got.Packages[0]) != "added ; changed rules.build,rules.spare; removed ; held " { // the file's two rules
		t.Errorf("the owner's check of what the task installed: %+v", got)
	}
	if got := checked(carryFor(t, http.MethodPost, ts.URL+"/charter/check?at=repos.r.task&format=tony", token, installer,
		hookedTaskCharter(`{script: "true", environment: {systems: {viff: {}}}}`))); got.Verdict != "refused" || !strings.Contains(got.Refusal, "charter-install") {
		t.Errorf("the task's check of a spawn that installs charters: %+v", got)
	}
	rev := func() queue.Rev { return queue.Rev{At: "repos.r.task", Rule: "build", N: head().Rules["build"]} }
	tasks := rev()
	by, within, err := queue.InstalledBy(system, tasks)
	if err != nil || by != installer || entity.Get(within, "systems") == nil {
		t.Fatalf("the revision the task's request created: task %q within %v (%v), want the task and what it could hand on", by, within, err)
	}
	if entity.Get(entity.Get(within, "systems"), "network") == nil || strings.Contains(codecString(t, within), "charter-install") {
		t.Errorf("what the task could hand on is recorded as %s, want its network and no installing of charters", codecString(t, within))
	}
	if _, owner, _, _ := queue.Content(system, tasks); owner != "user:"+tester {
		t.Errorf("the rule the task installed acts as %q, want the task's owner", owner)
	}
	resp = getAs(t, "user:"+tester, ts.URL+"/charter?at=repos.r.task&format=tony")
	if read := readBody(t, resp); strings.Count(read, "task: "+installer) != 2 {
		t.Errorf("the charter reads %q, want each of its two rules marked with the task that installed it", read)
	}

	// The task ends and its record goes; its rule stands, held within what its request said.
	if code, msg := control(t, ts, "/tasks/"+installer+"/cancel", map[string]any{"reason": "done here"}); code != http.StatusNoContent {
		t.Fatalf("cancel = %d %s", code, msg)
	}
	waitTaskStatus(t, srv, installer, "cancelled")
	if _, _, err := srv.Store.Write(entity.Write{At: mirror.Ref(installer).At()}); err != nil {
		t.Fatal(err)
	}
	open := func(id string) {
		t.Helper()
		if _, _, err := entity.As(srv.Store, "user:"+tester).Write(entity.Write{
			At: entity.RefAt("repos", "r", "task", "pr", id).At(), Value: entity.Obj{"stage": "open"}.Payload()}); err != nil {
			t.Fatal(err)
		}
	}
	open("one")
	if status, why := firingTaskOf(t, srv, "one"); status == "failed" {
		t.Errorf("a firing within the task was not launched: %s: %s", status, why)
	}
	// The runner here keeps a script running, and says so some two hundred times a second,
	// each a commit: the task is cancelled before the test goes on.
	stop := func(id string) {
		t.Helper()
		for _, e := range entity.Below(srv.Store, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System) {
			if e.Ref.Under(entity.ViffRoot, mirror.System, mirror.InstanceKind) && entity.Str(e.Payload, "flow") == "repos.r.task.pr."+id {
				if code, msg := control(t, ts, "/tasks/"+url.PathEscape(e.Ref.Name())+"/cancel", map[string]any{"reason": "the test goes on"}); code != http.StatusNoContent {
					t.Fatalf("cancelling the task of the firing about %s = %d %s", id, code, msg)
				}
				eventually(t, "the task of the firing about "+id+" cancelled", func() bool {
					now, _, _ := srv.Store.Get(e.Ref)
					return entity.Str(now.Payload, "status") == "cancelled"
				})
			}
		}
	}
	stop("one")

	// The same rule, by the same owner, from a task that could hand on nothing: a new revision,
	// and its spawn, which reaches the network, is beyond it.
	content, _, _, err := queue.Content(system, tasks)
	if err != nil {
		t.Fatal(err)
	}
	n, err := queue.Add(system, "user:"+tester, queue.Request{Kind: queue.Apply, At: "repos.r.task",
		Charters: map[string]queue.Charter{"repos.r.task": {Rules: map[string]entity.Payload{"build": content}}},
		Task:     installer, Within: entity.Obj{"systems": entity.Obj{}}.Payload()})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := queue.Wait(t.Context(), system, n, 0); err != nil || a.Outcome != queue.Applied {
		t.Fatalf("the narrower request: %+v %v", a, err)
	}
	if rev().N != n {
		t.Fatalf("the rule stands at revision %d, want the narrower request's %d", rev().N, n)
	}
	open("two")
	// What is refused is never started: the position ends failed with the reason, which the
	// rule's onFailed writes on the subject.
	var stage, why string
	eventually(t, "the firing about two ended", func() bool {
		pr, _, _ := system.Get(entity.RefAt("repos", "r", "task", "pr", "two"))
		stage, why = entity.Str(pr.Payload, "stage"), entity.Str(pr.Payload, "why")
		return stage == "broken" || stage == "built"
	})
	if stage != "broken" || !strings.Contains(why, "installed by task "+installer) || !strings.Contains(why, "environment.systems.network") {
		t.Errorf("a firing beyond the task left the subject %s: %q, want it broken, naming the task and the network", stage, why)
	}
	// And the task that could not be started has its record, failed, with the same reason.
	if status, said := firingTaskOf(t, srv, "two"); status != "failed" || !strings.Contains(said, "installed by task "+installer) {
		t.Errorf("the refused task's record is %s: %q, want it failed naming the task", status, said)
	}

	// Its owner installs the same rule over it: theirs, held by nothing the task was.
	installCharter(t, ts, "", file)
	if by, within, err := queue.InstalledBy(system, rev()); err != nil || by != "" || within != nil || rev().N == n {
		t.Fatalf("installed by its owner, revision %d says task %q within %v (%v); want a new one that names no task", rev().N, by, within, err)
	}
	resp = getAs(t, "user:"+tester, ts.URL+"/charter?at=repos.r.task&format=tony")
	if read := readBody(t, resp); strings.Contains(read, "task: "+installer) {
		t.Errorf("installed by its owner, the charter reads %q", read)
	}
	open("three")
	if status, why := firingTaskOf(t, srv, "three"); status == "failed" {
		t.Errorf("the owner's rule's firing was not launched: %s: %s", status, why)
	}
}

// A rule whose task acts as whoever wrote its subject is installed only over a place its
// installer may take, where rules run as records as elsewhere.
func TestAQueuedRuleActsAsTheSubjectOnlyInItsInstallersPlace(t *testing.T) {
	srv, ts, system := recordsServer(t)
	const victor, installer = "user:victor@example.com", "user:installer@example.com"
	for place, owner := range map[string]string{"spaces.victor": victor, "ask": installer} {
		ref, err := entity.ParseAddr(place)
		if err != nil {
			t.Fatal(err)
		}
		if err := entity.Claim(srv.Store, ref, owner); err != nil {
			t.Fatal(err)
		}
	}
	rule := func(name, path, action string) string {
		return `{name: ` + name + `, condition: {subject: {path: "` + path + `", value: !and [{question: null}, !not {done: null}]}}, action: ` + action + `}`
	}
	for _, c := range []struct {
		name, rule, charter string
		want                int
	}{
		{"as the subject over victor's space", "harvest", rule("harvest", "spaces.victor.*",
			`{spawn: {script: "true", as: subject}, onDone: {patch: {done: true}}}`), http.StatusForbidden},
		{"as the subject in a hook, over victor's space", "later", rule("later", "spaces.victor.*",
			`{spawn: {script: "true"}, onDone: {patch: {done: true}, spawn: {script: "true", as: subject}}}`), http.StatusForbidden},
		{"as the subject in the installer's place", "asks", rule("asks", "ask.*",
			`{spawn: {script: "true", as: subject}, onDone: {patch: {done: true}}}`), http.StatusCreated},
		{"as itself over victor's space", "watch", rule("watch", "spaces.victor.*",
			`{spawn: {script: "true"}, onDone: {patch: {done: true}}}`), http.StatusCreated},
	} {
		resp := installAs(t, installer, ts.URL, c.charter)
		body := readBody(t, resp)
		if resp.StatusCode != c.want {
			t.Errorf("%s: install = %s, want %d: %s", c.name, resp.Status, c.want, body)
		}
		hs, err := queue.Heads(system)
		if err != nil {
			t.Fatal(err)
		}
		if stands := hs[""].Rules[c.rule] != 0; stands != (c.want == http.StatusCreated) {
			t.Errorf("%s: the rule stands = %v", c.name, stands)
		}
	}
}

// codecString is a payload as tony text, for a test to say and to search.
func codecString(t *testing.T, p entity.Payload) string {
	t.Helper()
	var b strings.Builder
	if err := codec.EncodeNode(&b, p, codec.Tony); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A spawn that is refused leaves the record of the task it would have started, failed, with
// the reason, where the rule has no onFailed to read it: the firing's record goes, and the
// refusal is on record all the same.
func TestARefusedSpawnLeavesAFailedTaskWhereTheRuleHasNoOnFailed(t *testing.T) {
	srv, _, system := recordsServer(t)
	def, err := codec.ParseNode([]byte(`name: build
condition: {subject: {path: "demo.pr.*", value: {stage: open}}}
action:
  patch: {stage: started}
  spawn: {script: "true", environment: {systems: {network: {mode: open}}}}
`), codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	// Installed, as it were, by a task that could hand on nothing: the spawn is beyond it.
	n, err := queue.Add(system, "user:"+ali, queue.Request{Kind: queue.Apply, At: "demo",
		Charters: map[string]queue.Charter{"demo": {Rules: map[string]entity.Payload{"build": def}}},
		Task:     "installer", Within: entity.Obj{"systems": entity.Obj{}}.Payload()})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := queue.Wait(t.Context(), system, n, 10*time.Millisecond); err != nil || a.Outcome != queue.Applied {
		t.Fatalf("the request was answered %+v, %v", a, err)
	}
	var failed []entity.Entity
	eventually(t, "the refused task's record", func() bool {
		failed = failed[:0]
		for _, e := range entity.Below(srv.Store, mirror.IsTaskish, 2, entity.ViffRoot, mirror.System) {
			if e.Ref.Under(entity.ViffRoot, mirror.System, mirror.InstanceKind) && entity.Str(e.Payload, "status") == "failed" {
				failed = append(failed, e)
			}
		}
		return len(failed) > 0
	})
	eventually(t, "the firing's record gone", func() bool {
		recs, err := obligation.Records(system)
		return err == nil && len(recs) == 0
	})
	if len(failed) != 1 {
		t.Fatalf("%d failed task records, want the one", len(failed))
	}
	got := failed[0].Payload
	if why := entity.Str(got, "err"); !strings.Contains(why, "installed by task installer") || !strings.Contains(why, "environment.systems.network") {
		t.Errorf("the refused task's record says %q, want the task and the network named", why)
	}
	if entity.Str(got, "flow") != entity.RefAt("demo", "pr", "1").String() || entity.Str(got, "chain") != "build" || entity.Str(got, "runner") != "" || entity.Str(got, "ended") == "" {
		t.Errorf("the refused task's record is %s; want it about demo.pr.1, of the rule build, on no runner, and ended",
			strings.ReplaceAll(codecString(t, got), "\n", " | "))
	}
	if got := stageOf(t, system, "1"); got != "started" {
		t.Errorf("the subject is at %v, want started: the rule's patch was made before its spawn was refused", got)
	}
}
