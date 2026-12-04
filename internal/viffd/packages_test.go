package viffd

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.viff.dev/viff/internal/trigger/charter"
	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
)

// declareReads posts a package's `reads:` declaration, which a rule reading outside its own
// address needs installed first.
func declareReads(t *testing.T, url, at string, imports ...string) (int, string) {
	t.Helper()
	var q []string
	for _, im := range imports {
		q = append(q, im)
	}
	node, err := codec.ParseNode([]byte("{reads: ["+strings.Join(q, ", ")+"]}"), codec.Tony)
	if err != nil {
		t.Fatalf("parse reads: %v", err)
	}
	resp := postTony(t, url+"/charter?at="+at, node)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(body))
}

// installAt posts a charter into the package at an address, answering with the status so a test
// can assert a refusal as readily as an install.
func installAt(t *testing.T, url, at, src string) (int, string) {
	t.Helper()
	node, err := codec.ParseNode([]byte(src), codec.Tony)
	if err != nil {
		t.Fatalf("parse charter: %v", err)
	}
	resp := postTony(t, url+"/charter?at="+at, node)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(body))
}

// A charter installed at an address runs in an engine of its own and writes inside that
// address. This is the whole shape end to end: install, fire, and the entity lands.
func TestACharterPackageRunsAtItsAddress(t *testing.T) {
	srv := testServer(t)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	if code, msg := declareReads(t, ts.URL, "notes", "git"); code != 201 {
		t.Fatalf("declaring imports = %d: %s", code, msg)
	}
	if code, msg := installAt(t, ts.URL, "notes", `{
		name: note-the-head,
		condition: {when: {path: "git.head.*"}, subject: {path: "notes.seen.head"}},
		action: {patch: {saw: "yes"}},
	}`); code != 201 {
		t.Fatalf("installing a package = %d: %s", code, msg)
	}

	entitytest.Set(t, srv.Store, entity.RefAt("git", "head", "viff"), entity.Obj{"sha": "abc"}.Payload())
	waitUntil(t, "the package's rule to fire", func() bool {
		e, ok, _ := srv.Store.Get(entity.RefAt("notes", "seen", "head"))
		return ok && entity.Str(e.Payload, "saw") == "yes"
	})

	if _, stands := ruleStands(t, srv, "notes", "note-the-head"); !stands {
		t.Fatal("the package's rule does not stand at its address")
	}
}

// A package may not install a rule that writes outside its address — the isolation, refused at
// the moment somebody writes it rather than discovered when it fires.
func TestACharterPackageCannotReachOutsideItsAddress(t *testing.T) {
	srv := testServer(t)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	code, msg := installAt(t, ts.URL, "notes", `{
		name: reach,
		condition: {subject: {path: "demo.pr.*"}},
		action: {patch: {tampered: true}},
	}`)
	if code == 201 {
		t.Fatal("a package installed a rule writing outside its address")
	}
	if !strings.Contains(msg, "demo.pr") || !strings.Contains(msg, "notes") {
		t.Errorf("the refusal names neither the address nor the package: %s", msg)
	}
}

// Viff's own half is nobody's to install a charter into: a package there could write the
// records viff keeps about its own running, which is the boundary P1b drew.
func TestACharterPackageMayNotBeInstalledInViffsHalf(t *testing.T) {
	srv := testServer(t)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	code, msg := installAt(t, ts.URL, "mirror.task", `{
		name: sneaky,
		condition: {subject: {path: "mirror.task.instance.*"}},
		action: {patch: {status: done}},
	}`)
	if code == 201 {
		t.Fatal("a charter installed itself into viff's own half")
	}
	if !strings.Contains(msg, "mirror") {
		t.Errorf("the refusal does not say why: %s", msg)
	}
}

// charterListings counts the listings of the charter's slice a server makes through it.
type charterListings struct {
	entity.Store
	n int
}

func (c *charterListings) count(at []string) {
	if slices.Equal(at, []string{entity.ViffRoot, charter.System}) {
		c.n++
	}
}
func (c *charterListings) ListAt(at []string, depth int, pred func(entity.Ref) bool) []entity.Entity {
	c.count(at)
	return c.Store.ListAt(at, depth, pred)
}
func (c *charterListings) ListAtErr(at []string, depth int, pred func(entity.Ref) bool) ([]entity.Entity, error) {
	c.count(at)
	return entity.ListAtErr(c.Store, at, depth, pred)
}

