package gitlabtest

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// OAuth as GitLab does it: an application, codes with PKCE (S256), and
// pairs of tokens where renewing ends the old pair at once.

// App is the OAuth application, if one was made.
type App struct{ ID, Secret, Redirect string }

type code struct {
	challenge, redirect string
}

type oauthState struct {
	app      *App
	lasts    time.Duration
	codes    map[string]code
	access   map[string]time.Time // token: when it ends
	refresh  map[string]bool
	n        int
	Renewals int
}

// UseOAuth makes the application; tokens it gives last lasts.
func (s *Server) UseOAuth(a App, lasts time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oauth = &oauthState{app: &a, lasts: lasts, codes: map[string]code{}, access: map[string]time.Time{}, refresh: map[string]bool{}}
}

// Renewals is how many times a pair was renewed.
func (s *Server) Renewals() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.oauth == nil {
		return 0
	}
	return s.oauth.Renewals
}

// Approve is the person saying yes at the authorize address: it gives
// where GitLab sends their browser back to, with the code and state.
func (s *Server) Approve(authorize string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := url.Parse(authorize)
	if err != nil {
		return "", err
	}
	q := u.Query()
	o := s.oauth
	switch {
	case o == nil || u.Path != "/oauth/authorize":
		return "", fmt.Errorf("not an authorize address: %s", authorize)
	case q.Get("client_id") != o.app.ID || q.Get("redirect_uri") != o.app.Redirect:
		return "", fmt.Errorf("client %q or redirect %q is not the application's", q.Get("client_id"), q.Get("redirect_uri"))
	case q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		return "", fmt.Errorf("not a PKCE code request: %s", authorize)
	}
	o.n++
	c := fmt.Sprintf("code-%d", o.n)
	o.codes[c] = code{challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri")}
	return q.Get("redirect_uri") + "?" + url.Values{"code": {c}, "state": {q.Get("state")}}.Encode(), nil
}

// serveToken is POST /oauth/token. Called under the lock.
func (s *Server) serveToken(w http.ResponseWriter, r *http.Request) {
	o := s.oauth
	if o == nil || r.Method != http.MethodPost || r.ParseForm() != nil {
		no(w, http.StatusNotFound, "404 Not Found")
		return
	}
	f := r.PostForm
	bad := func(why string) {
		reply(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": why})
	}
	if f.Get("client_id") != o.app.ID || f.Get("client_secret") != o.app.Secret {
		reply(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client", "error_description": "Client authentication failed"})
		return
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		c, ok := o.codes[f.Get("code")]
		delete(o.codes, f.Get("code"))
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		switch {
		case !ok:
			bad("The provided authorization grant is invalid, expired, revoked")
			return
		case f.Get("redirect_uri") != c.redirect:
			bad("The redirect URI doesn't match")
			return
		case base64.RawURLEncoding.EncodeToString(sum[:]) != c.challenge:
			bad("The code verifier doesn't match")
			return
		}
	case "refresh_token":
		if !o.refresh[f.Get("refresh_token")] {
			bad("The refresh token is invalid")
			return
		}
		// Ends the old pair: every token given before is dead.
		clear(o.refresh)
		clear(o.access)
		o.Renewals++
	default:
		bad("unsupported grant type")
		return
	}
	o.n++
	a, rt := fmt.Sprintf("oauth-access-%d", o.n), fmt.Sprintf("oauth-refresh-%d", o.n)
	o.access[a] = s.now().Add(o.lasts)
	o.refresh[rt] = true
	reply(w, http.StatusOK, map[string]any{"access_token": a, "refresh_token": rt, "token_type": "Bearer", "expires_in": int(o.lasts.Seconds()),
		"scope": "read_api read_repository", "created_at": s.now().Unix()})
}

// oauthToken says whether the bearer is a live OAuth token. Called under
// the lock.
func (s *Server) oauthToken(bearer string) bool {
	if s.oauth == nil {
		return false
	}
	end, ok := s.oauth.access[bearer]
	return ok && s.now().Before(end)
}
