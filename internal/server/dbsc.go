package server

import (
	"bytes"
	"net/http"
	"time"

	"github.com/hyperspike/hagane/internal/dbsc"
)

// dbscBinding is a session's Device Bound Session Credentials state
// (docs/design/step-up-ssf-dbsc.md §3): whether its enterprise has them
// on, whether it's bound to a device's key, and the hashes of its current
// and previous bound cookies (__Host-dbsc) with when they expire.
type dbscBinding struct {
	Enabled, Bound       bool
	Cookie, Prev         []byte
	Expires, PrevExpires time.Time
}

// dbscBound is whether a session's request may go on. A bound session,
// in an enterprise with DBSC on, needs a current bound cookie, which only
// the device's key renews (internal/login's /login/dbsc/refresh); without
// one the request answers 401, as for no session. While Hagane can't
// write, no refresh can, so the cookie isn't asked for. A session not yet
// bound is offered binding on the SPA's GET /user: a browser without DBSC
// ignores the header.
func (s *Server) dbscBound(w http.ResponseWriter, r *http.Request, secret string, c *Credential) bool {
	b := c.DBSC
	if !b.Enabled {
		return true
	}
	if !b.Bound {
		if r.Method == http.MethodGet && r.URL.Path == "/api/ui/user" && s.writable() {
			w.Header().Set("Secure-Session-Registration", dbsc.Registration(secret, s.now()))
		}
		return true
	}
	if !s.writable() {
		return true
	}
	if ck, err := r.Cookie(dbsc.Cookie); err == nil && ck.Value != "" {
		h, now := hashSecret(ck.Value), s.now()
		if (len(b.Cookie) > 0 && bytes.Equal(h, b.Cookie) && now.Before(b.Expires)) ||
			(len(b.Prev) > 0 && bytes.Equal(h, b.Prev) && now.Before(b.PrevExpires)) {
			return true
		}
	}
	writeProblem(w, r, problem(http.StatusUnauthorized, "unauthenticated",
		"This session is bound to the device it signed in on, and its device-bound cookie is missing or expired."))
	return false
}
