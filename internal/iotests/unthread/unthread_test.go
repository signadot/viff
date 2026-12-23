package unthread_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	viffio "go.viff.dev/viff/pkg/io"
	"go.viff.dev/viff/pkg/io/iod"
	"go.viff.dev/viff/pkg/io/unthread"
)

var testOnly = []unthread.Project{{Name: "testing", ID: testProject}}

func build(f *fakeUnthread, cfg unthread.Config) (*unthread.Unthread, error) {
	cfg.Key = apiKey
	cfg.Base = f.serve()
	if cfg.Projects == nil {
		cfg.Projects = testOnly
	}
	return unthread.New(context.Background(), cfg)
}

func newSource(t *testing.T, f *fakeUnthread, cfg unthread.Config) *unthread.Unthread {
	t.Helper()
	src, err := build(f, cfg)
	if err != nil {
		t.Fatalf("unthread.New: %v", err)
	}
	return src
}

func reflectAll(t *testing.T, src viffio.Source) map[string]entity.Obj {
	t.Helper()
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if err := rn.Check(unthread.Root); err != nil {
		t.Fatalf("the reflection is not safe to converge: %v", err)
	}
	out := map[string]entity.Obj{}
	for _, e := range rn.Entities {
		if _, twice := out[e.Ref.String()]; twice {
			t.Fatalf("%s is answered twice", e.Ref)
		}
		out[e.Ref.String()] = entity.ToObj(e.Payload)
	}
	return out
}

// refuses asserts that a pass is an error, says why, answers nothing, and quotes no ticket.
func refuses(t *testing.T, src viffio.Source, says string) {
	t.Helper()
	rn, err := src.Reflect(context.Background(), entity.Ref{})
	if err == nil {
		t.Fatalf("the pass answered %d entities, want an error saying %q", len(rn.Entities), says)
	}
	if !strings.Contains(err.Error(), says) {
		t.Fatalf("error %q does not say %q", err, says)
	}
	if held := holdsWords(err.Error()); held != nil {
		t.Fatalf("the error quotes a ticket: %v", held)
	}
	if len(rn.Covers) != 0 || len(rn.Entities) != 0 {
		t.Fatalf("a failed reflect answered %+v", rn)
	}
}

func at(n int) string { return fmt.Sprintf(`unthread.testing.conversation."%d"`, n) }

