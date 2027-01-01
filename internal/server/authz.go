package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/tracing"
)

// Principal is who is calling. An agent acts on behalf of a human: what it
// may do is the intersection of its own grants and that human's (computed
// by the store's permission function).
type Principal struct {
	ID, Login, Kind string // kind: user, bot or agent
	Enterprise      string
	// For agents: the human's id and login.
	OnBehalfOf, OnBehalfLogin string
	// GitdbUser is the gitdb user Hagane's gitdb calls act for: the
	// principal's own, or an agent's human's. "" until that account is
	// synced to gitdb, and then the calls are the service account's alone.
	GitdbUser string
	// Frozen is what of the caller is frozen in the enterprise
	// (credential, principal, or human for an agent whose person is), and
	// FrozenReason why; "" when nothing is (security-signals.md §5.2).
	Frozen, FrozenReason string
	// Impersonation is set while an admin's session sees Hagane as this
	// person (impersonation.go): the principal is the person, and the
	// admin is who the audit log names as the actor.
	Impersonation *Impersonating
}

// Credential is how the caller authenticated. A credential narrows what its
// principal can do; it never widens it. The narrowing itself happens in the
// store, from the credential's row; Perms is kept for self operations.
type Credential struct {
	ID, Kind  string // kind: token or session
	Principal string
	// Perms the credential carries. Nil means unrestricted.
	Perms []string
	// Repos limits a fine-grained token to these repo ids.
	Repos []string
	// Job says it's an Actions job's token (actions.JobTokenPrefix),
	// whose reads of repos other than its own are audited.
	Job bool
	// DormantDays is how long it had gone unused, when that was 30 days or
	// more before this use.
	DormantDays int
	// Window is the identity provider of a session made during a
	// maintenance window, kept in Valkey until the flush writes it
	// (internal/window); empty for every other credential.
	Window string
	// Step-up (stepup.go): when a session last signed in at its identity
	// provider, that provider's slug ("" for none, and for tokens),
	// whether it (or its person) must sign in again before any write, and
	// the enterprise's max age for risky operations.
	AuthenticatedAt time.Time
	Provider        string
	StepUpPending   bool
	StepUpMaxAge    time.Duration
	// DBSC is a session's device binding (dbsc.go).
	DBSC dbscBinding
}

// dbIDs are the credential's id and window provider as the request's
// transaction knows them (store.Caller): a window session has no
// credentials row until the flush, and its provider stands in for the row
// in the permission functions (00245).
func (c *Credential) dbIDs() (id, provider string) { return c.ID, c.Window }

// callerOf is the transaction's caller for p with c, from r.
func callerOf(p *Principal, c *Credential, r *http.Request) store.Caller {
	caller := store.Caller{PrincipalID: p.ID, ClientIP: clientIP(r)}
	caller.CredentialID, caller.SessionProvider = c.dbIDs()
	return caller
}

type ctxKey int

const (
	principalKey ctxKey = iota
	credentialKey
	repoKey
	projectKey // projectRow, for a project's operations
	stateKey
	approvalKey
	txKey
	asServiceKey
	viewerKey      // the caller's effective permissions on the request's repo or org
	mountKey       // the API's path prefix: /api/v1 or /api/ui
	authKey        // the secret RateLimit looked up (authResult)
	windowKey      // the request writes through the maintenance window (window.go)
	leaseFrozenKey // a lease's heartbeat answered without writing, the database being read-only (runner_scale_sets.go)
	rateKey        // the request's take from its rate limit (rateInfo)
	orgIDKey       // an org operation's org id (uuid.UUID)
)

// mountFrom is the prefix the request came in under, for URLs a response
// gives back to the same client.
func mountFrom(ctx context.Context) string {
	if m, _ := ctx.Value(mountKey).(string); m != "" {
		return m
	}
	return "/api/v1"
}

// viewerPermissions is what authorize found the caller may do on the
// request's repo or org.
func viewerPermissions(ctx context.Context) []string {
	p, _ := ctx.Value(viewerKey).([]string)
	if p == nil {
		return []string{}
	}
	return p
}

