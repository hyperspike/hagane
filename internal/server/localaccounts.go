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
