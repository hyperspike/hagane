// Package idptest is an OIDC identity provider for tests: discovery, JWKS,
// an authorize endpoint that signs in whoever Next names without asking,
// and a token endpoint that checks the client, the redirect and PKCE.
package idptest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// User is who the next sign-in is.
type User struct {
	Subject, PreferredUsername, Name string
	AMR                              []string
	ACR                              string
	// Extra are more claims for its ID tokens, such as Entra's oid.
	Extra map[string]any
}

// IdP is a running provider.
type IdP struct {
	// Issuer is its URL, which ID tokens name as iss.
	Issuer string
	// ClientID and ClientSecret are the one client it knows.
	ClientID, ClientSecret string
	// Deny, when set, answers the next authorize with error=Deny.
	Deny string
	// WrongNonce signs the next ID token with another nonce.
	WrongNonce bool
	// ACRValues is the acr_values the last authorize asked for.
	ACRValues string
	// Prompt and MaxAge are the last authorize's prompt and max_age.
	Prompt, MaxAge string
	// Now is the provider's clock, for auth_time; time.Now if nil.
	Now func() time.Time
	// NoAuthTime leaves auth_time out of the next ID token, even when
	// max_age asked for it; StaleAuth says the person authenticated an
	// hour before it (the provider remembered them).
	NoAuthTime, StaleAuth bool

	srv  *httptest.Server
	key  *rsa.PrivateKey
	mu   sync.Mutex
	next User
	code map[string]grant
}

type grant struct {
	user                       User
	nonce, challenge, redirect string
	// authTime: max_age or prompt=login asked when the person signed in.
	authTime bool
}

// Start runs one, closed when t ends.
func Start(t testing.TB) *IdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &IdP{ClientID: "hagane", ClientSecret: "s3cret", key: key, code: map[string]grant{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /keys", p.keys)
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	p.srv = httptest.NewTLSServer(mux)
	p.Issuer = p.srv.URL
	t.Cleanup(p.srv.Close)
	return p
}

// Client trusts the IdP's certificate (and other's, when given), for
// Hagane's calls to it and for a test's browser.
func (p *IdP) Client(other ...*httptest.Server) *http.Client {
	c := p.srv.Client()
	tr := c.Transport.(*http.Transport).Clone()
	for _, o := range other {
		tr.TLSClientConfig.RootCAs.AddCert(o.Certificate())
	}
	tr.TLSClientConfig.MinVersion = tls.VersionTLS12
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

// SignIn sets who the next sign-in is.
func (p *IdP) SignIn(u User) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next = u
}

func (p *IdP) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"issuer": p.Issuer, "authorization_endpoint": p.Issuer + "/authorize", "token_endpoint": p.Issuer + "/token",
		"jwks_uri": p.Issuer + "/keys", "response_types_supported": []string{"code"},
		"subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported": []string{"S256"},
	})
}

func (p *IdP) keys(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &p.key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
}

func (p *IdP) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != p.ClientID || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" {
		http.Error(w, "bad authorize request", http.StatusBadRequest)
		return
	}
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	v := url.Values{"state": {q.Get("state")}}
	p.mu.Lock()
	p.ACRValues = q.Get("acr_values")
	p.Prompt, p.MaxAge = q.Get("prompt"), q.Get("max_age")
	if p.Deny != "" {
		v.Set("error", p.Deny)
		p.Deny = ""
	} else {
		code := random()
		p.code[code] = grant{user: p.next, nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri"),
			authTime: q.Get("max_age") != "" || q.Get("prompt") == "login"}
		v.Set("code", code)
	}
	p.mu.Unlock()
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound) // #nosec G710 -- a fake IdP for tests, redirecting where its test asks
}

func (p *IdP) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != p.ClientID || secret != p.ClientSecret {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
		return
	}
	p.mu.Lock()
	g, ok := p.code[r.PostForm.Get("code")]
	delete(p.code, r.PostForm.Get("code"))
	wrong := p.WrongNonce
	p.WrongNonce = false
	noAuthTime, stale := p.NoAuthTime, p.StaleAuth
	p.NoAuthTime, p.StaleAuth = false, false
	clock := p.Now
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || g.redirect != r.PostForm.Get("redirect_uri") || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	nonce := g.nonce
	if wrong {
		nonce = "not-" + nonce
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: p.key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	now := time.Now()
	claims := map[string]any{"iss": p.Issuer, "aud": p.ClientID, "sub": g.user.Subject, "nonce": nonce,
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "preferred_username": g.user.PreferredUsername,
		"name": g.user.Name}
	if g.user.AMR != nil {
		claims["amr"] = g.user.AMR
	}
	if g.user.ACR != "" {
		claims["acr"] = g.user.ACR
	}
	if g.authTime && !noAuthTime {
		at := now
		if clock != nil {
			at = clock()
		}
		if stale {
			at = at.Add(-time.Hour)
		}
		claims["auth_time"] = at.Unix()
	}
	for k, v := range g.user.Extra {
		claims[k] = v
	}
	idToken, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"access_token": random(), "token_type": "Bearer", "expires_in": 300, "id_token": idToken})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func random() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