// GitdbUser is the gitdb user the request's gitdb calls act for, so gitdb
// records who did a write next to Hagane's service account: "" for an
// anonymous caller, one not yet in gitdb, or under AsService.
func GitdbUser(ctx context.Context) string {
	if ctx.Value(asServiceKey) != nil {
		return ""
	}
	if p := principalFrom(ctx); p != nil {
		return p.GitdbUser
	}
	return ""
}

// AsService makes the gitdb calls under ctx Hagane's own, acting for no
// one. It is for what Hagane authorizes whole and gitdb would check piece
// by piece against the user: creating a repo (Hagane's AuthzProvider can't
// see it until its gitdb id is recorded) and renaming a branch (to gitdb a
// delete, which needs more than the rename does, and a SetHead).
func AsService(ctx context.Context) context.Context {
	return context.WithValue(ctx, asServiceKey, true)
}

func principalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey).(*Principal)
	return p
}

func credentialFrom(ctx context.Context) *Credential {
	c, _ := ctx.Value(credentialKey).(*Credential)
	return c
}

// requestState lets a handler tell the audit middleware about the request,
// such as an idempotent replay that must not be audited twice.
type requestState struct {
	replayed bool
	// wrote: a read changed something, so its x-audit event is recorded;
	// a read's event is recorded only then.
	wrote    bool
	resource string         // set by handlers that create the resource
	detail   map[string]any // what changed, for the audit record
	events   []outEvent     // for the outbox, written after the audit record
	// From the request, for the audit record.
	sourceIP, userAgent, org string
	// orgID is the org the record is about, when its login no longer
	// finds it (it was deleted) or the path doesn't name it.
	orgID uuid.UUID
	// renderRepo is the repo a conversation's messages render against when
	// the path names none: a thread's, found by the handler.
	renderRepo *repoRow
	// subject is whom an impersonation that starts or ends is of, for the
	// record's on_behalf_of.
	subject *auditSubject
}

type auditSubject struct {
	id    uuid.UUID
	login string
}

func stateFrom(ctx context.Context) *requestState {
	s, _ := ctx.Value(stateKey).(*requestState)
	if s == nil {
		return &requestState{}
	}
	return s
}

// denied is 403 when the principal lacks the permission, and 403
// insufficient_scope (RFC 6750) when only the credential does.
func denied(meta specmeta.Operation, principalHas bool) error {
	if principalHas {
		p := problem(http.StatusForbidden, "insufficient_scope",
			"Your token lacks "+meta.Permission+"; one of these scopes grants it: "+strings.Join(meta.Scopes, ", ")+".")
		p.Header = http.Header{"WWW-Authenticate": {`Bearer error="insufficient_scope", scope="` + strings.Join(meta.Scopes, " ") + `"`}}
		return p
	}
	return problem(http.StatusForbidden, "forbidden", "You need "+meta.Permission+".")
}

// pullCounterpart is the pull request permission that counts as each issue
// permission on a pull request: what GitHub's pull-requests permission
// covers of the issue API. cmd/specgen and 00620's hagane_issue_kind_perms
// say the same.
var pullCounterpart = map[string]string{
	"repo.issues.read":   "repo.pulls.read",
	"repo.issues.create": "repo.pulls.create",
	"repo.issues.triage": "repo.pulls.triage",
}

// onPull is what the caller may do on the request's issue or pull request.
// On a pull request, each pull request permission they hold counts as its
// issue permission too (pullCounterpart), so a handler's own checks (sc.has,
// sc.triage) go by what the row is; elsewhere, and on an issue, effective
// is unchanged. An operation the caller passed only by its
// x-permission-pull is refused unless {number} is a pull request; without
// {number} it is on what issues and pull requests share, and passes.
//
// The kind is looked up under row security, as the request: a pull request
// the caller can't read, an issue and a number with nothing are alike.
func onPull(ctx context.Context, meta specmeta.Operation, r *http.Request, rid uuid.UUID, effective, held []string) ([]string, error) {
	byPull := !slices.Contains(effective, meta.Permission)
	onNumber := strings.Contains(meta.Path, "{number}")
	if !onNumber || (meta.PullPermission == "" && !strings.HasPrefix(meta.Path, "/repos/{owner}/{repo}/pulls/{number}")) {
		return effective, nil
	}
	var extra []string
	for issue, pull := range pullCounterpart {
		if slices.Contains(effective, pull) && !slices.Contains(effective, issue) {
			extra = append(extra, issue)
		}
	}
	if len(extra) == 0 {
		return effective, nil
	}
	n, err := strconv.ParseInt(r.PathValue("number"), 10, 64)
	kind := ""
	if err == nil {
		kind, err = q(ctx).IssueKind(ctx, db.IssueKindParams{RepoID: rid, Number: n})
		if store.NotFound(err) {
			err = nil
		}
		if err != nil {
			return nil, internalError(err)
		}
	}
	if kind != "pull" {
		if byPull {
			return nil, denied(meta, slices.Contains(held, meta.Permission))
		}
		return effective, nil
	}
	slices.Sort(extra)
	return append(slices.Clone(effective), extra...), nil
}

