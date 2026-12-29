package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/passkey"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Passkeys as a second factor for admins
// (docs/design/passkey-admin-approval.md). An operation marked x-passkey
// answers a session 403 passkey_required with a check: a WebAuthn
// challenge bound to the session, the operation and the request's digest.
// The SPA answers it (answerPasskeyCheck) and repeats the request with
// Passkey-Check. With the enterprise's two-person rule, a two-person
// operation's answered check waits for a second admin's approval.

const (
	passkeyChallengeTTL = 5 * time.Minute // to answer a check, or finish a registration
	passkeyAnsweredTTL  = 5 * time.Minute // to use an answered check
	passkeyPendingTTL   = time.Hour       // for a second admin to decide
	maxPasskeys         = 10
	passkeyEnrolPath    = "/settings/passkeys"
)

// passkeyAlways are operations that need a passkey answered, whatever the
// policy and its grace: approving another's request and resetting
// someone's passkeys are done "with your own passkey".
var passkeyAlways = map[string]bool{"approvePasskeyApproval": true, "resetMemberPasskeys": true}

// passkeyServicePerson are requests of x-passkey-service operations that
// still need a person's passkey from a service account: an invitation to
// be an owner makes someone who may sign in past the IdP and do anything.
var passkeyServicePerson = map[string]func(req any) bool{
	"inviteLocalAccount": func(req any) bool {
		switch r := req.(type) {
		case api.InviteLocalAccountRequestObject:
			return r.Body == nil || r.Body.Owner
		case *api.InviteLocalAccountRequestObject:
			return r == nil || r.Body == nil || r.Body.Owner
		}
		return true
	},
}

// passkeyEnrolling is the operation that adds a passkey: someone with none
// may always make it.
const passkeyEnrolling = "createUserPasskey"

// passkeyRequest is what the gate needs of the request, put in its context
// by authorize, and what it found (used), for the audit record.
type passkeyRequest struct {
	r            *http.Request
	req          any
	meta         specmeta.Operation
	resourceKind string
	resourceID   *uuid.UUID
	used         *passkeyUsed
	// exempt says why a token was let through where the enterprise
	// requires passkeys: "service_account" (passkeyServiceExempt).
	exempt string
}

type passkeyUsed struct {
	check, passkey   uuid.UUID
	twoPerson        bool
	approvedBy, byID string
}

type passkeyReqKey struct{}

func passkeyRequestFrom(ctx context.Context) *passkeyRequest {
	pr, _ := ctx.Value(passkeyReqKey{}).(*passkeyRequest)
	return pr
}

// withPasskeyRequest is authorize's: the request, for the gate here or a
// handler's requirePasskey.
func withPasskeyRequest(ctx context.Context, r *http.Request, req any, meta specmeta.Operation) context.Context {
	pr := &passkeyRequest{r: r, req: req, meta: meta}
	switch meta.Resource {
	case "enterprise":
		if p := principalFrom(ctx); p != nil {
			id, err := uuid.Parse(p.Enterprise)
			if err == nil {
				pr.resourceKind, pr.resourceID = "enterprise", &id
			}
		}
	case "org":
		if id, ok := ctx.Value(orgIDKey).(uuid.UUID); ok {
			pr.resourceKind, pr.resourceID = "org", &id
		}
	}
	return context.WithValue(ctx, passkeyReqKey{}, pr)
}

// requirePasskey is the gate for a handler whose operation is sensitive
// only sometimes (setOrgMember giving the owner role). Call it before
// writing anything.
func (s *Server) requirePasskey(ctx context.Context, mode string) error {
	pr := passkeyRequestFrom(ctx)
	if pr == nil {
		return internalError(errors.New("passkey: no request in the context"))
	}
	return s.passkeyGate(ctx, pr, mode)
}

// passkeyPeek says whether the request carries a passkey check answered
// (or approved) for this very request, by this session, still usable,
// without taking it: authorize asks it before sec-stepup's step-up, which
// a passkey check satisfies for a risky operation (§7). The gate takes
// the check afterwards, in the request's transaction.
func (s *Server) passkeyPeek(ctx context.Context, pr *passkeyRequest) (bool, error) {
	if pr == nil || pr.meta.Passkey == "" {
		return false, nil
	}
	cred := credentialFrom(ctx)
	h := strings.TrimSpace(pr.r.Header.Get("Passkey-Check"))
	if cred == nil || cred.Kind != "session" || h == "" {
		return false, nil
	}
	id, err := uuid.Parse(h)
	if err != nil {
		return false, nil
	}
	c, err := q(ctx).GetPasskeyCheck(ctx, id)
	if store.NotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, internalError(err)
	}
	digest, _ := requestDigest(pr.meta.ID, pr.r, pr.req)
	ok := c.CredentialID.String() == cred.ID && c.Kind == "check" && c.Operation == pr.meta.ID && c.RequestDigest == digest &&
		(c.State == "answered" || c.State == "approved") && c.ExpiresAt.After(s.now())
	return ok, nil
}

