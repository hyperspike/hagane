package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Admin impersonation (docs/design/impersonation-and-abuse.md). An admin's
// browser session sees Hagane as one of the enterprise's people: sessionAuth
// swaps the admin for the person, under the impersonation's own credential,
// whose permissions are what its mode allows, so that the database narrows
// every check by it as it does a token's. The audit log names the admin as
// the actor and the person as on_behalf_of.

// Impersonating is the impersonation a request runs under.
type Impersonating struct {
	ID         uuid.UUID
	AdminID    uuid.UUID
	AdminLogin string
	Mode       string // read or act
	Reason     string
	EndsAt     time.Time
}

// impersonationNever are the permissions an impersonation's credential
// never holds, in either mode: what reaches credentials, tokens, keys and
// security settings, approving agents, and the enterprise's administration.
var impersonationNever = []string{
	"user.keys.", "user.tokens.", "user.git.token", "approvals.", "repo.secrets.write", "org.secrets.write",
	"repo.deploykeys.", "repo.webhooks.", "org.webhooks.", "repo.runners.write", "org.runners.write", "repo.secretalerts.",
	"org.security.", "org.tokenpolicy.", "org.tokenapprovals.", "org.ipallowlist.", "org.imports.", "org.integrations.write",
	// Their passkeys: adding, removing, answering checks, approving others'.
	"user.passkeys.",
}

// impersonationNeverPaths are the operations refused while impersonating
// by their path, as some need only user.read.
var impersonationNeverPaths = []string{
	"/user/security", "/user/sessions", "/user/tokens", "/user/ssh-keys", "/user/signing-keys", "/user/git-tokens", "/user/slack-links",
	"/user/passkeys", "/user/passkey-registrations", "/user/passkey-checks", "/user/passkey-approvals",
}