// authorize enforces x-permission with the store's permission function, the
// same one the RLS policies call. Repos the caller can't see are 404, not
// 403, so a probe can't learn they exist.
func (s *Server) authorize(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	meta, known := specmeta.ByHandler[operationID]
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		if !known {
			return nil, problem(http.StatusInternalServerError, "internal", "operation has no metadata")
		}
		p, cred := principalFrom(ctx), credentialFrom(ctx)
		if p != nil && p.Impersonation != nil {
			if err := impersonationRefuses(p.Impersonation, meta, r); err != nil {
				return nil, err
			}
		}
		if p != nil && p.Frozen != "" && !(cred != nil && cred.Kind == "session" && frozenAllowed[operationID]) {
			metrics.SecurityRefused("frozen")
			return nil, frozenProblem(p)
		}
		var inOrg uuid.UUID // the org a write here is refused in, to someone blocked from it
		// orgLogin names inOrg, for its enterprise, when the repo's row
		// hasn't said (orgEnterprise).
		var orgEnterprise uuid.UUID
		orgLogin := ""
		switch meta.Resource {
		case "repo":
			arg := db.AuthorizeRepoParams{Owner: r.PathValue("owner"), Name: r.PathValue("repo")}
			if v := r.PathValue("repo_id"); v != "" {
				id, err := uuid.Parse(v)
				if err != nil {
					return nil, notFound()
				}
				arg.ID = &id
			}
			a, err := q(ctx).AuthorizeRepo(ctx, arg)
			if store.NotFound(err) {
				return nil, notFound()
			}
			if err != nil {
				return nil, internalError(err)
			}
			// Soft-deleted repos are only reachable to restore them.
			if a.Deleted && operationID != "RestoreRepository" {
				return nil, notFound()
			}
			// The permission, or (x-permission-pull) the pull request one,
			// which counts only once {number} is known to be a pull request.
			has := func(perms []string) bool {
				return slices.Contains(perms, meta.Permission) || meta.PullPermission != "" && slices.Contains(perms, meta.PullPermission)
			}
			// Someone who holds the permission but hasn't met the org's
			// sign-on is told where to sign in, even for a private repo:
			// they have access, and nobody else learns anything.
			if a.Sso != "" && !has(a.Effective) && has(a.Held) {
				return nil, s.unmet(ctx, a.Sso, nil, &a.RepoID)
			}
			if !slices.Contains(a.Effective, "repo.metadata.read") && !has(a.Effective) {
				return nil, notFound()
			}
			if !has(a.Effective) {
				return nil, denied(meta, has(a.Held))
			}
			perms, err := onPull(ctx, meta, r, a.RepoID, a.Effective, a.Held)
			if err != nil {
				return nil, err
			}
			if err := s.auditCrossRead(ctx, r, cred, a.RepoID, "api", meta.ID); err != nil {
				return nil, err
			}
			row, err := s.getRepo(ctx, a.RepoID)
			if err != nil {
				return nil, internalError(err)
			}
			// Whoever asks, and from whichever enterprise.
			if !tenantKeyOps[operationID] && s.tenantLocked(ctx, row.EnterpriseID.String()) {
				return nil, tenantKeyUnavailable()
			}
			repo := fromGetRepo(row)
			ctx = context.WithValue(ctx, repoKey, repo)
			ctx = context.WithValue(ctx, viewerKey, perms)
			ctx = secrets.ForOrg(ctx, row.OrgID)
			inOrg, orgEnterprise = row.OrgID, row.EnterpriseID
		case "org":
			a, err := q(ctx).AuthorizeOrg(ctx, r.PathValue("org"))
			if store.NotFound(err) {
				return nil, notFound()
			}
			if err != nil {
				return nil, internalError(err)
			}
			if a.Sso != "" && !slices.Contains(a.Effective, meta.Permission) && slices.Contains(a.Held, meta.Permission) {
				return nil, s.unmet(ctx, a.Sso, &a.OrgID, nil)
			}
			if !slices.Contains(a.Effective, meta.Permission) {
				return nil, denied(meta, slices.Contains(a.Held, meta.Permission))
			}
			ctx = context.WithValue(ctx, viewerKey, a.Effective)
			ctx = context.WithValue(ctx, orgIDKey, a.OrgID)
			ctx = secrets.ForOrg(ctx, a.OrgID)
			inOrg, orgLogin = a.OrgID, r.PathValue("org")
		case "team":
			a, err := q(ctx).AuthorizeTeam(ctx, db.AuthorizeTeamParams{OrgLogin: r.PathValue("org"), Slug: r.PathValue("team")})
			if store.NotFound(err) {
				return nil, notFound()
			}
			if err != nil {
				return nil, internalError(err)
			}
			if a.Sso != "" && !slices.Contains(a.Effective, meta.Permission) && slices.Contains(a.Held, meta.Permission) {
				return nil, ssoRequired(a.Sso)
			}
			if !slices.Contains(a.Effective, meta.Permission) {
				return nil, denied(meta, slices.Contains(a.Held, meta.Permission))
			}
		case "project":
			n, err := strconv.ParseInt(r.PathValue("project_number"), 10, 64)
			if err != nil {
				return nil, notFound()
			}
			a, err := q(ctx).AuthorizeProject(ctx, db.AuthorizeProjectParams{Owner: r.PathValue("owner"), Number: n})
			if store.NotFound(err) {
				return nil, notFound()
			}
			if err != nil {
				return nil, internalError(err)
			}
			if a.Sso != "" && !slices.Contains(a.Effective, meta.Permission) && slices.Contains(a.Held, meta.Permission) {
				return nil, ssoRequired(a.Sso)
			}
			// One you can't read is as one that doesn't exist.
			if !slices.Contains(a.Effective, "project.read") && !slices.Contains(a.Effective, meta.Permission) {
				return nil, notFound()
			}
			if !slices.Contains(a.Effective, meta.Permission) {
				return nil, denied(meta, slices.Contains(a.Held, meta.Permission))
			}
			ctx = context.WithValue(ctx, projectKey, &projectRow{ID: a.ProjectID, OrgID: a.OrgID})
			if a.OrgID != uuid.Nil {
				ctx = secrets.ForOrg(ctx, a.OrgID)
			}
			inOrg, orgLogin = a.OrgID, r.PathValue("owner")
			ctx = context.WithValue(ctx, viewerKey, a.Effective)
		case "enterprise":
			a, err := q(ctx).AuthorizeEnterprise(ctx, r.PathValue("enterprise"))
			if store.NotFound(err) {
				return nil, notFound()
			}
			if err != nil {
				return nil, internalError(err)
			}
			if !slices.Contains(a.Effective, meta.Permission) {
				if slices.Contains(a.Held, meta.Permission) {
					if out, err := q(ctx).EnterpriseIPRefused(ctx); err == nil && out {
						return nil, ssoRequired("!ip")
					}
					if why, err := q(ctx).EnterpriseTokenRefused(ctx); err == nil && why != "" {
						return nil, tokenPolicyRefused(why)
					}
				}
				return nil, denied(meta, slices.Contains(a.Held, meta.Permission))
			}
			ctx = secrets.ForEnterprise(ctx, a.EnterpriseID)
		case "anyone":
			// Signed in or not, whatever the credential's scopes.
		case "self":
			if p == nil {
				return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
			}
			if cred != nil && cred.Perms != nil && !slices.Contains(cred.Perms, meta.Permission) {
				return nil, denied(meta, true)
			}
		}
		// An enterprise whose own key is unavailable answers only for the
		// key and for the caller themselves (customer-kms.md §4).
		if p != nil && meta.Resource != "self" && meta.Resource != "anyone" && !tenantKeyOps[operationID] && s.tenantLocked(ctx, p.Enterprise) {
			return nil, tenantKeyUnavailable()
		}
		ctx = scoped(ctx, p)
		// Someone blocked from an org reads there what anyone may, and
		// writes nothing (impersonation-and-abuse.md, abuse reports §9).
		if inOrg != uuid.Nil && p != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
			blocked, err := q(ctx).BlockedInOrg(ctx, inOrg)
			if err != nil {
				return nil, internalError(err)
			}
			if blocked {
				return nil, blockedProblem()
			}
		}
		// Step-up at the IdP, then a sensitive operation's passkey check
		// (passkey-admin-approval.md §7). A passkey check answered for
		// this very request counts as the risky operation's step-up; it
		// never clears a session marked for step-up.
		ctx = withPasskeyRequest(ctx, r, req, meta)
		pk, err := s.passkeyPeek(ctx, passkeyRequestFrom(ctx))
		if err != nil {
			return nil, err
		}
		if err := s.stepUp(ctx, meta, operationID, pk); err != nil {
			return nil, err
		}
		if err := s.passkeyGate(ctx, passkeyRequestFrom(ctx), meta.Passkey); err != nil {
			return nil, err
		}
		passedAuthorize(ctx)
		// Used on the org's resources: the org's owners see from where.
		s.sightOrg(r, p, cred, inOrg, orgEnterprise, orgLogin)
		return f(ctx, w, r, req)
	}
}