// One node per conversation, with exactly the fields the reference names. A null is an absence,
// and of several triage threads the earliest is the node's.
func TestANodeIsReferencesStateAndTimes(t *testing.T) {
	f := newFake(t)
	r := f.ticket(testProject, 165, "in_progress")
	r["priority"] = 5
	r["assignedToUserId"] = "user-9"
	r["respondedAt"] = "2026-12-17T18:51:42.005Z"
	r["closedAt"] = "2026-12-17T19:00:00.000Z" // closed once, and reopened
	r["triageThreads"] = []any{
		row{"channelId": "C2", "ts": "200.1", "createdAt": "2026-12-17T18:59:00.000Z", "text": "ZZLATEST"},
		row{"channelId": "C1", "ts": "100.1", "createdAt": "2026-12-17T18:51:00.000Z"},
	}
	f.ticket(testProject, 190, "open")

	got := reflectAll(t, newSource(t, f, unthread.Config{}))
	want := map[string]entity.Obj{
		at(165): entity.ToObj(entity.Obj{
			"project": "testing", "id": "uuid-165", "number": 165, "status": "in_progress",
			"priority": 5, "assignee": "user-9", "customer": "cust-1", "source": "slack",
			"triage":    map[string]any{"channel": "C1", "ts": "100.1"},
			"createdAt": "2026-12-17T18:50:52.000Z", "closedAt": "2026-12-17T19:00:00.000Z",
			"respondedAt": "2026-12-17T18:51:42.005Z", "statusAt": "2026-12-17T18:50:53.000Z",
			"latestMessageAt":   "2026-12-17T18:50:52.500Z",
			"standingMessageAt": "2026-12-17T18:50:52.500Z", "standingMessageExternal": true,
		}.Payload()),
		at(190): entity.ToObj(entity.Obj{
			"project": "testing", "id": "uuid-190", "number": 190, "status": "open",
			"customer": "cust-1", "source": "slack",
			"createdAt": "2026-12-17T18:50:52.000Z", "statusAt": "2026-12-17T18:50:53.000Z",
			"latestMessageAt":   "2026-12-17T18:50:52.500Z",
			"standingMessageAt": "2026-12-17T18:50:52.500Z", "standingMessageExternal": true,
		}.Payload()),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

// NO TEXT, asked of the bytes viff is sent: every ticket of the fake carries a title, a summary,
// messages and names, and none of them is in the answer.
func TestNoWordOfATicketIsReflected(t *testing.T) {
	f := newFake(t)
	f.ticket(testProject, 1, "open")
	f.closedTicket(testProject, 2, 1)
	d := httptest.NewServer(iod.New(newSource(t, f, unthread.Config{})).Handler())
	defer d.Close()
	rn, err := viffio.HTTP(unthread.Root, d.URL, nil).Reflect(context.Background(), entity.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rn.Entities) != 2 {
		t.Fatalf("%d entities, want 2", len(rn.Entities))
	}
	for _, e := range rn.Entities {
		b, err := codec.Marshal(e, codec.Tony)
		if err != nil {
			t.Fatal(err)
		}
		if held := holdsWords(string(b)); held != nil {
			t.Errorf("%s holds %v", e.Ref, held)
		}
	}
}

// Unthread answers a filter or an order it does not know with 200 and every row, so a row that
// should not be there is the only sign that one was not applied. Each is an error of the pass.
func TestARowThatWasNotAskedForFailsThePass(t *testing.T) {
	for _, c := range []struct {
		name string
		off  func(*fakeUnthread)
		says string
	}{
		{"another project's", func(f *fakeUnthread) {
			f.ticket(otherProject, 9, "open")
			f.ignoreProject = true
		}, "of another project"},
		{"a closed one in the open list", func(f *fakeUnthread) { f.ignoreStatus = true }, "is closed"},
		{"an open one in the closed list", func(f *fakeUnthread) {
			// The open list is read right, and the filter goes after it.
			f.between = func() { f.ignoreStatus, f.ignoreOrder = true, true }
		}, "is not closed"},
		{"closed ones out of order", func(f *fakeUnthread) { f.ignoreOrder = true }, "out of order"},
		{"a closed one with no time before one that has it", func(f *fakeUnthread) {
			f.rows[1]["closedAt"] = nil
			f.ignoreOrder = true
		}, "out of order"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.ticket(testProject, 1, "open")
			f.closedTicket(testProject, 2, 1)
			f.closedTicket(testProject, 3, 2)
			src := newSource(t, f, unthread.Config{})
			c.off(f)
			refuses(t, src, c.says)
		})
	}
}

// A time is reflected as it came, so one that is no time is refused, and not quoted.
func TestATimeThatIsNoneFailsThePass(t *testing.T) {
	for _, field := range []string{"createdAt", "closedAt", "respondedAt", "statusUpdatedAt", "latestMessage"} {
		f := newFake(t)
		r := f.ticket(testProject, 1, "open")
		src := newSource(t, f, unthread.Config{})
		if r[field] = "ZZLATEST"; field == "latestMessage" {
			r[field] = row{"timestamp": "ZZLATEST"}
		}
		refuses(t, src, field)
	}
}

// A closed row with no closedAt is not an error where Unthread puts it, which is last.
func TestAClosedTicketWithNoTimeIsKept(t *testing.T) {
	f := newFake(t)
	f.ticket(testProject, 1, "closed")
	f.closedTicket(testProject, 2, 1)
	got := reflectAll(t, newSource(t, f, unthread.Config{}))
	if got[at(1)] == nil || got[at(2)] == nil {
		t.Fatalf("got %v", got)
	}
	if _, ok := got[at(1)]["closedAt"]; ok {
		t.Fatalf("a closedAt was made up: %v", got[at(1)])
	}
}

func TestAFailedAnswerIsAnErrorThatQuotesNothing(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		says   string
	}{
		{"a rate limit", 429, "ZZLATEST", "rate limited"},
		{"a 5xx", 502, "ZZLATEST", "502"},
		{"a refusal", 403, `{"error":"ZZTITLE"}`, "403"},
		{"not JSON", 0, `ZZLATEST`, "undecodable"},
		{"a field of another type", 0, `{"data":[{"friendlyId":"ZZTITLE"}],"totalCount":1}`, "friendlyId"},
		{"a 200 that is no list", 0, `{"error":"ZZTITLE"}`, "no list"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.ticket(testProject, 1, "open")
			src := newSource(t, f, unthread.Config{})
			f.status, f.body = c.status, c.body
			refuses(t, src, c.says)
			// And at start, in front of whoever deployed it.
			if _, err := build(f, unthread.Config{}); err == nil || holdsWords(err.Error()) != nil {
				t.Fatalf("New: %v", err)
			}
		})
	}
}

