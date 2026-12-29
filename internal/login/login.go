// Package login is Hagane's OIDC and SAML sign-in for the SPA. OIDC is the
// authorization code flow with PKCE, a nonce, and a state bound to the
// browser; SAML is SP-initiated Web Browser SSO (saml.go). Each enterprise
// names its identity providers (identity_providers), by slug:
//
//	GET  /login/{idp}?return_to=/path   start: redirect to the IdP
//	GET  /login/{idp}/callback          OIDC: verify, sign in, redirect
//	POST /login/{idp}/saml/acs          SAML: verify, sign in, redirect
//	GET  /login/{idp}/saml/metadata     SAML: Hagane's SP metadata
//	GET  /login/{idp}/saml/slo          SAML: single logout, either way
//	POST /login/{idp}/saml/slo          (slo.go)
//	POST /logout                        revoke this browser's session
//
// Local accounts sign in at a provider of kind local, with a passkey, on
// the sign-in page itself (local.go).
//
// A person is linked to an IdP subject (external_identities) by SCIM or,
// where the IdP allows it, on first sign-in. The subject is the ID token's
// sub, or the claim the IdP names in subject_claim. A sign-in makes a session
// credential, sent as the __Host-session cookie that /api/ui reads. It ends
// at the IdP's session lifetime or idle timeout, or at sign-out. Every
// sign-in, failed sign-in and sign-out is audited with the IdP's amr and
// acr, the source address and the user agent.
package login

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/hyperspike/hagane/internal/dbsc"
	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/localpw"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/window"
)

// Options configure sign-in.
type Options struct {
	// BaseURL is Hagane's external URL (https://hagane.example.com): the
	// callback is BaseURL/login/{idp}/callback.
	BaseURL string
	// HTTPClient talks to the IdPs; http.DefaultClient if nil.
	HTTPClient *http.Client
	// Now is the clock (tests).
	Now func() time.Time
	// Secrets opens the providers' sealed client secrets; secrets.None
	// (legacy plaintext only) if nil.
	Secrets secrets.Sealer
	// Refusing, when set, says whether sign-in is refused just now
	// (maintenance mode), and why: a session is a write. Signing out then
	// clears the browser's cookie only, and says so, unless Window is set.
	Refusing func() (string, bool)
	// Window, when set, keeps sign-ins and sign-outs while Refusing
	// refuses (window.go): only single logout is refused then.
	Window *window.Window
	// GitAccount, when set, makes the person's gitdb account after they
	// sign in, where they haven't one (server.UserInGitdb). It answers
	// nothing: sign-in goes on without it, and their first git token
	// tries again.
	GitAccount func(ctx context.Context, principal uuid.UUID)
	// Argon2 hashes local accounts' passwords; localpw.Default when zero.
	Argon2 localpw.Params
	// Breach checks a new password: the bundled list, and a Pwned
	// Passwords range API when its URL is set
	// (HAGANE_PWNED_PASSWORDS_URL).
	Breach localpw.Breach
	// Signal, when set, records a security signal (server.RecordSignal):
	// a break-glass owner's sign-in is one (auth.break_glass).
	Signal func(ctx context.Context, g signals.Signal)
}

// Handler serves the sign-in routes.
type Handler struct {
	q   *db.Queries
	opt Options

	mu        sync.Mutex
	providers map[string]*oidc.Provider // by issuer

	rp localRP // local accounts' (local.go)
}

