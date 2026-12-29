package login

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/hyperspike/hagane/internal/dbsc"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Device Bound Session Credentials (docs/design/step-up-ssf-dbsc.md §3):
//
//	POST /login/dbsc/start     the browser registers a key for its session
//	POST /login/dbsc/refresh   and proves it holds it, for a new bound cookie
//
// Opt-in per enterprise. The SPA's GET /api/ui/user, for a session not yet
// bound, carries Secure-Session-Registration (internal/server); a browser
// without DBSC ignores it. One with it posts a registration JWT (typ
// dbsc+jwt, its public key as jwk, the challenge as jti) in
// Secure-Session-Response. The session then keeps the key, and the API
// takes it only with a current __Host-dbsc cookie, which lives ten
// minutes: the browser refreshes it by signing a challenge with the key,
// which a stolen __Host-session alone can't.

func (h *Handler) dbscCookie(w http.ResponseWriter) (secret string, expires time.Time) {
	secret, expires = random(), h.now().Add(dbsc.CookieTTL)
	http.SetCookie(w, &http.Cookie{Name: dbsc.Cookie, Value: secret, Path: "/", MaxAge: int(dbsc.CookieTTL / time.Second),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	return secret, expires
}

func writeInstructions(w http.ResponseWriter, id string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(dbsc.Instructions(id))
}

// dbscSession is the browser's session, or false once it has answered:
// a 401 ends the browser's DBSC session, as any 4xx but 403 does.
func (h *Handler) dbscSession(w http.ResponseWriter, r *http.Request) (db.DBSCSessionRow, string, bool) {
	ck, err := r.Cookie(sessionCookie)
	if err != nil || ck.Value == "" {
		http.Error(w, "Not signed in.", http.StatusUnauthorized)
		return db.DBSCSessionRow{}, "", false
	}
	s, err := h.q.DBSCSession(r.Context(), db.DBSCSessionParams{SecretHash: hash(ck.Value), At: h.now()})
	if store.NotFound(err) {
		http.Error(w, "This session ended.", http.StatusUnauthorized)
		return s, "", false
	}
	if err != nil {
		fail(w, err)
		return s, "", false
	}
	return s, ck.Value, true
}

func (h *Handler) dbscStart(w http.ResponseWriter, r *http.Request) {
	s, secret, ok := h.dbscSession(w, r)
	if !ok {
		return
	}
	if !s.Enabled || s.Bound {
		http.Error(w, "This session can't be bound to a device.", http.StatusBadRequest)
		return
	}
	p, ok := dbsc.Verify(r.Header.Get("Secure-Session-Response"), nil)
	if !ok || !dbsc.ChallengeOK(secret, p.Jti, h.now()) {
		http.Error(w, "The registration didn't verify.", http.StatusBadRequest)
		return
	}
	key, err := p.Key.MarshalJSON()
	if err != nil {
		http.Error(w, "The registration's key isn't usable.", http.StatusBadRequest)
		return
	}
	id := random()
	bound, expires := h.dbscCookie(w)
	done, err := h.q.DBSCBind(r.Context(), db.DBSCBindParams{CredentialID: s.CredentialID, SessionID: id, PublicKey: key,
		CookieHash: hash(bound), ExpiresAt: expires})
	if err != nil {
		fail(w, err)
		return
	}
	if !done {
		w.Header().Del("Set-Cookie")
		http.Error(w, "This session can't be bound to a device.", http.StatusBadRequest)
		return
	}
	ev := event{h: h, r: r, credential: s.CredentialID}
	if err := ev.record("auth.session.bound", map[string]any{"alg": p.Key.Algorithm}); err != nil {
		slog.Error("login: dbsc audit", "err", err)
	}
	writeInstructions(w, id)
}

func (h *Handler) dbscRefresh(w http.ResponseWriter, r *http.Request) {
	s, secret, ok := h.dbscSession(w, r)
	if !ok {
		return
	}
	if !s.Bound || dbsc.SessionID(r.Header.Get("Sec-Secure-Session-Id")) != s.SessionID {
		http.Error(w, "No such device-bound session.", http.StatusUnauthorized)
		return
	}
	var key jose.JSONWebKey
	if err := key.UnmarshalJSON(s.PublicKey); err != nil {
		fail(w, err)
		return
	}
	resp := r.Header.Get("Secure-Session-Response")
	p, ok := dbsc.Verify(resp, &key)
	if resp == "" || !ok || !dbsc.ChallengeOK(secret, p.Jti, h.now()) {
		// Sign this, and post again.
		w.Header().Set("Secure-Session-Challenge", dbsc.ChallengeHeader(secret, s.SessionID, h.now()))
		http.Error(w, "Sign the challenge.", http.StatusForbidden)
		return
	}
	bound, expires := h.dbscCookie(w)
	if err := h.q.DBSCRefresh(r.Context(), db.DBSCRefreshParams{CredentialID: s.CredentialID, CookieHash: hash(bound),
		ExpiresAt: expires, At: h.now()}); err != nil {
		w.Header().Del("Set-Cookie")
		fail(w, err)
		return
	}
	writeInstructions(w, s.SessionID)
}
