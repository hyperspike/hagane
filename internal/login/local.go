package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/localaccount"
	"github.com/hyperspike/hagane/internal/passkey"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Local accounts (docs/design/local-accounts.md): people whose sign-in
// Hagane checks itself, at the enterprise's provider of kind local. The
// sign-in page (the SPA's /login) runs each ceremony with these, as JSON:
//
//	POST /login/{idp}/passkey/options      {step_up?, return_to?} → {options}
//	POST /login/{idp}/passkey              {credential} → 303 to return_to
//	POST /login/{idp}/invitation           {token} → {login, name, owner, reset, expires_at, options}
//	POST /login/{idp}/invitation/enrol     {token, credential, name?} → 303 to /
//
// and, with a password and TOTP instead of a passkey, localpassword.go's.
//
// GET /login/{idp} and GET /login/{idp}/step-up send the browser to that
// page. Each ceremony is begun as an IdP sign-in is (login_states, bound
// to the browser by the state cookie), with WebAuthn's session data where
// an IdP's PKCE verifier goes; it finishes as one does (finish,
// finishStepUp): the same session, cookie, audit and seat check.
//
// Sign-in is a discoverable-credential assertion, user verified: its user
// handle is the account's principal id, which is also its subject at the
// provider. A step-up is a fresh one by the session's own person, which
// moves the session's authenticated_at. Enrolling uses a one-time
// invitation (localaccount): it makes the account, or for a reset
// replaces its passkeys and ends its sessions, with a passkey that must be
// discoverable and user verified, then signs in.

const (
	maxLocalBody     = 64 << 10
	localPasskeyName = "Passkey"
)

// localAMR is what a passkey sign-in says it was (RFC 8176): a key held in
// hardware, or one synced as software, with the person verified.
func localAMR(synced bool) []string {
	if synced {
		return []string{"swk", "user", "mfa"}
	}
	return []string{"hwk", "user", "mfa"}
}

// localACR is a passkey sign-in's authentication context: phishing
// resistant.
const localACR = "phr"

// localRP is the WebAuthn relying party, the API's (passkey).
type localRP struct {
	once sync.Once
	wa   *webauthn.WebAuthn
	err  error
}

func (h *Handler) relyingParty() (*webauthn.WebAuthn, error) {
	h.rp.once.Do(func() { h.rp.wa, h.rp.err = passkey.RelyingParty(h.opt.BaseURL) })
	return h.rp.wa, h.rp.err
}

// localPage sends the browser to the sign-in page for provider idp (GET
// /login/{idp} and its step-up, for kind local).
func localPage(w http.ResponseWriter, r *http.Request, stepUp bool) {
	v := url.Values{"provider": {r.PathValue("idp")}, "return_to": {returnTo(r.URL.Query().Get("return_to"))}}
	if stepUp {
		v.Set("step_up", "1")
	}
	http.Redirect(w, r, "/login?"+v.Encode(), http.StatusFound)
}

