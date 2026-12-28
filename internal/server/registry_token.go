package server

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The registry's tokens (docs/design/registry.md §5). A client trades its
// Hagane credential for one at RegistryTokenPath, as docker's token
// protocol has it. The token narrows the credential to some packages, and
// grants nothing: the door looks the credential and its permissions up
// again on every request.

const (
	// RegistryTokenPath is where clients get tokens.
	RegistryTokenPath = "/api/registry/token"
	// registryAudience keeps these tokens from being used as git's or
	// LFS's, and theirs as these.
	registryAudience = "hagane-registry"
	registryTTL      = 15 * time.Minute
	// maxRegistryScopes bounds the packages one token is for: a push names
	// its own, and those it may mount layers from.
	maxRegistryScopes = 64

	packagesRead  = "repo.packages.read"
	packagesWrite = "repo.packages.write"

	actPull = "pull"
	actPush = "push"
)

// registryAccess is what a token is for, as distribution's have it.
type registryAccess struct {
	Type    string   `json:"type"`
	Name    string   `json:"name"`
	Actions []string `json:"actions"`
}

const ociComponent = `[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*`

var ociName = regexp.MustCompile(`^` + ociComponent + `(?:/` + ociComponent + `)+$`)

// packageName is an OCI name: its repo's owner and name, and the image
// below it, "" for the repo's own.
type packageName struct{ full, owner, repo, image string }

func parsePackageName(name string) (packageName, bool) {
	p := strings.SplitN(name, "/", 3)
	if len(name) > 255 || len(p) < 2 || !ociName.MatchString(name) {
		return packageName{}, false
	}
	out := packageName{full: name, owner: p[0], repo: p[1]}
	if len(p) == 3 {
		out.image = p[2]
	}
	return out, len(out.image) <= 200
}

// storage is the name the package's bytes are under: the repo's id's, so a
// rename moves nothing, and a new repo of an old name has none.
func (n packageName) storage(repo string) string {
	if n.image == "" {
		return "r/" + repo
	}
	return "r/" + repo + "/" + n.image
}

// registryCaller is who a registry token is for: a credential, or, with
// none, anyone.
type registryCaller struct {
	cred   uuid.UUID
	access []registryAccess
}

// has says whether the token is for action on the package.
func (c registryCaller) has(name, action string) bool {
	return slices.ContainsFunc(c.access, func(a registryAccess) bool {
		return a.Type == "repository" && a.Name == name && slices.Contains(a.Actions, action)
	})
}

// registryCaller is r's token's caller; ok is false without a good token.
func (s *Server) registryCaller(r *http.Request) (c registryCaller, ok bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || s.issuer == nil {
		return c, false
	}
	var extra struct {
		Cred   uuid.UUID        `json:"cred"`
		Access []registryAccess `json:"access"`
	}
	if _, err := s.issuer.Verify(r.Context(), tok, registryAudience, &extra); err != nil {
		return c, false
	}
	return registryCaller{cred: extra.Cred, access: extra.Access}, true
}

// live is the token's principal and credential as they are now; ok is
// false once the credential isn't good any more.
func (s *Server) live(ctx context.Context, c registryCaller) (p *Principal, cred *Credential, ok bool, err error) {
	if c.cred == uuid.Nil {
		return nil, nil, true, nil
	}
	row, err := s.store.Queries().RegistryCredential(ctx, db.RegistryCredentialParams{ID: c.cred, At: s.now()})
	if store.NotFound(err) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	p = &Principal{ID: row.PrincipalID.String(), Login: row.Login, Kind: row.Kind, Enterprise: row.EnterpriseID.String()}
	if row.Kind == "agent" {
		p.OnBehalfOf, p.OnBehalfLogin = row.OnBehalfOf.String(), row.OnBehalfLogin
	}
	if s.tenantLocked(ctx, p.Enterprise) {
		return nil, nil, false, tenantKeyUnavailable()
	}
	return p, &Credential{ID: row.CredentialID.String(), Kind: row.CredentialKind, Principal: p.ID, Perms: row.Permissions}, true, nil
}