// New returns sign-in on pool (as hagane_app).
func New(pool *pgxpool.Pool, opt Options) *Handler {
	if opt.HTTPClient == nil {
		opt.HTTPClient = http.DefaultClient
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Secrets == nil {
		opt.Secrets = secrets.None{}
	}
	opt.BaseURL = strings.TrimRight(opt.BaseURL, "/")
	return &Handler{q: db.New(pool), opt: opt, providers: map[string]*oidc.Provider{}}
}

const (
	sessionCookie = "__Host-session"
	stateCookie   = "__Host-login"
	stateTTL      = 10 * time.Minute
)

// Register adds the routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /login/{idp}", h.refusingUnlessWindow(h.begin))
	mux.HandleFunc("GET /login/{idp}/callback", h.refusingUnlessWindow(h.callback))
	// Signing in again for a risky action (stepup.go): it writes to the
	// session, so not during a maintenance window.
	mux.HandleFunc("GET /login/{idp}/step-up", h.refusing(h.stepUpBegin))
	// Device-bound sessions (dbsc.go): the browser's own requests, proved
	// by its key's signature rather than by their origin.
	mux.HandleFunc("POST "+dbsc.StartPath, h.refusing(h.dbscStart))
	mux.HandleFunc("POST "+dbsc.RefreshPath, h.dbscRefresh)
	// SAML's answer is a cross-site form post by design: no
	// cross-origin protection here; the state cookie and the signed,
	// once-only assertion are what make it safe.
	mux.HandleFunc("POST /login/{idp}/saml/acs", h.refusingUnlessWindow(h.samlACS))
	mux.HandleFunc("GET /login/{idp}/saml/metadata", h.samlMetadata)
	// Single logout is cross-site too, a redirect or a form post: the IdP's
	// requests are signed and once-only, and its answers must answer this
	// browser's request.
	mux.HandleFunc("GET /login/{idp}/saml/slo", h.refusing(h.samlSLO))
	mux.HandleFunc("POST /login/{idp}/saml/slo", h.refusing(h.samlSLO))
	cop := http.NewCrossOriginProtection()
	mux.Handle("POST /logout", cop.Handler(http.HandlerFunc(h.logout)))
	// Local accounts (local.go): the sign-in page's own requests. Signing
	// in is kept during a maintenance window; enrolling, a write, isn't.
	mux.Handle("POST /login/{idp}/passkey/options", cop.Handler(h.refusingUnlessWindow(h.localOptions)))
	mux.Handle("POST /login/{idp}/passkey", cop.Handler(h.refusingUnlessWindow(h.localSignIn)))
	mux.Handle("POST /login/{idp}/invitation", cop.Handler(h.refusing(h.localInvitation)))
	mux.Handle("POST /login/{idp}/invitation/enrol", cop.Handler(h.refusing(h.localEnrol)))
	// A password with TOTP (localpassword.go): every sign-in writes (the
	// code's step, the failures), so none during a window.
	mux.Handle("POST /login/{idp}/password", cop.Handler(h.refusing(h.localPassword)))
	mux.Handle("POST /login/{idp}/invitation/totp", cop.Handler(h.refusing(h.localInvitationTOTP)))
	mux.Handle("POST /login/{idp}/invitation/enrol-password", cop.Handler(h.refusing(h.localEnrolPassword)))
}

// refusing answers 503 with the reason while sign-in is refused.
func (h *Handler) refusing(f http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if why, refused := h.refused(); refused {
			w.Header().Set("Retry-After", "60")
			http.Error(w, why+" Signing in waits until then.", http.StatusServiceUnavailable)
			return
		}
		f(w, r)
	}
}

// refusingUnlessWindow is refusing, but for a sign-in the window keeps.
func (h *Handler) refusingUnlessWindow(f http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.opt.Window != nil {
			f(w, r)
			return
		}
		h.refusing(f)(w, r)
	}
}

func (h *Handler) now() time.Time { return h.opt.Now().UTC().Truncate(time.Microsecond) }

func (h *Handler) ctx(r *http.Request) context.Context {
	return oidc.ClientContext(r.Context(), h.opt.HTTPClient)
}

// provider is the IdP's discovery document, fetched once per issuer.
func (h *Handler) provider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	h.mu.Lock()
	p := h.providers[issuer]
	h.mu.Unlock()
	if p != nil {
		return p, nil
	}
	p, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.providers[issuer] = p
	h.mu.Unlock()
	return p, nil
}

func (h *Handler) config(p *oidc.Provider, idp db.IdentityProviderRow, slug string) *oauth2.Config {
	// The client secret is opened only to exchange a code (callback).
	return &oauth2.Config{ClientID: idp.ClientID, Endpoint: p.Endpoint(),
		RedirectURL: h.opt.BaseURL + "/login/" + slug + "/callback", Scopes: idp.Scopes}
}