// passkeyGate is the check (docs/design/passkey-admin-approval.md §2).
func (s *Server) passkeyGate(ctx context.Context, pr *passkeyRequest, mode string) error {
	if mode == "" || pr.used != nil {
		return nil
	}
	p, cred := principalFrom(ctx), credentialFrom(ctx)
	if p == nil {
		return nil
	}
	op := pr.meta.ID
	st, err := q(ctx).PasskeyState(ctx)
	if err != nil {
		return internalError(err)
	}
	required := st.Mode == "required"
	if cred == nil || cred.Kind != "session" {
		if required {
			ok, err := s.passkeyServiceExempt(ctx, pr, p)
			if err != nil {
				return err
			}
			if ok {
				pr.exempt = "service_account"
				return nil
			}
			metrics.SecurityRefused("passkey")
			return passkeyProblem(op, "The enterprise requires a passkey for this, so it can't be done with a token: do it in the browser.", nil)
		}
		return nil
	}
	twoPerson := mode == "two-person" && st.TwoPerson
	digest, body := requestDigest(op, pr.r, pr.req)
	detail := ""
	if h := pr.r.Header.Get("Passkey-Check"); h != "" {
		used, err := s.takePasskeyCheck(ctx, h, op, digest)
		if err != nil {
			return err
		}
		if used != nil {
			pr.used = used
			return nil
		}
		detail = "That passkey check has expired, was used, or was for another request. "
	}
	if st.Passkeys == 0 {
		switch {
		case op == passkeyEnrolling:
			return nil
		case twoPerson || passkeyAlways[op]:
		case !required:
			return nil
		case s.now().Before(st.RequiredSince.Add(time.Duration(st.GraceDays) * 24 * time.Hour)):
			return nil
		}
		metrics.SecurityRefused("passkey")
		return passkeyProblem(op, "This needs your passkey, and you have none: add one in your settings, then try again.",
			&api.PasskeyChallenge{Enrol: passkeyEnrolPath})
	}
	// A fresh step-up counts as a passkey check on or-step-up operations:
	// a sign-in at the IdP within the enterprise's step-up max age
	// (sec-stepup's Credential.AuthenticatedAt), not a session marked for
	// step-up.
	if mode == "or-step-up" && !cred.StepUpPending && !cred.AuthenticatedAt.IsZero() && s.now().Sub(cred.AuthenticatedAt) <= cred.StepUpMaxAge {
		return nil
	}
	ch, err := s.issuePasskeyCheck(ctx, pr, op, digest, body, twoPerson)
	if err != nil {
		return err
	}
	metrics.SecurityRefused("passkey")
	what := "This is a sensitive action: confirm it with your passkey."
	if twoPerson {
		what = "This is a sensitive action: confirm it with your passkey, and another admin must approve it too."
	}
	prob := passkeyProblem(op, detail+what, ch)
	// or-step-up: signing in again at the IdP would do too, so the
	// dialog can offer either.
	if mode == "or-step-up" && cred.Provider != "" {
		prob.SignIn = "/login/" + cred.Provider + "/step-up"
	}
	return prob
}

// passkeyServiceExempt says whether a token may make this request although
// the enterprise requires passkeys (passkey-admin-approval.md, Service
// accounts): the operation says x-passkey-service: allow, the request
// isn't one that still needs a person (passkeyServicePerson), and the
// caller is a service account, an enterprise's own bot (kind bot, no org),
// such as forge-operator's. It also covers the operation's two-person
// check: a bot has no passkey to answer one with, nor a second admin.
func (s *Server) passkeyServiceExempt(ctx context.Context, pr *passkeyRequest, p *Principal) (bool, error) {
	if pr.meta.PasskeyService != "allow" || p.Kind != "bot" || p.Impersonation != nil {
		return false, nil
	}
	if person := passkeyServicePerson[pr.meta.ID]; person != nil && person(pr.req) {
		return false, nil
	}
	ok, err := q(ctx).ServiceAccount(ctx)
	if err != nil {
		return false, internalError(err)
	}
	return ok, nil
}

func passkeyProblem(op, detail string, ch *api.PasskeyChallenge) *Problem {
	p := problem(http.StatusForbidden, "passkey_required", detail)
	if ch == nil {
		ch = &api.PasskeyChallenge{}
	}
	ch.Operation = op
	p.Passkey = ch
	return p
}

