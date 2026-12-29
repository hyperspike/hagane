package login

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/localaccount"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/window"
)

// Signing in and out while Hagane can't write its database (maintenance,
// decision 11): with a window (Options.Window), what sign-in would write
// goes to Valkey, and one replica writes it to Postgres afterwards. Only
// people already linked to the provider sign in then: nobody new is
// provisioned, and the email kept for them is not updated.

// refused is Options.Refusing's answer.
func (h *Handler) refused() (string, bool) {
	if h.opt.Refusing == nil {
		return "", false
	}
	return h.opt.Refusing()
}

// inWindow is whether sign-in goes through the window just now.
func (h *Handler) inWindow() bool {
	_, refused := h.refused()
	return refused && h.opt.Window != nil
}

// beginState keeps a sign-in begun, in Postgres or in the window.
func (h *Handler) beginState(ctx context.Context, arg db.LoginBeginParams) error {
	if h.inWindow() {
		return h.opt.Window.BeginLogin(ctx, arg.StateHash, window.Login{ProviderID: arg.ProviderID,
			Verifier: arg.Verifier, Nonce: arg.Nonce, ReturnTo: arg.ReturnTo})
	}
	return h.q.LoginBegin(ctx, arg)
}

// takeState takes a sign-in begun, wherever it was kept: one begun during
// the window may finish after it, and the other way round.
func (h *Handler) takeState(ctx context.Context, stateHash []byte) (db.LoginTakeRow, error) {
	if !h.inWindow() {
		st, err := h.q.LoginTake(ctx, db.LoginTakeParams{StateHash: stateHash, At: h.now()})
		if !store.NotFound(err) || h.opt.Window == nil {
			return st, err
		}
	}
	if h.opt.Window == nil {
		return db.LoginTakeRow{}, pgx.ErrNoRows
	}
	l, ok, err := h.opt.Window.TakeLogin(ctx, stateHash)
	if err != nil {
		return db.LoginTakeRow{}, err
	}
	if !ok {
		return db.LoginTakeRow{}, pgx.ErrNoRows
	}
	return db.LoginTakeRow{ProviderID: l.ProviderID, Nonce: l.Nonce, Verifier: l.Verifier, ReturnTo: l.ReturnTo}, nil
}

// consumeAssertion records a SAML assertion as used: false if it was.
// During the window in Valkey only; after it in Postgres, and Valkey is
// asked too, for an assertion first seen during the window.
func (h *Handler) consumeAssertion(ctx context.Context, provider uuid.UUID, id string, expires time.Time) (bool, error) {
	key := provider.String() + ":" + hexOf(hash(id))
	if h.inWindow() {
		return h.opt.Window.Once(ctx, key, expires)
	}
	fresh, err := h.q.SAMLConsume(ctx, db.SAMLConsumeParams{ProviderID: provider, IDHash: hash(id),
		ExpiresAt: expires.UTC(), At: h.now()})
	if err != nil || !fresh || h.opt.Window == nil {
		return fresh, err
	}
	if once, err := h.opt.Window.Once(ctx, key, expires); err == nil {
		return once, nil
	}
	return true, nil
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 2*len(b))
	for i, c := range b {
		out[2*i], out[2*i+1] = digits[c>>4], digits[c&15]
	}
	return string(out)
}