func (h *Handler) idp(w http.ResponseWriter, r *http.Request) (db.IdentityProviderRow, bool) {
	idp, err := h.q.IdentityProvider(r.Context(), r.PathValue("idp"))
	if store.NotFound(err) {
		http.Error(w, "No such sign-in provider.", http.StatusNotFound)
		return idp, false
	}
	if err != nil {
		fail(w, err)
		return idp, false
	}
	return idp, true
}

func (h *Handler) begin(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.idp(w, r)
	if !ok {
		return
	}
	if idp.Kind == "local" {
		localPage(w, r, false)
		return
	}
	h.start(w, r, idp, nil)
}

// start sends the browser to the IdP to sign in: afresh, or, with
// session (the cookie's secret), to step that session up (stepup.go).
func (h *Handler) start(w http.ResponseWriter, r *http.Request, idp db.IdentityProviderRow, session *string) {
	if idp.Kind == "saml" {
		h.samlBegin(w, r, idp, session)
		return
	}
	p, err := h.provider(h.ctx(r), idp.Issuer)
	if err != nil {
		slog.Error("login: discovery", "issuer", idp.Issuer, "err", err)
		http.Error(w, "The sign-in provider is unavailable.", http.StatusBadGateway)
		return
	}
	state, nonce, verifier := random(), random(), oauth2.GenerateVerifier()
	arg := db.LoginBeginParams{StateHash: hash(state), ProviderID: idp.ID,
		Nonce: nonce, Verifier: verifier, ReturnTo: returnTo(r.URL.Query().Get("return_to")),
		ExpiresAt: h.now().Add(stateTTL)}
	stepUp, err := h.beginStateFor(r.Context(), arg, session)
	if err != nil {
		fail(w, err)
		return
	}
	// The state is also this browser's cookie, so a callback URL someone
	// else started can't sign this browser in (login CSRF).
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: state, Path: "/", MaxAge: int(stateTTL / time.Second),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	opts := []oauth2.AuthCodeOption{oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)}
	if stepUp {
		// Authenticate the person now, whatever session the IdP has: the
		// ID token must then say when (auth_time).
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "login"), oauth2.SetAuthURLParam("max_age", "0"))
	}
	if len(idp.RequiredAcr) > 0 {
		// Ask for what will be required; the ID token's acr is checked.
		opts = append(opts, oauth2.SetAuthURLParam("acr_values", strings.Join(idp.RequiredAcr, " ")))
	}
	http.Redirect(w, r, h.config(p, idp, r.PathValue("idp")).AuthCodeURL(state, opts...), http.StatusFound)
}

// claims are the ID token's claims Hagane reads.
type claims struct {
	PreferredUsername string   `json:"preferred_username"`
	Name              string   `json:"name"`
	AMR               []string `json:"amr"`
	ACR               string   `json:"acr"`
	AuthTime          float64  `json:"auth_time"`
	Email             string   `json:"email"`
	// EmailVerified is a bool, or from some providers the string "true".
	EmailVerified any `json:"email_verified"`
}

// verifiedEmail is the address the provider says is theirs, or "".
func (c claims) verifiedEmail() string {
	if c.EmailVerified != true && c.EmailVerified != "true" || len(c.Email) > 254 {
		return ""
	}
	return c.Email
}

