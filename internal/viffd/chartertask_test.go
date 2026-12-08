package viffd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/systems"
)

// taskCharterFile is a package whose rule spawns as spawn says, with a second rule beside it.
func taskCharterFile(spawn string) string {
	return `at: repos.r.task
rules:
- name: build
  condition: {subject: {path: "repos.r.task.pr.*", value: {stage: open}}}
  action:
    patch: {stage: started}
    spawn: ` + spawn + `
- name: spare
  condition: {subject: {path: "repos.r.task.spare.*"}}
  action:
    patch: {seen: true}
`
}

// fired writes a pull request the rule build fires on, as the tester, and answers the record of
// the task it spawned for it.
func fired(t *testing.T, srv *Server, id string) entity.Ref {
	t.Helper()
	at := entity.RefAt("repos", "r", "task", "pr", id)
	if _, _, err := entity.As(srv.Store, "user:"+tester).Write(entity.Write{
		At: at.At(), Value: entity.Obj{"stage": "open"}.Payload(),
	}); err != nil {
		t.Fatal(err)
	}
	return taskFor(t, srv, "build", at.String()).Ref
}

// launchedFor waits for viff to launch the task at ref: hosted, as only a spawn that passed
// every check before its launch is.
func launchedFor(t *testing.T, srv *Server, ref entity.Ref) bool {
	t.Helper()
	for deadline := time.Now().Add(waitLong); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if srv.hostedOf(ref.Name()).launched != nil {
			return true
		}
	}
	return false
}

// refusedFor waits for the task at ref to fail, and answers why, or "" where it did not.
func refusedFor(t *testing.T, srv *Server, ref entity.Ref) string {
	t.Helper()
	if taskStatus(t, srv, ref) != "failed" {
		return ""
	}
	rec, _, _ := srv.Store.Get(ref)
	return entity.Str(rec.Payload, "err")
}