// RegistryToken serves RegistryTokenPath.
func (s *Server) RegistryToken() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := s.registryToken(w, r); err != nil {
			s.registryFail(w, r, err)
		}
	})
}

func (s *Server) registryToken(w http.ResponseWriter, r *http.Request) error {
	if s.registry == nil {
		return registryErr(http.StatusNotFound, "UNSUPPORTED", "This forge has no registry.")
	}
	if r.Method != http.MethodGet {
		// Clients that try OAuth's POST first fall back to GET.
		w.Header().Set("Allow", http.MethodGet)
		return registryErr(http.StatusMethodNotAllowed, "UNSUPPORTED", "Ask for a token with GET.")
	}
	if s.issuer == nil {
		return registryErr(http.StatusServiceUnavailable, "UNAVAILABLE", "Tokens can't be signed here.")
	}
	var p *Principal
	var cred *Credential
	if r.Header.Get("Authorization") != "" {
		// Git's tokens and gitdb's aren't taken: they were given out for
		// git, not to publish with.
		secret, ok := headerSecret(r)
		var err error
		if ok {
			if p, cred, err = s.tokenCaller(r.Context(), secret); err != nil {
				return err
			}
		}
		if p == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="hagane"`)
			return registryErr(http.StatusUnauthorized, "UNAUTHORIZED", "Sign in with a Hagane API token as the password.")
		}
	}
	access := []registryAccess{}
	err := s.callerTx(r, p, cred, func(ctx context.Context, qs *db.Queries) error {
		n := 0
		for _, scope := range r.URL.Query()["scope"] {
			for _, one := range strings.Fields(scope) {
				if n++; n > maxRegistryScopes {
					return nil
				}
				a, err := s.registryScope(ctx, qs, p, one)
				if err != nil {
					return err
				}
				if a != nil {
					access = append(access, *a)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	claims := map[string]any{"access": access}
	sub := "anonymous"
	if p != nil {
		sub, claims["cred"] = p.ID, cred.ID
	}
	tok, _, err := s.issuer.Sign(r.Context(), issuer.Token{Subject: sub, Audience: registryAudience, TTL: registryTTL, Claims: claims})
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	return json.NewEncoder(w).Encode(map[string]any{"token": tok, "access_token": tok, "expires_in": int(registryTTL.Seconds()),
		"issued_at": s.now().UTC().Format(time.RFC3339)})
}

// registryScope is what of a scope (repository:{name}:pull,push) the
// caller may do; nil for nothing. The protocol has the rest left out, not
// refused.
func (s *Server) registryScope(ctx context.Context, qs *db.Queries, p *Principal, scope string) (*registryAccess, error) {
	f := strings.Split(scope, ":")
	if len(f) != 3 || f[0] != "repository" {
		return nil, nil
	}
	n, ok := parsePackageName(f[1])
	if !ok {
		return nil, nil
	}
	if alias, _, ok := proxyName(n); ok {
		// The dependency proxy's: pulls only, for whom it lets through.
		up, err := qs.ProxyUpstream(ctx, db.ProxyUpstreamParams{Org: n.owner, Alias: alias})
		if err != nil {
			return nil, err
		}
		switch {
		case up.Route == "ok" && slices.Contains(strings.Split(f[2], ","), actPull):
			return &registryAccess{Type: "repository", Name: n.full, Actions: []string{actPull}}, nil
		case up.Route != "repo":
			return nil, nil
		}
	}
	a, err := qs.AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: n.owner, Name: n.repo})
	if store.NotFound(err) || err == nil && a.Deleted {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var acts []string
	for _, act := range strings.Split(f[2], ",") {
		if act == actPull && slices.Contains(a.Effective, packagesRead) ||
			act == actPush && slices.Contains(a.Effective, packagesWrite) && p != nil {
			acts = append(acts, act)
		}
	}
	if len(acts) == 0 {
		return nil, nil
	}
	return &registryAccess{Type: "repository", Name: n.full, Actions: acts}, nil
}