// localIdP is the request's provider, which must be a local one.
func (h *Handler) localIdP(w http.ResponseWriter, r *http.Request) (db.IdentityProviderRow, bool) {
	idp, ok := h.idp(w, r)
	if !ok {
		return idp, false
	}
	if idp.Kind != "local" {
		http.Error(w, "This provider signs in at an identity provider: start at /login/"+r.PathValue("idp")+".", http.StatusNotFound)
		return idp, false
	}
	return idp, true
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLocalBody))
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		http.Error(w, "The request isn't JSON this takes.", http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// beginLocal keeps a ceremony begun with session data sd, as a sign-in
// is kept, and gives the browser its state cookie. With session (the
// cookie's secret), it steps up that session when it is the provider's.
func (h *Handler) beginLocal(w http.ResponseWriter, r *http.Request, idp db.IdentityProviderRow, sd *webauthn.SessionData,
	back string, session *string) (stepUp bool, ok bool) {
	sdj, err := json.Marshal(sd)
	if err != nil {
		fail(w, err)
		return false, false
	}
	return h.beginLocalState(w, r, idp, string(sdj), back, session)
}

// beginLocalState is beginLocal with what the ceremony keeps (verifier)
// as it is: WebAuthn's session data, or a TOTP secret being set up.
func (h *Handler) beginLocalState(w http.ResponseWriter, r *http.Request, idp db.IdentityProviderRow, verifier string,
	back string, session *string) (stepUp bool, ok bool) {
	var err error
	state := random()
	arg := db.LoginBeginParams{StateHash: hash(state), ProviderID: idp.ID, Verifier: verifier, ReturnTo: returnTo(back),
		ExpiresAt: h.now().Add(stateTTL)}
	if stepUp, err = h.beginStateFor(r.Context(), arg, session); err != nil {
		fail(w, err)
		return false, false
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: state, Path: "/", MaxAge: int(stateTTL / time.Second),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	return stepUp, true
}

// takeLocal takes the ceremony this browser began at idp, and its
// session data; it has answered when not ok.
func (h *Handler) takeLocal(w http.ResponseWriter, r *http.Request, ev *event, idp db.IdentityProviderRow, failed func(reason, msg string)) (db.LoginTakeRow, webauthn.SessionData, bool) {
	var sd webauthn.SessionData
	st, ok := h.takeLocalState(w, r, idp, failed)
	if !ok {
		return st, sd, false
	}
	if err := json.Unmarshal([]byte(st.Verifier), &sd); err != nil || len(sd.Challenge) == 0 {
		failed("state_expired", "This sign-in expired. Start again.")
		return st, sd, false
	}
	return st, sd, true
}

// takeLocalState takes the ceremony this browser began at idp, whatever
// it keeps; it has answered when not ok.
func (h *Handler) takeLocalState(w http.ResponseWriter, r *http.Request, idp db.IdentityProviderRow, failed func(reason, msg string)) (db.LoginTakeRow, bool) {
	ck, err := r.Cookie(stateCookie)
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	if err != nil || ck.Value == "" {
		failed("state_mismatch", "This sign-in was not started in this browser. Start again.")
		return db.LoginTakeRow{}, false
	}
	st, err := h.takeState(r.Context(), hash(ck.Value))
	if store.NotFound(err) || (err == nil && st.ProviderID != idp.ID) {
		failed("state_expired", "This sign-in expired. Start again.")
		return st, false
	}
	if err != nil {
		fail(w, err)
		return st, false
	}
	return st, true
}

// --- signing in ---

type localOptionsRequest struct {
	StepUp   bool   `json:"step_up"`
	ReturnTo string `json:"return_to"`
}

// localOptions begins a passkey sign-in: the assertion options for
// navigator.credentials.get, with no credentials named, so the browser
// offers the person's passkeys for this site.
func (h *Handler) localOptions(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.localIdP(w, r)
	if !ok {
		return
	}
	var b localOptionsRequest
	if !readJSON(w, r, &b) {
		return
	}
	var session *string
	if b.StepUp {
		// A step-up writes to the session: not during a window.
		if why, refused := h.refused(); refused {
			w.Header().Set("Retry-After", "60")
			http.Error(w, why+" Signing in again waits until then.", http.StatusServiceUnavailable)
			return
		}
		if ck, err := r.Cookie(sessionCookie); err == nil && ck.Value != "" {
			session = &ck.Value
		}
	}
	wa, err := h.relyingParty()
	if err != nil {
		http.Error(w, "Passkeys need the server's base URL set.", http.StatusServiceUnavailable)
		return
	}
	assertion, sd, err := wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		fail(w, err)
		return
	}
	stepUp, ok := h.beginLocal(w, r, idp, sd, b.ReturnTo, session)
	if !ok {
		return
	}
	writeJSON(w, map[string]any{"options": assertion, "step_up": stepUp})
}

type localSignInRequest struct {
	Credential json.RawMessage `json:"credential"`
}

// localAccount is who a local sign-in is, as hagane_local_account says:
// breakGlass, an owner of an enterprise that has an identity provider
// (local-accounts.md §4).
type localAccount struct {
	principal                  uuid.UUID
	outcome, login, name, mail string
	breakGlass                 bool
}

// localSignIn finishes a passkey sign-in (or step-up) begun with
// localOptions.
func (h *Handler) localSignIn(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.localIdP(w, r)
	if !ok {
		return
	}
	ev := event{h: h, r: r, provider: idp.ID, idp: r.PathValue("idp")}
	var b localSignInRequest
	if !readJSON(w, r, &b) {
		return
	}
	failed := func(reason, msg string) { ev.failed(w, reason, "", msg) }
	st, sd, ok := h.takeLocal(w, r, &ev, idp, failed)
	if !ok {
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(b.Credential)
	if err != nil {
		failed("bad_assertion", "The browser's answer isn't a passkey's. Start again.")
		return
	}
	acct, synced, why := h.verifyLocalPasskey(r.Context(), idp, sd, parsed)
	if acct.principal != uuid.Nil {
		ev.subject, ev.login = acct.principal.String(), acct.login
	}
	if why != "" {
		slog.Info("login: a local passkey didn't verify", "idp", ev.idp, "why", why)
		failed("bad_passkey", "That passkey didn't sign you in: "+why+".")
		return
	}
	h.localSignedIn(w, r, &ev, idp, st, acct, localAMR(synced), localACR, http.StatusSeeOther)
}

// localSignedIn signs acct in, once its credentials verified (a passkey,
// or a password with TOTP: acr says which), or steps up the session st is
// for: the account must still be one that may sign in, as the policy
// says. With redirect 0 a sign-in sets the cookie and doesn't answer: the
// caller does, when it's ok.
func (h *Handler) localSignedIn(w http.ResponseWriter, r *http.Request, ev *event, idp db.IdentityProviderRow, st db.LoginTakeRow,
	acct localAccount, amr []string, acr string, redirect int) bool {
	switch acct.outcome {
	case "ok":
	case "disabled":
		ev.failed(w, acct.outcome, acct.login, "Your Hagane account is disabled.")
		return false
	case "owners_only":
		ev.failed(w, acct.outcome, acct.login, "Local accounts are for the enterprise's owners only. Sign in with your identity provider.")
		return false
	case "off":
		ev.failed(w, acct.outcome, acct.login, "Local accounts are off. Sign in with your identity provider.")
		return false
	default:
		ev.failed(w, "unknown_user", acct.login, "That passkey isn't a Hagane account's.")
		return false
	}
	p := profile{subject: acct.principal.String(), login: acct.login, name: acct.name, email: acct.mail,
		amr: amr, acr: acr, authTime: h.now(), breakGlass: acct.breakGlass}
	ev.amr, ev.acr = amr, acr
	if st.StepUpCredential != uuid.Nil {
		h.finishStepUp(w, r, ev, idp, st, p, http.StatusSeeOther)
		return false
	}
	return h.finish(w, r, ev, idp, st.ReturnTo, p, redirect)
}

// breakGlassSignal raises auth.break_glass for a break-glass owner's
// sign-in (local-accounts.md §4), once it has its session: every owner is
// told of it too, by the database (00630), as the session is kept.
func (h *Handler) breakGlassSignal(r *http.Request, ev *event, enterprise, principal, credential uuid.UUID, maintenance bool) {
	slog.InfoContext(r.Context(), "login: a break-glass owner signed in", "login", ev.login, "idp", ev.idp)
	if h.opt.Signal == nil || enterprise == uuid.Nil {
		return
	}
	g := signals.Signal{At: h.now(), EnterpriseID: enterprise, Class: signals.BreakGlass, PrincipalID: &principal,
		PrincipalKind: "user", CredentialID: &credential, SourceIP: sourceIP(r), UserAgent: r.UserAgent(),
		Outcome: signals.Allowed, Detail: map[string]any{"login": ev.login, "provider": ev.idp}}
	if maintenance {
		g.Detail["maintenance"] = true
	}
	h.opt.Signal(r.Context(), g)
}

// localUser is an account as go-webauthn sees it, with its passkeys.
type localUser struct {
	id    uuid.UUID
	login string
	creds []webauthn.Credential
	keys  []uuid.UUID // creds' passkey ids
}

func (u *localUser) WebAuthnID() []byte                         { return u.id[:] }
func (u *localUser) WebAuthnName() string                       { return u.login }
func (u *localUser) WebAuthnDisplayName() string                { return u.login }
func (u *localUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

var errNotLocal = errors.New("not a local account's passkey")

// verifyLocalPasskey checks a sign-in's assertion: whose passkey it is (by
// its user handle), that it is one of theirs, user verified and not
// cloned. Its record (the sign count) is kept, except during a window.
// It answers who, whether the passkey is synced, and why not.
func (h *Handler) verifyLocalPasskey(ctx context.Context, idp db.IdentityProviderRow, sd webauthn.SessionData,
	parsed *protocol.ParsedCredentialAssertionData) (localAccount, bool, string) {
	wa, err := h.relyingParty()
	if err != nil {
		return localAccount{}, false, "passkeys need the server's base URL set"
	}
	var acct localAccount
	var user *localUser
	handler := func(_, userHandle []byte) (webauthn.User, error) {
		pid, err := uuid.FromBytes(userHandle)
		if err != nil {
			return nil, errNotLocal
		}
		a, err := h.q.LocalAccount(ctx, db.LocalAccountParams{ProviderID: idp.ID, PrincipalID: pid})
		if err != nil {
			return nil, err
		}
		if a.Outcome == "unknown" {
			return nil, errNotLocal
		}
		acct = localAccount{principal: pid, outcome: a.Outcome, login: a.Login, name: a.DisplayName, mail: a.Email,
			breakGlass: a.BreakGlass}
		keys, err := h.q.LocalPasskeys(ctx, db.LocalPasskeysParams{ProviderID: idp.ID, PrincipalID: pid})
		if err != nil {
			return nil, err
		}
		user = &localUser{id: pid, login: a.Login}
		for _, k := range keys {
			var c webauthn.Credential
			if err := json.Unmarshal(k.Record, &c); err != nil {
				return nil, err
			}
			user.creds, user.keys = append(user.creds, c), append(user.keys, k.ID)
		}
		return user, nil
	}
	c, err := wa.ValidateDiscoverableLogin(handler, sd, parsed)
	if err != nil {
		if acct.principal == uuid.Nil {
			return acct, false, "it isn't a Hagane account's"
		}
		return acct, false, webauthnReason(err)
	}
	if !c.Flags.UserVerified {
		return acct, false, "the authenticator didn't verify you (a PIN or biometric)"
	}
	if c.Authenticator.CloneWarning {
		return acct, false, "its signature counter went backwards: it may have been copied"
	}
	for i, k := range user.creds {
		if string(k.ID) != string(c.ID) {
			continue
		}
		if !h.inWindow() {
			rec, err := json.Marshal(c)
			if err == nil {
				err = h.q.LocalPasskeyUsed(ctx, db.LocalPasskeyUsedParams{ProviderID: idp.ID, PrincipalID: acct.principal,
					PasskeyID: user.keys[i], Record: rec, At: h.now()})
			}
			if err != nil {
				slog.Error("login: passkey record", "err", err)
			}
		}
		return acct, c.Flags.BackupEligible, ""
	}
	return acct, false, "it isn't one of the account's passkeys"
}

// webauthnReason is what a ceremony's error says, without its wrapping.
func webauthnReason(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.Details != "" {
		return strings.TrimSuffix(pe.Details, ".")
	}
	return err.Error()
}

// --- enrolling ---

type localInvitationRequest struct {
	Token string `json:"token"`
}

// invitationRefused says why an invitation can't be used, for
// hagane_local_invitation's and hagane_local_enrol's outcomes.
func invitationRefused(outcome string) string {
	switch outcome {
	case "used":
		return "This invitation was used already, or a newer one replaced it. Ask an owner for a new one."
	case "expired":
		return "This invitation has expired. Ask an owner for a new one."
	case "off":
		return "Local accounts are off in this enterprise, so this invitation can't be used."
	case "owners_only":
		return "Local accounts are for the enterprise's owners only now, so this invitation can't be used."
	case "taken_login":
		return "Its name was taken meanwhile. Ask an owner for a new invitation."
	case "gone":
		return "That account was deleted. Ask an owner for a new invitation."
	case "passkey_only":
		return "This account signs in with a passkey only: an owner's does, and so does every account where the enterprise takes passkeys only."
	case "owner_cap":
		return fmt.Sprintf("The enterprise has %d break-glass owners already, the most it may have, so this invitation can't be used. "+
			"Ask an owner to remove one first.", localaccount.MaxBreakGlassOwners)
	}
	return "This isn't an invitation to this Hagane. Check the link."
}

// localInvitation begins enrolling with an invitation: whose it is, and
// the options for navigator.credentials.create.
func (h *Handler) localInvitation(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.localIdP(w, r)
	if !ok {
		return
	}
	var b localInvitationRequest
	if !readJSON(w, r, &b) {
		return
	}
	inv, err := h.q.LocalInvitation(r.Context(), db.LocalInvitationParams{TokenHash: localaccount.Hash(b.Token), ProviderID: idp.ID, At: h.now()})
	if err != nil {
		fail(w, err)
		return
	}
	if inv.Outcome != "ok" {
		http.Error(w, invitationRefused(inv.Outcome), http.StatusForbidden)
		return
	}
	wa, err := h.relyingParty()
	if err != nil {
		http.Error(w, "Passkeys need the server's base URL set.", http.StatusServiceUnavailable)
		return
	}
	// A local account's passkeys sign it in: discoverable, and the person
	// verified (local-accounts.md §2).
	creation, sd, err := wa.BeginRegistration(&localUser{id: inv.PrincipalID, login: inv.Login},
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{ResidentKey: protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(), UserVerification: protocol.VerificationRequired}),
		webauthn.WithExtensions(webauthn.WithExtensionCredProps()))
	if err != nil {
		fail(w, err)
		return
	}
	// Whether it may choose a password with TOTP instead (LA2): not an
	// owner, where the enterprise takes them.
	password, err := h.q.LocalInvitationPassword(r.Context(), db.LocalInvitationPasswordParams{TokenHash: localaccount.Hash(b.Token), ProviderID: idp.ID})
	if err != nil {
		fail(w, err)
		return
	}
	if _, ok := h.beginLocal(w, r, idp, sd, "/", nil); !ok {
		return
	}
	writeJSON(w, map[string]any{"login": inv.Login, "name": inv.DisplayName, "owner": inv.IsOwner, "reset": inv.IsReset,
		"expires_at": inv.ExpiresAt.UTC(), "options": creation, "password": password})
}

type localEnrolRequest struct {
	Token      string          `json:"token"`
	Credential json.RawMessage `json:"credential"`
	Name       string          `json:"name"`
}

// localEnrol finishes enrolling: the passkey verified, the invitation is
// used (the account made, or reset), and the person is signed in.
func (h *Handler) localEnrol(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.localIdP(w, r)
	if !ok {
		return
	}
	ev := event{h: h, r: r, provider: idp.ID, idp: r.PathValue("idp")}
	var b localEnrolRequest
	if !readJSON(w, r, &b) {
		return
	}
	enrolFailed := func(reason, msg string) {
		if err := ev.record("auth.local.enrol.failed", map[string]any{"reason": reason}); err != nil {
			fail(w, err)
			return
		}
		http.Error(w, msg, http.StatusForbidden)
	}
	st, sd, ok := h.takeLocal(w, r, &ev, idp, enrolFailed)
	if !ok {
		return
	}
	th := localaccount.Hash(b.Token)
	inv, err := h.q.LocalInvitation(r.Context(), db.LocalInvitationParams{TokenHash: th, ProviderID: idp.ID, At: h.now()})
	if err != nil {
		fail(w, err)
		return
	}
	ev.login = inv.Login
	if inv.Outcome != "ok" {
		enrolFailed("invitation_"+inv.Outcome, invitationRefused(inv.Outcome))
		return
	}
	name := strings.TrimSpace(b.Name)
	if name == "" {
		name = localPasskeyName
	}
	if n := len([]rune(name)); n > 64 {
		http.Error(w, "A passkey's name is 1 to 64 characters.", http.StatusBadRequest)
		return
	}
	wa, err := h.relyingParty()
	if err != nil {
		http.Error(w, "Passkeys need the server's base URL set.", http.StatusServiceUnavailable)
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(b.Credential)
	if err != nil {
		enrolFailed("bad_credential", "The browser's answer isn't a new passkey: "+webauthnReason(err)+".")
		return
	}
	// The ceremony was begun for this invitation's account: its user
	// handle is in the session data, and must be this one's.
	c, err := wa.CreateCredential(&localUser{id: inv.PrincipalID, login: inv.Login}, sd, parsed)
	if err != nil {
		enrolFailed("bad_credential", "The passkey didn't verify: "+webauthnReason(err)+".")
		return
	}
	if !c.Flags.UserVerified {
		enrolFailed("not_verified", "The authenticator didn't verify you (a PIN or biometric). Try again with one that does.")
		return
	}
	// credProps, where the browser says: a passkey that isn't
	// discoverable couldn't sign in.
	if cp := parsed.ClientExtensionResults.CredProps; cp != nil && cp.RK != nil && !*cp.RK {
		enrolFailed("not_discoverable", "That passkey can't sign you in by itself (it isn't discoverable). Try another authenticator.")
		return
	}
	rec, err := json.Marshal(c)
	if err != nil {
		fail(w, err)
		return
	}
	res, err := h.q.LocalEnrol(r.Context(), db.LocalEnrolParams{TokenHash: th, ProviderID: idp.ID, Name: name, CredentialID: c.ID,
		Record: rec, Synced: c.Flags.BackupEligible, At: h.now()})
	if msg, ok := licence.SeatRefused(err); ok {
		enrolFailed("no_seat", "Hagane can't add you: "+msg+". Ask an administrator.")
		return
	}
	if store.IsUniqueViolation(err, "") {
		enrolFailed("passkey_exists", "That passkey is registered already. Use another.")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if res.Outcome != "enrolled" {
		enrolFailed("invitation_"+res.Outcome, invitationRefused(res.Outcome))
		return
	}
	ev.subject = res.PrincipalID.String()
	if err := ev.record("auth.local.enrolled", map[string]any{"owner": res.IsOwner, "reset": res.IsReset,
		"aaguid": aaguid(c.Authenticator.AAGUID)}); err != nil {
		fail(w, err)
		return
	}
	a, err := h.q.LocalAccount(r.Context(), db.LocalAccountParams{ProviderID: idp.ID, PrincipalID: res.PrincipalID})
	if err != nil {
		fail(w, err)
		return
	}
	acct := localAccount{principal: res.PrincipalID, outcome: a.Outcome, login: a.Login, name: a.DisplayName, mail: a.Email,
		breakGlass: a.BreakGlass}
	h.localSignedIn(w, r, &ev, idp, db.LoginTakeRow{ProviderID: st.ProviderID, ReturnTo: "/", ExpiresAt: st.ExpiresAt},
		acct, localAMR(c.Flags.BackupEligible), localACR, http.StatusSeeOther)
}

// aaguid is an authenticator's AAGUID as a uuid, or "" for none.
func aaguid(b []byte) string {
	if id, err := uuid.FromBytes(b); err == nil && id != uuid.Nil {
		return id.String()
	}
	return ""
}
