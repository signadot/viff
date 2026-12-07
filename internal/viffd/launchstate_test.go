package viffd

import (
	"net/http/httptest"
	"testing"
	"time"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/client"
)

// A TASK'S SPAWN WRITES ITS LAUNCH ON ITS RECORD: the environment it was given, its systems
// alone, since its vars are data handed to the script and the record is no place for them.
func TestASpawnWritesItsLaunchOnTheRecord(t *testing.T) {
	srv := testServer(t)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	resp := postTony(t, ts.URL+"/tasks", map[string]any{"name": "launched", "spawn": map[string]any{
		"script": "true", "environment": map[string]any{"vars": map[string]any{"TOKEN": "s3cret"},
			"systems": map[string]any{"question": map[string]any{}, "network": map[string]any{"mode": "open"}}},
	}})
	if resp.StatusCode/100 != 2 {
		t.Fatalf("spawn = %s: %s", resp.Status, readBody(t, resp))
	}
	launched := spawned(t, resp).ID
	waitTaskStatus(t, srv, launched, "done")
	rec, _, _ := srv.Store.Get(mirror.Ref(launched))
	if env := mirror.EnvironmentOf(rec.Payload); env == nil || env.Systems["question"] == nil {
		t.Errorf("the record's environment is %v, want the spawn's", entity.ToObj(rec.Payload)["environment"])
	}
	if env, _ := entity.ToObj(rec.Payload)["environment"].(map[string]any); env["vars"] != nil {
		t.Errorf("the record's environment carries the spawn's vars: %v", env)
	}
}

// WHAT VIFF HOSTED OF A TASK IS DROPPED A RETENTION AFTER THE TASK ENDS, and a later run's under
// the same id is not.
func TestWhatViffHostedOfATaskIsDroppedAfterItEnds(t *testing.T) {
	srv := testServer(t)
	srv.HostedRetention = time.Hour
	clock := clockOf(t, srv)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	resp := postTony(t, ts.URL+"/tasks", map[string]any{"name": "brief", "spawn": map[string]any{
		"script": "true", "environment": map[string]any{"systems": map[string]any{"network": map[string]any{"mode": "open"}}},
	}})
	if resp.StatusCode/100 != 2 {
		t.Fatalf("spawn = %s: %s", resp.Status, readBody(t, resp))
	}
	brief := spawned(t, resp).ID
	waitTaskStatus(t, srv, brief, "done")
	// The record says done before the end arms the retention, so the clock is moved until the
	// timer has been armed and passed.
	waitRetired(t, srv, clock, brief)

	first := srv.host("again", hostedTask{subject: "first"})
	srv.retire("again", first)
	srv.host("again", hostedTask{subject: "second"})
	clock.Advance(2 * srv.HostedRetention)
	if v, ok := srv.hosted.Load("again"); !ok || v.(hostedTask).subject != "second" {
		sc := v
		t.Errorf("a later run's entry is %v (%v), want it kept past the first run's retention", sc, ok)
	}
}

// waitRetired moves the clock past the retention until what viff hosted of id is gone. The
// record says the task ended before its end arms the retention, so one advance may come before
// the timer is set.
func waitRetired(t *testing.T, srv *Server, clock *fakeClock, id string) {
	t.Helper()
	for deadline := time.Now().Add(waitLong); ; time.Sleep(10 * time.Millisecond) {
		clock.Advance(2 * srv.HostedRetention)
		if _, ok := srv.hosted.Load(id); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("what viff hosted of %s was kept past its end and retention", id)
		}
	}
}

// A RUN'S END RETIRES THAT RUN'S ENTRY, read when it was reflected: a later run hosted under the
// same id while the first was still going is not dropped when the first ends.
func TestARunsEndLeavesALaterRunsEntry(t *testing.T) {
	remote := remoteRuntime(t, 5)
	client.HTTP(remote.URL).Launch(runner.Launch{ID: "twice", Script: "true"})
	srv := testServer(t)
	srv.HostedRetention = time.Hour
	clock := clockOf(t, srv)

	first := srv.host("twice", hostedTask{subject: "first"})
	srv.reflect(srv.Store, "twice", first, client.HTTP(remote.URL).Attach("twice"), mirror.Meta{Runner: remote.URL})
	srv.host("twice", hostedTask{subject: "second"})

	waitTaskStatus(t, srv, "twice", "done")
	clock.Advance(2 * srv.HostedRetention)
	if v, ok := srv.hosted.Load("twice"); !ok || v.(hostedTask).subject != "second" {
		sc := v
		t.Errorf("the later run's entry is %v (%v), want it kept past the first run's end", sc, ok)
	}
}
