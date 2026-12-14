package workspace

import (
	"errors"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/transport/http"
)

// A credential read at each use presents the token it reads then, so a mirror fetched an hour
// after the runner started is fetched with the token of that hour. None, one that cannot be
// read, and a remote on this filesystem are no auth, as with a token that is one value.
func TestACredentialIsReadAtEachFetch(t *testing.T) {
	const remote = "https://github.com/acme/app"
	tok, err := "ghs_1", error(nil)
	auth := CredentialAuth(func() (string, error) { return tok, err })
	password := func() string {
		t.Helper()
		b, ok := auth(remote).(*http.BasicAuth)
		if !ok {
			t.Fatalf("the auth is %T", auth(remote))
		}
		return b.Password
	}
	if got := password(); got != "ghs_1" {
		t.Errorf("the first fetch presents %q", got)
	}
	tok = "ghs_2"
	if got := password(); got != "ghs_2" {
		t.Errorf("a fetch after the token turned over presents %q", got)
	}
	if a := auth("/srv/forge/acme/app"); a != nil {
		t.Errorf("a remote on this filesystem is given %v", a)
	}
	err = errors.New("no token")
	if a := auth(remote); a != nil {
		t.Errorf("a token that cannot be read is presented as %v", a)
	}
	if a := CredentialAuth(nil)(remote); a != nil {
		t.Errorf("no credential is presented as %v", a)
	}
}