func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.idp(w, r)
	if !ok {
		return
	}
	if idp.Kind == "saml" {
		http.Error(w, "This provider signs in with SAML: its answers go to /login/"+r.PathValue("idp")+"/saml/acs.", http.StatusNotFound)
		return
	}
	if idp.Kind == "local" {
		http.Error(w, "Local accounts sign in on the sign-in page, with a passkey.", http.StatusNotFound)
		return
	}
	ev := event{h: h, r: r, provider: idp.ID, idp: r.PathValue("idp")}
	q := r.URL.Query()
	ck, err := r.Cookie(stateCookie)
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if err != nil || ck.Value == "" || ck.Value != q.Get("state") {
		ev.failed(w, "state_mismatch", "", "This sign-in was not started in this browser. Start again.")
		return
	}
	st, err := h.takeState(r.Context(), hash(ck.Value))
	if store.NotFound(err) || (err == nil && st.ProviderID != idp.ID) {
		ev.failed(w, "state_expired", "", "This sign-in expired. Start again.")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if e := q.Get("error"); e != "" {
		ev.failed(w, "idp_error", "", "The sign-in provider refused: "+e+".")
		return
	}
	p, err := h.provider(h.ctx(r), idp.Issuer)
	if err != nil {
		http.Error(w, "The sign-in provider is unavailable.", http.StatusBadGateway)
		return
	}
	cfg := h.config(p, idp, ev.idp)
	if cfg.ClientSecret, err = h.opt.Secrets.Open(r.Context(), idp.ClientSecret,
		secrets.AAD("identity_providers", "client_secret", idp.ID.String())); err != nil {
		slog.Error("login: the provider's client secret doesn't open", "idp", ev.idp, "err", err)
		http.Error(w, "The sign-in provider is misconfigured. Tell an administrator.", http.StatusBadGateway)
		return
	}
	tok, err := cfg.Exchange(h.ctx(r), q.Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		slog.Warn("login: code exchange", "idp", ev.idp, "err", err)
		ev.failed(w, "exchange_failed", "", "The sign-in provider didn't accept the sign-in. Start again.")
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	idt, err := p.VerifierContext(h.ctx(r), &oidc.Config{ClientID: idp.ClientID, Now: h.opt.Now}).Verify(h.ctx(r), raw)
	if err != nil || idt.Nonce != st.Nonce {
		slog.Warn("login: id token", "idp", ev.idp, "err", err)
		ev.failed(w, "bad_id_token", "", "The sign-in provider's answer didn't verify.")
		return
	}
	var c claims
	if err := idt.Claims(&c); err != nil {
		ev.failed(w, "bad_id_token", "", "The sign-in provider's answer didn't verify.")
		return
	}
	var all map[string]any
	if err := idt.Claims(&all); err != nil {
		ev.failed(w, "bad_id_token", "", "The sign-in provider's answer didn't verify.")
		return
	}
	subject, ok := subjectOf(idt, all, idp.SubjectClaim)
	if !ok {
		ev.failed(w, "no_subject", c.PreferredUsername, "The sign-in provider's answer has no "+idp.SubjectClaim+" claim.")
		return
	}
	// An Entra oid is unique only in its tenant. The issuer is the tenant's
	// own already (the store allows no other); tid says so too.
	if idp.Kind == "entra" {
		if tid, _ := all["tid"].(string); tid != idp.TenantID {
			ev.subject = subject
			ev.failed(w, "wrong_tenant", c.PreferredUsername, "This sign-in is from another Entra tenant.")
			return
		}
	}
	ev.subject, ev.amr, ev.acr = subject, c.AMR, c.ACR
	// The provider may require an authentication context (MFA, a
	// phishing-resistant method): an ID token without one of them signs
	// nobody in, whatever the provider was asked.
	if len(idp.RequiredAcr) > 0 && !slices.Contains(idp.RequiredAcr, c.ACR) {
		ev.failed(w, "acr_insufficient", c.PreferredUsername, "Sign in again with a stronger method: this provider requires one.")
		return
	}

	who := profile{subject: subject, login: c.PreferredUsername, name: c.Name,
		email: c.verifiedEmail(), amr: c.AMR, acr: c.ACR}
	if c.AuthTime > 0 {
		who.authTime = time.Unix(int64(c.AuthTime), 0).UTC()
	}
	if st.StepUpCredential != uuid.Nil {
		h.finishStepUp(w, r, &ev, idp, st, who, http.StatusFound)
		return
	}
	h.finish(w, r, &ev, idp, st.ReturnTo, who, http.StatusFound)
}

// profile is who the provider says signed in, as either protocol says it.
type profile struct {
	subject, login, name, email string
	amr                         []string
	acr                         string
	// authTime is when the IdP says it authenticated them (auth_time,
	// AuthnInstant); zero when it doesn't say.
	authTime time.Time
	// samlNameID and samlSessionIndex are a SAML sign-in's, kept on the
	// session for single logout.
	samlNameID, samlSessionIndex string
	// breakGlass is a local sign-in by a break-glass owner (local.go):
	// told to every owner and raised as a signal; its session ends
	// within localaccount.BreakGlassSession (the database keeps to that
	// for a session it holds).
	breakGlass bool
}

// finish signs p in, after the provider's answer verified: the session,
// the email to mail them at, the audit record and the cookie, then back to
// returnTo.
//
// With redirect 0 (local accounts' enrolment, which answers with its
// recovery codes) it sets the cookie without answering, and says whether
// it signed p in; it has answered when it didn't.
func (h *Handler) finish(w http.ResponseWriter, r *http.Request, ev *event, idp db.IdentityProviderRow, returnTo string, p profile, redirect int) bool {
	if h.inWindow() {
		h.finishWindow(w, r, ev, idp, returnTo, p, cmp.Or(redirect, http.StatusSeeOther))
		return false
	}
	secret := random()
	res, err := h.q.Login(r.Context(), db.LoginParams{ProviderID: idp.ID, Subject: p.subject,
		Login: p.login, DisplayName: p.name, SecretHash: hash(secret), Amr: nonNil(p.amr), Acr: p.acr, At: h.now()})
	if msg, ok := licence.SeatRefused(err); ok {
		// A first sign-in would take a seat the licence hasn't got.
		ev.failed(w, "no_seat", p.login, "Hagane can't add you: "+msg+". Ask an administrator.")
		return false
	}
	if err != nil {
		fail(w, err)
		return false
	}
	switch res.Outcome {
	case "signed_in", "provisioned":
	case "unknown_user":
		ev.failed(w, res.Outcome, p.login, "You don't have a Hagane account. Ask an administrator to add you.")
		return false
	case "taken_login":
		ev.failed(w, res.Outcome, p.login, "The name "+p.login+" is taken. Ask an administrator to add you.")
		return false
	case "invalid_login":
		ev.failed(w, res.Outcome, p.login, "Your sign-in name can't be a Hagane login. Ask an administrator to add you.")
		return false
	default: // disabled
		ev.login = res.PrincipalLogin
		ev.failed(w, res.Outcome, res.PrincipalLogin, "Your Hagane account is disabled.")
		return false
	}
	ev.login, ev.credential = res.PrincipalLogin, res.CredentialID
	// Where to mail them: kept as of their last sign-in. Without it they are
	// still signed in.
	if err := h.q.LoginEmail(r.Context(), db.LoginEmailParams{ProviderID: idp.ID, Subject: p.subject, Email: p.email}); err != nil {
		slog.Error("login: email", "idp", ev.idp, "err", err)
	}
	// Where they signed in, for their list of sessions; the audit record has
	// it too, so without it they are still signed in.
	if err := h.q.SessionOrigin(r.Context(), db.SessionOriginParams{CredentialID: res.CredentialID,
		SourceIp: sourceIP(r), UserAgent: strings.ToValidUTF8(r.UserAgent(), "")}); err != nil {
		slog.Error("login: session origin", "idp", ev.idp, "err", err)
	}
	// Without them, signing out here doesn't sign out at the IdP, nor the
	// IdP's at Hagane; they are still signed in.
	if p.samlNameID != "" {
		if err := h.q.SessionSAMLSet(r.Context(), db.SessionSAMLSetParams{CredentialID: res.CredentialID,
			NameID: p.samlNameID, SessionIndex: p.samlSessionIndex}); err != nil {
			slog.Error("login: saml session", "idp", ev.idp, "err", err)
		}
	}
	// When the IdP last authenticated them, for step-up's max age; without
	// it, the session's start stands in.
	if !p.authTime.IsZero() {
		if err := h.q.SessionAuthenticated(r.Context(), db.SessionAuthenticatedParams{CredentialID: res.CredentialID,
			AuthAt: p.authTime}); err != nil {
			slog.Error("login: session authenticated", "idp", ev.idp, "err", err)
		}
	}
	detail := map[string]any{"outcome": res.Outcome}
	if p.breakGlass {
		detail["break_glass"] = true
	}
	if err := ev.record("auth.login", detail); err != nil {
		fail(w, err)
		return false
	}
	if p.breakGlass {
		h.breakGlassSignal(r, ev, res.EnterpriseID, res.PrincipalID, res.CredentialID, false)
	}
	if h.opt.GitAccount != nil {
		h.opt.GitAccount(r.Context(), res.PrincipalID)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: secret, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteLaxMode})
	if redirect != 0 {
		http.Redirect(w, r, returnTo, redirect)
	}
	return true
}

