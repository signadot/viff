package viffd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"

	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd"
	"go.viff.dev/viff/pkg/systems/systemstest"
	"go.viff.dev/viff/pkg/task"
)

// registerRunner installs a runner face offering the agents named (and scripts) under name,
// probed, so a charter spawning one of those agents installs and its firing is routed there.
func registerRunner(t *testing.T, ts *httptest.Server, name string, agents ...string) {
	t.Helper()
	release := make(chan struct{})
	build := func(l runner.Launch, _ *task.Registry) *task.Task {
		sup := systemstest.Opened(task.NewSupervisor(l.Environment, task.Autonomy{{Then: task.Then{Mode: task.ThenAllow}}}, task.AutoResolver{}), l.Environment)
		return task.NewTask(l.ID, sup, &blockedDriver{release: release}, okExecutor{})
	}
	face := provenFace(t, ts.URL, offeringAll(runnerd.NewInProcessHandler(build), agents...).HTTPHandler(), func() { close(release) })
	if resp := postTony(t, ts.URL+"/runners", face.reg(name)); resp.StatusCode != http.StatusCreated {
		t.Fatalf("runner add %s = %s", name, resp.Status)
	}
}

// …AND VIFF ASKS WHEN IT STARTS. A new server over a store holding registrations without
// offers probes them: the one that answers has its offers kept, the one that does not stays as
// it was.
func TestStartProbesRunnersWithoutOffers(t *testing.T) {
	store := entitytest.Store(t)
	first := issuing(t, serverWith(t, runnerdtest.Scripted, store))
	ts := httptest.NewServer(first.Handler())
	face := runnerFace(t, ts.URL)
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	for name, reg := range map[string]map[string]any{"up": face.reg("up"), "down": {"name": "down", "url": deadURL, "subject": someSubject(t)}} {
		if resp := postTony(t, ts.URL+"/runners?probe=false", reg); resp.StatusCode != http.StatusCreated {
			t.Fatalf("--no-probe add %s = %s", name, resp.Status)
		}
	}
	// The first viff instance stops serving its operators; its keys stay where the runner reads them, as
	// a restarted viff's are, under the same issuer and key.
	defer ts.Close()

	second := issuing(t, serverWith(t, runnerdtest.Scripted, store))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	second.ctx = ctx
	if err := second.probeRunners(); err != nil {
		t.Fatal(err)
	}
	if e, ok := findRunner(store, "up"); !ok || len(e.Description().Offers) == 0 {
		t.Errorf("the runner that answers was not asked at start: %+v", e)
	}
	if e, ok := findRunner(store, "down"); !ok || len(e.Description().Offers) != 0 {
		t.Errorf("the runner that does not answer gained offers: %+v", e)
	}
}
