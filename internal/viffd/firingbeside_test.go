package viffd

import (
	"context"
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
	// The new grid's next instant is within its hour. (That it differs from the old grid's is
	// not asked: in the last hour before the old grid's instant the two are the same.)
	rec, _ = record()
	if at, err := time.Parse(time.RFC3339, entity.Str(rec, schedule.NextField)); entity.Str(rec, schedule.EveryField) != "1h" || err != nil ||
		time.Until(at) > time.Hour || time.Until(at) < -time.Minute {
		t.Errorf("installed on another grid: every %s, next %s (%v), want an hour's grid and its next instant",
			entity.Str(rec, schedule.EveryField), entity.Str(rec, schedule.NextField), err)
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

// A charter installed again as it stands has its outboxes held out again: the grant is a
// record at the outbox, and removing the outbox's place takes it. The same install writes
// nothing where the grant stands, and is refused, as a first install is, where the io that
// read the place it sends to has gone.
func TestAnInstallRestoresAnOutboxGrantThatWent(t *testing.T) {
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
	n := 0
	answers := func() bool {
		n++
		status := entity.RefAt("demo", "announce", "out", "slack", fmt.Sprintf("m%d%s", n, viffio.StatusSuffix))
		return write(srv.Store, slackIO, status, entity.Obj{"posted": "x"}) == nil
	}
	const charter = `{at: demo.announce, sends: [{from: out.slack, to: slack.ws.out}], rules: ` +
		`[{name: r, condition: {subject: {path: "demo.announce.in.*", value: {a: todo}}}, action: {patch: {a: done}}}]}`
	put := func() (int, string) {
		t.Helper()
		resp := installAs(t, alice, ts.URL, charter)
		return resp.StatusCode, bodyOf(t, resp)
	}
	outbox := entity.RefAt("demo", "announce", "out", "slack")
	record := func() (entity.Entity, bool) {
		t.Helper()
		e, ok, err := system.Get(entity.PermsRef(outbox))
		if err != nil {
			t.Fatal(err)
		}
		return e, ok
	}
	if code, body := put(); code != http.StatusCreated {
		t.Fatalf("the install answered %d: %s", code, body)
	}
	if !answers() {
		t.Fatal("the io cannot answer in the outbox declared for it: this test shows nothing")
	}
	// Installed again with the grant standing: the record is as it was.
	before, _ := record()
	if code, body := put(); code != http.StatusCreated {
		t.Fatalf("the second install answered %d: %s", code, body)
	}
	if after, ok := record(); !ok || !entity.Equal(before.Payload, after.Payload) {
		t.Errorf("an install with the grant standing changed the outbox's record:\n%v\n%v", before.Payload, after.Payload)
	}
	// The outbox's place is removed, as `viff data … -rm` removes it, and its grant with it.
	if code, body := remove(t, "alice@example.com", ts.URL+"/entity?at="+outbox.String()); code != http.StatusNoContent {
		t.Fatalf("removing the outbox answered %d: %s", code, body)
	}
	if _, ok := record(); ok || answers() {
		t.Fatal("removing the outbox's place left its grant: this test shows nothing")
	}
	if code, body := put(); code != http.StatusCreated {
		t.Fatalf("the install after the removal answered %d: %s", code, body)
	}
	if !answers() {
		t.Error("the charter installed again as it stands did not hold its outbox out to the io again")
	}
	if e, ok := record(); !ok || entity.Str(e.Payload, entity.OwnerField) != alice {
		t.Errorf("the outbox's record after the install: stands=%v, owner %q, want %s", ok, entity.Str(e.Payload, entity.OwnerField), alice)
	}
	// The io gone, the same install is refused, and the charter stands as it did.
	if resp := deleteAs(t, ana, ts.URL+"/iods/workspace"); resp.StatusCode >= 300 {
		t.Fatalf("io removal: %s: %s", resp.Status, bodyOf(t, resp))
	}
	if code, body := put(); code != http.StatusBadRequest || !strings.Contains(body, "slack.ws.out is no io's out place") {
		t.Errorf("the install with its io gone answered %d: %s", code, body)
	}
	if resp := getAs(t, alice, ts.URL+"/charter?at=demo.announce"); !strings.Contains(bodyOf(t, resp), "from: out.slack") {
		t.Error("the charter no longer shows its outbox after the refused install")
	}
}

// The base charter, where rules run as records: the start adds it to the queue as the system,
// the reconciler runs its rules and the old engine is given none of them, and its schedules
// are the system's. A tick of the minutely schedule is derived into the clock by the
// reconciler, which is the only engine that has the rule.
func TestTheBaseCharterIsInstalledThroughTheQueueAtStart(t *testing.T) {
	srv, _, system := recordsServer(t)
	eventually(t, "the base charter applied", func() bool {
		hs, err := queue.Heads(system)
		return err == nil && hs[""].Rules["clock"] != 0 && hs[""].Rules["calendar"] != 0
	})
	hs, err := queue.Heads(system)
	if err != nil {
		t.Fatal(err)
	}
	for _, level := range []string{"ticks", "calendar", "asks"} {
		if hs[""].Levels[level] == nil {
			t.Errorf("the root's head has no level %q", level)
		}
	}
	rev := queue.Rev{At: "", Rule: "clock", N: hs[""].Rules["clock"]}
	if _, owner, ok, err := queue.Content(system, rev); err != nil || !ok || !entity.IsSystem(owner) {
		t.Errorf("the clock's revision: owner %q ok=%v err=%v, want the system's", owner, ok, err)
	}
	for _, name := range []string{"minutely", "hourly", "daily", "weekly"} {
		ref := schedule.Ref(schedule.RecordID("", name))
		if _, ok, err := system.Get(ref); err != nil || !ok {
			t.Errorf("the schedule %s: stands=%v err=%v", name, ok, err)
			continue
		}
		if who, err := entity.ActsAs(srv.Store, ref); err != nil || !entity.IsSystem(who) {
			t.Errorf("the schedule %s acts as %q (%v), want the system", name, who, err)
		}
	}
	// A tick, and the clock.
	// Two minutes from now is past the schedule's next instant, so a tick is due: written as
	// the schedule, which acts as the owner on its record, the system.
	if err := srv.tickAt(schedule.RecordID("", "minutely"), time.Now().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := system.Get(schedule.Ref(schedule.RecordID("", "minutely"))); len(schedule.Standing(rec.Payload)) != 1 {
		t.Fatalf("the minutely schedule has %d ticks standing, want the one just written", len(schedule.Standing(rec.Payload)))
	}
	eventually(t, "the clock derived from the tick", func() bool {
		e, ok, err := system.Get(entity.ViffRef(schedule.System, "time"))
		return err == nil && ok && entity.Str(e.Payload, "time") != ""
	})
	// Installed again, as at the next start: one more request, and the same revisions.
	if err := srv.installAsSystem("the base charter", baseCharter); err != nil {
		t.Fatal(err)
	}
	again, err := queue.Heads(system)
	if err != nil || again[""].Rules["clock"] != hs[""].Rules["clock"] || again[""].Rules["calendar"] != hs[""].Rules["calendar"] {
		t.Errorf("installed again, the root's rules are %v (%v), want %v", again[""].Rules, err, hs[""].Rules)
	}
}

// A system charter rejected at start for want of the io it sends to waits, and is applied
// when the io is registered: through the queue both times, as the system.
func TestASystemCharterRejectedAtStartWaitsForItsIO(t *testing.T) {
	srv := serverWith(t, runnerdtest.Scripted, entitytest.Store(t), WithPerms(Perms{ChildGrants: entity.Levels{}}), WithReconciler())
	srv.SystemCharters = []SystemCharter{{Name: "announce", Text: []byte(
		`{at: sys.announce, sends: [{from: out.slack, to: slack.ws.out}], rules: [{name: r, condition: {subject: {path: "sys.announce.in.*", value: {a: todo}}}, action: {patch: {a: done}}}]}`)}}
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	system := entity.As(srv.Store, entity.SystemDefault)
	waiting := func() int {
		srv.systemMu.Lock()
		defer srv.systemMu.Unlock()
		return len(srv.systemWaiting)
	}
	at := func(addr string) queue.Head {
		t.Helper()
		hs, err := queue.Heads(system)
		if err != nil {
			t.Fatal(err)
		}
		return hs[addr]
	}
	head := func() queue.Head { return at("sys.announce") }
	// The rejection is said where the request was made, which for the system's is the root.
	if waiting() != 1 || len(head().Rules) != 0 || !strings.Contains(at("").LastError, "slack.ws.out is no io's out place") {
		t.Fatalf("after the start: %d charters waiting, the head %+v, the root's last error %q; want one waiting, nothing applied, and the rejection said",
			waiting(), head(), at("").LastError)
	}
	if resp := installIO(t, ts, "user:ana@example.com", map[string]any{
		"name": "workspace", "root": "slack", "url": "http://slack-iod:9801",
		"owns": []any{map[string]any{"at": "slack.ws"}},
		"out":  map[string]any{"places": []any{slackOut}, "as": slackIO},
	}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("io install: %s: %s", resp.Status, bodyOf(t, resp))
	}
	eventually(t, "the system charter applied once its io stands", func() bool { return waiting() == 0 && head().Rules["r"] != 0 })
	if _, owner, ok, err := queue.Content(system, queue.Rev{At: "sys.announce", Rule: "r", N: head().Rules["r"]}); err != nil || !ok || !entity.IsSystem(owner) {
		t.Errorf("the rule's revision: owner %q ok=%v err=%v, want the system's", owner, ok, err)
	}
	if write(srv.Store, slackIO, entity.RefAt("sys", "announce", "out", "slack", "m1"+viffio.StatusSuffix), entity.Obj{"posted": "x"}) != nil {
		t.Error("the io cannot answer in the system charter's outbox")
	}
}

// A charter's ttl, where rules run as records: the instant it is over is in its declaration,
// stood from when the request was made; when it passes, the charter at that address alone is
// uninstalled by a request on the queue, and one under it stands; installed again it stands
// its ttl from then, and an uninstall asked for the earlier instant is refused; installed with
// none it stands; and a start sets the timers again from the heads.
func TestAQueuedCharterGoesWhenItsTTLIsOver(t *testing.T) {
	srv := issuing(t, serverWith(t, runnerdtest.Scripted, entitytest.Store(t), WithReconciler()))
	t.Cleanup(srv.stopAllIOs)
	clock := clockOf(t, srv)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	system := entity.As(srv.Store, entity.SystemDefault)
	eventually(t, "the queue's places standing", func() bool { _, err := queue.Processed(system); return err == nil })
	head := func(at string) queue.Head {
		t.Helper()
		hs, err := queue.Heads(system)
		if err != nil {
			t.Fatal(err)
		}
		return hs[at]
	}
	stands := func(at string) bool { return head(at).Rules["lift"] != 0 }
	armed := func(at string) bool {
		srv.charterExpiries.mu.Lock()
		defer srv.charterExpiries.mu.Unlock()
		return srv.charterExpiries.timers[at] != nil
	}
	gone := func(at string) {
		t.Helper()
		eventually(t, "the charter at "+at+" gone, its ttl being over", func() bool { return !stands(at) })
	}
	still := func(at, why string) {
		t.Helper()
		time.Sleep(300 * time.Millisecond)
		if !stands(at) {
			t.Fatalf("the charter at %s went %s", at, why)
		}
	}
	const at = "repos.r.hello"
	said := installTTL(t, ts, ttlPackage(at, "2s"))
	want := clock.Now().Add(2 * time.Second).UTC().Format(time.RFC3339)
	if !strings.Contains(said, want) {
		t.Errorf("the install said %q, want it to say it expires at %s", said, want)
	}
	if got := entity.Str(head(at).Declare, charterExpiresField); got != want {
		t.Errorf("the head's declaration says it expires at %q, want %s", got, want)
	}
	installTTL(t, ts, "at: "+at+".sub\nschedules:\n- {name: hourly, every: 1h}\n")
	resp := getAs(t, "user:"+tester, ts.URL+"/charter?at="+at+"&depth=0&format=tony")
	if read := readBody(t, resp); !strings.Contains(read, "ttl: 2s") || !strings.Contains(read, want) {
		t.Errorf("the charter reads %q, want its ttl and when it expires", read)
	}
	eventually(t, "the expiry's timer", func() bool { return armed(at) })
	clock.Advance(time.Second)
	still(at, "before its ttl was over")
	clock.Advance(time.Second)
	gone(at)
	if head(at+".sub").Declare == nil {
		t.Error("the charter under it went with it")
	}
	if _, ok, err := system.Get(schedule.Ref(schedule.RecordID(at+".sub", "hourly"))); err != nil || !ok {
		t.Errorf("the schedule of the charter under it: stands=%v err=%v", ok, err)
	}
	eventually(t, "the timer dropped", func() bool { return !armed(at) })

	// Installed again, it stands its ttl from then; and the uninstall asked for the first
	// instant, were it late, is refused.
	installTTL(t, ts, ttlPackage(at, "2s"))
	first := entity.Str(head(at).Declare, charterExpiresField)
	clock.Advance(time.Second)
	installTTL(t, ts, ttlPackage(at, "2s"))
	srv.expireQueued(at, first)
	if !stands(at) {
		t.Fatal("an uninstall for an expiry the charter no longer declares took it down")
	}
	clock.Advance(time.Second)
	still(at, "at its first ttl, though installed again")
	clock.Advance(time.Second)
	gone(at)

	// Installed with none, it stands.
	const bye = "repos.r.bye"
	installTTL(t, ts, ttlPackage(bye, "2s"))
	eventually(t, "the expiry's timer", func() bool { return armed(bye) })
	installTTL(t, ts, ttlPackage(bye, ""))
	resp = getAs(t, "user:"+tester, ts.URL+"/charter?at="+bye+"&depth=0&format=tony")
	if read := readBody(t, resp); strings.Contains(read, "ttl") || strings.Contains(read, "expires") {
		t.Errorf("installed with no ttl, the charter reads %q", read)
	}
	eventually(t, "the timer dropped", func() bool { return !armed(bye) })
	clock.Advance(3 * time.Second)
	still(bye, "though installed again with no ttl")

	// A start: the timers are this process's, and are set again from the heads.
	installTTL(t, ts, ttlPackage(bye, "2s"))
	eventually(t, "the expiry's timer", func() bool { return armed(bye) })
	srv.charterExpiries.drop(bye)
	if err := srv.armQueuedExpiries(); err != nil || !armed(bye) {
		t.Fatalf("setting the timers from the heads: armed=%v err=%v", armed(bye), err)
	}
	clock.Advance(2 * time.Second)
	gone(bye)
}

// A system charter the config stops naming is taken down at the next start, where rules run as
// records: uninstalled by a request as the system, with what it kept at its address; one the
// config still names stands across a restart; and a charter somebody installed beside it stays.
func TestAQueuedSystemCharterTheConfigDropsIsOffAfterARestart(t *testing.T) {
	const reconciler = `at: sys.thing
rules:
- name: note
  condition: {when: {path: "sys.thing.in"}, subject: {path: "sys.thing.out"}}
  action: {patch: {saw: "yes"}}
`
	addr := entitytest.Addr(t)
	start := func(texts []SystemCharter) (*Server, *httptest.Server, entity.Store, func()) {
		srv := serverWith(t, runnerdtest.Scripted, entitytest.StoreAt(t, addr), WithReconciler())
		srv.SystemCharters = texts
		ctx, stop := context.WithCancel(t.Context())
		srv.Start(ctx)
		ts := httptest.NewServer(srv.Handler())
		return srv, ts, entity.As(srv.Store, entity.SystemDefault), func() {
			ts.Close()
			stop()
			time.Sleep(50 * time.Millisecond)
		}
	}
	rules := func(system entity.Store, at string) map[string]int64 {
		t.Helper()
		hs, err := queue.Heads(system)
		if err != nil {
			t.Fatal(err)
		}
		return hs[at].Rules
	}
	kept := entity.RefAt("sys", "thing", "out")

	srv, ts, system, stop := start([]SystemCharter{{Name: "thing", Text: []byte(reconciler)}})
	first := rules(system, "sys.thing")["note"]
	if first == 0 {
		t.Fatal("the configured system charter did not install")
	}
	if code, msg := installAt(t, ts.URL, "repos.thing", `{
		name: keep,
		condition: {when: {path: "repos.thing.in"}, subject: {path: "repos.thing.out"}},
		action: {patch: {saw: "yes"}},
	}`); code != 201 {
		t.Fatalf("installing a charter beside it = %d: %s", code, msg)
	}
	entitytest.Set(t, srv.Store, entity.RefAt("sys", "thing", "in"), entity.Obj{"n": 1}.Payload())
	eventually(t, "the system charter keeping its state", func() bool {
		_, ok, _ := srv.Store.Get(kept)
		return ok
	})
	stop()

	_, _, system, stop = start([]SystemCharter{{Name: "thing", Text: []byte(reconciler)}})
	time.Sleep(300 * time.Millisecond)
	if got := rules(system, "sys.thing")["note"]; got != first {
		t.Fatalf("a restart with the config unchanged left the system charter's rule at revision %d, want %d", got, first)
	}
	if _, ok, _ := system.Get(kept); !ok {
		t.Fatal("a restart with the config unchanged lost what the system charter kept")
	}
	stop()

	_, _, system, stop = start(nil)
	defer stop()
	eventually(t, "the system charter the config dropped uninstalled", func() bool { return len(rules(system, "sys.thing")) == 0 })
	eventually(t, "what the dropped system charter kept at its address gone", func() bool {
		_, ok, _ := system.Get(kept)
		return !ok
	})
	if gone, err := queue.Cancelled(system, queue.Rev{At: "sys.thing", Rule: "note", N: first}); err != nil || !gone {
		t.Errorf("the dropped charter's rule revision is cancelled = %v (%v), want cancelled", gone, err)
	}
	if rules(system, "repos.thing")["keep"] == 0 {
		t.Error("the charter installed beside it was taken down with it")
	}
	if len(rules(system, "")) == 0 {
		t.Error("the base charter was taken down with it")
	}
}

// What a dropped system charter kept at its address is not removed while the queue has
// answered a request since the charters were read: the write is conditional on that.
func TestTheProcessedConditionRefusesAWriteAfterAnAnswer(t *testing.T) {
	_, ts, system := recordsServer(t)
	done, err := queue.Processed(system)
	if err != nil {
		t.Fatal(err)
	}
	at := entity.RefAt("demo", "kept")
	write := func(n int64) bool {
		t.Helper()
		ok, _, err := system.Write(entity.Write{At: at.At(), Value: entity.Obj{"n": n}.Payload(), When: []entity.Require{queue.ProcessedIs(n)}})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !write(done) {
		t.Fatal("a write conditional on the queue standing where it was read was refused")
	}
	if code, body := install(t, ts, "", `{at: demo, reads: [demo], rules: []}`); code != http.StatusCreated {
		t.Fatalf("install = %d %s", code, body)
	}
	if write(done) {
		t.Fatal("a write conditional on the queue as read landed after a request was answered")
	}
}
