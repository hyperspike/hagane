package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/localaccount"
	"github.com/hyperspike/hagane/internal/localpw"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Local accounts' passwords with TOTP (docs/design/local-accounts.md §2,
// §6, LA2), beside the passkey (local.go), as JSON from the sign-in page:
//
//	POST /login/{idp}/password                    {login, password, code, step_up?, return_to?} → 303 to return_to
//	POST /login/{idp}/invitation/totp             {token} → {secret, uri, qr}
//	POST /login/{idp}/invitation/enrol-password   {token, password, code} → {recovery_codes, location}
//
// Signing in takes the login, the password and a TOTP code (or a
// recovery code) at once, and a refusal never says which was wrong, nor
// whether the login exists. Each account counts its failures in Postgres
// (00629): after 5, the next waits, 1 minute doubling to 1 hour. A
// step-up is the password and a code again. Enrolling with an invitation
// sets up the authenticator app first (its secret kept, sealed, in the
// ceremony's state), then takes the password and the app's first code
// together, and answers the account's recovery codes, the only time
// they're shown. A password is never a Git or API credential.

// localPasswordAMR is what a password sign-in says it was (RFC 8176): a
// password, a one-time code, two factors.
var localPasswordAMR = []string{"pwd", "otp", "mfa"}

// signInFailed is every wrong answer's text.
const signInFailed = "The sign-in failed. Check your login, password and code, and try again."

// localTotpState is what an enrolment's TOTP ceremony keeps: the new
// secret, sealed.
type localTotpState struct {
	TOTP string `json:"totp"`
}

type localPasswordRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
	Code     string `json:"code"`
	StepUp   bool   `json:"step_up"`
	ReturnTo string `json:"return_to"`
}

// localPassword signs in (or steps up) with a password and a TOTP code,
// or a recovery code in its place.
func (h *Handler) localPassword(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.localIdP(w, r)
	if !ok {
		return
	}
	ev := event{h: h, r: r, provider: idp.ID, idp: r.PathValue("idp")}
	var b localPasswordRequest
	if !readJSON(w, r, &b) {
		return
	}
	login := strings.TrimSpace(b.Login)
	if login == "" || b.Password == "" || strings.TrimSpace(b.Code) == "" {
		http.Error(w, "A password sign-in takes a login, a password and a code.", http.StatusBadRequest)
		return
	}
	ev.login = login
	ctx := r.Context()
	now := h.now()
	pw := localpw.Normalise(b.Password)
	if len(b.Password) > 4*localpw.MaxLength {
		ev.failed(w, "bad_password", "", signInFailed)
		return
	}
	a, err := h.q.LocalPasswordAccount(ctx, db.LocalPasswordAccountParams{ProviderID: idp.ID, Login: login, At: now})
	if err != nil {
		fail(w, err)
		return
	}
	if a.Outcome == "unknown" {
		// As long as a real account's check takes.
		localpw.Waste(pw, h.opt.Argon2)
		ev.failed(w, "bad_password", "", signInFailed)
		return
	}
	ev.subject, ev.login = a.PrincipalID.String(), a.Login
	if a.WaitUntil.After(now) {
		wait := a.WaitUntil.Sub(now)
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		if err := ev.record("auth.login.failed", map[string]any{"reason": "waiting", "until": a.WaitUntil.UTC()}); err != nil {
			fail(w, err)
			return
		}
		mins := int(math.Ceil(wait.Minutes()))
		http.Error(w, fmt.Sprintf("Too many sign-ins with this login failed. Wait %d minute%s, then try again.", mins, plural(mins)),
			http.StatusTooManyRequests)
		return
	}
	// The password, then the code: both must be right, and a refusal
	// doesn't say which wasn't.
	var step *int64
	var recovery []byte
	good, rehash := false, false
	if a.Hash != "" && a.Totp != "" {
		good, rehash = localpw.Verify(pw, a.Hash, h.opt.Argon2)
	} else {
		localpw.Waste(pw, h.opt.Argon2)
	}
	if good {
		if localpw.IsCode(b.Code) {
			secret, err := h.opt.Secrets.Open(ctx, a.Totp, localpw.SecretAAD(a.PrincipalID))
			if err != nil {
				slog.Error("login: a local account's TOTP secret didn't open", "idp", ev.idp, "err", err)
				http.Error(w, "Hagane can't check codes just now (its secret store didn't answer). Try again, or use a passkey.",
					http.StatusServiceUnavailable)
				return
			}
			s, ok := localpw.VerifyCode(secret, b.Code, now, a.LastStep)
			good, step = ok, &s
		} else {
			recovery = localpw.HashRecovery(b.Code)
			good, err = h.q.LocalRecoveryUnused(ctx, db.LocalRecoveryUnusedParams{ProviderID: idp.ID, PrincipalID: a.PrincipalID,
				Recovery: recovery})
			if err != nil {
				fail(w, err)
				return
			}
		}
	}
	if !good {
		h.localFailed(ctx, &ev, idp, a.PrincipalID, now)
		ev.failed(w, "bad_password", "", signInFailed)
		return
	}
	// Right, but not something this account may sign in with now: owners
	// and enterprises that take passkeys only.
	if a.Owner || a.Credentials != "passkey_or_password" {
		ev.failed(w, "passkey_only", "", "Your account signs in with a passkey only now. Use your passkey, or ask an owner to reset your account.")
		return
	}
	acct := localAccount{principal: a.PrincipalID, outcome: a.Outcome, login: a.Login, name: a.DisplayName, mail: a.Email}
	if acct.outcome != "ok" {
		h.localSignedIn(w, r, &ev, idp, db.LoginTakeRow{}, acct, localPasswordAMR, "", http.StatusSeeOther)
		return
	}
	rehashed := ""
	if rehash {
		rehashed = localpw.Hash(pw, h.opt.Argon2)
	}
	if recovery != nil {
		step = nil
	}
	out, err := h.q.LocalPasswordUsed(ctx, db.LocalPasswordUsedParams{ProviderID: idp.ID, PrincipalID: a.PrincipalID, Step: step,
		Recovery: recovery, Rehash: rehashed, At: now})
	if err != nil {
		fail(w, err)
		return
	}
	if out != "ok" {
		// The step or the recovery code was used already (it's counted).
		ev.failed(w, "replayed", "", signInFailed)
		return
	}
	if recovery != nil {
		if err := ev.record("auth.local.recovery_code", nil); err != nil {
			fail(w, err)
			return
		}
	}
	// The sign-in's state, as a passkey's would be: a step-up of this
	// browser's session, when it is one of this provider's.
	var session *string
	if b.StepUp {
		if ck, err := r.Cookie(sessionCookie); err == nil && ck.Value != "" {
			session = &ck.Value
		}
	}
	state := random()
	if _, err := h.beginStateFor(ctx, db.LoginBeginParams{StateHash: hash(state), ProviderID: idp.ID, Verifier: "password",
		ReturnTo: returnTo(b.ReturnTo), ExpiresAt: now.Add(stateTTL)}, session); err != nil {
		fail(w, err)
		return
	}
	st, err := h.takeState(ctx, hash(state))
	if err != nil {
		fail(w, err)
		return
	}
	h.localSignedIn(w, r, &ev, idp, st, acct, localPasswordAMR, "", http.StatusSeeOther)
}

