package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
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
