package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// An installation token is kept while it is good, and replaced shortly before it lapses, so a
// request never reaches GitHub carrying one that expired on the way.
func TestAnInstallationTokenIsReplacedBeforeItExpires(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	clock := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	minted := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		minted++
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": fmt.Sprintf("ghs_%d", minted), "expires_at": clock.Add(time.Hour).Format(time.RFC3339),
		})
	}))
	t.Cleanup(srv.Close)
	inst, err := newInstallation(AppAuth{AppID: "1", InstallationID: "2", PrivateKey: p}, srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	now := clock
	inst.now = func() time.Time { return now }
	ask := func(want string) {
		t.Helper()
		got, err := inst.authorization(context.Background())
		if err != nil || got != "Bearer "+want {
			t.Fatalf("at %s: %q, %v; want Bearer %s", now.Format(time.Kitchen), got, err, want)
		}
	}
	ask("ghs_1")
	now = clock.Add(54 * time.Minute)
	ask("ghs_1") // six minutes left: still good
	now = clock.Add(56 * time.Minute)
	ask("ghs_2") // four left: replaced
	if minted != 2 {
		t.Errorf("minted %d, want 2", minted)
	}
}

// slowMint is an installation whose exchange waits at GitHub until release is closed, and says on
// arrived when one got there. minted counts the exchanges.
func slowMint(t *testing.T) (inst *installation, arrived chan struct{}, release chan struct{}, minted *atomic.Int32) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	arrived, release, minted = make(chan struct{}, 16), make(chan struct{}), new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := minted.Add(1)
		arrived <- struct{}{}
		<-release
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": fmt.Sprintf("ghs_%d", n), "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		})
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	inst, err = newInstallation(AppAuth{AppID: "1", InstallationID: "2", PrivateKey: p}, srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return inst, arrived, release, minted
}

// EVERY REQUEST THAT FINDS THE TOKEN DUE TAKES ONE EXCHANGE'S RESULT, and the exchange holds no
// lock while GitHub is slow: a request with nothing to wait for (a refused token dropped) is not
// kept behind it (git-issue np9fce9dh12ks2q4qsn0).
func TestRequestsThatFindTheTokenDueShareOneExchange(t *testing.T) {
	inst, arrived, release, minted := slowMint(t)
	const askers = 8
	got := make(chan string, askers)
	for range askers {
		go func() {
			h, err := inst.authorization(context.Background())
			if err != nil {
				h = "error: " + err.Error()
			}
			got <- h
		}()
	}
	<-arrived
	// The exchange is at GitHub and not answered. What needs no token does not wait for it.
	dropped := make(chan struct{})
	go func() { inst.invalidate("Bearer some-other-token"); close(dropped) }()
	select {
	case <-dropped:
	case <-time.After(5 * time.Second):
		t.Fatal("dropping a token waited on an exchange under way")
	}
	// Give the other askers time to find the token due; none starts an exchange of its own.
	time.Sleep(100 * time.Millisecond)
	close(release)
	for range askers {
		if h := <-got; h != "Bearer ghs_1" {
			t.Errorf("a request was authorized with %q, want the one exchange's token", h)
		}
	}
	if n := minted.Load(); n != 1 {
		t.Errorf("%d exchanges for %d requests that found the token due, want 1", n, askers)
	}
}

// A REQUEST THAT GIVES UP STOPS WAITING, AND THE EXCHANGE IT STARTED GOES ON: the next request
// takes its token, where an exchange under the first request's context would have failed with
// it and been started again.
func TestAnExchangeOutlivesTheRequestThatStartedIt(t *testing.T) {
	inst, arrived, release, minted := slowMint(t)
	ctx, giveUp := context.WithCancel(context.Background())
	failed := make(chan error, 1)
	go func() { _, err := inst.authorization(ctx); failed <- err }()
	<-arrived
	giveUp()
	select {
	case err := <-failed:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the request that gave up: %v, want its cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a request that gave up went on waiting for the exchange")
	}
	next := make(chan string, 1)
	go func() { h, _ := inst.authorization(context.Background()); next <- h }()
	time.Sleep(100 * time.Millisecond)
	close(release)
	if h := <-next; h != "Bearer ghs_1" {
		t.Errorf("the next request was authorized with %q, want the token of the exchange the first started", h)
	}
	if n := minted.Load(); n != 1 {
		t.Errorf("%d exchanges, want the 1 the first request started", n)
	}
}

