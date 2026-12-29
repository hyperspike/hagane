package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/i18n"
	"github.com/hyperspike/hagane/internal/localaccount"
	"github.com/hyperspike/hagane/internal/mail"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Local accounts (docs/design/local-accounts.md), for the enterprise's
// owners: invitations, resets and the policy. Enrolling and signing in are
// internal/login's (local.go), before there is a session.

func (s *Server) InviteLocalAccount(ctx context.Context, req api.InviteLocalAccountRequestObject) (api.InviteLocalAccountResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	name, email := strings.TrimSpace(b.Name), strings.TrimSpace(b.Email)
	if len([]rune(name)) > 200 {
		return nil, invalid("name", "200 characters at most")
	}
	if email != "" && (len(email) > 254 || !strings.Contains(email, "@") || strings.ContainsAny(email, " \r\n<>")) {
		return nil, invalid("email", "an email address")
	}
	out, err := s.localInvite(ctx, eid, strings.TrimSpace(b.Login), name, email, b.Owner, false)
	if err != nil {
		return nil, err
	}
	return api.InviteLocalAccount201JSONResponse(out), nil
}

func (s *Server) ResetLocalAccount(ctx context.Context, req api.ResetLocalAccountRequestObject) (api.ResetLocalAccountResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := s.localInvite(ctx, eid, req.Login, "", "", false, true)
	if err != nil {
		return nil, err
	}
	return api.ResetLocalAccount201JSONResponse(out), nil
}

// localInvite makes an invitation for login (to be an owner, with owner; a
// reset of its account, with reset), mails it after the request commits
// when it can, and answers its link: the only time it's shown.
func (s *Server) localInvite(ctx context.Context, eid uuid.UUID, login, name, email string, owner, reset bool) (api.LocalInvitation, error) {
	token, hash := localaccount.NewToken()
	now := s.now()
	row, err := q(ctx).LocalInvite(ctx, db.LocalInviteParams{EnterpriseID: eid, Login: login, DisplayName: name, Email: email,
		Owner: owner, Reset: reset, TokenHash: hash, Ttl: pgtype.Interval{Microseconds: localaccount.InvitationTTL.Microseconds(), Valid: true}, At: now})
	if err != nil {
		return api.LocalInvitation{}, internalError(err)
	}
	switch row.Outcome {
	case "invited":
	case "forbidden":
		if owner {
			return api.LocalInvitation{}, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners invite someone to be one.")
		}
		return api.LocalInvitation{}, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners invite people to local accounts.")
	case "yourself":
		return api.LocalInvitation{}, problem(http.StatusConflict, "yourself", "Not your own: ask another owner to reset yours.")
	case "unknown":
		return api.LocalInvitation{}, problem(http.StatusNotFound, "not_found", localaccount.Refusal(row.Outcome, login))
	case "invalid_login":
		return api.LocalInvitation{}, invalid("login", localaccount.Refusal(row.Outcome, login))
	case "off":
		return api.LocalInvitation{}, problem(http.StatusConflict, "local_accounts_off", localaccount.Refusal(row.Outcome, login))
	case "owners_only", "taken", "owner_cap":
		return api.LocalInvitation{}, problem(http.StatusConflict, row.Outcome, localaccount.Refusal(row.Outcome, login))
	default:
		return api.LocalInvitation{}, internalError(errors.New("local invite: " + row.Outcome))
	}
	link := localaccount.Link(s.baseURL, row.ProviderSlug, token)
	mailed := s.mail != nil && row.Email != ""
	if mailed {
		msg := s.invitationMessage(row.Email, row.Login, link, reset)
		afterCommit(ctx, func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := s.mail.Send(ctx, msg); err != nil {
				slog.Warn("email: a local account's invitation wasn't sent", "login", row.Login, "err", err)
			}
		})
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + row.PrincipalID.String()
	st.detail = map[string]any{"login": row.Login, "owner": row.IsOwner, "reset": reset, "expires_at": row.ExpiresAt.UTC(),
		"mailed": mailed}
	return api.LocalInvitation{Login: row.Login, Owner: row.IsOwner, Reset: reset, Url: link, ExpiresAt: row.ExpiresAt.UTC(),
		Mailed: mailed}, nil
}