// finishWindow is finish during the window: the session goes to Valkey.
func (h *Handler) finishWindow(w http.ResponseWriter, r *http.Request, ev *event, idp db.IdentityProviderRow, returnTo string, p profile, redirect int) {
	res, err := h.q.LoginLookup(r.Context(), db.LoginLookupParams{ProviderID: idp.ID, Subject: p.subject})
	if err != nil {
		fail(w, err)
		return
	}
	switch res.Outcome {
	case "signed_in":
	case "unknown_user":
		ev.failed(w, res.Outcome, p.login, "You don't have a Hagane account yet, and none can be made while Hagane "+
			"is in maintenance. Sign in again once it's over.")
		return
	default: // disabled
		ev.login = res.PrincipalLogin
		ev.failed(w, res.Outcome, res.PrincipalLogin, "Your Hagane account is disabled.")
		return
	}
	now := h.now()
	secret := random()
	ttl := interval(res.SessionTtl)
	if p.breakGlass {
		ttl = min(ttl, localaccount.BreakGlassSession)
	}
	s := window.Session{ID: uuid.New(), PrincipalID: res.PrincipalID, ProviderID: idp.ID, SecretHash: hash(secret),
		CreatedAt: now, ExpiresAt: now.Add(ttl), IdleTimeout: interval(res.IdleTimeout),
		LastUsedAt: now, AMR: nonNil(p.amr), ACR: p.acr, SourceIP: sourceIP(r),
		UserAgent: strings.ToValidUTF8(r.UserAgent(), ""), SAMLNameID: p.samlNameID, SAMLSessionIndex: p.samlSessionIndex}
	if err := h.opt.Window.PutSession(r.Context(), s); err != nil {
		h.windowDown(w, err)
		return
	}
	ev.login, ev.credential = res.PrincipalLogin, s.ID
	detail := map[string]any{"outcome": res.Outcome, "maintenance": true}
	if p.breakGlass {
		detail["break_glass"] = true
	}
	if err := ev.record("auth.login", detail); err != nil {
		h.windowDown(w, err)
		return
	}
	if p.breakGlass {
		h.breakGlassSignal(r, ev, res.EnterpriseID, res.PrincipalID, s.ID, true)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: secret, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, returnTo, redirect)
}

// logoutWindow is logout during the window: the session goes on the deny
// list, which every replica checks, until the flush revokes it.
func (h *Handler) logoutWindow(w http.ResponseWriter, r *http.Request, secret string) {
	var id uuid.UUID
	var login string
	var saml db.SessionSAMLRow
	who, err := h.q.Authenticate(r.Context(), db.AuthenticateParams{SecretHash: hash(secret), At: h.now()})
	switch {
	case err == nil && who.CredentialKind == "session":
		id, login = who.CredentialID, who.Login
		if saml, err = h.q.SessionSAML(r.Context(), hash(secret)); err != nil && !store.NotFound(err) {
			fail(w, err)
			return
		}
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
		return
	case store.NotFound(err):
		s, ok, err := h.opt.Window.Session(r.Context(), hash(secret), h.now())
		if err != nil {
			h.windowDown(w, err)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id = s.ID
		if s.SAMLNameID != "" {
			slug, err := h.q.SAMLProviderSlug(r.Context(), s.ProviderID)
			if err != nil && !store.NotFound(err) {
				fail(w, err)
				return
			}
			saml = db.SessionSAMLRow{ProviderID: s.ProviderID, Slug: slug, NameID: s.SAMLNameID, SessionIndex: s.SAMLSessionIndex}
		}
	default:
		fail(w, err)
		return
	}
	if err := h.opt.Window.Deny(r.Context(), id, h.now()); err != nil {
		h.windowDown(w, err)
		return
	}
	ev := event{h: h, r: r, login: login, credential: id}
	if err := ev.record("auth.logout", map[string]any{"maintenance": true}); err != nil {
		h.windowDown(w, err)
		return
	}
	if saml.NameID != "" && saml.Slug != "" {
		if u := h.samlLogoutURL(w, r, saml); u != "" {
			logoutRedirect(w, u)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// windowDown answers when Valkey can't keep what the window must.
func (h *Handler) windowDown(w http.ResponseWriter, err error) {
	why, _ := h.refused()
	slog.Error("login: the maintenance window's store", "err", err)
	w.Header().Set("Retry-After", "60")
	http.Error(w, strings.TrimSpace(why+" Signing in and out can't be kept just now either; try again in a minute."),
		http.StatusServiceUnavailable)
}

// interval is a session lifetime as a duration (months as 30 days).
func interval(i pgtype.Interval) time.Duration {
	if !i.Valid {
		return 0
	}
	return time.Duration(i.Microseconds)*time.Microsecond + time.Duration(i.Days)*24*time.Hour +
		time.Duration(i.Months)*30*24*time.Hour
}
