package viffd

import (
	"errors"
	"time"

	"github.com/signadot/tony-format/go-tony/ir"
)

// A CHARTER STANDS FOR AS LONG AS ITS INSTALL SAYS: a fielded charter's `ttl:` is how long, and
// at the end of it the package goes as `viff charter -r <address>` takes it down — its rules,
// levels, schedules, outboxes and declaration, and nothing it wrote. Whoever installs a charter
// may give it one, a task carried by its runner included, and nobody has to: a charter written to
// outlive what installed it, and then to stop, is what it is for.
//
//	at: repos.r.watch
//	ttl: 72h
//	rules:
//	- …
//
// IT IS THE PACKAGE'S DECLARATION, beside `reads:` and `sends:`, kept on the same record
// (trigger.PackageRef) and replaced whole by each fielded install as they are: installing the
// file again renews it, and installing it with no `ttl:` leaves it standing until it is removed.
// The shorthand — bare rules at a path — declares nothing, so it leaves the expiry as it stands.
// Baseline has none, as it has no `reads:`: it is not removed whole. Nor has a scope's charter,
// which goes with its scope.
//
// The install writes `expires`, its own instant plus the ttl, where `viff charter` reads it
// back: the file says `ttl:`, which installs as it was written, and the instant is a note beside
// it, as a held rule is — state, not the author's text. The timer that acts on it is this
// process's, armed from a watch on the declarations, which opens by replaying what stands; so a
// restart arms what a previous process left, as the asks' expiries are (askttl.go).

const (
	// charterTTLField is how long a package stands, as its file wrote it (`72h`).
	charterTTLField = "ttl"
	// charterExpiresField is the instant it goes at, RFC 3339.
	charterExpiresField = "expires"
)

// charterTTL reads a fielded charter's `ttl:`: a duration, more than none.
func charterTTL(v *ir.Node) (time.Duration, error) {
	bad := errors.New("a charter's `ttl:` is how long it stands, a duration (`72h`, `30m`): " +
		"when it is over the charter is removed")
	if v == nil || v.Type != ir.StringType {
		return 0, bad
	}
	d, err := time.ParseDuration(v.String)
	if err != nil || d <= 0 {
		return 0, bad
	}
	return d, nil
}

// armCharters is the startup phase: follow every package's declaration, the ones standing now
// included, and arm a timer for each expiry.
func (s *Server) armCharters() error {
	if err := s.awaiting(phaseFirings); err != nil {
		return err
	}
	return s.armQueuedExpiries()
}