// invitationMessage is the mail that carries an invitation's link.
func (s *Server) invitationMessage(to, login, link string, reset bool) mail.Message {
	key := "email.local.invitation"
	if reset {
		key = "email.local.reset"
	}
	args := i18n.Args{"login": login, "link": link}
	return mail.Message{To: to, Subject: i18n.T(s.mailLocale, key+".subject", args), Date: s.now(),
		Text: i18n.T(s.mailLocale, key, args) + "\n", Header: [][2]string{
			{"Auto-Submitted", "auto-generated"},
			{"X-Hagane-Reason", "local-account"},
		}}
}

func (s *Server) GetLocalAccountPolicy(ctx context.Context, req api.GetLocalAccountPolicyRequestObject) (api.GetLocalAccountPolicyResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	p, err := s.localPolicy(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.GetLocalAccountPolicy200JSONResponse(p), nil
}

func (s *Server) localPolicy(ctx context.Context, eid uuid.UUID) (api.LocalAccountPolicy, error) {
	row, err := q(ctx).LocalPolicy(ctx, db.LocalPolicyParams{EnterpriseID: eid, At: s.now()})
	if store.IsCode(err, "42501") {
		return api.LocalAccountPolicy{}, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners see its local-account policy.")
	}
	if err != nil {
		return api.LocalAccountPolicy{}, internalError(err)
	}
	creds, err := q(ctx).LocalCredentialsPolicy(ctx, eid)
	if err != nil {
		return api.LocalAccountPolicy{}, internalError(err)
	}
	return api.LocalAccountPolicy{LocalAccounts: api.LocalAccountsMode(row.LocalAccounts), LocalCredentials: api.LocalCredentialsMode(creds),
		Provider: row.ProviderSlug, BreakGlass: row.BreakGlass, OwnerAccounts: int(row.OwnerAccounts), MaxOwnerAccounts: localaccount.MaxBreakGlassOwners}, nil
}

func (s *Server) UpdateLocalAccountPolicy(ctx context.Context, req api.UpdateLocalAccountPolicyRequestObject) (api.UpdateLocalAccountPolicyResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	m, c := req.Body.LocalAccounts, req.Body.LocalCredentials
	if m == nil && c == nil {
		return nil, invalid("local_accounts", "on, owners or off; or local_credentials")
	}
	if m != nil && !m.Valid() {
		return nil, invalid("local_accounts", "on, owners or off")
	}
	if c != nil && !c.Valid() {
		return nil, invalid("local_credentials", "passkey_or_password or passkey")
	}
	refused := func(err error) error {
		if store.IsCode(err, "42501") {
			return problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change its local-account policy.")
		}
		return internalError(err)
	}
	detail := map[string]any{}
	if m != nil {
		was, err := q(ctx).SetLocalPolicy(ctx, db.SetLocalPolicyParams{EnterpriseID: eid, Mode: string(*m), At: s.now()})
		if err != nil {
			return nil, refused(err)
		}
		detail["local_accounts"], detail["was"] = string(*m), was
	}
	if c != nil {
		was, err := q(ctx).SetLocalCredentials(ctx, db.SetLocalCredentialsParams{EnterpriseID: eid, Mode: string(*c)})
		if err != nil {
			return nil, refused(err)
		}
		detail["local_credentials"], detail["was_local_credentials"] = string(*c), was
	}
	p, err := s.localPolicy(ctx, eid)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "enterprise:" + eid.String()
	st.detail = detail
	return api.UpdateLocalAccountPolicy200JSONResponse(p), nil
}

// The People list and lifecycle (LA5, docs/design/local-accounts.md §7):
// nothing outside Hagane deprovisions a local account, so its owners
// disable, enable and delete it here, and revoke open invitations.

func (s *Server) ListLocalAccounts(ctx context.Context, req api.ListLocalAccountsRequestObject) (api.ListLocalAccountsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	accounts, err := s.localAccounts(ctx, eid)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).LocalInvitations(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	now := s.now()
	invs := make([]api.OpenLocalInvitation, 0, len(rows))
	for _, r := range rows {
		invs = append(invs, api.OpenLocalInvitation{Id: r.ID, Login: r.Login, Name: r.DisplayName, Email: r.Email, Owner: r.Owner,
			Reset: r.Reset, CreatedAt: r.CreatedAt.UTC(), ExpiresAt: r.ExpiresAt.UTC(), Expired: !r.ExpiresAt.After(now),
			CreatedBy: r.CreatedBy})
	}
	return api.ListLocalAccounts200JSONResponse{Accounts: accounts, Invitations: invs,
		InactiveDays: int(localaccount.InactiveAfter / (24 * time.Hour))}, nil
}

// localAccounts is the enterprise's local accounts, by login.
func (s *Server) localAccounts(ctx context.Context, eid uuid.UUID) ([]api.LocalAccount, error) {
	rows, err := q(ctx).LocalAccounts(ctx, db.LocalAccountsParams{EnterpriseID: eid, At: s.now(),
		Idle: pgtype.Interval{Microseconds: localaccount.InactiveAfter.Microseconds(), Valid: true}})
	if store.IsCode(err, "42501") {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners see its local accounts.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]api.LocalAccount, 0, len(rows))
	for _, r := range rows {
		a := api.LocalAccount{Login: r.Login, Name: r.DisplayName, Email: r.Email, Owner: r.Owner, Status: api.LocalAccountActive,
			Credentials: []api.LocalAccountCredentials{}, Passkeys: int(r.Passkeys), CreatedAt: r.CreatedAt.UTC(),
			LastUsedAt: r.LastUsedAt.UTC(), Inactive: r.Inactive}
		if r.Passkeys > 0 {
			a.Credentials = append(a.Credentials, api.LocalAccountCredentialsPasskey)
		}
		if r.Password {
			a.Credentials = append(a.Credentials, api.LocalAccountCredentialsPassword)
		}
		if r.Totp {
			a.Credentials = append(a.Credentials, api.LocalAccountCredentialsTotp)
		}
		if r.DisabledAt.Unix() > 0 {
			a.Status, a.DisabledAt = api.LocalAccountDisabled, r.DisabledAt.UTC()
		}
		if r.LastSignInAt.Unix() > 0 {
			a.LastSignInAt = r.LastSignInAt.UTC()
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *Server) DisableLocalAccount(ctx context.Context, req api.DisableLocalAccountRequestObject) (api.DisableLocalAccountResponseObject, error) {
	a, err := s.localChange(ctx, req.Enterprise, req.Login, "disable")
	if err != nil {
		return nil, err
	}
	return api.DisableLocalAccount200JSONResponse(a), nil
}

func (s *Server) EnableLocalAccount(ctx context.Context, req api.EnableLocalAccountRequestObject) (api.EnableLocalAccountResponseObject, error) {
	a, err := s.localChange(ctx, req.Enterprise, req.Login, "enable")
	if err != nil {
		return nil, err
	}
	return api.EnableLocalAccount200JSONResponse(a), nil
}

func (s *Server) DeleteLocalAccount(ctx context.Context, req api.DeleteLocalAccountRequestObject) (api.DeleteLocalAccountResponseObject, error) {
	if _, err := s.localChange(ctx, req.Enterprise, req.Login, "delete"); err != nil {
		return nil, err
	}
	return api.DeleteLocalAccount204Response{}, nil
}

// localChange disables, enables or deletes the local account login, and
// answers it as it is now (nothing, once deleted).
func (s *Server) localChange(ctx context.Context, enterprise, login, action string) (api.LocalAccount, error) {
	eid, err := enterpriseID(ctx, enterprise)
	if err != nil {
		return api.LocalAccount{}, err
	}
	row, err := q(ctx).LocalChange(ctx, db.LocalChangeParams{EnterpriseID: eid, Login: login, Action: action, At: s.now()})
	if err != nil {
		return api.LocalAccount{}, internalError(err)
	}
	switch row.Outcome {
	case "done":
	case "forbidden":
		return api.LocalAccount{}, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change its local accounts.")
	case "unknown":
		return api.LocalAccount{}, problem(http.StatusNotFound, "not_found", localaccount.Refusal(row.Outcome, login))
	case "yourself":
		return api.LocalAccount{}, problem(http.StatusConflict, "yourself", "Not your own: ask another owner.")
	case "last_owner":
		return api.LocalAccount{}, problem(http.StatusConflict, "last_owner",
			login+" is the enterprise's last owner who can sign in: make someone else an owner first.")
	default:
		return api.LocalAccount{}, internalError(errors.New("local change: " + row.Outcome))
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + row.PrincipalID.String()
	st.detail = map[string]any{"login": row.Login, "owner": row.IsOwner, "changed": row.Changed}
	if action == "delete" {
		return api.LocalAccount{}, nil
	}
	all, err := s.localAccounts(ctx, eid)
	if err != nil {
		return api.LocalAccount{}, err
	}
	for _, a := range all {
		if strings.EqualFold(a.Login, row.Login) {
			return a, nil
		}
	}
	return api.LocalAccount{}, internalError(errors.New("local change: " + row.Login + " isn't listed"))
}

func (s *Server) RevokeLocalInvitation(ctx context.Context, req api.RevokeLocalInvitationRequestObject) (api.RevokeLocalInvitationResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	row, err := q(ctx).LocalRevokeInvitation(ctx, db.LocalRevokeInvitationParams{EnterpriseID: eid, InvitationID: req.InvitationId, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch row.Outcome {
	case "revoked":
	case "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners revoke its invitations.")
	case "not_found":
		return nil, problem(http.StatusNotFound, "not_found", "No open invitation has that id: it was used or replaced, or never was.")
	default:
		return nil, internalError(errors.New("local revoke: " + row.Outcome))
	}
	st := stateFrom(ctx)
	st.resource = "local_invitation:" + req.InvitationId.String()
	st.detail = map[string]any{"login": row.Login, "reset": row.IsReset, "principal": row.PrincipalID.String()}
	return api.RevokeLocalInvitation204Response{}, nil
}

// RunLocalAccounts tells owners of their enterprises' local accounts
// unused for localaccount.InactiveAfter, every interval until ctx ends;
// the security emails send the notices.
func (s *Server) RunLocalAccounts(ctx context.Context, every time.Duration) {
	for {
		if err := metrics.Run(ctx, "local_accounts", func(ctx context.Context) error { _, err := s.LocalInactivity(ctx); return err }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("local accounts: the inactivity notices", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// LocalInactivity makes the notices due for inactive local accounts, as
// the worker, and answers how many.
func (s *Server) LocalInactivity(ctx context.Context) (int, error) {
	n, err := s.store.Queries().LocalInactiveNotices(ctx, db.LocalInactiveNoticesParams{At: s.now(),
		Idle: pgtype.Interval{Microseconds: localaccount.InactiveAfter.Microseconds(), Valid: true}})
	if err == nil && n > 0 {
		slog.Info("local accounts: owners told of inactive accounts", "notices", n)
	}
	return int(n), err
}

func (s *Server) GetLocalAccount(ctx context.Context, req api.GetLocalAccountRequestObject) (api.GetLocalAccountResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	accounts, err := s.localAccounts(ctx, eid)
	if err != nil {
		return nil, err
	}
	out := api.LocalAccountState{Login: req.Login}
	for i := range accounts {
		if a := accounts[i]; strings.EqualFold(a.Login, req.Login) {
			out.Login, out.Account, out.State = a.Login, a, api.LocalAccountEnrolled
			if a.Status == api.LocalAccountDisabled {
				out.State = api.LocalAccountStateDisabled
			}
		}
	}
	invs, err := q(ctx).LocalInvitations(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range invs {
		if strings.EqualFold(r.Login, req.Login) {
			out.Invitation = api.OpenLocalInvitation{Id: r.ID, Login: r.Login, Name: r.DisplayName, Email: r.Email, Owner: r.Owner,
				Reset: r.Reset, CreatedAt: r.CreatedAt.UTC(), ExpiresAt: r.ExpiresAt.UTC(), Expired: !r.ExpiresAt.After(s.now()),
				CreatedBy: r.CreatedBy}
			if out.State == "" {
				out.Login, out.State = r.Login, api.LocalAccountInvited
			}
		}
	}
	if out.State == "" {
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no local account or open invitation "+req.Login+".")
	}
	return api.GetLocalAccount200JSONResponse(out), nil
}
