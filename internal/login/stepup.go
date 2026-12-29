package login

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store/db"
)

// Step-up at the IdP (docs/design/step-up-ssf-dbsc.md §1):
//
//	GET /login/{idp}/step-up?return_to=/path
//
// The API answers a risky operation, or any write of a marked session,
// with 403 step_up_required naming this. It sends the browser's session
// back to its IdP to authenticate now: OIDC with prompt=login and
// max_age=0, SAML with ForceAuthn, and the provider's required
// authentication context as at sign-in. The answer must say the person
// authenticated during this sign-in, and be the session's own person.
// The session then keeps its cookie, with its authenticated_at moved to
// then; nothing else about it changes. A browser without a session of the
// provider signs in afresh.

// stepUpSkew is how much earlier than the sign-in began the IdP's clock
// may say the person authenticated.
const stepUpSkew = time.Minute

func (h *Handler) stepUpBegin(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.idp(w, r)
	if !ok {
		return
	}
	// A local account steps up with a fresh passkey assertion, on the
	// sign-in page (local.go).
	if idp.Kind == "local" {
		localPage(w, r, true)
		return
	}
	var session *string
	if ck, err := r.Cookie(sessionCookie); err == nil && ck.Value != "" {
		session = &ck.Value
	}
	h.start(w, r, idp, session)
}

// beginStateFor keeps a sign-in begun: one stepping up session when it is
// a live session of the provider (stepUp), else an ordinary one.
func (h *Handler) beginStateFor(ctx context.Context, arg db.LoginBeginParams, session *string) (stepUp bool, err error) {
	if session != nil {
		id, err := h.q.LoginBeginStepUp(ctx, db.LoginBeginStepUpParams{StateHash: arg.StateHash, ProviderID: arg.ProviderID,
			Nonce: arg.Nonce, Verifier: arg.Verifier, ReturnTo: arg.ReturnTo, ExpiresAt: arg.ExpiresAt,
			SecretHash: hash(*session), At: h.now()})
		if err != nil {
			return false, err
		}
		if id != uuid.Nil {
			return true, nil
		}
	}
	return false, h.beginState(ctx, arg)
}

// finishStepUp moves the session st steps up to p's sign-in, once the
// provider's answer verified, and goes back to where the person was.
func (h *Handler) finishStepUp(w http.ResponseWriter, r *http.Request, ev *event, idp db.IdentityProviderRow,
	st db.LoginTakeRow, p profile, redirect int) {
	ev.credential = st.StepUpCredential
	failed := func(reason, msg string) {
		if err := ev.record("auth.step_up.failed", map[string]any{"reason": reason}); err != nil {
			fail(w, err)
			return
		}
		http.Error(w, msg, http.StatusForbidden)
	}
	// The provider must say it authenticated the person during this
	// sign-in, not that it remembered them.
	begun := st.ExpiresAt.Add(-stateTTL)
	if p.authTime.IsZero() {
		failed("no_auth_time", "The sign-in provider didn't say when you signed in, so this can't count as signing in again. Tell an administrator.")
		return
	}
	if p.authTime.Before(begun.Add(-stepUpSkew)) || p.authTime.After(h.now().Add(stepUpSkew)) {
		failed("stale_auth", "The sign-in provider didn't ask you to sign in again. Start again.")
		return
	}
	outcome, err := h.q.StepUp(r.Context(), db.StepUpParams{CredentialID: st.StepUpCredential, ProviderID: idp.ID,
		Subject: p.subject, Amr: nonNil(p.amr), Acr: p.acr, AuthAt: p.authTime, At: h.now()})
	if err != nil {
		fail(w, err)
		return
	}
	switch outcome {
	case "stepped_up":
	case "wrong_person":
		failed(outcome, "You signed in as someone else. Sign in again as yourself, or sign out first.")
		return
	default:
		slog.Info("login: step-up for a session that ended", "idp", ev.idp)
		failed(outcome, "This session ended meanwhile. Sign in again.")
		return
	}
	if err := ev.record("auth.step_up", map[string]any{"auth_time": p.authTime}); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, st.ReturnTo, redirect)
}
