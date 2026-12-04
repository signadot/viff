package viffd

import (
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"
	"go.viff.dev/viff/internal/trigger/queue"
	"go.viff.dev/viff/internal/trigger/rules"
	"go.viff.dev/viff/pkg/api"
	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/entity"
	"go.viff.dev/viff/pkg/entity/entitytest"
	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd"
	"go.viff.dev/viff/pkg/runner/runnerd/runnerdtest"
)

// testIssuerURL is what a test server signs as, until a test makes it an issuer at its own
// address. Every viff instance issues, as `viff up` does, since it proves itself to every runner.
const testIssuerURL = "http://viff.test"

// testIssuerKey is the key every test server signs with: one per package, since making one is
// slow.
var testIssuerKey = sync.OnceValue(func() *rsa.PrivateKey {
	key, err := NewIssuerKey()
	if err != nil {
		panic(err)
	}
	return key
})

// localRunners is each test server's local runner, for a test to look at the tasks it holds where
// they run, or to change what it offers.
var localRunners sync.Map // *Server → *runnerdtest.Runner

// waitLong is how long a test waits for what it expects before it says it never came. It is
// generous because the tests run beside each other, and a wait that is met costs nothing.
const waitLong = 20 * time.Second

// alone is the tests that have said they run by themselves (serial), and parallel those
// already running beside the others.
var alone, parallel sync.Map

// serial says the test changes something the package's tests share, and runs by itself. It is
// called before the test's server is made.
func serial(t testing.TB) { alone.Store(t, true) }

// inParallel runs the test beside the others: each has a store and a server of its own, and
// the suite's time is the making of them. A test that said serial is left as it is.
func inParallel(t testing.TB) {
	tt, ok := t.(*testing.T)
	if !ok {
		return
	}
	if _, is := alone.Load(t); is {
		return
	}
	if _, already := parallel.LoadOrStore(t, true); already {
		return
	}
	tt.Parallel()
}

// serverWith is a server over store, with build served as its local runner: a runner like any
// registered one, offering everything a test asks of it (runnerdtest.Everything), registered as
// `local` as `viff up` registers its own. No task runs in a viff instance's process, so a test that runs
// tasks hands the server a runner this way.
func serverWith(t testing.TB, build runnerd.Builder, store entity.Store, opts ...Option) *Server {
	t.Helper()
	inParallel(t)
	s := NewWithStore(store, opts...)
	withRunner(t, s, build, runnerdtest.Everything())
	// A test that never starts its server still installs charters and has their rules fire:
	// the queue and the reconciler run from here, and Start takes the loop over where a test
	// does start it.
	if err := s.firings.start(t.Context(), time.Second); err != nil {
		t.Fatalf("starting the queue and the reconciler: %v", err)
	}
	return s
}

// withRunner serves build as s's local runner, offering desc, and registers it described.
func withRunner(t testing.TB, s *Server, build runnerd.Builder, desc runner.Description) *runnerdtest.Runner {
	t.Helper()
	r := runnerdtest.Serve(t, build, desc)
	if err := s.RegisterLocalRunner(r.URL, r.Subject); err != nil {
		t.Fatalf("registering the local runner: %v", err)
	}
	if e, ok := findRunner(s.Store, LocalRunnerName); !ok || !e.Current() {
		t.Fatalf("the local runner was not described at its registration: %+v", e)
	}
	localRunners.Store(s, r)
	return r
}

// localOf is s's local runner, served by withRunner.
func localOf(t testing.TB, s *Server) *runnerdtest.Runner {
	t.Helper()
	r, ok := localRunners.Load(s)
	if !ok {
		t.Fatal("the server has no local runner served by the test")
	}
	return r.(*runnerdtest.Runner)
}

// describeLocal has s's local runner offer desc, and s read it.
func describeLocal(t testing.TB, s *Server, desc runner.Description) {
	t.Helper()
	r := localOf(t, s)
	r.Describe(desc)
	e, _ := findRunner(s.Store, LocalRunnerName)
	if _, err := s.handshake(e); err != nil {
		t.Fatalf("describing the local runner again: %v", err)
	}
}