// A package reads its own address and what it DECLARES, and nothing else. The refusal names the
// line to add, because a rule reaching past its imports is a dependency somebody has not written
// down rather than a mistake in the rule.
func TestAPackageReadsOnlyWhatItDeclares(t *testing.T) {
	srv := testServer(t)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	rule := `{
		name: note-the-head,
		condition: {when: {path: "git.head.*"}, subject: {path: "notes.seen.head"}},
		action: {patch: {saw: "yes"}},
	}`
	code, msg := installAt(t, ts.URL, "notes", rule)
	if code == 201 {
		t.Fatal("a package read a system it never declared")
	}
	if !strings.Contains(msg, "does not declare") || !strings.Contains(msg, "reads: [git.head]") {
		t.Errorf("the refusal does not say what to add: %s", msg)
	}

	// Declared, it installs — the same rule, one line of declaration apart.
	if code, msg := declareReads(t, ts.URL, "notes", "git"); code != 201 {
		t.Fatalf("declaring imports = %d: %s", code, msg)
	}
	if code, msg := installAt(t, ts.URL, "notes", rule); code != 201 {
		t.Fatalf("installing after the declaration = %d: %s", code, msg)
	}
}

// A declaration is durable and comes back BEFORE the rules it allows: a restore that loaded the
// charter first would refuse the very rules it is bringing back.
func TestAPackagesImportsAreRestored(t *testing.T) {
	addr := entitytest.Addr(t)
	first := serverWith(t, runnerdtest.Scripted, entitytest.StoreAt(t, addr))
	ctx, stop := context.WithCancel(t.Context())
	first.Start(ctx)
	ts := httptest.NewServer(first.Handler())
	if code, msg := declareReads(t, ts.URL, "notes", "git"); code != 201 {
		t.Fatalf("declaring = %d: %s", code, msg)
	}
	if code, msg := installAt(t, ts.URL, "notes", `{
		name: note-the-head,
		condition: {when: {path: "git.head.*"}, subject: {path: "notes.seen.head"}},
		action: {patch: {saw: "yes"}},
	}`); code != 201 {
		t.Fatalf("installing = %d: %s", code, msg)
	}
	ts.Close()
	stop()
	time.Sleep(50 * time.Millisecond)

	second := serverWith(t, runnerdtest.Scripted, entitytest.StoreAt(t, addr))
	second.Start(t.Context())

	// It runs, which is the whole assertion: the rule reads `git`, and it could only be
	// restored into an engine that had the declaration back first.
	entitytest.Set(t, second.Store, entity.RefAt("git", "head", "viff"), entity.Obj{"sha": "abc"}.Payload())
	waitUntil(t, "the restored package to fire", func() bool {
		e, ok, _ := second.Store.Get(entity.RefAt("notes", "seen", "head"))
		return ok && entity.Str(e.Payload, "saw") == "yes"
	})
}

// flakyCharter fails one listing of the charter's slice — the fail'th since n was zeroed — while
// every other read happens and the store's shared flag says all is well.
type flakyCharter struct {
	entity.Store
	n, fail int
}

func (f *flakyCharter) ListAt(at []string, depth int, pred func(entity.Ref) bool) []entity.Entity {
	out, _ := f.ListAtErr(at, depth, pred)
	return out
}
func (f *flakyCharter) ListAtErr(at []string, depth int, pred func(entity.Ref) bool) ([]entity.Entity, error) {
	if slices.Equal(at, []string{entity.ViffRoot, charter.System}) {
		f.n++
		if f.n == f.fail {
			return nil, errFor("context deadline exceeded")
		}
	}
	return entity.ListAtErr(f.Store, at, depth, pred)
}
func (*flakyCharter) ReadError() error { return nil }

