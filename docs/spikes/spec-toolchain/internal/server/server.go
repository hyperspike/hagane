// Package server is the spike's forge server: the generated strict handlers
// behind the spec-driven middleware, on an in-memory store. It exists to
// test the toolchain, not as the forge's design for storage.
package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"
	middleware "github.com/oapi-codegen/nethttp-middleware"

	"hyperspike.io/sdlc/spikes/spectoolchain/internal/api"
)

type (
	StrictHandlerFunc    = api.StrictHandlerFunc
	StrictMiddlewareFunc = api.StrictMiddlewareFunc
)

type repoRow struct {
	ID, Enterprise, Owner, Name, Description, Visibility, DefaultBranch string
	ObjectFormat                                                        string
	Archived                                                            bool
	Version                                                             int
	Created, Updated, DeletedAt                                         time.Time
	Branches                                                            map[string]string // name -> commit
	DeletedBranches                                                     map[string]branchTomb
}

type branchTomb struct {
	Commit string
	At     time.Time
}

// Server holds the store and the fixtures. Audit is exported for tests.
type Server struct {
	mu         sync.Mutex
	repos      map[string]*repoRow // by id
	orgs       map[string]string   // login -> enterprise
	principals map[string]*Principal
	tokens     map[string]*Credential // bearer token or session cookie
	approvals  map[string]*approvalRow
	grants     map[string]string // "repo:<id>:<principal>" or "org:<login>:<principal>" -> role
	idem       map[string]string // principal + key -> repo id
	Audit      []AuditRecord
	now        func() time.Time
	git        Git
	// Git is the fixture's stand-in for gitdb, for tests to push to.
	Git *FakeGit
}

// New builds the handler: the same generated handlers mounted at /api/v1
// (bearer tokens) and /api/ui (session cookie plus cross-origin protection).
func New(s *Server) http.Handler {
	mux := http.NewServeMux()
	for _, m := range []struct{ prefix, surface string }{{"/api/v1", "public"}, {"/api/ui", "ui"}} {
		strict := api.NewStrictHandlerWithOptions(s,
			// Run order is the reverse of this list: surface, authorize, agentPolicy, audit.
			[]StrictMiddlewareFunc{s.audit, s.agentPolicy, s.authorize, surface(m.surface)},
			api.StrictHTTPServerOptions{RequestErrorHandlerFunc: requestError, ResponseErrorHandlerFunc: responseError})
		h := api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
			BaseURL:          m.prefix,
			ErrorHandlerFunc: requestError,
		})
		h = validator(m.prefix)(h)
		if m.surface == "ui" {
			h = s.sessionAuth(h)
			cop := http.NewCrossOriginProtection()
			cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeProblem(w, r, problem(http.StatusForbidden, "cross_origin", "Cross-origin request refused."))
			}))
			h = cop.Handler(h)
		} else {
			h = s.bearerAuth(h)
		}
		mux.Handle(m.prefix+"/", h)
	}
	return mux
}

// validator checks requests against the spec (patterns, lengths, enums,
// required fields), which the strict server's binding does not.
func validator(prefix string) func(http.Handler) http.Handler {
	spec, err := api.GetSwagger()
	if err != nil {
		panic(err)
	}
	spec.Servers = nil // matched by Prefix instead
	return middleware.OapiRequestValidatorWithOptions(spec, &middleware.Options{
		Prefix: prefix,
		Options: openapi3filter.Options{
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc, // authn is ours
			MultiError:         true,
		},
		ErrorHandlerWithOpts: func(ctx context.Context, err error, w http.ResponseWriter, r *http.Request, _ middleware.ErrorHandlerOpts) {
			validationError(w, r, err)
		},
	})
}

func (s *Server) bearerAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "" {
			tok, ok := strings.CutPrefix(h, "Bearer ")
			c := s.tokens[tok]
			if !ok || c == nil || s.principals[c.Principal] == nil {
				writeProblem(w, r, problem(http.StatusUnauthorized, "unauthenticated", "Invalid token."))
				return
			}
			ctx := context.WithValue(r.Context(), principalKey, s.principals[c.Principal])
			r = r.WithContext(context.WithValue(ctx, credentialKey, c))
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) sessionAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("__Host-session"); err == nil {
			// Sessions are for humans: an agent credential is never a session,
			// so x-agent approval (202) can't happen on /api/ui.
			if cred := s.tokens[c.Value]; cred != nil && s.principals[cred.Principal] != nil &&
				s.principals[cred.Principal].Kind != "agent" {
				p := s.principals[cred.Principal]
				r = r.WithContext(context.WithValue(r.Context(), principalKey, p))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// lookupRepo finds the repo named by the path, deleted or not.
func (s *Server) lookupRepo(r *http.Request) *repoRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id := r.PathValue("repo_id"); id != "" {
		return s.repos[id]
	}
	owner, name := strings.ToLower(r.PathValue("owner")), strings.ToLower(r.PathValue("repo"))
	var deleted *repoRow
	for _, repo := range s.repos {
		if strings.ToLower(repo.Owner) == owner && strings.ToLower(repo.Name) == name {
			if repo.DeletedAt.IsZero() {
				return repo
			}
			deleted = repo
		}
	}
	return deleted
}

func (s *Server) orgExists(login string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.orgs[login]
	return ok
}

// Advance moves the fixture clock forward, for expiry tests.
func (s *Server) Advance(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().Add(d)
	s.now = func() time.Time { return now }
}
