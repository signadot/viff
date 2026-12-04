package viffd

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/mirror"
	"go.viff.dev/viff/pkg/task"
)

// A task is named by its id without its firing. The name names the live one; where none is
// live, the one of the latest firing, the firings compared as numbers; where several are live,
// none, and the refusal lists them. A whole id names that task whatever else stands, and a
// name names no task about another subject or with something other than a firing after it.
func TestATaskIsNamedWithoutItsFiring(t *testing.T) {
	srv := testServer(t)
	put := func(id, status string) {
		entitytest.Set(t, srv.Store, mirror.Ref(id), entity.Obj{"status": status}.Payload())
	}
	put("review@demo.pr.1@3.99", "done")
	put("review@demo.pr.1@12.9", "failed")
	put("review@demo.pr.1@12.10", "done")
	put("review@demo.pr.10@12.40", "running")
	put("review@demo.pr.1@note", "running")
	put("review.onDone@demo.pr.1@12.10", "running")
	put("bare", "running")

	named := func(name, want string) {
		t.Helper()
		if got, err := taskNamed(srv.Store, name); err != nil || got != want {
			t.Errorf("%q names %q, %v; want %q", name, got, err, want)
		}
	}
	named("review@demo.pr.1", "review@demo.pr.1@12.10")
	named("review@demo.pr.1@12.9", "review@demo.pr.1@12.9")
	named("review.onDone@demo.pr.1", "review.onDone@demo.pr.1@12.10")
	named("review@demo.pr.10", "review@demo.pr.10@12.40")
	named("bare", "bare")
	named("review@demo.pr.2", "review@demo.pr.2")
	named("review", "review")

	put("review@demo.pr.1@12.30", "running")
	named("review@demo.pr.1", "review@demo.pr.1@12.30")

	put("review@demo.pr.1@13.2", "paused")
	_, err := taskNamed(srv.Store, "review@demo.pr.1")
	if err == nil || !strings.Contains(err.Error(), "review@demo.pr.1@12.30, review@demo.pr.1@13.2") {
		t.Errorf("a name of two live tasks: %v, want a refusal listing both", err)
	}
	named("review@demo.pr.1@13.2", "review@demo.pr.1@13.2")
}

// Every route on one task, and every flow verb, takes the task by its name: read and cancelled
// here without the firing.
func TestTheRoutesOnATaskTakeItsName(t *testing.T) {
	srv, ts, _, id := running(t)
	name := id[:strings.LastIndex(id, "@")]
	if _, _, ok := firingOf(id[len(name)+1:]); !ok {
		t.Fatalf("the task's id %q does not end in a firing", id)
	}
	resp := getAs(t, ali, ts.URL+"/tasks/"+name)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), id) {
		t.Fatalf("reading %s answered %d: %s", name, resp.StatusCode, body)
	}
	if rows := flows(t, ts, "?task="+name); len(rows) != 1 || rows[0].Task != id {
		t.Fatalf("the flows of %s: %+v, want the one task %s", name, rows, id)
	}
	if code, body := flowDo(t, ts, "cancel", "{task: '"+name+"'}"); code != http.StatusOK || !strings.Contains(body, id) {
		t.Fatalf("the cancel of %s answered %d: %s", name, code, body)
	}
	eventually(t, "the task cancelled", func() bool {
		return recordAt(t, srv, id)["status"] == string(task.Cancelled)
	})
	// Ended, the name still names it: the latest firing's.
	resp = getAs(t, ali, ts.URL+"/tasks/"+name)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), id) {
		t.Errorf("reading %s once ended answered %d: %s", name, resp.StatusCode, body)
	}
}
