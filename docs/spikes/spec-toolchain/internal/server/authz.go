package server

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"hyperspike.io/sdlc/spikes/spectoolchain/internal/specmeta"
)

// Principal is who is calling. An agent acts on behalf of a human: what it
// may do is the intersection of its own grants and that human's permissions.
type Principal struct {
	ID         string
	Kind       string // user, bot or agent
	Enterprise string
	OnBehalfOf string // for agents: the human's id
}

// Credential is how the caller authenticated. A token narrows what its
// principal can do; it never widens it.
type Credential struct {
	Principal string
	// Perms the token carries, from its scopes or chosen one by one.
	// Nil means unrestricted (a session, or a classic full-access token).
	Perms []string
	// Repos limits a fine-grained token to these repo ids. Elsewhere it has
	// only what the repo's visibility gives any signed-in caller.
	Repos []string
}

type ctxKey int

const (
	principalKey ctxKey = iota
	credentialKey
	repoKey
	stateKey
	approvalKey
)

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
	resource string // set by handlers that create the resource
}

func stateFrom(ctx context.Context) *requestState {
	s, _ := ctx.Value(stateKey).(*requestState)
	if s == nil {
		return &requestState{}
	}
	return s
}

type permSet map[string]bool

func (s permSet) addRole(role string) {
	for _, perm := range specmeta.Roles[role] {
		s[perm] = true
	}
}

// visibilityPerms is what a repo's visibility gives a caller with no role.
func visibilityPerms(p *Principal, repo *repoRow) permSet {
	out := permSet{}
	switch {
	case repo.Visibility == "public",
		repo.Visibility == "limited" && p != nil,
		repo.Visibility == "internal" && p != nil && p.Enterprise == repo.Enterprise:
		out.addRole("repo/read")
	}
	return out
}

// principalPerms returns what a principal can do on a repo: role grants on
// the repo, org ownership, and visibility. Agents get the intersection with
// their human. In the forge this is the function the RLS policies call.
func (s *Server) principalPerms(p *Principal, repo *repoRow) permSet {
	grants := func(p *Principal) permSet {
		out := visibilityPerms(p, repo)
		if p == nil {
			return out
		}
		if role, ok := s.grants["repo:"+repo.ID+":"+p.ID]; ok {
			out.addRole(role)
		}
		if s.grants["org:"+repo.Owner+":"+p.ID] == "org/owner" {
			out.addRole("repo/admin")
		}
		return out
	}
	if p != nil && p.Kind == "agent" {
		human, own := grants(s.principals[p.OnBehalfOf]), grants(p)
		out := permSet{}
		for perm := range human {
			if own[perm] {
				out[perm] = true
			}
		}
		return out
	}
	return grants(p)
}

// narrow applies a credential's limits to a principal's permissions.
func narrow(c *Credential, perms permSet, repoID string, visible permSet) permSet {
	if c == nil {
		return perms
	}
	if c.Repos != nil && repoID != "" && !slices.Contains(c.Repos, repoID) {
		perms = visible
	}
	if c.Perms == nil {
		return perms
	}
	out := permSet{}
	for _, p := range c.Perms {
		if perms[p] {
			out[p] = true
		}
	}
	return out
}

func (s *Server) orgPerms(p *Principal, org string) permSet {
	out := permSet{}
	out.addRole("org/viewer")
	if p == nil {
		return out
	}
	who := p.ID
	if p.Kind == "agent" {
		who = p.OnBehalfOf // simplified: agents get their human's org role
	}
	if role, ok := s.grants["org:"+org+":"+who]; ok {
		out.addRole(role)
	}
	return out
}