// AuditRecord is an audit_log row as tests and the audit API read it.
type AuditRecord struct {
	Event, Operation, Actor, ActorKind, OnBehalfOf, Resource string
	ApprovalID, ApprovedBy                                   string
	Detail                                                   map[string]any
}

// record writes an audit record in the request's transaction.
func (s *Server) record(ctx context.Context, rec AuditRecord, approvedBy string) error {
	p, cred := principalFrom(ctx), credentialFrom(ctx)
	if p == nil {
		return nil // nothing anonymous is audited yet
	}
	arg := db.InsertAuditParams{
		EnterpriseID: uuid.MustParse(p.Enterprise), At: s.now(), Event: rec.Event, Operation: rec.Operation,
		ActorID: uuidPtr(p.ID), ActorLogin: p.Login, ActorKind: p.Kind,
		OnBehalfOf: uuidPtr(p.OnBehalfOf), OnBehalfLogin: p.OnBehalfLogin,
		Resource: rec.Resource, ApprovalID: uuidPtr(rec.ApprovalID),
		ApprovedBy: uuidPtr(approvedBy), ApprovedByLogin: rec.ApprovedBy,
	}
	st := stateFrom(ctx)
	// While impersonating, the admin is the actor and the person is whom
	// it was on behalf of; so is it for starting or ending one, which
	// names the person (st.subject).
	if im := p.Impersonation; im != nil {
		arg.ActorID, arg.ActorLogin, arg.ActorKind = &im.AdminID, im.AdminLogin, "user"
		arg.OnBehalfOf, arg.OnBehalfLogin = uuidPtr(p.ID), p.Login
		if rec.Detail == nil {
			rec.Detail = map[string]any{}
		}
		rec.Detail["impersonation"] = im.ID
	} else if st.subject != nil {
		arg.OnBehalfOf, arg.OnBehalfLogin = &st.subject.id, st.subject.login
	}
	arg.SourceIp, arg.UserAgent = st.sourceIP, st.userAgent
	// The org the record is about: the request's repo's, or the org in its
	// path, so the org's owners can read it.
	if repo, ok := ctx.Value(repoKey).(*repoRow); ok {
		arg.OrgID = uuidPtr(repo.OrgID)
	} else if st.orgID != nilID {
		arg.OrgID = &st.orgID
	} else if st.org != "" {
		if o, err := q(ctx).AuthorizeOrg(ctx, st.org); err == nil {
			arg.OrgID = &o.OrgID
		}
	}
	if len(rec.Detail) > 0 {
		b, err := json.Marshal(rec.Detail)
		if err != nil {
			return err
		}
		arg.Detail = b
	}
	if cred != nil {
		arg.CredentialID = uuidPtr(cred.ID)
	}
	if inWindow(ctx) {
		return s.queueAudit(ctx, arg)
	}
	return q(ctx).InsertAudit(ctx, arg)
}

