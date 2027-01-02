package server

import (
	"context"
	"net/http"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Step-up at the IdP (docs/design/step-up-ssf-dbsc.md §1). A risky
// operation (x-step-up) needs a session that signed in at its identity
// provider within the enterprise's step-up max age. A session, or a
// person, marked by a rule or a shared signal needs a sign-in after the
// mark before any write; a marked person's tokens are refused writes until
// they step up in a browser. Both answer 403 step_up_required, which names
// where to sign in again.

// stepUpAllowed are the writes a marked session may still make: ending
// its own sessions and tokens, and appealing a finding, so a person who
// fears the worst can act on it at once.
var stepUpAllowed = map[string]bool{
	"RevokeUserSession":    true,
	"RevokeUserToken":      true,
	"CreateSecurityAppeal": true,
}

// stepUp is the request's step-up check, after it was authorized.
// passkeyChecked is a passkey check answered for this very request
// (passkeyPeek): phishing-resistant, user-verified and fresh, it counts as
// a risky operation's step-up, but never clears a session marked for one,
// which is the IdP's to clear (passkey-admin-approval.md §7).
func (s *Server) stepUp(ctx context.Context, meta specmeta.Operation, operationID string, passkeyChecked bool) error {
	write := meta.Method != http.MethodGet && meta.Method != http.MethodHead
	cred := credentialFrom(ctx)
	if cred == nil || !write {
		return nil
	}
	if cred.StepUpPending && !stepUpAllowed[operationID] {
		return stepUpProblem(cred, "marked")
	}
	if meta.StepUp && !passkeyChecked {
		return s.requireStepUp(ctx)
	}
	return nil
}

// requireStepUp is the check a risky operation makes, for a handler whose
// operation is risky only sometimes (making a repo public): a session
// must have signed in at its IdP within the max age. Tokens pass, and so
// do sessions with no identity provider, which have nowhere to step up.
func (s *Server) requireStepUp(ctx context.Context) error {
	cred := credentialFrom(ctx)
	if cred == nil || cred.Kind != "session" || cred.Provider == "" {
		return nil
	}
	if cred.StepUpPending {
		return stepUpProblem(cred, "marked")
	}
	if s.now().Sub(cred.AuthenticatedAt) > cred.StepUpMaxAge {
		return stepUpProblem(cred, "risky")
	}
	return nil
}

// stepUpProblem is 403 step_up_required: why, for a marked credential or a
// risky operation, and where to sign in again.
func stepUpProblem(cred *Credential, why string) *Problem {
	metrics.SecurityRefused("step_up")
	detail := "This is a sensitive action: sign in again to continue."
	if why == "marked" {
		detail = "Hagane noticed something unusual about this session, or your identity provider asked it to check: sign in again to continue."
	}
	if cred.Kind != "session" {
		p := problem(http.StatusForbidden, "step_up_required",
			"Your identity provider, or Hagane, asked you to sign in again: until you do, in the browser, this token can't make changes.")
		// RFC 9470's step-up challenge, besides the problem.
		p.Header = http.Header{"WWW-Authenticate": {`Bearer error="insufficient_user_authentication", error_description="sign in again in the browser"`}}
		return p
	}
	p := problem(http.StatusForbidden, "step_up_required", detail)
	if cred.Provider != "" {
		p.SignIn = "/login/" + cred.Provider + "/step-up"
	}
	return p
}

func (s *Server) GetSessionSettings(ctx context.Context, req api.GetSessionSettingsRequestObject) (api.GetSessionSettingsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	st, err := q(ctx).GetSessionSettings(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetSessionSettings200JSONResponse(sessionSettings(st)), nil
}

func (s *Server) UpdateSessionSettings(ctx context.Context, req api.UpdateSessionSettingsRequestObject) (api.UpdateSessionSettingsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	arg := db.SetSessionSettingsParams{EnterpriseID: eid}
	detail := map[string]any{}
	if b := req.Body.StepUpMaxAge; b != nil {
		v := int32(*b) // #nosec G115 -- the spec bounds step_up_max_age to 60-86400
		arg.MaxAge = &v
		detail["step_up_max_age"] = *b
	}
	if b := req.Body.DeviceBoundSessions; b != nil {
		arg.Dbsc = b
		detail["device_bound_sessions"] = *b
	}
	ok, err := q(ctx).SetSessionSettings(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change its session settings.")
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "enterprise:"+eid.String(), detail
	set, err := q(ctx).GetSessionSettings(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.UpdateSessionSettings200JSONResponse(sessionSettings(set)), nil
}

func sessionSettings(r db.GetSessionSettingsRow) api.SessionSettings {
	return api.SessionSettings{StepUpMaxAge: int(r.StepUpMaxAge), DeviceBoundSessions: r.DeviceBoundSessions}
}
