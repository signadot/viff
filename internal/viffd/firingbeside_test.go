package viffd

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/entity"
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
	if !armed() {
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
	if _, ok := record(); !ok || !armed() {
		t.Fatalf("after a pruning install that declares it: the record stands=%v, armed=%v", ok, armed())
	}
	if code, body := install(t, ts, "?prune=demo", `{at: demo, rules: [`+rule+`]}`); code != http.StatusCreated {
		t.Fatalf("the pruning install answered %d: %s", code, body)
	}
	if _, ok := record(); ok || armed() || owned() {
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
	if armed() || owned() {
		t.Errorf("after the uninstall: armed=%v, owned=%v", armed(), owned())
	}
}
