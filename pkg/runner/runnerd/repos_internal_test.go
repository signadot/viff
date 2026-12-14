package runnerd

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/runner/runnerd/delivery"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
)

// A push is made with the runner's own token: to a forge over the network, refused when the runner
// has none, rather than reaching it as somebody else's "authentication required"; to one on this
// filesystem, with none.
func TestTheRunnersTokenIsWhatAPushIsMadeWith(t *testing.T) {
	github := workspace.Repo{Remote: "https://github.com/acme/app"}
	if got, err := NewRepos(t.TempDir(), "", delivery.Holds("the-runners-own")).credential(github); err != nil || got != "the-runners-own" {
		t.Errorf("a forge got %q (%v), want the runner's token", got, err)
	}
	if _, err := NewRepos(t.TempDir(), "", nil).credential(github); err == nil || !strings.Contains(err.Error(), "no token") {
		t.Errorf("a runner with no token pushed to a forge over the network: %v", err)
	}
	local := workspace.Repo{Remote: "/srv/forge/acme/app"}
	if got, err := NewRepos(t.TempDir(), "/srv/forge", nil).credential(local); err != nil || got != "" {
		t.Errorf("a forge on this filesystem was refused a push for want of a token: %q %v", got, err)
	}
	if r := NewRepos(t.TempDir(), "", nil); r.Forge != DefaultForge {
		t.Errorf("no forge named fetches from %q, want %s", r.Forge, DefaultForge)
	}
}

// The token is read at each act, not kept from the first: a GitHub App's installation token
// turns over every hour, and the push after that is made with the new one. One that cannot be
// read refuses the act and says why.
func TestTheTokenIsReadAtEachAct(t *testing.T) {
	github := workspace.Repo{Remote: "https://github.com/acme/app"}
	n := 0
	var failing error
	rs := NewRepos(t.TempDir(), "", func() (string, error) {
		if failing != nil {
			return "", failing
		}
		n++
		return fmt.Sprintf("ghs_%d", n), nil
	})
	for _, want := range []string{"ghs_1", "ghs_2"} {
		if got, err := rs.credential(github); err != nil || got != want {
			t.Fatalf("the credential is %q (%v), want %s", got, err, want)
		}
	}
	failing = errors.New("minting a token: 503")
	if got, err := rs.credential(github); err == nil || got != "" || !strings.Contains(err.Error(), "minting a token: 503") {
		t.Errorf("a token that cannot be read gave %q, %v", got, err)
	}
}
