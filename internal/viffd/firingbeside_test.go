package viffd

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"
	"go.viff.dev/viff/pkg/schedule"
)

// A schedule a charter declares, where rules run as records: its record is written in the
// commit that applies the request, and is its installer's from that commit on; a request that
// is rejected writes none; installed again on the same grid it keeps its next instant; a
// pruning install that leaves it out, and an uninstall, remove the record, its perms record
// and its timer, in their own commits.
func TestAQueuedChartersSchedulesStandWhileItDoes(t *testing.T) {
	const mallory = "user:mallory@example.com"
	srv, ts, system := recordsServer(t)
	const rule = `{name: r, condition: {subject: {path: "demo.pr.*", value: {a: todo}}}, action: {patch: {a: done}}}`
	id := schedule.RecordID("demo", "nightly")
	ref := schedule.Ref(id)
	record := func() (entity.Payload, bool) {
		t.Helper()
		e, ok, err := system.Get(ref)
		if err != nil {
			t.Fatal(err)
		}
		return e.Payload, ok
	}
	armed := func() bool {
		srv.clocks.mu.Lock()
		defer srv.clocks.mu.Unlock()
		return srv.clocks.timers[id] != nil
	}
	// The timer follows the commit: it is set or dropped by the processor once the commit has
	// landed, which the request's answer does not wait for. becomes waits for it, briefly.
	becomes := func(want bool) bool {
		for range 200 {
			if armed() == want {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	owned := func() bool {
		t.Helper()
		_, ok, err := system.Get(entity.PermsRef(ref))
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	// Rejected, for a rule that names a level nobody declares: no schedule.
	code, body := install(t, ts, "", `{at: demo, schedules: [{name: nightly, every: 24h}], rules: [{name: r, stratum: nowhere, condition: {subject: {path: "demo.pr.*"}}, action: {patch: {a: done}}}]}`)
	if code != http.StatusBadRequest || !strings.Contains(body, "nowhere") || !strings.Contains(body, "a charter request is applied as one step") {
		t.Fatalf("the install that is to be rejected answered %d: %s", code, body)
	}
	if _, ok := record(); ok || armed() || owned() {
		t.Fatalf("after a rejected request: the record stands=%v, armed=%v, owned=%v", ok, armed(), owned())
	}
	// Applied.
	if code, body := install(t, ts, "", `{at: demo, schedules: [{name: nightly, every: 24h}], rules: [`+rule+`]}`); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	rec, ok := record()
	if !ok || entity.Str(rec, schedule.EveryField) != "24h" || entity.Str(rec, schedule.AtField) != "demo" || entity.Str(rec, schedule.NextField) == "" {
		t.Fatalf("the schedule's record: %v (stands=%v)", rec, ok)
	}
	if who, err := entity.ActsAs(srv.Store, ref); err != nil || who != "user:"+ali {
		t.Errorf("the schedule acts as %q (%v), want %s", who, err, ali)
	}
	if _, _, err := entity.As(system, mallory).Write(entity.Write{At: ref.At(schedule.EveryField), Value: entity.Val("1m")}); !errors.Is(err, entity.ErrForbidden) {
		t.Errorf("a stranger's write to the schedule: %v, want it refused", err)
	}
	if !becomes(true) {
		t.Error("the schedule has no timer")
	}
	// Installed again on the same grid: the same next instant. On another: a new one.
	next := entity.Str(rec, schedule.NextField)
	if code, body := install(t, ts, "", `{at: demo, schedules: [{name: nightly, every: 24h}], rules: [`+rule+`]}`); code != http.StatusCreated {
		t.Fatalf("the second install answered %d: %s", code, body)
	}
	if rec, _ := record(); entity.Str(rec, schedule.NextField) != next {
		t.Errorf("installed again on the same grid, next went from %s to %s", next, entity.Str(rec, schedule.NextField))
	}
	if code, body := install(t, ts, "", `{at: demo, schedules: [{name: nightly, every: 1h}], rules: [`+rule+`]}`); code != http.StatusCreated {
		t.Fatalf("the install on another grid answered %d: %s", code, body)
	}
	if rec, _ := record(); entity.Str(rec, schedule.EveryField) != "1h" || entity.Str(rec, schedule.NextField) == next {
		t.Errorf("installed on another grid: %v", rec)
	}
	// It is listed with its charter.
	resp := getAs(t, ali, ts.URL+"/charter?at=demo&depth=0")
	listing := readBody(t, resp)
	if !strings.Contains(listing, "nightly") {
		t.Errorf("the charter at demo lists no schedule: %s", listing)
	}
	// An install that does not prune leaves it; one that prunes and leaves it out removes it.
	if code, body := install(t, ts, "", `{at: demo, rules: [`+rule+`]}`); code != http.StatusCreated {
		t.Fatalf("the install without it answered %d: %s", code, body)
	}
	if _, ok := record(); !ok {
		t.Fatal("an install that does not prune removed the schedule")
	}
	if code, body := install(t, ts, "?prune=demo", `{at: demo, schedules: [{name: nightly, every: 1h}], rules: [`+rule+`]}`); code != http.StatusCreated {
		t.Fatalf("the pruning install that declares it answered %d: %s", code, body)
	}
	if _, ok := record(); !ok || !becomes(true) {
		t.Fatalf("after a pruning install that declares it: the record stands=%v, armed=%v", ok, armed())
	}
	if code, body := install(t, ts, "?prune=demo", `{at: demo, rules: [`+rule+`]}`); code != http.StatusCreated {
		t.Fatalf("the pruning install answered %d: %s", code, body)
	}
	if _, ok := record(); ok || !becomes(false) || owned() {
		t.Errorf("after a pruning install that leaves it out: the record stands=%v, armed=%v, owned=%v", ok, armed(), owned())
	}
	// And an uninstall removes it, and one under the address with it, and not one elsewhere.
	other := schedule.Ref(schedule.RecordID("other", "nightly"))
	sub := schedule.Ref(schedule.RecordID("demo.sub", "hourly"))
	if code, body := install(t, ts, "", `{at: demo, schedules: [{name: nightly, every: 24h}], rules: [`+rule+`]}`+"\n---\n"+
		`{at: demo.sub, schedules: [{name: hourly, every: 1h}], rules: [{name: s, condition: {subject: {path: "demo.sub.*", value: {a: todo}}}, action: {patch: {a: done}}}]}`+"\n---\n"+
		`{at: other, schedules: [{name: nightly, every: 24h}], rules: [{name: o, condition: {subject: {path: "other.*", value: {a: todo}}}, action: {patch: {a: done}}}]}`+"\n"); code != http.StatusCreated {
		t.Fatalf("the install of three answered %d: %s", code, body)
	}
	if code, body := remove(t, ali, ts.URL+"/charter?at=demo&recurse=true"); code != http.StatusNoContent {
		t.Fatalf("the uninstall answered %d: %s", code, body)
	}
	for at, want := range map[entity.Ref]bool{ref: false, sub: false, other: true} {
		if _, ok, err := system.Get(at); err != nil || ok != want {
			t.Errorf("after the uninstall at demo, %s stands=%v (%v), want %v", at, ok, err, want)
		}
	}
	if !becomes(false) || owned() {
		t.Errorf("after the uninstall: armed=%v, owned=%v", armed(), owned())
	}
}

// An outbox a charter declares, where rules run as records: it is held out to the io that
// reads the place it sends to in the commit that applies the request, and is its installer's
// place; a request rejected holds out nothing; an install that no longer declares it, and an
// uninstall, take the io's hold back; and the io's own going and coming takes it back and
// gives it again, from the declaration as the queue's charter keeps it.
func TestAQueuedChartersOutboxIsHeldOutWhileItIsDeclared(t *testing.T) {
	srv := serverWith(t, runnerdtest.Scripted, entitytest.Store(t), WithPerms(Perms{ChildGrants: entity.Levels{}}), WithReconciler())
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	system := entity.As(srv.Store, entity.SystemDefault)
	eventually(t, "the queue's places standing", func() bool { _, err := queue.Processed(system); return err == nil })
	const ana = "user:ana@example.com"
	io := map[string]any{
		"name": "workspace", "root": "slack", "url": "http://slack-iod:9801",
		"owns": []any{map[string]any{"at": "slack.ws"}},
		"out":  map[string]any{"places": []any{slackOut}, "as": slackIO},
	}
	if resp := installIO(t, ts, ana, io); resp.StatusCode != http.StatusCreated {
		t.Fatalf("io install: %s: %s", resp.Status, bodyOf(t, resp))
	}
	// A fresh name each time: the io owns a status it made, so writing one again asks nothing
	// of the outbox's grant.
	n := 0
	answers := func() bool {
		n++
		status := entity.RefAt("demo", "announce", "out", "slack", fmt.Sprintf("m%d%s", n, viffio.StatusSuffix))
		return write(srv.Store, slackIO, status, entity.Obj{"posted": "x"}) == nil
	}
	put := func(charter string) (int, string) {
		t.Helper()
		resp := installAs(t, alice, ts.URL, charter)
		return resp.StatusCode, bodyOf(t, resp)
	}
	const rules = `rules: [{name: r, condition: {subject: {path: "demo.announce.in.*", value: {a: todo}}}, action: {patch: {a: done}}}]`
	outbox := entity.RefAt("demo", "announce", "out", "slack")
	if code, body := put(`{at: demo.announce, ` + rules + `}`); code != http.StatusCreated {
		t.Fatalf("the install without sends answered %d: %s", code, body)
	}
	if answers() {
		t.Fatal("the io writes in the package before it declares an outbox: this test shows nothing")
	}
	// Rejected, for a place no io reads: nothing is held out.
	if code, body := put(`{at: demo.announce, sends: [{from: out.slack, to: slack.ws.out}, {from: out.mail, to: mail.out}], ` + rules + `}`); code != http.StatusBadRequest || !strings.Contains(body, "mail.out is no io's out place") {
		t.Fatalf("the install sending to a place no io reads answered %d: %s", code, body)
	}
	if answers() || len(srv.outboxesTo(slackOut)) != 0 {
		t.Fatalf("after a rejected request the io answers, or the outbox is listed: %v", srv.outboxesTo(slackOut))
	}
	// Declared.
	if code, body := put(`{at: demo.announce, sends: [{from: out.slack, to: slack.ws.out}], ` + rules + `}`); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	if !answers() {
		t.Fatal("the io cannot answer in the outbox declared for it")
	}
	if write(srv.Store, slackIO, entity.RefAt("demo", "announce", "elsewhere"), entity.Obj{"x": 1}) == nil {
		t.Error("the io wrote in the package outside its outbox")
	}
	if got := srv.outboxesTo(slackOut); len(got) != 1 || got[0].From != "demo.announce.out.slack" {
		t.Errorf("the outboxes sending to %s: %v", slackOut, got)
	}
	// The outbox has a record of its own, naming its installer, with one line for the io.
	lines := func() (owner string, forIO int) {
		t.Helper()
		e, ok, err := system.Get(entity.PermsRef(outbox))
		if err != nil || !ok {
			t.Fatalf("the outbox's perms record: stands=%v err=%v", ok, err)
		}
		grants, err := entity.ParseGrants(outbox.Segs(), e.Payload)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range grants {
			for _, names := range g.To {
				if slices.Contains(names, slackIO) {
					forIO++
					break
				}
			}
		}
		return entity.Str(e.Payload, entity.OwnerField), forIO
	}
	if owner, n := lines(); owner != alice || n != 1 {
		t.Errorf("the outbox's record names %q its owner and has %d lines for the io, want %s and 1", owner, n, alice)
	}
	if resp := getAs(t, alice, ts.URL+"/charter?at=demo.announce"); !strings.Contains(bodyOf(t, resp), "from: out.slack") {
		t.Error("the charter's listing does not show its outbox as written")
	}
	// Declared again: one line, so one taking back takes it all (below).
	if code, body := put(`{at: demo.announce, sends: [{from: out.slack, to: slack.ws.out}], ` + rules + `}`); code != http.StatusCreated {
		t.Fatalf("the second install answered %d: %s", code, body)
	}
	if owner, n := lines(); owner != alice || n != 1 {
		t.Errorf("declared twice, the outbox's record names %q its owner and has %d lines for the io, want %s and 1", owner, n, alice)
	}
	// The io goes and comes back.
	if resp := deleteAs(t, ana, ts.URL+"/iods/workspace"); resp.StatusCode >= 300 {
		t.Fatalf("io removal: %s: %s", resp.Status, bodyOf(t, resp))
	}
	if answers() {
		t.Fatal("the io's hold on the outbox outlived the io")
	}
	if resp := installIO(t, ts, ana, io); resp.StatusCode != http.StatusCreated {
		t.Fatalf("io re-install: %s: %s", resp.Status, bodyOf(t, resp))
	}
	if !answers() {
		t.Fatal("the io installed again cannot answer in the outbox still declared for it")
	}
	// No longer declared.
	if code, body := put(`{at: demo.announce, ` + rules + `}`); code != http.StatusCreated {
		t.Fatalf("the install without sends answered %d: %s", code, body)
	}
	if answers() || len(srv.outboxesTo(slackOut)) != 0 {
		t.Errorf("after an install that no longer declares it the io answers, or the outbox is listed: %v", srv.outboxesTo(slackOut))
	}
	// Declared, and the charter uninstalled.
	if code, body := put(`{at: demo.announce, sends: [{from: out.slack, to: slack.ws.out}], ` + rules + `}`); code != http.StatusCreated {
		t.Fatalf("the third install answered %d: %s", code, body)
	}
	if !answers() {
		t.Fatal("the io cannot answer in the outbox declared again")
	}
	if code, body := remove(t, "alice@example.com", ts.URL+"/charter?at=demo.announce"); code != http.StatusNoContent {
		t.Fatalf("the uninstall answered %d: %s", code, body)
	}
	if answers() {
		t.Error("the io answers in the outbox of a charter that is uninstalled")
	}
}