// Go drops Authorization on a redirect to another host, and not a header of somebody's own.
func TestARedirectIsNotFollowedWithTheKey(t *testing.T) {
	f := newFake(t)
	f.ticket(testProject, 1, "open")
	src := newSource(t, f, unthread.Config{})
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the source followed the redirect, with key %v", r.Header.Get("X-Api-Key") != "")
	}))
	defer elsewhere.Close()
	f.redirect = elsewhere.URL
	refuses(t, src, "307")
}

func TestTheProjectFlag(t *testing.T) {
	for _, bad := range []string{
		"", "testing", "testing=", "=" + testProject, "a.b=" + testProject, "a b=" + testProject,
		"a/b=" + testProject, "*=" + testProject, "12=" + testProject,
		"a=b=" + testProject, "testing=not-a-uuid",
	} {
		if p, err := unthread.ParseProject(bad); err == nil {
			t.Errorf("%q was read as %+v", bad, p)
		}
	}
	p, err := unthread.ParseProject("testing=" + strings.ToUpper(testProject))
	if err != nil || p != testOnly[0] {
		t.Fatalf("got %+v, %v", p, err)
	}

	f := newFake(t)
	f.ticket(testProject, 1, "open")
	f.ticket(otherProject, 2, "open")
	for name, c := range map[string]struct {
		projects []unthread.Project
		says     string
	}{
		"none":             {[]unthread.Project{}, "at least one"},
		"a name twice":     {[]unthread.Project{{Name: "testing", ID: testProject}, {Name: "testing", ID: otherProject}}, "two projects are named"},
		"a uuid twice":     {[]unthread.Project{{Name: "testing", ID: testProject}, {Name: "other", ID: testProject}}, "the same project"},
		"a name of a path": {[]unthread.Project{{Name: "a.b", ID: testProject}}, "plain word"},
	} {
		if _, err := build(f, unthread.Config{Projects: c.projects}); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v, want an error saying %q", name, err, c.says)
		}
	}
	if f.requests != 0 {
		t.Errorf("%d requests were made for a configuration that is refused", f.requests)
	}
}