// localFailed counts a failed password sign-in of principal.
func (h *Handler) localFailed(ctx context.Context, ev *event, idp db.IdentityProviderRow, principal uuid.UUID, now time.Time) {
	f, err := h.q.LocalSignInFailed(ctx, db.LocalSignInFailedParams{ProviderID: idp.ID, PrincipalID: principal, At: now})
	if err != nil {
		slog.Error("login: counting a failed sign-in", "idp", ev.idp, "err", err)
		return
	}
	if f.Failures >= 5 {
		slog.Info("login: a local account's sign-ins keep failing", "idp", ev.idp, "login", ev.login, "failures", f.Failures)
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// --- enrolling with a password ---

// localInvitationTOTP begins setting up the authenticator app an
// invitation's account will sign in with: a new secret, kept sealed in
// the ceremony's state, for the page to show.
func (h *Handler) localInvitationTOTP(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.localIdP(w, r)
	if !ok {
		return
	}
	var b localInvitationRequest
	if !readJSON(w, r, &b) {
		return
	}
	ctx := r.Context()
	th := localaccount.Hash(b.Token)
	inv, err := h.q.LocalInvitation(ctx, db.LocalInvitationParams{TokenHash: th, ProviderID: idp.ID, At: h.now()})
	if err != nil {
		fail(w, err)
		return
	}
	if inv.Outcome != "ok" {
		http.Error(w, invitationRefused(inv.Outcome), http.StatusForbidden)
		return
	}
	allowed, err := h.q.LocalInvitationPassword(ctx, db.LocalInvitationPasswordParams{TokenHash: th, ProviderID: idp.ID})
	if err != nil {
		fail(w, err)
		return
	}
	if !allowed {
		http.Error(w, invitationRefused("passkey_only"), http.StatusForbidden)
		return
	}
	secret := localpw.NewSecret()
	sealed, err := h.opt.Secrets.Seal(ctx, secret, localpw.SecretAAD(inv.PrincipalID))
	if errors.Is(err, secrets.ErrNoStore) {
		http.Error(w, "This Hagane has no secret store to keep an authenticator app's secret in, so it takes passkeys only.",
			http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		slog.Error("login: sealing a TOTP secret", "err", err)
		http.Error(w, "Hagane's secret store didn't answer. Try again, or use a passkey.", http.StatusServiceUnavailable)
		return
	}
	v, err := json.Marshal(localTotpState{TOTP: sealed})
	if err != nil {
		fail(w, err)
		return
	}
	if _, ok := h.beginLocalState(w, r, idp, string(v), "/", nil); !ok {
		return
	}
	uri := localpw.URI(localpw.Issuer(h.opt.BaseURL), inv.Login, secret)
	qr, err := localpw.QR(uri)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"secret": secret, "uri": uri, "qr": qr})
}

type localEnrolPasswordRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
	Code     string `json:"code"`
}

