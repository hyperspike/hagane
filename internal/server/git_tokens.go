package server

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/issuer"
)

// GitdbAudience is the aud gitdb's trust in Hagane names.
const GitdbAudience = "gitdb"

// CreateGitToken signs a gitdb user token for the caller (sub: the
// principal's id, which gitdb links to its gitdb user). gitdb asks Hagane's
// AuthzProvider about everything the token does, so it can do no more than
// the caller; its gitdb_scope also keeps it within the credential that
// asked: that credential's repositories, and read-only unless it may push.
func (s *Server) CreateGitToken(ctx context.Context, req api.CreateGitTokenRequestObject) (api.CreateGitTokenResponseObject, error) {
	if s.issuer == nil {
		return nil, problem(http.StatusServiceUnavailable, "not_configured", "Hagane doesn't issue git tokens here.")
	}
	var body api.CreateGitToken
	if req.Body != nil {
		body = *req.Body
	}
	p, cred := principalFrom(ctx), credentialFrom(ctx)
	q := q(ctx)
	// A person whose gitdb account sign-in couldn't make (gitdb was down)
	// gets it now, when git is wanted.
	var made error
	if id, err := uuid.Parse(p.ID); err == nil && p.Kind == "user" {
		if made = s.UserInGitdb(ctx, id, "CreateGitToken"); made != nil {
			slog.WarnContext(ctx, "git token: the person's gitdb account", "login", p.Login, "err", made)
		}
	}
	gid, err := q.CurrentGitdbID(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	if gid == 0 {
		if made != nil {
			return nil, problem(http.StatusServiceUnavailable, "unavailable", "Hagane couldn't make your gitdb account just now. Try again shortly.")
		}
		return nil, problem(http.StatusConflict, "not_in_gitdb", "Your account isn't in gitdb yet. Ask an administrator to sync it.")
	}

	// A git token reaches any repo its person can, and gitdb doesn't know
	// which credential asked; so a token an org's policy refuses gets none.
	if cred != nil {
		orgs, err := q.TokenPolicyRefusingOrgs(ctx)
		if err != nil {
			return nil, internalError(err)
		}
		if len(orgs) > 0 {
			p := tokenPolicyRefused("")
			p.Detail = "The token policy of " + strings.Join(orgs, ", ") + " refuses this token, so it gets no git token: " +
				"make one that meets it (its owners can tell you what it allows), or sign in."
			return nil, p
		}
	}
	canWrite := cred == nil || cred.Perms == nil || slices.Contains(cred.Perms, "repo.branches.write")
	access := string(body.Access)
	switch {
	case access == "":
		access = "read"
		if canWrite {
			access = "write"
		}
	case access == "write" && !canWrite:
		return nil, problem(http.StatusForbidden, "forbidden", "This credential can't push, so it can't get a git token that can.")
	}

	// Repositories: those asked for, within the credential's.
	ids := body.Repositories
	if cred != nil && cred.Repos != nil {
		if ids == nil {
			for _, r := range cred.Repos {
				ids = append(ids, uuid.MustParse(r))
			}
		}
		for _, id := range ids {
			if !slices.Contains(cred.Repos, id.String()) {
				return nil, problem(http.StatusForbidden, "forbidden", "This credential is limited to other repositories.")
			}
		}
	}
	scope := map[string]any{}
	if ids != nil {
		rows, err := q.GitdbRepoIDs(ctx, ids)
		if err != nil {
			return nil, internalError(err)
		}
		if len(rows) != len(uniq(ids)) {
			return nil, problem(http.StatusBadRequest, "invalid_request", "A repository isn't there, or isn't in gitdb.")
		}
		repos := make([]int64, 0, len(rows))
		for _, r := range rows {
			repos = append(repos, r.GitdbID)
		}
		slices.Sort(repos)
		scope["repos"] = repos
	}
	if access == "read" {
		scope["max_role"] = "read"
	}

	ttl := time.Hour
	if body.TtlSeconds > 0 {
		ttl = time.Duration(body.TtlSeconds) * time.Second
	}
	login := strings.ToLower(p.Login)
	// hagane_kind: the budget its git requests spend (RateLimit).
	claims := map[string]any{"preferred_username": login, "hagane_kind": p.Kind}
	if len(scope) > 0 {
		claims["gitdb_scope"] = scope
	}
	tok, exp, err := s.issuer.Sign(ctx, issuer.Token{Subject: p.ID, Audience: GitdbAudience, TTL: ttl, Claims: claims})
	if err != nil {
		return nil, internalError(err)
	}
	return api.CreateGitToken201JSONResponse{Token: tok, ExpiresAt: exp.UTC(), Username: login}, nil
}

func uniq(ids []uuid.UUID) []uuid.UUID {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(out)
}