// subjectOf is the person's subject at the IdP: the ID token's sub, or the
// claim the IdP names instead (identity_providers.subject_claim), such as
// Entra's oid, so it matches the externalId SCIM provisioned.
func subjectOf(idt *oidc.IDToken, all map[string]any, claim string) (string, bool) {
	if claim == "" || claim == "sub" {
		return idt.Subject, idt.Subject != ""
	}
	v, ok := all[claim].(string)
	return v, ok && v != ""
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if why, refused := h.refused(); refused && h.opt.Window == nil {
		w.Header().Set("Retry-After", "60")
		http.Error(w, why+" This browser no longer has the session, but the session stays valid until it's ended: "+
			"end it under Settings › Sessions once Hagane writes again.", http.StatusServiceUnavailable)
		return
	}
	ck, err := r.Cookie(sessionCookie)
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if h.inWindow() {
		h.logoutWindow(w, r, ck.Value)
		return
	}
	who, err := h.q.Authenticate(r.Context(), db.AuthenticateParams{SecretHash: hash(ck.Value), At: h.now()})
	if store.NotFound(err) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if who.CredentialKind != "session" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	saml, err := h.q.SessionSAML(r.Context(), hash(ck.Value))
	if err != nil && !store.NotFound(err) {
		fail(w, err)
		return
	}
	if _, err := h.q.Logout(r.Context(), db.LogoutParams{SecretHash: hash(ck.Value), At: h.now()}); err != nil {
		fail(w, err)
		return
	}
	ev := event{h: h, r: r, login: who.Login, credential: who.CredentialID}
	if err := ev.record("auth.logout", nil); err != nil {
		fail(w, err)
		return
	}
	// Signed out here first; then, for a SAML session, at the IdP too.
	if saml.NameID != "" {
		if u := h.samlLogoutURL(w, r, saml); u != "" {
			logoutRedirect(w, u)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// event is one authentication audit record in the making.
type event struct {
	h                    *Handler
	r                    *http.Request
	provider, credential uuid.UUID
	idp, subject, login  string
	amr                  []string
	acr                  string
	idpInitiated         bool
}

func (e *event) record(name string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	if e.idp != "" {
		detail["idp"] = e.idp
	}
	if e.subject != "" {
		detail["subject"] = e.subject
	}
	if e.amr != nil {
		detail["amr"] = e.amr
	}
	if e.acr != "" {
		detail["acr"] = e.acr
	}
	if e.idpInitiated {
		detail["idp_initiated"] = true
	}
	js, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	arg := db.AuditAuthParams{Event: name, AttemptedLogin: e.login, SourceIp: sourceIP(e.r),
		UserAgent: e.r.UserAgent(), Detail: js, At: e.h.now()}
	if e.provider != uuid.Nil {
		arg.ProviderID = &e.provider
	}
	if e.credential != uuid.Nil {
		arg.CredentialID = &e.credential
	}
	if e.h.inWindow() {
		return e.h.opt.Window.Audit(e.r.Context(), window.AuditAuth, arg)
	}
	return e.h.q.AuditAuth(e.r.Context(), arg)
}

// failed audits a refused sign-in and tells the person why.
func (e *event) failed(w http.ResponseWriter, reason, login, msg string) {
	if login != "" && e.login == "" {
		e.login = login
	}
	if err := e.record("auth.login.failed", map[string]any{"reason": reason}); err != nil {
		fail(w, err)
		return
	}
	http.Error(w, msg, http.StatusForbidden)
}

func fail(w http.ResponseWriter, err error) {
	slog.Error("login", "err", err)
	http.Error(w, "Internal error.", http.StatusInternalServerError)
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// hash is how credentials and states are stored (as server.hashSecret).
func hash(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// returnTo keeps a redirect on this site: a path, not "//host" or "/\host".
func returnTo(s string) string {
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/\\") || strings.ContainsAny(s, "\r\n") {
		return "/"
	}
	return s
}

// sourceIP is the caller's address: behind a trusted proxy, the client's,
// as clientip's middleware put it in RemoteAddr.
func sourceIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
