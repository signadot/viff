package viffd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ttlPackage is a package that stands for ttl (none, for ""): two levels and a rule, so its
// going takes both kinds.
func ttlPackage(at, ttl string) string {
	doc := "at: " + at + "\n"
	if ttl != "" {
		doc += "ttl: " + ttl + "\n"
	}
	return doc + `strata:
- {name: low, level: 0, match: {path: ` + at + `.low}}
- {name: high, level: 1, match: {path: ` + at + `.high}}
rules:
- name: lift
  stratum: low
  condition: {subject: {path: "` + at + `.low.*"}}
  action:
    derive:
    - {path: ` + at + `.high, id: seen, value: {seen: true}}
`
}

// ttlViff is a started viff on a clock the test moves.
func ttlViff(t *testing.T) (*Server, *httptest.Server, *fakeClock) {
	t.Helper()
	srv := testServer(t)
	clock := clockOf(t, srv)
	srv.Start(t.Context())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, clock
}

// installTTL posts a charter file and answers what the install said.
func installTTL(t *testing.T, ts *httptest.Server, file string) string {
	t.Helper()
	code, body := postCharterFile(t, ts.URL, file)
	if code != http.StatusCreated {
		t.Fatalf("the install = %d %s", code, body)
	}
	return body
}

// expiryArmed waits for this process to hold a timer for the package at an address: the watch
// has seen its expiry.
func expiryArmed(t *testing.T, srv *Server, at string) {
	t.Helper()
	deadline := time.Now().Add(waitLong)
	for {
		srv.charterExpiries.mu.Lock()
		armed := srv.charterExpiries.timers[at] != nil
		srv.charterExpiries.mu.Unlock()
		if armed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no expiry was armed for the charter at %s", at)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A TTL IS A PACKAGE'S, AND A DURATION: baseline is not removed whole, and a ttl that is not a
// span of time is refused, by the install and by the check alike.
func TestACharterTTLIsAPackagesDuration(t *testing.T) {
	_, ts, _ := ttlViff(t)
	for file, want := range map[string]string{
		"ttl: 2s\nrules: []\n":                  "ttl: a charter with no address",
		ttlPackage("repos.r.hello", "soon"):     "a charter's `ttl:` is how long it stands",
		ttlPackage("repos.r.hello", "0s"):       "a charter's `ttl:` is how long it stands",
		ttlPackage("repos.r.hello", "[1h, 2h]"): "a charter's `ttl:` is how long it stands",
	} {
		if code, body := postCharterFile(t, ts.URL, file); code != http.StatusBadRequest || !strings.Contains(body, want) {
			t.Errorf("%q installed = %d %s, want it refused saying %q", file, code, body, want)
		}
	}
	if got := checkAt(t, ts, "repos.r", ttlPackage("repos.r.hello", "soon")); got.Verdict != "refused" ||
		!strings.Contains(got.Refusal, "`ttl:`") {
		t.Errorf("the check of a ttl that is no duration = %+v", got)
	}
	if got := checkAt(t, ts, "repos.r", ttlPackage("repos.r.hello", "2s")); got.Verdict != "installs" {
		t.Errorf("the check of a charter with a ttl = %+v", got)
	}

	// A scope has no charter, with a ttl or without one.
	resp, err := httpPost(ts.URL+"/charter?scope=sandbox", "application/tony", strings.NewReader(ttlPackage("repos.r.hello", "2s")))
	if err != nil {
		t.Fatal(err)
	}
	if body := readBody(t, resp); resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "a scope has no charter") {
		t.Errorf("a ttl installed in a scope = %s %s, want it refused", resp.Status, body)
	}
}