// Unthread answers an unknown uuid with 200 and nothing, so a project with nothing in it is what
// a mistyped one looks like: refused at start, and an error of a later pass.
func TestAProjectWithNoConversationIsAnError(t *testing.T) {
	f := newFake(t)
	if _, err := build(f, unthread.Config{}); err == nil || !strings.Contains(err.Error(), "no conversation") {
		t.Fatalf("New: %v", err)
	}
	f.ticket(testProject, 1, "open")
	src := newSource(t, f, unthread.Config{})
	f.rows = nil
	refuses(t, src, "no conversation")

	// Nothing open is an ordinary day, where something is closed.
	f.closedTicket(testProject, 2, 1)
	if got := reflectAll(t, src); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestAReadIsToTheEndOrAnError(t *testing.T) {
	f := newFake(t)
	for n := 1; n <= 5; n++ {
		f.ticket(testProject, n, "open")
	}
	src := newSource(t, f, unthread.Config{PageSize: 2})
	if got := reflectAll(t, src); len(got) != 5 {
		t.Fatalf("%d of 5 survived the paging", len(got))
	}
	for _, skew := range []int{1, -1} {
		f.skew = skew
		refuses(t, src, "changed under the paging")
	}
	f.skew = 0

	capped := newSource(t, f, unthread.Config{PageSize: 2, MaxOpen: 5})
	f.ticket(testProject, 6, "open")
	before := f.requests
	refuses(t, capped, "-max-open")
	if f.requests != before+1 {
		t.Errorf("%d requests to learn what the first page says", f.requests-before)
	}
}

func TestTheClosedWindowIsReadOverPagesAndStops(t *testing.T) {
	f := newFake(t)
	for n := 1; n <= 9; n++ {
		f.closedTicket(testProject, n, n)
	}
	got := reflectAll(t, newSource(t, f, unthread.Config{PageSize: 2, Closed: 5}))
	if len(got) != 5 {
		t.Fatalf("%d closed, want 5: %v", len(got), got)
	}
	for n := 5; n <= 9; n++ {
		if got[at(n)] == nil {
			t.Errorf("%d is one of the five last closed and is missing", n)
		}
	}
	// A window smaller than a page asks for no more than it keeps.
	f.limits = nil
	newSource(t, f, unthread.Config{Closed: 3})
	if !reflect.DeepEqual(f.limits, []int{100, 3}) {
		t.Errorf("limits %v, want the open page's 100 and the window's 3", f.limits)
	}
}

func TestATicketThatClosesBetweenTheReadsIsClosed(t *testing.T) {
	f := newFake(t)
	r := f.ticket(testProject, 1, "open")
	src := newSource(t, f, unthread.Config{})
	f.between = func() { r["status"], r["closedAt"] = "closed", "2026-12-18T10:00:00.000Z" }
	if got := reflectAll(t, src); got[at(1)]["status"] != "closed" {
		t.Fatalf("got %v", got)
	}
}

// Through the reflector and over the wire, which is how viff converges it: the covers carry a
// `!not`, and one that did not survive the trip would tombstone nothing, or everything.
func TestConvergingAProject(t *testing.T) {
	ctx := context.Background()
	store := entitytest.Store(t)
	f := newFake(t)
	one := f.ticket(testProject, 1, "open")
	f.ticket(testProject, 2, "escalated") // a status this source has never heard of
	f.closedTicket(testProject, 3, 1)
	f.closedTicket(testProject, 4, 2)
	f.ticket(otherProject, 50, "open")

	reflector := func(name, id string) func() int {
		src := newSource(t, f, unthread.Config{Closed: 2, Projects: []unthread.Project{{Name: name, ID: id}}})
		d := httptest.NewServer(iod.New(src).Handler())
		t.Cleanup(d.Close)
		rf := viffio.NewReflector(viffio.HTTP(unthread.Root, d.URL, nil), store, 0)
		wrote := 0
		rf.OnPass(func(p viffio.Pass) { wrote = p.Wrote })
		return func() int {
			t.Helper()
			if err := rf.Reconcile(ctx, entity.Ref{}); err != nil {
				t.Fatal(err)
			}
			return wrote
		}
	}
	pass, other := reflector("testing", testProject), reflector("support", otherProject)
	node := func(project string, n int) entity.Obj {
		t.Helper()
		e, ok, err := store.Get(entity.RefAt("unthread", project, "conversation", fmt.Sprint(n)))
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return nil
		}
		return entity.ToObj(e.Payload)
	}
	wants := func(n int, status string) {
		t.Helper()
		if got := node("testing", n); status == "" && got != nil || status != "" && got["status"] != status {
			t.Fatalf("#%d is %v, want status %q", n, got, status)
		}
	}

	if n := pass(); n != 4 {
		t.Fatalf("the first pass wrote %d, want 4", n)
	}
	if n := pass(); n != 0 {
		t.Fatalf("an unchanged pass wrote %d: every rule over the tickets would fire again", n)
	}

	// One project's pass leaves the other's alone, both ways.
	other()
	if n := pass() + other(); n != 0 {
		t.Fatalf("the two projects wrote %d over each other", n)
	}
	if node("support", 50) == nil {
		t.Fatal("another project's ticket was tombstoned")
	}

	// #1 closes: its node stays and says so, and #3, the first closed, leaves the window.
	one["status"], one["closedAt"] = "closed", "2026-12-18T10:30:00.000Z"
	pass()
	wants(1, "closed")
	wants(3, "")
	wants(4, "closed")

	// #1 reopens: it is back under the open cover, and closedAt says when it last closed.
	one["status"] = "open"
	pass()
	wants(1, "open")
	if got := node("testing", 1)["closedAt"]; got != "2026-12-18T10:30:00.000Z" {
		t.Fatalf("closedAt = %v", got)
	}
	wants(3, "closed")

	// A pass that fails writes nothing.
	f.status = 502
	src := viffio.NewReflector(brokenAfterStart(t, f), store, 0)
	if err := src.Reconcile(ctx, entity.Ref{}); err == nil {
		t.Fatal("a 502 converged")
	}
	f.status = 0
	wants(1, "open")
	wants(2, "escalated")

	// A ticket deleted in Unthread leaves, and one whose status nobody here knows leaves too.
	f.rows = append(f.rows[:1], f.rows[2:]...)
	pass()
	wants(2, "")
	wants(1, "open")
}