// noLocalRunner takes s's local runner out of routing: a viff instance that hosts nothing.
func noLocalRunner(t testing.TB, s *Server) {
	t.Helper()
	if err := s.RemoveLocalRunner(); err != nil {
		t.Fatal(err)
	}
}

// testServer is a server over a store of its own — the assembly `up` performs, minus
// the daemons it would spawn, so an HTTP-surface test gets the real store the product
// runs on without knowing how to stand one up.
func testServer(t *testing.T) *Server {
	t.Helper()
	s := serverWith(t, runnerdtest.Scripted, entitytest.Store(t))
	issuing(t, s)
	// A source installed in a test runs a reflector under the server's context, which for a
	// server nobody started is Background — so without this it outlives the store it writes to
	// and goes on polling into a closed session, in whichever test runs next.
	t.Cleanup(s.stopAllIOs)
	t.Cleanup(func() { checkAskRecords(t, s.Store) })
	return s
}

// owns gives each place an owner record naming who, as the install, spawn or first write that
// made it would have left: a fixture that stands something up through the engine or the store
// directly acts as the system, which leaves no record, and a node with none is its nearest
// owner's — the root's, or viff's — so nobody the test goes on to act as would hold anything
// there. grants is what the record holds out; nil is the default above it.
func owns(t *testing.T, srv *Server, who string, grants []entity.Grant, places ...entity.Ref) {
	t.Helper()
	for _, at := range places {
		if err := entity.Establish(srv.Store, at, who, entity.Ref{}, grants); err != nil {
			t.Fatalf("recording %s as %s's: %v", at, who, err)
		}
	}
}

// testerOwns is owns for the principal an unattributed test request is made as.
func testerOwns(t *testing.T, srv *Server, places ...entity.Ref) {
	t.Helper()
	owns(t, srv, "user:"+tester, nil, places...)
}

// asTester is the store a fixture seeds the world through when the test goes on to act on it
// as the tester: what they wrote is theirs.
func asTester(srv *Server) entity.Store { return entity.As(srv.Store, "user:"+tester) }

// issuing makes s an issuer as every test server is, for a server a test assembles itself.
func issuing(t *testing.T, s *Server) *Server {
	t.Helper()
	if err := s.SetIssuer(testIssuerURL, testIssuerKey(), "config"); err != nil {
		t.Fatal(err)
	}
	return s
}

// face is a runner face that proves itself: served behind a runner's door holding a static
// token, whose hash is the Subject its registration names. Bare is the same handler with no door,
// for a test that pokes the runner as its own operator would, from beside it; viff is given URL.
type face struct {
	*httptest.Server
	Subject string
	Token   string
	Bare    string
}

// provenFace serves h as a runner of the viff instance at viffURL, behind the door runnerd puts in
// front of a runner (Guard): it takes the viff instance's tokens, read against the issuer the viff instance
// publishes, and answers its own static token on the describe. release ends the work on h
// before the face closes.
func provenFace(t *testing.T, viffURL string, h http.Handler, release func()) *face {
	t.Helper()
	tok := runnerStaticToken(t)
	sub, err := runner.StaticSubject(tok)
	if err != nil {
		t.Fatal(err)
	}
	g, err := runnerd.NewGuard(runnerd.Viff{URL: viffURL, Issuer: issuerOf(t, viffURL)}, tokenFile(t, t.TempDir(), "token", tok))
	if err != nil {
		t.Fatal(err)
	}
	bare := httptest.NewServer(h)
	t.Cleanup(bare.Close) // after the guarded face's cleanup, which releases the work
	return &face{Server: faceServing(t, g.Wrap(h), release), Subject: sub, Token: tok, Bare: bare.URL}
}