// sourceIP is the caller's address: behind a trusted proxy, the client's,
// as clientip's middleware put it in RemoteAddr.
func sourceIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func uuidPtr(s string) *uuid.UUID {
	if s == "" {
		return nil
	}
	id := uuid.MustParse(s)
	return &id
}

// audit records x-audit events for successful writes, in the same
// transaction as the change.
func (s *Server) audit(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	meta := specmeta.ByHandler[operationID]
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		st := &requestState{sourceIP: sourceIP(r), userAgent: r.UserAgent(), org: r.PathValue("org")}
		ctx = context.WithValue(ctx, stateKey, st)
		resp, err := f(ctx, w, r, req)
		if err != nil || meta.AuditEvent == "" || st.replayed || (r.Method == http.MethodGet && !st.wrote) {
			return resp, err
		}
		rec := AuditRecord{Event: meta.AuditEvent, Operation: meta.ID}
		if repo, ok := ctx.Value(repoKey).(*repoRow); ok {
			rec.Resource = "repo:" + repo.ID
		}
		if st.resource != "" {
			rec.Resource = st.resource
		}
		rec.Detail = st.detail
		// A write its holder makes under an emergency override says so.
		if repo, ok := ctx.Value(repoKey).(*repoRow); ok {
			if p := principalFrom(ctx); p != nil && p.Kind == "user" {
				id, err := q(ctx).MyOverride(ctx, uuid.MustParse(repo.ID))
				if err != nil {
					return nil, internalError(err)
				}
				if id != uuid.Nil {
					if rec.Detail == nil {
						rec.Detail = map[string]any{}
					}
					rec.Detail["override"] = id
				}
			}
		}
		var approvedBy string
		if a, ok := ctx.Value(approvalKey).(*approvalRow); ok {
			rec.ApprovalID, rec.ApprovedBy, approvedBy = a.ID, a.DecidedBy, a.DecidedByID
		}
		// A write a passkey check let through says which, and a
		// two-person one who approved it.
		if pr := passkeyRequestFrom(ctx); pr != nil && pr.used != nil {
			if rec.Detail == nil {
				rec.Detail = map[string]any{}
			}
			rec.Detail["passkey"] = map[string]any{"check": pr.used.check, "passkey": pr.used.passkey}
			if pr.used.twoPerson {
				rec.ApprovalID, rec.ApprovedBy, approvedBy = pr.used.check.String(), pr.used.approvedBy, pr.used.byID
			}
		}
		// A service account's token let through where passkeys are
		// required says so (passkeyServiceExempt); the bot is the actor.
		if pr := passkeyRequestFrom(ctx); pr != nil && pr.exempt != "" {
			if rec.Detail == nil {
				rec.Detail = map[string]any{}
			}
			rec.Detail["passkey_exempt"] = pr.exempt
		}
		if err := s.record(ctx, rec, approvedBy); err != nil {
			var p *Problem
			if errors.As(err, &p) {
				return nil, p
			}
			return nil, internalError(err)
		}
		s.auditSignals(ctx, r, meta.AuditEvent, st)
		if inWindow(ctx) {
			// Revoking through the window has no events to send.
			if len(st.events) > 0 {
				slog.Error("maintenance window: events dropped", "operation", meta.ID, "count", len(st.events))
			}
			return resp, nil
		}
		// After the audit record: the audit lock, then the outbox's.
		if err := s.writeEvents(ctx, st.events); err != nil {
			return nil, internalError(err)
		}
		return resp, nil
	}
}

// surface rejects operations that the mount doesn't serve (x-surface).
// traceOperation names the request's span by its operation id.
func traceOperation(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		tracing.Operation(ctx, operationID)
		return f(ctx, w, r, req)
	}
}

func surface(mount string) StrictMiddlewareFunc {
	return func(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
		served := slices.Contains([]string{"both", mount}, specmeta.ByHandler[operationID].Surface)
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
			if !served {
				return nil, notFound()
			}
			prefix := "/api/v1"
			if mount == "ui" {
				prefix = "/api/ui"
			}
			ctx = context.WithValue(ctx, mountKey, prefix)
			return f(ctx, w, r, req)
		}
	}
}
