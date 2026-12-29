package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/localpw"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A local account's own password with TOTP and recovery codes
// (docs/design/local-accounts.md §2, LA2), at Settings › Passkeys. Signing
// in with them is internal/login's (localpassword.go). Every write but
// starting an authenticator app needs a recent sign-in (x-step-up) and,
// from someone with a passkey, the passkey (x-passkey: required): a
// stolen session can't add a password to sign in with later.

// totpPendingTTL is how long an authenticator app being set up waits for
// its first code.
const totpPendingTTL = 10 * time.Minute

func localCredentialsAPI(c db.LocalMyCredentialsRow) api.LocalCredentials {
	out := api.LocalCredentials{Local: c.Local, Owner: c.Owner, LocalCredentials: api.LocalCredentialsLocalCredentials(c.Credentials),
		Password: c.Password, Totp: c.Totp, TotpPending: c.Pending, RecoveryCodes: int(c.RecoveryCodes), Passkeys: int(c.Passkeys)}
	if c.Password {
		out.PasswordChangedAt = c.ChangedAt.UTC()
	}
	return out
}

func (s *Server) myLocalCredentials(ctx context.Context) (db.LocalMyCredentialsRow, error) {
	c, err := q(ctx).LocalMyCredentials(ctx, s.now())
	if err != nil {
		return c, internalError(err)
	}
	return c, nil
}

// localPasswordAllowed refuses a password to an account that may not
// hold one: not a local account, an owner, or of an enterprise that takes
// passkeys only.
func localPasswordAllowed(c db.LocalMyCredentialsRow) error {
	switch {
	case !c.Local:
		return problem(http.StatusConflict, "not_local", "You sign in at your identity provider: Hagane keeps no password of yours.")
	case c.Owner:
		return problem(http.StatusConflict, "passkey_only", "An enterprise owner signs in with a passkey only, so has no password.")
	case c.Credentials != "passkey_or_password":
		return problem(http.StatusConflict, "passkey_only", "Your enterprise's local accounts sign in with passkeys only.")
	}
	return nil
}

// localOutcome is a 00629 function's refusal as a problem; nil for ok.
func localOutcome(outcome string) error {
	switch outcome {
	case "not_local":
		return localPasswordAllowed(db.LocalMyCredentialsRow{})
	case "passkey_only":
		return problem(http.StatusConflict, "passkey_only", "Your account signs in with a passkey only.")
	case "no_totp":
		return problem(http.StatusConflict, "no_totp", "Set up an authenticator app first (startLocalTotp): its code goes with the password. It waits 10 minutes for one.")
	case "no_password":
		return problem(http.StatusConflict, "no_password", "You have no password: set one first.")
	case "last_credential":
		return problem(http.StatusConflict, "last_credential", "You'd have no way to sign in: add a passkey first.")
	}
	return nil
}