// takePasskeyCheck takes check h for this request, in the request's
// transaction (a request that fails later leaves it unused). nil, nil: no
// usable check, ask again. A two-person check not yet approved is refused
// as such.
func (s *Server) takePasskeyCheck(ctx context.Context, h, op, digest string) (*passkeyUsed, error) {
	id, err := uuid.Parse(strings.TrimSpace(h))
	if err != nil {
		return nil, nil
	}
	now := s.now()
	row, err := q(ctx).UsePasskeyCheck(ctx, db.UsePasskeyCheckParams{At: now, ID: id, Kind: "check", Operation: op, RequestDigest: digest})
	if store.NotFound(err) {
		c, gerr := q(ctx).GetPasskeyCheck(ctx, id)
		if gerr == nil && c.TwoPerson && c.Operation == op && c.RequestDigest == digest && c.ExpiresAt.After(now) {
			switch c.State {
			case "pending":
				p := problem(http.StatusForbidden, "passkey_approval_pending", "Another admin must approve this before it can be done.")
				p.Passkey = &api.PasskeyChallenge{Operation: op, CheckId: id, TwoPerson: true, ExpiresAt: c.ExpiresAt}
				return nil, p
			case "rejected":
				msg := "Another admin rejected this request."
				if c.Reason != "" {
					msg += " Their reason: " + c.Reason
				}
				return nil, problem(http.StatusForbidden, "passkey_approval_rejected", msg)
			}
		}
		return nil, nil
	}
	if err != nil {
		return nil, internalError(err)
	}
	u := &passkeyUsed{check: row.ID, twoPerson: row.TwoPerson}
	if row.PasskeyID != nil {
		u.passkey = *row.PasskeyID
	}
	if row.TwoPerson {
		d, err := q(ctx).PasskeyDecider(ctx, row.ID)
		if err != nil {
			return nil, internalError(err)
		}
		u.approvedBy = d.Login
		if d.ID != nil {
			u.byID = d.ID.String()
		}
	}
	return u, nil
}