// A FIRING IS HELD WITHIN WHAT ITS RULE RECORDED OF THE TASK AT THE INSTALL, bound: a repository
// the firing binds that the task never reached is refused, though written as `$…` it installed,
// and charter-install is not given whatever the task was. No record of the task is read.
func TestARulesFiringIsHeldWithinTheTaskThatInstalledIt(t *testing.T) {
	srv := testServer(t)
	node, err := codec.ParseNode([]byte(`{systems: {git: {repo: github.com/acme/app, fetch: {}}, viff: {}}}`), codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	var env systems.Environment
	if err := env.FromTonyIR(node); err != nil {
		t.Fatal(err)
	}
	hands := (&launched{environment: env}).handsOn()
	rule := rules.Trigger{Name: "build", Task: "installer", TaskEnvironment: &hands}
	held := func(rule rules.Trigger, spec launch.Spec) error { return srv.heldByItsTask(rule, spec) }
	spawn := func(systems string) launch.Spec {
		t.Helper()
		node, err := codec.ParseNode([]byte(`{script: "true", environment: {systems: `+systems+`}}`), codec.Tony)
		if err != nil {
			t.Fatal(err)
		}
		var spec launch.Spec
		if err := codec.FromNode(node, &spec); err != nil {
			t.Fatal(err)
		}
		return spec
	}
	if err := held(rule, spawn(`{git: {repo: github.com/acme/app, fetch: {}}, viff: {data-get: {}}}`)); err != nil {
		t.Errorf("a firing within the task: %v", err)
	}
	for what, c := range map[string]struct{ systems, want string }{
		"another repository":  {`{git: {repo: github.com/other/app, fetch: {}}}`, "environment.systems.git"},
		"installing charters": {`{viff: {charter-install: {}}}`, "charter-install"},
	} {
		if err := held(rule, spawn(c.systems)); err == nil || !strings.Contains(err.Error(), c.want) ||
			!strings.Contains(err.Error(), "installed by task installer") {
			t.Errorf("a firing on %s: %v, want it refused naming %s and the task", what, err, c.want)
		}
	}
	if err := held(rules.Trigger{Name: "build"}, spawn(`{git: {repo: github.com/other/app, fetch: {}}}`)); err != nil {
		t.Errorf("a rule no task installed: %v", err)
	}

	// A rule that names a task and keeps nothing of it holds nothing, and is refused.
	if err := held(rules.Trigger{Name: "build", Task: "installer"}, spawn(`{git: {repo: github.com/acme/app, fetch: {}}}`)); err == nil ||
		!strings.Contains(err.Error(), "keeps nothing") {
		t.Errorf("a rule naming a task and keeping no hold: %v, want it refused", err)
	}
}

// WHAT FOLLOWS A TASK'S ASK INSTALLS NO CHARTER, on a yes or a no, nor anything an ask it raises
// on a yes does: each spawn is held within the task less charter-install, as a task's charter's
// is, and what else of viff the task reaches it may still hand on.
func TestATasksAskHandsOnNoCharterInstall(t *testing.T) {
	srv, ts, cluster := runnerServer(t)
	token := cluster.Token(iodAudience, runnerSub, nil)
	face := guardedFace(t, ts.URL, tokenFile(t, t.TempDir(), "gpu", token))
	resp := postTony(t, ts.URL+"/runners", map[string]any{"name": "gpu", "url": face.URL, "subject": runnerSub})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add = %s: %s", resp.Status, readBody(t, resp))
	}
	resp.Body.Close()
	resp = postTony(t, ts.URL+"/tasks", map[string]any{"name": "raiser", "spawn": map[string]any{
		"script":      "true",
		"environment": map[string]any{"systems": map[string]any{"viff": map[string]any{}}},
	}})
	if resp.StatusCode/100 != 2 {
		t.Fatalf("spawn raiser = %s: %s", resp.Status, readBody(t, resp))
	}
	raiser := spawned(t, resp).ID
	waitTaskStatus(t, srv, raiser, "running")
	const alice = "user:alice@example.com"
	spawn := func(viff string) string {
		return `{spawn: {script: "true", environment: {systems: {viff: ` + viff + `}}}}`
	}

	for what, follow := range map[string]string{
		"a row that reaches every verb": `on: [{then: ` + spawn(`{}`) + `}]`,
		"a row that installs":           `on: [{match: {verdict: proceed}, then: ` + spawn(`{charter-install: {}}`) + `}]`,
		"a later row that installs":     `on: [{match: {verdict: proceed}, then: null}, {then: ` + spawn(`{charter-install: {}}`) + `}]`,
		"an ask's row that installs":    `on: [{match: {verdict: proceed}, then: {ask: {question: "And then?", to: [` + alice + `], on: [{then: ` + spawn(`{}`) + `}]}}}]`,
	} {
		code, body := raiseFor(t, ts.URL, token, raiser, `{name: more, question: "More?", to: [`+alice+`], `+follow+`}`)
		if code != http.StatusBadRequest || !strings.Contains(body, "charter-install") {
			t.Errorf("%s = %d %s, want 400 naming charter-install", what, code, body)
		}
	}
	code, body := raiseFor(t, ts.URL, token, raiser, `{name: rest, question: "The rest?", to: [`+alice+`], on: [{match: {verdict: proceed}, then: `+
		spawn(`{data-get: {}, charter-remove: {}}`)+`}, {then: `+spawn(`{ask-create: {}}`)+`}]}`)
	if code != http.StatusCreated {
		t.Errorf("two rows with the rest of viff = %d %s, want it raised", code, body)
	}
}

// A CHECK FOR A TASK VIFF HOLDS NO LAUNCH OF IS REFUSED AS A VERDICT, as every refusal of a check
// is, never as an error.
func TestACheckForATaskWithNoLaunchIsAVerdict(t *testing.T) {
	srv := testServer(t)
	r := httptest.NewRequest(http.MethodPost, "/charter/check?at=repos.r&format=tony", strings.NewReader(checkedPackage))
	r.Header.Set("Content-Type", "application/tony")
	r = relayingTask(r, "ghost")
	w := httptest.NewRecorder()
	srv.checkCharter(w, r)
	if body := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(body, "refused") || !strings.Contains(body, "no launch") {
		t.Errorf("the check = %d %s, want a refused verdict naming the launch", w.Code, body)
	}
}