// brokenAfterStart is a source built while the fake answered, and handed back with it failing.
func brokenAfterStart(t *testing.T, f *fakeUnthread) viffio.Source {
	t.Helper()
	status := f.status
	f.status = 0
	src := newSource(t, f, unthread.Config{})
	f.status = status
	return src
}

func TestOwnsAndTargetsAreTheProjectsNamed(t *testing.T) {
	f := newFake(t)
	f.ticket(testProject, 1, "open")
	f.ticket(otherProject, 2, "open")
	src := newSource(t, f, unthread.Config{})
	if owns := viffio.Describe(src).Owns; len(owns) != 1 || owns[0].At != "unthread.testing" {
		t.Fatalf("owns %v", owns)
	}
	reflectAll(t, src)
	for _, id := range f.asked {
		if id != testProject {
			t.Fatalf("project %s was asked for, and nobody named it", id)
		}
	}

	both := newSource(t, f, unthread.Config{Projects: []unthread.Project{
		{Name: "testing", ID: testProject}, {Name: "support", ID: otherProject}}})
	if got := reflectAll(t, both); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	f.asked = nil
	rn, err := both.Reflect(context.Background(), entity.RefAt("unthread", "support", "conversation", "2"))
	if err != nil || len(rn.Entities) != 1 || len(rn.Covers) != 2 {
		t.Fatalf("got %+v, %v", rn, err)
	}
	if !reflect.DeepEqual(f.asked, []string{otherProject, otherProject}) {
		t.Fatalf("a ref under one project asked for %v", f.asked)
	}
	// A project of another source's: no covers, so nothing of it is tombstoned.
	rn, err = both.Reflect(context.Background(), entity.RefAt("unthread", "elsewhere"))
	if err != nil || len(rn.Covers) != 0 || len(rn.Entities) != 0 {
		t.Fatalf("got %+v, %v", rn, err)
	}
}

// It serves the two routes viff calls and takes no delivery: there is no webhook in this source.
func TestNothingIsServedButTheTwoRoutes(t *testing.T) {
	f := newFake(t)
	f.ticket(testProject, 1, "open")
	h := iod.New(newSource(t, f, unthread.Config{})).Handler()
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", viffio.DescribePath, 200},
		{"GET", viffio.ReflectPath, 200},
		{"POST", "/unthread/webhook", 404},
		{"POST", viffio.ReflectPath, 405},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, w.Code, c.want)
		}
	}
}