// denied is 403 when the principal lacks the permission, and 403
// insufficient_scope (RFC 6750) when only the token does.
func denied(meta specmeta.Operation, principalHas bool) error {
	if principalHas {
		p := problem(http.StatusForbidden, "insufficient_scope",
			"Your token lacks "+meta.Permission+"; one of these scopes grants it: "+strings.Join(meta.Scopes, ", ")+".")
		p.Header = http.Header{"WWW-Authenticate": {`Bearer error="insufficient_scope", scope="` + strings.Join(meta.Scopes, " ") + `"`}}
		return p
	}
	return problem(http.StatusForbidden, "forbidden", "You need "+meta.Permission+".")
}

// authorize is the strict middleware that enforces x-permission. Repos the
// caller can't see are 404, not 403, so a probe can't learn they exist.
func (s *Server) authorize(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	meta, known := specmeta.ByHandler[operationID]
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		if !known {
			return nil, problem(http.StatusInternalServerError, "internal", "operation has no metadata")
		}
		p, cred := principalFrom(ctx), credentialFrom(ctx)
		switch meta.Resource {
		case "repo":
			repo := s.lookupRepo(r)
			if repo == nil {
				return nil, notFound()
			}
			// Soft-deleted repos are only reachable to restore them.
			if !repo.DeletedAt.IsZero() && operationID != "RestoreRepository" {
				return nil, notFound()
			}
			has := s.principalPerms(p, repo)
			perms := narrow(cred, has, repo.ID, visibilityPerms(p, repo))
			if !perms["repo.metadata.read"] && !perms[meta.Permission] {
				return nil, notFound()
			}
			if !perms[meta.Permission] {
				return nil, denied(meta, has[meta.Permission])
			}
			ctx = context.WithValue(ctx, repoKey, repo)
		case "org":
			org := r.PathValue("org")
			if !s.orgExists(org) {
				return nil, notFound()
			}
			has := s.orgPerms(p, org)
			if !narrow(cred, has, "", nil)[meta.Permission] {
				return nil, denied(meta, has[meta.Permission])
			}
		case "self":
			if p == nil {
				return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
			}
			if !narrow(cred, permSet{meta.Permission: true}, "", nil)[meta.Permission] {
				return nil, denied(meta, true)
			}
		}
		return f(ctx, w, r, req)
	}
}

// AuditRecord is what the audit middleware writes for x-audit operations.
type AuditRecord struct {
	Event, Operation, Actor, ActorKind, OnBehalfOf, Resource string
	ApprovalID, ApprovedBy                                   string
}

func (s *Server) record(rec AuditRecord) {
	s.mu.Lock()
	s.Audit = append(s.Audit, rec)
	s.mu.Unlock()
}

// audit records x-audit events for successful writes. In the forge the
// record is written in the same transaction as the change (outbox), not
// after it; the spike only shows the declaration driving the record.
func (s *Server) audit(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	meta := specmeta.ByHandler[operationID]
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		st := &requestState{}
		ctx = context.WithValue(ctx, stateKey, st)
		resp, err := f(ctx, w, r, req)
		if err != nil || meta.AuditEvent == "" || st.replayed {
			return resp, err
		}
		rec := AuditRecord{Event: meta.AuditEvent, Operation: meta.ID}
		if p := principalFrom(ctx); p != nil {
			rec.Actor, rec.ActorKind, rec.OnBehalfOf = p.ID, p.Kind, p.OnBehalfOf
		}
		if repo, ok := ctx.Value(repoKey).(*repoRow); ok {
			rec.Resource = "repo:" + repo.ID
		}
		if st.resource != "" {
			rec.Resource = st.resource
		}
		if a, ok := ctx.Value(approvalKey).(*approvalRow); ok {
			rec.ApprovalID, rec.ApprovedBy = a.ID, a.DecidedBy
		}
		s.record(rec)
		return resp, err
	}
}

// surface rejects operations that the mount doesn't serve (x-surface).
func surface(mount string) StrictMiddlewareFunc {
	return func(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
		served := slices.Contains([]string{"both", mount}, specmeta.ByHandler[operationID].Surface)
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
			if !served {
				return nil, notFound()
			}
			return f(ctx, w, r, req)
		}
	}
}