// apart runs f in a transaction of its own as the request's caller, so
// what it writes outlives a refusal (a check the 403 hands out, the audit
// record of a wrong answer).
func (s *Server) apart(ctx context.Context, f func(ctx context.Context) error) error {
	t := txFrom(ctx)
	tx, qs, err := s.store.Tx(ctx, t.caller, false)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := f(context.WithValue(ctx, txKey, &reqTx{tx: tx, q: qs, caller: t.caller})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// issuePasskeyCheck writes a check for the request and gives its
// challenge.
func (s *Server) issuePasskeyCheck(ctx context.Context, pr *passkeyRequest, op, digest string, body map[string]any, twoPerson bool) (*api.PasskeyChallenge, error) {
	wa, err := s.webAuthn()
	if err != nil {
		return nil, internalError(err)
	}
	user, _, err := s.passkeyUser(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	assertion, sd, err := wa.BeginLogin(user, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, internalError(err)
	}
	opts, err := jsonMap(assertion)
	if err != nil {
		return nil, internalError(err)
	}
	sdj, err := json.Marshal(sd)
	if err != nil {
		return nil, internalError(err)
	}
	now := s.now()
	arg := db.CreatePasskeyCheckParams{Kind: "check", Operation: op, Method: pr.r.Method, Path: pr.r.URL.Path, RequestDigest: digest,
		SessionData: sdj, TwoPerson: twoPerson, At: now, ExpiresAt: now.Add(passkeyChallengeTTL)}
	if twoPerson {
		b, err := json.Marshal(maskSecrets(body))
		if err != nil {
			return nil, internalError(err)
		}
		arg.Body, arg.Permission, arg.ResourceKind, arg.ResourceID = b, pr.meta.Permission, pr.resourceKind, pr.resourceID
	}
	var id uuid.UUID
	err = s.apart(ctx, func(ctx context.Context) error {
		id, err = q(ctx).CreatePasskeyCheck(ctx, arg)
		return err
	})
	if err != nil {
		return nil, internalError(err)
	}
	return &api.PasskeyChallenge{CheckId: id, Options: opts, ExpiresAt: arg.ExpiresAt, TwoPerson: twoPerson}, nil
}

// maskSecrets is a request's body as an approver sees it.
func maskSecrets(v map[string]any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(v))
	for k, x := range v {
		lk := strings.ToLower(k)
		if strings.Contains(lk, "secret") || strings.Contains(lk, "password") || strings.Contains(lk, "private") || strings.Contains(lk, "token") {
			if s, ok := x.(string); ok && s != "" {
				out[k] = "********"
				continue
			}
		}
		switch y := x.(type) {
		case map[string]any:
			out[k] = maskSecrets(y)
		default:
			out[k] = x
		}
	}
	return out
}

func jsonMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

// --- the relying party ---

func (s *Server) webAuthn() (*webauthn.WebAuthn, error) {
	s.passkeyRP.once.Do(func() {
		s.passkeyRP.wa, s.passkeyRP.err = passkey.RelyingParty(s.baseURL)
	})
	return s.passkeyRP.wa, s.passkeyRP.err
}

// passkeyRP is the server's relying party, made once from its base URL.
type passkeyRP struct {
	once sync.Once
	wa   *webauthn.WebAuthn
	err  error
}

// passkeyUser is the caller as go-webauthn sees them, with their passkeys.
type passkeyUser struct {
	id    uuid.UUID
	login string
	creds []webauthn.Credential
}

func (u *passkeyUser) WebAuthnID() []byte                         { return u.id[:] }
func (u *passkeyUser) WebAuthnName() string                       { return u.login }
func (u *passkeyUser) WebAuthnDisplayName() string                { return u.login }
func (u *passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (s *Server) passkeyUser(ctx context.Context) (*passkeyUser, []db.MyPasskeysRow, error) {
	p := principalFrom(ctx)
	keys, err := q(ctx).MyPasskeys(ctx)
	if err != nil {
		return nil, nil, err
	}
	u := &passkeyUser{id: uuid.MustParse(p.ID), login: p.Login}
	for _, k := range keys {
		var c webauthn.Credential
		if err := json.Unmarshal(k.Record, &c); err != nil {
			return nil, nil, fmt.Errorf("passkey %s: %w", k.ID, err)
		}
		u.creds = append(u.creds, c)
	}
	return u, keys, nil
}

// sessionOnly refuses what isn't a person's browser session: passkeys are
// a browser's.
func sessionOnly(ctx context.Context) error {
	p, cred := principalFrom(ctx), credentialFrom(ctx)
	if p == nil || cred == nil || cred.Kind != "session" || p.Kind != "user" {
		return problem(http.StatusForbidden, "session_required", "Passkeys are a person's, in the browser.")
	}
	return nil
}

// --- your passkeys ---

func passkeyAPI(k db.MyPasskeysRow) api.Passkey {
	out := api.Passkey{Id: k.ID, Name: k.Name, Synced: k.Synced, CreatedAt: k.CreatedAt.UTC()}
	if k.LastUsedAt != nil {
		out.LastUsedAt = k.LastUsedAt.UTC()
	}
	return out
}

func (s *Server) ListUserPasskeys(ctx context.Context, _ api.ListUserPasskeysRequestObject) (api.ListUserPasskeysResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	keys, err := q(ctx).MyPasskeys(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	st, err := q(ctx).PasskeyState(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.PasskeyList{Items: []api.Passkey{}, Required: st.Mode == "required", Admin: st.Admin}
	for _, k := range keys {
		out.Items = append(out.Items, passkeyAPI(k))
	}
	if out.Required && st.Admin && len(keys) == 0 {
		out.EnrolBy = st.RequiredSince.Add(time.Duration(st.GraceDays) * 24 * time.Hour).UTC()
	}
	return api.ListUserPasskeys200JSONResponse(out), nil
}

func (s *Server) StartPasskeyRegistration(ctx context.Context, _ api.StartPasskeyRegistrationRequestObject) (api.StartPasskeyRegistrationResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	wa, err := s.webAuthn()
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "passkeys_unavailable", "Passkeys need the server's base URL set.")
	}
	user, keys, err := s.passkeyUser(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	if len(keys) >= maxPasskeys {
		return nil, problem(http.StatusConflict, "too_many", fmt.Sprintf("You have %d passkeys, the most there may be: remove one first.", maxPasskeys))
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(user.creds))
	for _, c := range user.creds {
		exclude = append(exclude, c.Descriptor())
	}
	// A local account signs in with its passkeys (local-accounts.md §2):
	// they must be discoverable, so that the browser can offer them.
	local, err := q(ctx).LocalMe(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	sel := protocol.AuthenticatorSelection{ResidentKey: protocol.ResidentKeyRequirementPreferred, UserVerification: protocol.VerificationRequired}
	if local {
		sel.ResidentKey, sel.RequireResidentKey = protocol.ResidentKeyRequirementRequired, protocol.ResidentKeyRequired()
	}
	creation, sd, err := wa.BeginRegistration(user,
		webauthn.WithExclusions(exclude),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithAuthenticatorSelection(sel))
	if err != nil {
		return nil, internalError(err)
	}
	opts, err := jsonMap(creation)
	if err != nil {
		return nil, internalError(err)
	}
	sdj, err := json.Marshal(sd)
	if err != nil {
		return nil, internalError(err)
	}
	now := s.now()
	id, err := q(ctx).CreatePasskeyCheck(ctx, db.CreatePasskeyCheckParams{Kind: "register", Operation: passkeyEnrolling,
		SessionData: sdj, At: now, ExpiresAt: now.Add(passkeyChallengeTTL)})
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	return api.StartPasskeyRegistration201JSONResponse(api.PasskeyRegistration{Id: id, Options: opts, ExpiresAt: now.Add(passkeyChallengeTTL)}), nil
}

func (s *Server) CreateUserPasskey(ctx context.Context, req api.CreateUserPasskeyRequestObject) (api.CreateUserPasskeyResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	b := req.Body
	name := strings.TrimSpace(b.Name)
	if name == "" {
		name = "Passkey"
	}
	if n := len([]rune(name)); n > 64 {
		return nil, invalid("name", "1 to 64 characters")
	}
	wa, err := s.webAuthn()
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "passkeys_unavailable", "Passkeys need the server's base URL set.")
	}
	user, keys, err := s.passkeyUser(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	if len(keys) >= maxPasskeys {
		return nil, problem(http.StatusConflict, "too_many", fmt.Sprintf("You have %d passkeys, the most there may be: remove one first.", maxPasskeys))
	}
	now := s.now()
	sdj, err := q(ctx).UsePasskeyRegistration(ctx, db.UsePasskeyRegistrationParams{At: now, ID: b.RegistrationId})
	if store.NotFound(err) {
		return nil, problem(http.StatusConflict, "registration_expired", "That registration has expired or was used: start again.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	var sd webauthn.SessionData
	if err := json.Unmarshal(sdj, &sd); err != nil {
		return nil, internalError(err)
	}
	raw, err := json.Marshal(b.Credential)
	if err != nil {
		return nil, internalError(err)
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(raw)
	if err != nil {
		return nil, invalid("credential", "a PublicKeyCredential, as JSON: "+webauthnReason(err))
	}
	c, err := wa.CreateCredential(user, sd, parsed)
	if err != nil {
		return nil, invalid("credential", "it didn't verify: "+webauthnReason(err))
	}
	if !c.Flags.UserVerified {
		return nil, invalid("credential", "the authenticator didn't verify you (a PIN or biometric)")
	}
	rec, err := json.Marshal(c)
	if err != nil {
		return nil, internalError(err)
	}
	k, err := q(ctx).CreatePasskey(ctx, db.CreatePasskeyParams{Name: name, CredentialID: c.ID, Record: rec, Synced: c.Flags.BackupEligible, At: now})
	if store.IsCode(err, "23505") {
		return nil, problem(http.StatusConflict, "exists", "That passkey is registered already.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).PasskeyNotice(ctx, db.PasskeyNoticeParams{Event: "registered", At: now}); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"passkey": k.ID, "name": k.Name, "synced": k.Synced, "aaguid": uuidOf(c.Authenticator.AAGUID)}
	return api.CreateUserPasskey201JSONResponse(passkeyAPI(db.MyPasskeysRow(k))), nil
}

// uuidOf is an AAGUID as a uuid, or "" for none.
func uuidOf(b []byte) string {
	if id, err := uuid.FromBytes(b); err == nil && id != uuid.Nil {
		return id.String()
	}
	return ""
}

// webauthnReason is what a ceremony's error says, without its wrapping.
func webauthnReason(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.Details != "" {
		return pe.Details
	}
	return err.Error()
}

func (s *Server) UpdateUserPasskey(ctx context.Context, req api.UpdateUserPasskeyRequestObject) (api.UpdateUserPasskeyResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	if req.Body.Name == nil {
		return nil, invalid("name", "required")
	}
	name := strings.TrimSpace(*req.Body.Name)
	if n := len([]rune(name)); n < 1 || n > 64 {
		return nil, invalid("name", "1 to 64 characters")
	}
	k, err := q(ctx).RenamePasskey(ctx, db.RenamePasskeyParams{Name: name, ID: req.PasskeyId})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"passkey": k.ID, "name": k.Name}
	return api.UpdateUserPasskey200JSONResponse(passkeyAPI(db.MyPasskeysRow(k))), nil
}

func (s *Server) DeleteUserPasskey(ctx context.Context, req api.DeleteUserPasskeyRequestObject) (api.DeleteUserPasskeyResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	st, err := q(ctx).PasskeyState(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	if st.Mode == "required" && st.Admin && st.Passkeys <= 1 {
		return nil, problem(http.StatusConflict, "last_passkey",
			"The enterprise requires a passkey of you, so you can't remove your last one: add another first, or ask an owner to reset yours.")
	}
	// A local account signs in with its passkeys: its last one stays,
	// unless it signs in with a password and TOTP too.
	if st.Passkeys <= 1 {
		c, err := q(ctx).LocalMyCredentials(ctx, s.now())
		if err != nil {
			return nil, internalError(err)
		}
		if c.Local && !localPasswordSignsIn(c) {
			return nil, problem(http.StatusConflict, "last_passkey",
				"You sign in to Hagane with your passkeys, so you can't remove your last one: add another first, or a password with an authenticator app.")
		}
	}
	n, err := q(ctx).DeletePasskey(ctx, req.PasskeyId)
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, notFound()
	}
	if err := q(ctx).PasskeyNotice(ctx, db.PasskeyNoticeParams{Event: "removed", At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	rs := stateFrom(ctx)
	rs.resource = "principal:" + principalFrom(ctx).ID
	rs.detail = map[string]any{"passkey": req.PasskeyId}
	return api.DeleteUserPasskey204Response{}, nil
}

// --- checks ---

func (s *Server) passkeyCheckAPI(ctx context.Context, c db.GetPasskeyCheckRow) (api.PasskeyCheck, error) {
	out := api.PasskeyCheck{Id: c.ID, Operation: c.Operation, Method: c.Method, Path: c.Path, State: api.PasskeyCheckState(c.State),
		TwoPerson: c.TwoPerson, ExpiresAt: c.ExpiresAt.UTC(), Reason: c.Reason}
	if c.State != "used" && c.State != "rejected" && !c.ExpiresAt.After(s.now()) {
		out.State = api.PasskeyCheckState("expired")
	}
	if c.DecidedAt != nil {
		d, err := q(ctx).PasskeyDecider(ctx, c.ID)
		if err != nil {
			return out, internalError(err)
		}
		out.DecidedBy = d.Login
	}
	return out, nil
}

func (s *Server) GetPasskeyCheck(ctx context.Context, req api.GetPasskeyCheckRequestObject) (api.GetPasskeyCheckResponseObject, error) {
	c, err := q(ctx).GetPasskeyCheck(ctx, req.CheckId)
	if store.NotFound(err) || (err == nil && c.Kind != "check") {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	out, err := s.passkeyCheckAPI(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.GetPasskeyCheck200JSONResponse(out), nil
}

func (s *Server) AnswerPasskeyCheck(ctx context.Context, req api.AnswerPasskeyCheckRequestObject) (api.AnswerPasskeyCheckResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	cred := credentialFrom(ctx)
	c, err := q(ctx).GetPasskeyCheck(ctx, req.CheckId)
	if store.NotFound(err) || (err == nil && (c.Kind != "check" || c.CredentialID.String() != cred.ID)) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	now := s.now()
	if c.State != "open" {
		return nil, problem(http.StatusConflict, "answered", "That check was answered already.")
	}
	if !c.ExpiresAt.After(now) {
		return nil, problem(http.StatusConflict, "expired", "That check has expired: try the action again.")
	}
	keyID, rec, why := s.verifyPasskey(ctx, c.SessionData, req.Body.Credential)
	if why != "" {
		// Recorded apart: the refusal rolls the request back.
		err := s.apart(ctx, func(ctx context.Context) error {
			return s.record(ctx, AuditRecord{Event: "passkey.check.failed", Operation: "answerPasskeyCheck",
				Resource: "passkey_check:" + c.ID.String(), Detail: map[string]any{"operation": c.Operation, "reason": why}}, "")
		})
		if err != nil {
			return nil, internalError(err)
		}
		metrics.SecurityRefused("passkey_failed")
		return nil, invalid("credential", "the passkey didn't verify: "+why)
	}
	state, expires := "answered", now.Add(passkeyAnsweredTTL)
	if c.TwoPerson {
		state, expires = "pending", now.Add(passkeyPendingTTL)
	}
	n, err := q(ctx).AnswerPasskeyCheck(ctx, db.AnswerPasskeyCheckParams{State: state, At: now, PasskeyID: &keyID, ExpiresAt: expires, ID: c.ID})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusConflict, "answered", "That check was answered already, or has expired.")
	}
	if err := q(ctx).UsePasskey(ctx, db.UsePasskeyParams{Record: rec, At: now, ID: keyID}); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "passkey_check:" + c.ID.String()
	st.detail = map[string]any{"operation": c.Operation, "passkey": keyID, "two_person": c.TwoPerson}
	c.State, c.ExpiresAt = state, expires
	out, err := s.passkeyCheckAPI(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.AnswerPasskeyCheck200JSONResponse(out), nil
}

// verifyPasskey checks an assertion against a check's session data and the
// caller's passkeys: which passkey answered and its record now, or why not.
func (s *Server) verifyPasskey(ctx context.Context, sdj []byte, answer map[string]any) (uuid.UUID, []byte, string) {
	wa, err := s.webAuthn()
	if err != nil {
		return uuid.Nil, nil, err.Error()
	}
	var sd webauthn.SessionData
	if err := json.Unmarshal(sdj, &sd); err != nil {
		return uuid.Nil, nil, "the check is unreadable"
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return uuid.Nil, nil, "the answer is unreadable"
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(raw)
	if err != nil {
		return uuid.Nil, nil, webauthnReason(err)
	}
	user, keys, err := s.passkeyUser(ctx)
	if err != nil {
		return uuid.Nil, nil, "your passkeys are unreadable"
	}
	c, err := wa.ValidateLogin(user, sd, parsed)
	if err != nil {
		return uuid.Nil, nil, webauthnReason(err)
	}
	if !c.Flags.UserVerified {
		return uuid.Nil, nil, "the authenticator didn't verify you (a PIN or biometric)"
	}
	if c.Authenticator.CloneWarning {
		return uuid.Nil, nil, "its signature counter went backwards: it may have been copied"
	}
	for _, k := range keys {
		if string(k.CredentialID) == string(c.ID) {
			rec, err := json.Marshal(c)
			if err != nil {
				return uuid.Nil, nil, err.Error()
			}
			return k.ID, rec, ""
		}
	}
	return uuid.Nil, nil, "not one of your passkeys"
}

// --- the two-person rule ---

func (s *Server) ListPasskeyApprovals(ctx context.Context, _ api.ListPasskeyApprovalsRequestObject) (api.ListPasskeyApprovalsResponseObject, error) {
	rows, err := q(ctx).PasskeyApprovals(ctx, s.now())
	if err != nil {
		return nil, internalError(err)
	}
	out := api.PasskeyApprovalPage{Items: []api.PasskeyApproval{}}
	for _, r := range rows {
		a := api.PasskeyApproval{Id: r.ID, Requester: r.Login, Operation: r.Operation, Method: r.Method, Path: r.Path,
			Body: map[string]any{}, RequestedAt: r.AnsweredAt.UTC(), ExpiresAt: r.ExpiresAt.UTC()}
		_ = json.Unmarshal(r.Body, &a.Body)
		if a.Body == nil {
			a.Body = map[string]any{}
		}
		out.Items = append(out.Items, a)
	}
	return api.ListPasskeyApprovals200JSONResponse(out), nil
}

func (s *Server) ApprovePasskeyApproval(ctx context.Context, req api.ApprovePasskeyApprovalRequestObject) (api.ApprovePasskeyApprovalResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	used := passkeyRequestFrom(ctx).used
	if used == nil {
		return nil, passkeyProblem("approvePasskeyApproval", "Approve with your own passkey.", &api.PasskeyChallenge{Enrol: passkeyEnrolPath})
	}
	reason := ""
	if req.Body != nil {
		reason = strings.TrimSpace(req.Body.Reason)
	}
	who, err := q(ctx).DecidePasskeyCheck(ctx, db.DecidePasskeyCheckParams{ID: req.CheckId, Approve: true, PasskeyID: &used.passkey, Reason: reason, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if who == "" {
		return nil, notFound()
	}
	st := stateFrom(ctx)
	st.resource = "passkey_check:" + req.CheckId.String()
	st.detail = map[string]any{"requester": who}
	return api.ApprovePasskeyApproval204Response{}, nil
}

func (s *Server) RejectPasskeyApproval(ctx context.Context, req api.RejectPasskeyApprovalRequestObject) (api.RejectPasskeyApprovalResponseObject, error) {
	if err := sessionOnly(ctx); err != nil {
		return nil, err
	}
	reason := ""
	if req.Body != nil {
		reason = strings.TrimSpace(req.Body.Reason)
	}
	who, err := q(ctx).DecidePasskeyCheck(ctx, db.DecidePasskeyCheckParams{ID: req.CheckId, Approve: false, Reason: reason, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if who == "" {
		return nil, notFound()
	}
	st := stateFrom(ctx)
	st.resource = "passkey_check:" + req.CheckId.String()
	st.detail = map[string]any{"requester": who, "reason": reason}
	return api.RejectPasskeyApproval204Response{}, nil
}

// --- the enterprise's policy, and recovery ---

func passkeyPolicyAPI(p db.PasskeyPolicyRow) api.PasskeyPolicy {
	out := api.PasskeyPolicy{Mode: api.PasskeyPolicyMode(p.Mode), GraceDays: int(p.GraceDays), TwoPerson: p.TwoPerson}
	if p.RequiredSince != nil {
		out.RequiredSince = p.RequiredSince.UTC()
		out.EnrolBy = p.RequiredSince.Add(time.Duration(p.GraceDays) * 24 * time.Hour).UTC()
	}
	if p.UpdatedAt != nil {
		out.UpdatedAt = p.UpdatedAt.UTC()
	}
	return out
}

func (s *Server) GetPasskeyPolicy(ctx context.Context, req api.GetPasskeyPolicyRequestObject) (api.GetPasskeyPolicyResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	p, err := q(ctx).PasskeyPolicy(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetPasskeyPolicy200JSONResponse(passkeyPolicyAPI(p)), nil
}

func (s *Server) UpdatePasskeyPolicy(ctx context.Context, req api.UpdatePasskeyPolicyRequestObject) (api.UpdatePasskeyPolicyResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	was, err := q(ctx).PasskeyPolicy(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	arg := db.SetPasskeyPolicyParams{EnterpriseID: eid, Mode: was.Mode, GraceDays: was.GraceDays, TwoPerson: was.TwoPerson, At: s.now()}
	b := req.Body
	if b.Mode != nil {
		if *b.Mode != api.PasskeyPolicyMode("off") && *b.Mode != api.PasskeyPolicyMode("required") {
			return nil, invalid("mode", "off or required")
		}
		arg.Mode = string(*b.Mode)
	}
	if b.GraceDays != nil {
		if *b.GraceDays < 0 || *b.GraceDays > 90 {
			return nil, invalid("grace_days", "0 to 90")
		}
		arg.GraceDays = int32(*b.GraceDays)
	}
	if b.TwoPerson != nil {
		arg.TwoPerson = *b.TwoPerson
	}
	if arg.TwoPerson && arg.Mode != "required" {
		return nil, invalid("two_person", "needs mode required: the second admin approves with a passkey")
	}
	row, err := q(ctx).SetPasskeyPolicy(ctx, arg)
	if store.IsCode(err, "42501") {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change its passkey policy.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "enterprise:" + eid.String()
	st.detail = map[string]any{"mode": row.Mode, "grace_days": row.GraceDays, "two_person": row.TwoPerson,
		"was": map[string]any{"mode": was.Mode, "grace_days": was.GraceDays, "two_person": was.TwoPerson}}
	return api.UpdatePasskeyPolicy200JSONResponse(passkeyPolicyAPI(db.PasskeyPolicyRow{Mode: row.Mode, GraceDays: row.GraceDays,
		TwoPerson: row.TwoPerson, RequiredSince: row.RequiredSince, UpdatedAt: &row.UpdatedAt})), nil
}

func (s *Server) ListPasskeyEnrolment(ctx context.Context, req api.ListPasskeyEnrolmentRequestObject) (api.ListPasskeyEnrolmentResponseObject, error) {
	rows, err := q(ctx).PasskeyEnrolment(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.PasskeyEnrolmentPage{Items: []api.PasskeyEnrolment{}}
	for _, r := range rows {
		e := api.PasskeyEnrolment{Login: r.Login, EnterpriseOwner: r.EnterpriseOwner, OrgOwner: int(r.OrgOwner), Passkeys: int(r.Passkeys)}
		if isSet(r.LastUsedAt) {
			e.LastUsedAt = r.LastUsedAt.UTC()
		}
		out.Items = append(out.Items, e)
	}
	return api.ListPasskeyEnrolment200JSONResponse(out), nil
}

func (s *Server) ListMemberPasskeys(ctx context.Context, req api.ListMemberPasskeysRequestObject) (api.ListMemberPasskeysResponseObject, error) {
	rows, err := q(ctx).MemberPasskeys(ctx, req.Login)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.PasskeyList{Items: []api.Passkey{}}
	for _, r := range rows {
		k := api.Passkey{Id: r.ID, Name: r.Name, Synced: r.Synced, CreatedAt: r.CreatedAt.UTC()}
		if isSet(r.LastUsedAt) {
			k.LastUsedAt = r.LastUsedAt.UTC()
		}
		out.Items = append(out.Items, k)
	}
	return api.ListMemberPasskeys200JSONResponse(out), nil
}

func (s *Server) ResetMemberPasskeys(ctx context.Context, req api.ResetMemberPasskeysRequestObject) (api.ResetMemberPasskeysResponseObject, error) {
	if passkeyRequestFrom(ctx).used == nil {
		return nil, passkeyProblem("resetMemberPasskeys", "Reset someone's passkeys with your own passkey.", &api.PasskeyChallenge{Enrol: passkeyEnrolPath})
	}
	if p := principalFrom(ctx); strings.EqualFold(p.Login, req.Login) {
		return nil, problem(http.StatusConflict, "yourself", "Not your own: remove yours in your settings, or ask another owner.")
	}
	rows, err := q(ctx).ResetPasskeys(ctx, db.ResetPasskeysParams{Login: req.Login, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 {
		return nil, notFound()
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + rows[0].PrincipalID.String()
	st.detail = map[string]any{"login": req.Login, "removed": rows[0].Removed}
	return api.ResetMemberPasskeys200JSONResponse(api.PasskeyReset{Removed: int(rows[0].Removed)}), nil
}