func (s *Server) GetLocalCredentials(ctx context.Context, _ api.GetLocalCredentialsRequestObject) (api.GetLocalCredentialsResponseObject, error) {
	c, err := s.myLocalCredentials(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetLocalCredentials200JSONResponse(localCredentialsAPI(c)), nil
}

func (s *Server) StartLocalTotp(ctx context.Context, _ api.StartLocalTotpRequestObject) (api.StartLocalTotpResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	c, err := s.myLocalCredentials(ctx)
	if err != nil {
		return nil, err
	}
	if err := localPasswordAllowed(c); err != nil {
		return nil, err
	}
	pid, err := uuid.Parse(principalFrom(ctx).ID)
	if err != nil {
		return nil, internalError(err)
	}
	secret := localpw.NewSecret()
	// Sealed by the instance's store, as sign-in opens it (it has no
	// enterprise's scope there).
	sealed, err := s.sealSecret(ctx, "local_totp", "secret", pid, secret)
	if err != nil {
		return nil, err
	}
	now := s.now()
	until := now.Add(totpPendingTTL)
	out, err := q(ctx).LocalTotpBegin(ctx, db.LocalTotpBeginParams{Pending: sealed, PendingUntil: until, At: now})
	if err != nil {
		return nil, internalError(err)
	}
	if err := localOutcome(out); err != nil {
		return nil, err
	}
	uri := localpw.URI(localpw.Issuer(s.baseURL), c.Login, secret)
	qr, err := localpw.QR(uri)
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + pid.String()
	st.detail = map[string]any{"expires_at": until.UTC()}
	return api.StartLocalTotp201JSONResponse{Secret: secret, Uri: uri, Qr: qr, ExpiresAt: until.UTC()}, nil
}

// pendingStep checks code against the caller's authenticator app being
// set up: the step it's for.
func (s *Server) pendingStep(ctx context.Context, pid uuid.UUID, pending, code string) (int64, error) {
	if pending == "" {
		return 0, localOutcome("no_totp")
	}
	secret, err := s.seal.Open(ctx, pending, localpw.SecretAAD(pid))
	if err != nil {
		return 0, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
	}
	step, ok := localpw.VerifyCode(secret, code, s.now(), 0)
	if !ok {
		return 0, invalid("totp_code", "isn't the authenticator app's code now: check its clock")
	}
	return step, nil
}

func (s *Server) SetLocalPassword(ctx context.Context, req api.SetLocalPasswordRequestObject) (api.SetLocalPasswordResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	c, err := s.myLocalCredentials(ctx)
	if err != nil {
		return nil, err
	}
	if err := localPasswordAllowed(c); err != nil {
		return nil, err
	}
	pid, err := uuid.Parse(principalFrom(ctx).ID)
	if err != nil {
		return nil, internalError(err)
	}
	now := s.now()
	sec, err := q(ctx).LocalMySecrets(ctx, now)
	if err != nil {
		return nil, internalError(err)
	}
	b := req.Body
	if c.Password {
		if ok, _ := localpw.Verify(localpw.Normalise(b.CurrentPassword), sec.Hash, s.argon2); !ok {
			return nil, invalid("current_password", "isn't your password")
		}
	}
	pw := localpw.Normalise(b.Password)
	if err := s.breach.Check(ctx, pw, c.Login, sec.History); err != nil {
		var r *localpw.Refusal
		if errors.As(err, &r) {
			return nil, invalid("password", r.Msg)
		}
		return nil, internalError(err)
	}
	hash := localpw.Hash(pw, s.argon2)
	arg := db.LocalSetPasswordParams{Hash: hash, History: localpw.WithHistory(hash, sec.History), Codes: [][]byte{}, At: now}
	var codes []string
	if !c.Password {
		step, err := s.pendingStep(ctx, pid, sec.Pending, b.TotpCode)
		if err != nil {
			return nil, err
		}
		arg.Step = &step
		codes, arg.Codes = localpw.NewRecoveryCodes()
	}
	out, err := q(ctx).LocalSetPassword(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	if err := localOutcome(out); err != nil {
		return nil, err
	}
	if c, err = s.myLocalCredentials(ctx); err != nil {
		return nil, err
	}
	res := localCredentialsAPI(c)
	res.NewRecoveryCodes = codes
	st := stateFrom(ctx)
	st.resource = "principal:" + pid.String()
	st.detail = map[string]any{"first": out == "first"}
	return api.SetLocalPassword200JSONResponse(res), nil
}

func (s *Server) ConfirmLocalTotp(ctx context.Context, req api.ConfirmLocalTotpRequestObject) (api.ConfirmLocalTotpResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	c, err := s.myLocalCredentials(ctx)
	if err != nil {
		return nil, err
	}
	if err := localPasswordAllowed(c); err != nil {
		return nil, err
	}
	if !c.Password {
		return nil, localOutcome("no_password")
	}
	pid, err := uuid.Parse(principalFrom(ctx).ID)
	if err != nil {
		return nil, internalError(err)
	}
	now := s.now()
	sec, err := q(ctx).LocalMySecrets(ctx, now)
	if err != nil {
		return nil, internalError(err)
	}
	step, err := s.pendingStep(ctx, pid, sec.Pending, req.Body.TotpCode)
	if err != nil {
		return nil, err
	}
	out, err := q(ctx).LocalConfirmTotp(ctx, db.LocalConfirmTotpParams{Step: step, At: now})
	if err != nil {
		return nil, internalError(err)
	}
	if err := localOutcome(out); err != nil {
		return nil, err
	}
	if c, err = s.myLocalCredentials(ctx); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + pid.String()
	return api.ConfirmLocalTotp200JSONResponse(localCredentialsAPI(c)), nil
}

func (s *Server) CreateLocalRecoveryCodes(ctx context.Context, _ api.CreateLocalRecoveryCodesRequestObject) (api.CreateLocalRecoveryCodesResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	codes, hashes := localpw.NewRecoveryCodes()
	out, err := q(ctx).LocalSetRecoveryCodes(ctx, db.LocalSetRecoveryCodesParams{Codes: hashes, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if err := localOutcome(out); err != nil {
		return nil, err
	}
	c, err := s.myLocalCredentials(ctx)
	if err != nil {
		return nil, err
	}
	res := localCredentialsAPI(c)
	res.NewRecoveryCodes = codes
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	return api.CreateLocalRecoveryCodes201JSONResponse(res), nil
}

func (s *Server) DeleteLocalPassword(ctx context.Context, _ api.DeleteLocalPasswordRequestObject) (api.DeleteLocalPasswordResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	out, err := q(ctx).LocalDeletePassword(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	if out == "no_password" {
		return nil, notFound()
	}
	if err := localOutcome(out); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	return api.DeleteLocalPassword204Response{}, nil
}

// localPasswordSignsIn says whether the caller, a local account, can sign
// in with a password: it has one with TOTP, isn't an owner, and its
// enterprise takes them. Its last passkey may go then (DeleteUserPasskey).
func localPasswordSignsIn(c db.LocalMyCredentialsRow) bool {
	return c.Local && c.Password && c.Totp && !c.Owner && c.Credentials == "passkey_or_password"
}