// issuerOf is the issuer the viff instance at viffURL signs as, from its discovery document.
func issuerOf(t *testing.T, viffURL string) string {
	t.Helper()
	resp, err := http.Get(viffURL + issuerDiscoveryPath)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var doc struct {
		Issuer string `json:"issuer"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil || doc.Issuer == "" {
		t.Fatalf("the discovery document at %s: %s, %v", viffURL, resp.Status, err)
	}
	return doc.Issuer
}

// reg is the registration of the runner f under name, as `viff runner add -token-file` sends it.
func (f *face) reg(name string) map[string]any {
	return map[string]any{"name": name, "url": f.URL, "subject": f.Subject}
}

// staticRunnerAs registers, unprobed, a runner acting as principal (`runner:<identity>`), proved
// by a static token, and answers the token: what a request made as that runner presents.
func staticRunnerAs(t *testing.T, viffURL, principal string) string {
	t.Helper()
	tok := runnerStaticToken(t)
	sub, err := runner.StaticSubject(tok)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimPrefix(principal, "runner:")
	resp := postTony(t, viffURL+"/runners?probe=false", map[string]any{"name": id, "url": "http://" + id + ".invalid", "identity": id, "subject": sub})
	if body := readBody(t, resp); resp.StatusCode != http.StatusCreated {
		t.Fatalf("registering %s: %s: %s", principal, resp.Status, body)
	}
	return tok
}

// sendAs is a request made as who, presenting token where there is one.
func sendAs(t *testing.T, method, url, who, token, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/tony")
	if who != "" {
		req.Header.Set(api.PrincipalHeader, who)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// someSubject is a static token's subject no runner holds: a registration's, for a url nothing
// answers at.
func someSubject(t *testing.T) string {
	t.Helper()
	sub, err := runner.StaticSubject(runnerStaticToken(t))
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

// waitEntity waits for the entity at ref to stand as want says.
func waitEntity(t *testing.T, srv *Server, ref entity.Ref, want func(entity.Payload) bool) entity.Payload {
	t.Helper()
	deadline := time.After(20 * time.Second) // generous: the full suite runs beside it
	for {
		e, ok, _ := srv.Store.Get(ref)
		if ok && want(e.Payload) {
			return e.Payload
		}
		select {
		case <-deadline:
			var have any
			if ok {
				have = entity.ToObj(e.Payload)
			}
			t.Fatalf("%s never became what was waited for; have %v", ref, have)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// queueRule installs a rule at the root as the system, by a request on the queue, as a test
// that has a rule in hand rather than a charter file does. On a server that has started it waits
// for the queue's answer; on one that has not, the request is answered once it starts.
func queueRule(t testing.TB, s *Server, trig rules.Trigger) {
	t.Helper()
	doc, err := codec.ToNode(trig)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := charterFiles([]*ir.Node{doc}, "")
	if err != nil {
		t.Fatal(err)
	}
	req, err := requestOf(groups, "", "", s.now())
	if err != nil {
		t.Fatal(err)
	}
	n, err := queue.Add(s.firings.system, entity.SystemCharter, req)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := queue.Wait(t.Context(), s.firings.system, n, 5*time.Millisecond)
	if err != nil || answer.Outcome != queue.Applied {
		t.Fatalf("installing the rule %s: %+v, %v", trig.Name, answer, err)
	}
}

// ruleStands reports whether a rule stands at a charter's address, and whose its revision is.
func ruleStands(t testing.TB, s *Server, at, name string) (owner string, stands bool) {
	t.Helper()
	heads, err := queue.Heads(s.firings.system)
	if err != nil {
		return "", false // the queue's places do not stand: nothing was ever installed
	}
	n, ok := heads[at].Rules[name]
	if !ok {
		return "", false
	}
	_, owner, _, err = queue.Content(s.firings.system, queue.Rev{At: at, Rule: name, N: n})
	if err != nil {
		t.Fatal(err)
	}
	return owner, true
}

// charterStands reports whether a charter stands at an address.
func charterStands(t testing.TB, s *Server, at string) bool {
	t.Helper()
	standing, _ := s.chartersStanding()
	return slices.Contains(standing, at)
}