// impersonationPerms is what a mode's credential may hold: the catalogue
// less what is never reachable, and in read mode only what reads. The
// database keeps from it the enterprise's administration too.
func impersonationPerms(mode string) []string {
	var out []string
	for name := range specmeta.Permissions {
		if slices.ContainsFunc(impersonationNever, func(p string) bool {
			return name == p || (strings.HasSuffix(p, ".") && strings.HasPrefix(name, p))
		}) {
			continue
		}
		if strings.HasPrefix(name, "enterprise.") && !slices.Contains(specmeta.Roles["enterprise/member"], name) {
			continue
		}
		if mode != "act" && !strings.HasSuffix(name, ".read") && !strings.HasSuffix(name, ".list") {
			continue
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// impersonationDenied are the operations refused while impersonating,
// whatever the credential holds.
var impersonationDenied = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{}
	for _, op := range specmeta.Operations {
		if slices.ContainsFunc(impersonationNeverPaths, func(p string) bool { return op.Path == p || strings.HasPrefix(op.Path, p+"/") }) {
			out[op.ID] = true
		}
	}
	return out
})

func impersonatingProblem() *Problem {
	return problem(http.StatusForbidden, "impersonating", "Not while impersonating: their credentials, tokens, keys and security settings stay theirs.")
}

// impersonationRefuses is authorize's check of an impersonated request:
// the operations never reached, and in read mode every write but ending
// it.
func impersonationRefuses(im *Impersonating, meta specmeta.Operation, r *http.Request) error {
	if impersonationDenied()[meta.ID] {
		return impersonatingProblem()
	}
	if im.Mode != "act" && r.Method != http.MethodGet && r.Method != http.MethodHead && meta.ID != "endMyImpersonation" {
		return problem(http.StatusForbidden, "impersonation_read_only", "You are seeing Hagane as this person read-only: nothing can be changed.")
	}
	return nil
}

// impersonating is the person, and the credential, an admin's session c
// sees Hagane as, if it impersonates; nil when it doesn't.
func (s *Server) impersonating(ctx context.Context, p *Principal, c *Credential) (*Principal, *Credential, error) {
	// A frozen admin stays frozen: they don't get out of it as someone else.
	if c.Window != "" || p.Kind != "user" || p.Frozen != "" {
		return nil, nil, nil
	}
	row, err := s.store.Queries().ImpersonationFor(ctx, db.ImpersonationForParams{CredentialID: uuid.MustParse(c.ID), At: s.now()})
	if store.NotFound(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	ip := &Principal{ID: row.PrincipalID.String(), Login: row.Login, Kind: "user", Enterprise: row.EnterpriseID.String(),
		GitdbUser: row.GitdbUser, Frozen: row.Frozen, FrozenReason: row.FrozenReason,
		Impersonation: &Impersonating{ID: row.ImpersonationID, AdminID: row.AdminID, AdminLogin: row.AdminLogin, Mode: row.Mode,
			Reason: row.Reason, EndsAt: row.EndsAt}}
	perms := row.Permissions
	if perms == nil {
		perms = []string{}
	}
	return ip, &Credential{ID: row.CredentialID.String(), Kind: "session", Principal: ip.ID, Perms: perms}, nil
}

func (s *Server) StartImpersonation(ctx context.Context, req api.StartImpersonationRequestObject) (api.StartImpersonationResponseObject, error) {
	b := req.Body
	if p := principalFrom(ctx); p == nil || p.Kind != "user" || p.Impersonation != nil {
		return nil, problem(http.StatusForbidden, "not_a_person", "Only a person impersonates, from their own browser session.")
	}
	if c := credentialFrom(ctx); c == nil || c.Kind != "session" || c.Window != "" {
		return nil, problem(http.StatusForbidden, "not_a_session", "An impersonation starts from your own browser session.")
	}
	reason := strings.TrimSpace(b.Reason)
	if n := len([]rune(reason)); n < 20 || n > 2000 {
		return nil, invalid("reason", "20 to 2000 characters: why you need to see Hagane as them")
	}
	minutes := b.Minutes
	if minutes == 0 {
		minutes = 30
	}
	if minutes < 1 || minutes > 60 {
		return nil, invalid("minutes", "1 to 60")
	}
	mode := string(api.ImpersonationRead)
	if b.Mode != "" {
		mode = string(b.Mode)
	}
	if mode != string(api.ImpersonationRead) && mode != string(api.ImpersonationAct) {
		return nil, invalid("mode", "read or act")
	}
	if mode == "act" {
		a, err := q(ctx).AuthorizeEnterprise(ctx, req.Enterprise)
		if err != nil {
			return nil, internalError(err)
		}
		if !slices.Contains(a.Effective, "enterprise.impersonation.act") {
			return nil, problem(http.StatusForbidden, "forbidden", "Acting as someone needs enterprise.impersonation.act.")
		}
	}
	i, err := q(ctx).StartImpersonation(ctx, db.StartImpersonationParams{Login: b.Login, Mode: mode, Reason: reason, Minutes: int32(minutes),
		Perms: impersonationPerms(mode), At: s.now()})
	switch {
	case store.IsCode(err, "P0002"):
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no such person.")
	case store.IsCode(err, "23505"):
		return nil, problem(http.StatusConflict, "active", "You are impersonating someone already; end it to start another.")
	case store.IsConstraint(err, "impersonation_self"):
		return nil, problem(http.StatusConflict, "not_allowed", "You can't impersonate yourself.")
	case store.IsConstraint(err, "impersonation_frozen"):
		return nil, problem(http.StatusConflict, "not_allowed", "They are frozen: a frozen person isn't impersonated.")
	case store.IsConstraint(err, "impersonation_admin"):
		return nil, problem(http.StatusConflict, "not_allowed", "They impersonate people themselves: an admin isn't impersonated.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "Only a person with enterprise.impersonation.write impersonates, from their own browser session.")
	case err != nil:
		return nil, internalError(err)
	}
	out, err := s.impersonationAPI(ctx, i.ID)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + i.SubjectID.String()
	st.subject = &auditSubject{id: i.SubjectID, login: out.Subject}
	st.detail = map[string]any{"impersonation": i.ID, "subject": out.Subject, "mode": mode, "reason": i.Reason, "minutes": minutes,
		"ends_at": i.EndsAt}
	return api.StartImpersonation201JSONResponse(out), nil
}

func (s *Server) endImpersonation(ctx context.Context, id uuid.UUID) (api.Impersonation, error) {
	before, err := q(ctx).GetImpersonation(ctx, db.GetImpersonationParams{ID: id, At: s.now()})
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Impersonation{}, notFound()
	} else if err != nil {
		return api.Impersonation{}, internalError(err)
	}
	i, err := q(ctx).EndImpersonation(ctx, db.EndImpersonationParams{ID: id, At: s.now()})
	switch {
	case store.IsCode(err, "P0002"):
		return api.Impersonation{}, notFound()
	case store.IsCode(err, "42501"):
		return api.Impersonation{}, problem(http.StatusForbidden, "forbidden", "Only its admin, or another with enterprise.impersonation.write, ends an impersonation.")
	case err != nil:
		return api.Impersonation{}, internalError(err)
	}
	out, err := s.impersonationAPI(ctx, i.ID)
	if err != nil {
		return api.Impersonation{}, err
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + i.SubjectID.String()
	st.subject = &auditSubject{id: i.SubjectID, login: out.Subject}
	st.detail = map[string]any{"impersonation": i.ID, "subject": out.Subject, "admin": out.Admin, "was_active": before.Active}
	return out, nil
}

func (s *Server) EndEnterpriseImpersonation(ctx context.Context, req api.EndEnterpriseImpersonationRequestObject) (api.EndEnterpriseImpersonationResponseObject, error) {
	out, err := s.endImpersonation(ctx, req.ImpersonationId)
	if err != nil {
		return nil, err
	}
	return api.EndEnterpriseImpersonation200JSONResponse(out), nil
}

func (s *Server) EndMyImpersonation(ctx context.Context, _ api.EndMyImpersonationRequestObject) (api.EndMyImpersonationResponseObject, error) {
	p := principalFrom(ctx)
	if p == nil || p.Impersonation == nil {
		return nil, problem(http.StatusNotFound, "not_impersonating", "This session isn't impersonating anyone.")
	}
	out, err := s.endImpersonation(ctx, p.Impersonation.ID)
	if err != nil {
		return nil, err
	}
	return api.EndMyImpersonation200JSONResponse(out), nil
}

func (s *Server) ListImpersonations(ctx context.Context, req api.ListImpersonationsRequestObject) (api.ListImpersonationsResponseObject, error) {
	lim := limitOr(req.Params.Limit)
	arg := db.ListImpersonationsParams{ActiveOnly: req.Params.Active, At: s.now(), Lim: int32(lim + 1)} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if c := req.Params.Cursor; c != "" {
		t, err := time.Parse(time.RFC3339Nano, c)
		if err != nil {
			return nil, invalid("cursor", "a cursor from the last page")
		}
		arg.Before = &t
	}
	rows, err := q(ctx).ListImpersonations(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ImpersonationPage{Items: []api.Impersonation{}}
	for i, r := range rows {
		if i == lim {
			out.NextCursor = rows[i-1].StartedAt.Format(time.RFC3339Nano)
			break
		}
		out.Items = append(out.Items, impersonationRow(db.GetImpersonationRow(r)))
	}
	return api.ListImpersonations200JSONResponse(out), nil
}

func (s *Server) impersonationAPI(ctx context.Context, id uuid.UUID) (api.Impersonation, error) {
	r, err := q(ctx).GetImpersonation(ctx, db.GetImpersonationParams{ID: id, At: s.now()})
	if err != nil {
		return api.Impersonation{}, internalError(err)
	}
	return impersonationRow(r), nil
}

func impersonationRow(r db.GetImpersonationRow) api.Impersonation {
	out := api.Impersonation{Id: r.ID, Admin: r.AdminLogin, Subject: r.SubjectLogin, Mode: api.ImpersonationMode(r.Mode), Reason: r.Reason,
		Active: r.Active, StartedAt: r.StartedAt, EndsAt: r.EndsAt, EndedBy: r.EndedByLogin}
	if r.EndedAt != nil {
		out.EndedAt = *r.EndedAt
	}
	return out
}

// currentImpersonation is getAuthenticatedUser's impersonation, if any.
func currentImpersonation(ctx context.Context) api.CurrentImpersonation {
	p := principalFrom(ctx)
	if p == nil || p.Impersonation == nil {
		return api.CurrentImpersonation{}
	}
	im := p.Impersonation
	return api.CurrentImpersonation{Id: im.ID, By: im.AdminLogin, Mode: api.ImpersonationMode(im.Mode), Reason: im.Reason, EndsAt: im.EndsAt}
}