// localEnrolPassword finishes enrolling with a password: the password
// taken, the authenticator app's first code checked, the invitation used
// (the account made, or reset) and the person signed in; it answers the
// recovery codes. A password refused, or a wrong code, leaves the
// authenticator app's secret as it was, to try again.
func (h *Handler) localEnrolPassword(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.localIdP(w, r)
	if !ok {
		return
	}
	ev := event{h: h, r: r, provider: idp.ID, idp: r.PathValue("idp")}
	var b localEnrolPasswordRequest
	if !readJSON(w, r, &b) {
		return
	}
	ctx := r.Context()
	now := h.now()
	enrolFailed := func(reason, msg string) {
		if err := ev.record("auth.local.enrol.failed", map[string]any{"reason": reason}); err != nil {
			fail(w, err)
			return
		}
		http.Error(w, msg, http.StatusForbidden)
	}
	th := localaccount.Hash(b.Token)
	inv, err := h.q.LocalInvitation(ctx, db.LocalInvitationParams{TokenHash: th, ProviderID: idp.ID, At: now})
	if err != nil {
		fail(w, err)
		return
	}
	ev.login = inv.Login
	if inv.Outcome != "ok" {
		enrolFailed("invitation_"+inv.Outcome, invitationRefused(inv.Outcome))
		return
	}
	// The password first, before the ceremony is taken: refused, the
	// person picks another with the same app.
	pw := localpw.Normalise(b.Password)
	if err := h.opt.Breach.Check(ctx, pw, inv.Login, nil); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	st, ok := h.takeLocalState(w, r, idp, enrolFailed)
	if !ok {
		return
	}
	var ts localTotpState
	if err := json.Unmarshal([]byte(st.Verifier), &ts); err != nil || ts.TOTP == "" {
		enrolFailed("state_expired", "This sign-in expired. Start again.")
		return
	}
	secret, err := h.opt.Secrets.Open(ctx, ts.TOTP, localpw.SecretAAD(inv.PrincipalID))
	if err != nil {
		slog.Error("login: opening a TOTP secret being set up", "err", err)
		http.Error(w, "Hagane's secret store didn't answer. Try again.", http.StatusServiceUnavailable)
		return
	}
	step, good := localpw.VerifyCode(secret, b.Code, now, 0)
	if !good {
		// The same secret again, for another try.
		if _, ok := h.beginLocalState(w, r, idp, st.Verifier, "/", nil); !ok {
			return
		}
		enrolFailed("bad_code", "That code isn't your authenticator app's: check its clock, and type the code it shows now.")
		return
	}
	codes, hashes := localpw.NewRecoveryCodes()
	res, err := h.q.LocalEnrolPassword(ctx, db.LocalEnrolPasswordParams{TokenHash: th, ProviderID: idp.ID,
		Hash: localpw.Hash(pw, h.opt.Argon2), Totp: ts.TOTP, Step: step, Codes: hashes, At: now})
	if msg, ok := licence.SeatRefused(err); ok {
		enrolFailed("no_seat", "Hagane can't add you: "+msg+". Ask an administrator.")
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
	if err := ev.record("auth.local.enrolled", map[string]any{"owner": res.IsOwner, "reset": res.IsReset, "password": true}); err != nil {
		fail(w, err)
		return
	}
	a, err := h.q.LocalAccount(ctx, db.LocalAccountParams{ProviderID: idp.ID, PrincipalID: res.PrincipalID})
	if err != nil {
		fail(w, err)
		return
	}
	acct := localAccount{principal: res.PrincipalID, outcome: a.Outcome, login: a.Login, name: a.DisplayName, mail: a.Email}
	if !h.localSignedIn(w, r, &ev, idp, db.LoginTakeRow{ProviderID: idp.ID, ReturnTo: "/", ExpiresAt: st.ExpiresAt},
		acct, localPasswordAMR, "", 0) {
		return
	}
	writeJSON(w, map[string]any{"recovery_codes": codes, "location": "/"})
}