// Narrowing must not leave a rule standing outside what its package declares — re-installing a
// charter with a line deleted is exactly how that would happen.
func TestNarrowingImportsIsRefusedWhileARuleNeedsThem(t *testing.T) {
	srv := testServer(t)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	if code, msg := declareReads(t, ts.URL, "notes", "git"); code != 201 {
		t.Fatalf("declaring = %d: %s", code, msg)
	}
	if code, msg := installAt(t, ts.URL, "notes", `{
		name: note-the-head,
		condition: {when: {path: "git.head.*"}, subject: {path: "notes.seen.head"}},
		action: {patch: {saw: "yes"}},
	}`); code != 201 {
		t.Fatalf("installing = %d: %s", code, msg)
	}
	code, msg := declareReads(t, ts.URL, "notes")
	if code == 201 {
		t.Fatal("the declaration narrowed out from under an installed rule")
	}
	if !strings.Contains(msg, "note-the-head") {
		t.Errorf("the refusal does not name the rule that still needs it: %s", msg)
	}
}

// A store that cannot be READ answers the empty slice, which is what a viff instance holding nothing
// answers — so a listing built on `Store.List` reports "there is nothing here" for a store that
// is simply unreadable. That is how an unreplayable patch in the log presents: `viff data`
// empty, the charter tree showing no rules, every write still reporting success.
//
// The surfaces answer 503 instead. `storeUnreadable` is the store-wide question — right for a
// caller with no read of its own to report, which is what this asks about; a listing that CAN
// report its own read uses entity.ListErr, for the reason that helper gives.
func TestAnUnreadableStoreIsNotAnEmptyViff(t *testing.T) {
	if got := storeUnreadable(entitytest.Store(t)); got != nil {
		t.Fatalf("a healthy store reports %v", got)
	}
	if got := storeUnreadable(unreadableStore{}); got == nil {
		t.Fatal("a store that cannot be read reported no error")
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/state", nil)
	if !unreadable(rec, req, storeUnreadable(unreadableStore{})) {
		t.Fatal("the read failure did not answer")
	}
	if rec.Code != 503 {
		t.Errorf("answered %d, want 503 — the request is fine and the store is not", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "empty viff") {
		t.Errorf("the body does not say what would otherwise be reported: %s", rec.Body.String())
	}
}

// unreadableStore is a reader whose reads fail, which is the only way to have one: the guard in
// pkg/entity/raw.go means no write can create the real thing any more.
type unreadableStore struct{ entity.Reader }

func (unreadableStore) ReadError() error { return errors.New("replay failed at commit 2277") }

// A CHARTER MAY BE INSTALLED AT ANY DEPTH, and writes where it is. That is the whole point of
// the entity tree: `viff-dev.drift` keeps its tip fact and its ledger of findings as two levels
// UNDER its own address, which a two-segment address could not hold — the address ended at
// `<system>.<kind>` and the confinement was the whole of it.
func TestACharterInstallsAtAnyDepthAndWritesWhereItIs(t *testing.T) {
	srv := testServer(t)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	if code, msg := declareReads(t, ts.URL, "viff-dev.drift", "git"); code != 201 {
		t.Fatalf("declaring = %d: %s", code, msg)
	}
	for _, def := range []string{
		`{name: reflected, level: 0, match: {path: "git"}}`,
		`{name: tip, level: 10, match: {path: "viff-dev.drift.head"}}`,
		`{name: head-moved, stratum: reflected, condition: {subject: "git.head.viff"},
		  action: {derive: [{path: "viff-dev.drift.head", value: {sha: .[subject.value.sha]}}]}}`,
	} {
		if code, msg := installAt(t, ts.URL, "viff-dev.drift", def); code != 201 {
			t.Fatalf("installing %s = %d: %s", def[:24], code, msg)
		}
	}

	entitytest.Set(t, srv.Store, entity.RefAt("git", "head", "viff"), entity.Obj{"sha": "abc"}.Payload())
	waitUntil(t, "the deep package to derive", func() bool {
		return len(srv.Store.ListAt([]string{"viff-dev", "drift", "head"}, 4, nil)) > 0
	})

	// And the confinement holds at that depth: a derive outside the address does not install,
	// however deep the address is.
	code, msg := installAt(t, ts.URL, "viff-dev.drift", `{
		name: reach, stratum: tip,
		condition: {subject: {path: "viff-dev.drift.head.*"}},
		action: {derive: [{path: "somewhere.else", value: {x: 1}}]},
	}`)
	if code == 201 {
		t.Fatal("a derive outside a deep address installed")
	}
	if !strings.Contains(msg, "outside") && !strings.Contains(msg, "stratum") {
		t.Errorf("the refusal says neither why nor where: %s", msg)
	}
}