// An exchange that fails fails every request waiting on it, and the next request starts another.
func TestAFailedExchangeIsNotKept(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) == 1 {
			http.Error(w, `{"message":"Service unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_2", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	}))
	t.Cleanup(srv.Close)
	inst, err := newInstallation(AppAuth{AppID: "1", InstallationID: "2", PrivateKey: p}, srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inst.authorization(context.Background()); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("the exchange GitHub refused: %v, want its 503", err)
	}
	if h, err := inst.authorization(context.Background()); err != nil || h != "Bearer ghs_2" {
		t.Errorf("after a failed exchange: %q, %v; want another, and its token", h, err)
	}
}

// A token minted for a program that names what it does has those permissions and no others:
// each at the level named or the installation's, whichever is less, and none the installation
// lacks, which GitHub would refuse the exchange over. One that names nothing is minted with
// everything the installation has, as before.
func TestATokenIsMintedWithNoMoreThanIsNamed(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	has := map[string]string{"contents": "write", "statuses": "write", "issues": "read", "administration": "write"}
	var asked map[string]string
	var bodies int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"permissions": has})
			return
		}
		var body struct {
			Permissions map[string]string `json:"permissions"`
		}
		if json.NewDecoder(r.Body).Decode(&body) == nil {
			bodies++
		}
		asked = body.Permissions
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_1", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	}))
	t.Cleanup(srv.Close)
	mint := func(most map[string]string) error {
		asked, bodies = nil, 0
		inst, err := newInstallation(AppAuth{AppID: "1", InstallationID: "2", PrivateKey: p, Permissions: most}, srv.URL, srv.Client())
		if err != nil {
			return err
		}
		_, err = inst.authorization(context.Background())
		return err
	}
	if err := mint(map[string]string{"contents": "write", "statuses": "read", "issues": "write", "workflows": "write"}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"contents": "write", "statuses": "read", "issues": "read"}
	if fmt.Sprint(asked) != fmt.Sprint(want) {
		t.Errorf("the token is minted with %v, want %v", asked, want)
	}
	if err := mint(nil); err != nil || bodies != 0 {
		t.Errorf("an app that names nothing: %v, and %d exchange(s) named permissions", err, bodies)
	}
	if err := mint(map[string]string{"workflows": "write"}); err == nil {
		t.Error("a token with none of what was named was minted")
	}
	if err := mint(map[string]string{"contents": "everything"}); err == nil {
		t.Error("a level that is none was taken")
	}
	// What a token cannot do without is refused short of its level, whatever else it has.
	needs := func(most, requires map[string]string) error {
		inst, err := newInstallation(AppAuth{AppID: "1", InstallationID: "2", PrivateKey: p, Permissions: most, Requires: requires}, srv.URL, srv.Client())
		if err != nil {
			return err
		}
		_, err = inst.authorization(context.Background())
		return err
	}
	if err := needs(map[string]string{"contents": "write", "issues": "write"}, map[string]string{"contents": "write"}); err != nil {
		t.Errorf("an installation that has what is required: %v", err)
	}
	if err := needs(map[string]string{"contents": "write", "issues": "write"}, map[string]string{"issues": "write"}); err == nil ||
		!strings.Contains(err.Error(), "has issues: read") {
		t.Errorf("an installation with less than is required: %v", err)
	}
	if err := needs(map[string]string{"contents": "write", "pull_requests": "write"}, map[string]string{"pull_requests": "write"}); err == nil ||
		!strings.Contains(err.Error(), "has pull_requests: none") {
		t.Errorf("an installation with none of what is required: %v", err)
	}
	if err := needs(map[string]string{"contents": "read"}, map[string]string{"contents": "write"}); err == nil ||
		!strings.Contains(err.Error(), "not asked for") {
		t.Errorf("a requirement above what is asked: %v", err)
	}
}

// A SINGLE READ IS NOT CACHED (git-issue ne9fce9dh12ks1q4qsn0): one pull request or issue, read to
// act on it, is not read again, so keeping its body is memory spent for nothing. A listing is kept,
// for the 304 that makes a quiet pass free.
func TestASingleReadIsNotCached(t *testing.T) {
	conditional := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			conditional++
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	a, err := newAPI("t", nil, srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	var out struct{}
	for range 2 {
		if err := a.getOnce(context.Background(), "/repos/o/r/pulls/1", &out); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.cached) != 0 || conditional != 0 {
		t.Errorf("cached %d, asked conditionally %d times, want neither", len(a.cached), conditional)
	}
	if err := a.get(context.Background(), "/repos/o/r/pulls", &out); err != nil {
		t.Fatal(err)
	}
	if len(a.cached) != 1 {
		t.Errorf("a listing cached %d, want 1", len(a.cached))
	}
}
