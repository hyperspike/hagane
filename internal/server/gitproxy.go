package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/spiffe"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Git over HTTPS at Hagane's own URL (/{owner}/{repo}.git/..., or without
// .git, as actions/checkout asks): proxied to
// gitdb's smart-HTTP router. A credential gitdb accepts (a git token, a
// gitdb token) passes through as is. A job's token (S4 A3) is exchanged,
// request by request, for a git token of its Actions bot that gitdb
// accepts: scoped to the task's repo, read-only unless the job may push,
// and good for a few minutes. The job never holds it, so the moment its
// task stops, its git access does too. A person's or bot's API token is
// exchanged the same way, for the one repo and within what the token may do.

// gitPath is a smart-HTTP request: the repo, and what's asked of it.
var gitPath = regexp.MustCompile(`^/([A-Za-z0-9][A-Za-z0-9._-]*)/([A-Za-z0-9][A-Za-z0-9._-]*?)(\.git)?/(info/refs|git-upload-pack|git-receive-pack)$`)

// gitRequest is r's owner, repo and service, when it's git's: a pack
// request, or a ref advertisement asking for one (so the SPA keeps
// /{owner}/{repo}/info/refs as a page).
func gitRequest(r *http.Request) (owner, repo, service string, ok bool) {
	m := gitPath.FindStringSubmatch(r.URL.Path)
	if m == nil {
		return "", "", "", false
	}
	service = m[4]
	if service == "info/refs" {
		service = r.URL.Query().Get("service")
		if service != "git-upload-pack" && service != "git-receive-pack" {
			return "", "", "", false
		}
	} else if r.Method != http.MethodPost {
		return "", "", "", false
	}
	return m[1], m[2], service, true
}

// IsGitPath says whether r is git's.
func IsGitPath(r *http.Request) bool { _, _, _, ok := gitRequest(r); return ok }

// gitUsers makes and links gitdb users: the gitdb adapter does.
type gitUsers interface {
	ProvisionUser(ctx context.Context, login string) (int64, string, error)
	LinkIdentity(ctx context.Context, user, issuer, subject string) error
}

// agentHiddenGit is what git shows an agent refused a repo that hides
// files from agents (docs/design/agent-hidden-files.md).
const agentHiddenGit = "This repository hides files from agents, so an agent can't clone, fetch or push it over git. Use Hagane's API or MCP."

// gitExchangeTTL bounds the git tokens a job's token is exchanged for: a
// clone or push authenticates once, when it starts.
const gitExchangeTTL = 5 * time.Minute

// GitProxy serves git over HTTPS, proxied to gitdb's router at target
// through rt (nil: http.DefaultTransport).
func (s *Server) GitProxy(target *url.URL, rt http.RoundTripper) http.Handler {
	rp := &httputil.ReverseProxy{
		Transport: rt,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
			// The client's address (behind HAGANE_TRUSTED_PROXIES, the one
			// they gave), for gitdb's trusted_proxies to pass on: IP
			// allowlists decide by it. Rewrite drops what the client sent.
			pr.SetXForwarded()
			// gitdb's paths end in .git.
			if m := gitPath.FindStringSubmatch(pr.In.URL.Path); m != nil {
				pr.Out.URL.Path = strings.TrimSuffix(target.Path, "/") + "/" + m[1] + "/" + m[2] + ".git/" + m[4]
				pr.Out.URL.RawPath = ""
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.WarnContext(r.Context(), "git proxy", "err", err)
			http.Error(w, "gitdb is unavailable", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner, repo, service, ok := gitRequest(r)
		if !ok {
			http.NotFound(w, r)
			return
		}
		// In maintenance a push is refused here, with the reason, before
		// its pack is sent (authz refuses it too, for SSH and for gitdb's
		// own tokens).
		if service == "git-receive-pack" && !s.acceptingWrites() {
			s.writeMaintenance(w, false)
			return
		}
		// An enterprise whose own key is unavailable is locked, git too
		// (customer-kms.md §4). SSH goes to gitdb, which doesn't know.
		if s.keys != nil {
			if eid, err := s.store.Queries().TenantOrgEnterprise(r.Context(), owner); err == nil && s.tenantLocked(r.Context(), eid.String()) {
				http.Error(w, tenantKeyUnavailable().Detail, http.StatusServiceUnavailable)
				return
			}
		}
		secret := basicSecret(r)
		if strings.HasPrefix(secret, actions.JobTokenPrefix) {
			// An agent's run can't check out a repo that hides files
			// from agents, as the agent itself can't clone it.
			if hidden, err := s.store.Queries().ActionsGitHidden(r.Context(), db.ActionsGitHiddenParams{Secret: hashSecret(secret), Now: s.now()}); err != nil {
				slog.ErrorContext(r.Context(), "git proxy: agent-hidden files", "err", err)
				http.Error(w, "Hagane is unavailable.", http.StatusServiceUnavailable)
				return
			} else if hidden {
				http.Error(w, agentHiddenGit, http.StatusForbidden)
				return
			}
			tok, code := s.exchangeJobToken(r, secret, owner, repo, service)
			if code != 0 {
				if code == http.StatusUnauthorized {
					w.Header().Set("WWW-Authenticate", `Basic realm="hagane"`)
				}
				http.Error(w, http.StatusText(code), code)
				return
			}
			r = r.Clone(r.Context())
			r.SetBasicAuth("x-access-token", tok)
		} else if secret != "" && !strings.HasPrefix(secret, gitdbToken) && (!spiffe.LooksLikeJWT(secret) || s.spiffe != nil) {
			// A JWT may be a bot's JWT-SVID, exchanged as its tokens are;
			// any other (a git token Hagane issued) is gitdb's to judge.
			tok, err := s.exchangeAPIToken(r, secret, owner, repo, service == "git-receive-pack")
			if err != nil {
				code, msg := http.StatusServiceUnavailable, "Hagane is unavailable."
				var p *Problem
				if errors.As(err, &p) && p.Status < http.StatusInternalServerError {
					code, msg = p.Status, p.Detail
				} else {
					slog.ErrorContext(r.Context(), "git proxy: an API token", "err", err)
				}
				http.Error(w, msg, code) // git shows plain text
				return
			}
			if tok != "" {
				r = r.Clone(r.Context())
				r.SetBasicAuth("x-access-token", tok)
			}
		}
		rp.ServeHTTP(w, r)
	})
}

// basicSecret is the token a git client signs in with: the password, or,
// as Renovate and others do, the user name with nothing in the password.
func basicSecret(r *http.Request) string {
	user, pw, _ := r.BasicAuth()
	if pw == "" || pw == "x-oauth-basic" { // #nosec G101 -- x-oauth-basic is the placeholder password git clients send, not a secret
		return user
	}
	return pw
}

// exchangeAPIToken is a git token for an API token's principal, or a
// bot's JWT-SVID's, for the one repo, read-only unless it may push there;
// empty when the secret is neither, for gitdb to judge.
func (s *Server) exchangeAPIToken(r *http.Request, secret, owner, name string, push bool) (string, error) {
	ctx := r.Context()
	p, c, err := s.authenticate(ctx, secret)
	if err != nil {
		return "", err
	}
	if p == nil || c.Kind != "token" && c.Kind != "svid" {
		return "", nil
	}
	if s.issuer == nil {
		return "", problem(http.StatusServiceUnavailable, "not_configured", "Hagane doesn't issue git tokens here.")
	}
	// An agent uses git only with a running task's token (00155), on the
	// task's repo; it writes only under its own agent/<login>/.
	var taskRepo uuid.UUID
	if p.Kind == "agent" {
		cid, err := uuid.Parse(c.ID)
		if err != nil {
			return "", err
		}
		rows, err := s.store.Queries().AgentTaskGit(ctx, cid)
		if err != nil {
			return "", err
		}
		if len(rows) == 0 {
			return "", problem(http.StatusForbidden, "forbidden", "Agents use git over HTTPS only with a running task's token.")
		}
		if err := s.agentInGitdb(ctx, rows[0]); err != nil {
			slog.ErrorContext(ctx, "git proxy: an agent in gitdb", "err", err)
			return "", problem(http.StatusServiceUnavailable, "unavailable", "Hagane can't reach gitdb for the agent's account.")
		}
		taskRepo = rows[0].RepoID
	}
	tx, qs, err := s.store.Tx(ctx, callerOf(p, c, r), true)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	gid, err := qs.CurrentGitdbID(ctx)
	if err != nil {
		return "", err
	}
	if gid == 0 {
		return "", problem(http.StatusForbidden, "not_in_gitdb", "Your account isn't in gitdb yet. Ask an administrator to sync it.")
	}
	const read, write = "repo.contents.read", "repo.branches.write"
	hidden := problem(http.StatusNotFound, "not_found", "Repository not found.")
	// <repo>.wiki is the repo's wiki (00270), read and pushed as the repo is.
	wiki := strings.HasSuffix(strings.ToLower(name), ".wiki")
	if wiki {
		name = name[:len(name)-len(".wiki")]
	}
	a, err := qs.AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: owner, Name: name})
	if store.NotFound(err) || err == nil && a.Deleted {
		return "", hidden
	}
	if err != nil {
		return "", err
	}
	need := read
	if push {
		need = write
	}
	if !slices.Contains(a.Effective, need) {
		switch {
		case a.Sso != "" && slices.Contains(a.Held, need):
			return "", ssoRequired(a.Sso)
		case !slices.Contains(a.Effective, read):
			return "", hidden
		}
		return "", problem(http.StatusForbidden, "forbidden", "This token can't push to this repository.")
	}
	if taskRepo != uuid.Nil && a.RepoID != taskRepo {
		return "", hidden
	}
	// gitdb's AuthzProvider refuses it too (and over SSH); this says why
	// first. A push needs the history, so it's refused as well.
	if p.Kind != "user" {
		h, err := qs.AgentHiddenPaths(ctx, a.RepoID)
		if err != nil {
			return "", err
		}
		if len(h.OrgPatterns)+len(h.RepoPatterns) > 0 {
			return "", problem(http.StatusForbidden, "hidden_from_agents", agentHiddenGit)
		}
	}
	repo, err := qs.GetRepo(ctx, a.RepoID)
	if err != nil {
		return "", err
	}
	row := fromGetRepo(repo)
	if row.GitdbID == 0 {
		return "", hidden
	}
	gitdbRepo := row.GitdbID
	if wiki {
		w, err := qs.RepoWiki(ctx, a.RepoID)
		if err != nil {
			return "", err
		}
		if !w.WikiEnabled || w.WikiGitdbID == 0 {
			return "", hidden
		}
		gitdbRepo = w.WikiGitdbID
	}
	scope := map[string]any{"repos": []int64{gitdbRepo}}
	if !slices.Contains(a.Effective, write) {
		scope["max_role"] = "read"
	}
	tok, _, err := s.issuer.Sign(ctx, issuer.Token{Subject: p.ID, Audience: GitdbAudience, TTL: gitExchangeTTL,
		Claims: map[string]any{"preferred_username": strings.ToLower(p.Login), "gitdb_scope": scope}})
	if err != nil {
		return "", err
	}
	// The token was used, over git: where from is a sighting, as on the
	// API (bearerAuth's), and the org's, as after authorize. gitdb sees
	// only the git token it's exchanged for, which names no credential.
	s.sight(r, p, c)
	if org, err := uuid.Parse(row.OrgID); err == nil {
		eid, _ := uuid.Parse(row.Enterprise)
		s.sightOrg(r, p, c, org, eid, owner)
	}
	return tok, nil
}

// exchangeJobToken is the bot's git token for a job's token, used on
// owner/repo for service; git-receive-pack asks to write. Another repo
// than the job's own is read-only, where hagane_job_cross_repos_perms
// lets the job read it, and audited (actions.repo.read). A status is
// returned instead when the token isn't a running task's (401), may not
// read the repo (404) or write it (403), or Hagane can't sign or audit
// (503).
func (s *Server) exchangeJobToken(r *http.Request, secret, owner, repo, service string) (string, int) {
	ctx := r.Context()
	if s.issuer == nil {
		return "", http.StatusServiceUnavailable
	}
	push := service == "git-receive-pack"
	q := s.store.Queries()
	row, err := q.ActionsGit(ctx, db.ActionsGitParams{Secret: hashSecret(secret), Now: s.now()})
	if store.NotFound(err) {
		return "", http.StatusUnauthorized
	}
	if err != nil {
		slog.ErrorContext(ctx, "git proxy: a job token", "err", err)
		return "", http.StatusInternalServerError
	}
	gitdbRepo := row.RepoGitdb
	canPush := slices.Contains(row.Perms, "repo.branches.write")
	if !strings.EqualFold(row.RepoPath, owner+"/"+repo) {
		// Another repo: only to read, and only as the job may.
		x, err := q.ActionsGitCross(ctx, db.ActionsGitCrossParams{Secret: hashSecret(secret), Owner: owner, Name: repo, Now: s.now()})
		if store.NotFound(err) || err == nil && (!slices.Contains(x.Perms, "repo.contents.read") || x.RepoGitdb == 0) {
			return "", http.StatusNotFound
		}
		if err != nil {
			slog.ErrorContext(ctx, "git proxy: a job token on another repo", "err", err)
			return "", http.StatusInternalServerError
		}
		if push {
			return "", http.StatusForbidden
		}
		if _, err := q.ActionsCrossRead(context.WithoutCancel(ctx), db.ActionsCrossReadParams{Credential: x.CredentialID, Repo: x.RepoID,
			Via: "git", Operation: service, SourceIp: sourceIP(r), UserAgent: r.UserAgent(), At: s.now()}); err != nil {
			slog.ErrorContext(ctx, "git proxy: auditing a job token's read of another repo", "err", err)
			return "", http.StatusServiceUnavailable
		}
		gitdbRepo, canPush = x.RepoGitdb, false
	}
	if gitdbRepo == 0 {
		return "", http.StatusNotFound
	}
	if push && !canPush {
		return "", http.StatusForbidden
	}
	if err := s.actionsBotInGitdb(ctx, row); err != nil {
		slog.ErrorContext(ctx, "git proxy: the Actions bot in gitdb", "err", err)
		return "", http.StatusServiceUnavailable
	}
	scope := map[string]any{"repos": []int64{gitdbRepo}}
	if !canPush {
		scope["max_role"] = "read"
	}
	tok, _, err := s.issuer.Sign(ctx, issuer.Token{Subject: row.Bot.String(), Audience: GitdbAudience, TTL: gitExchangeTTL,
		Claims: map[string]any{"preferred_username": strings.ToLower(row.BotLogin), "gitdb_scope": scope}})
	if err != nil {
		slog.ErrorContext(ctx, "git proxy: signing", "err", err)
		return "", http.StatusServiceUnavailable
	}
	return tok, 0
}

// actionsBotInGitdb makes the Actions bot's gitdb user and links it to
// Hagane's issuer, the first time it's needed.
func (s *Server) actionsBotInGitdb(ctx context.Context, row db.ActionsGitRow) error {
	iss := s.issuer.URL()
	if row.BotGitdb != 0 && row.BotIssuer == iss {
		return nil
	}
	gu, ok := s.git.(gitUsers)
	if !ok {
		return errNoGitUsers
	}
	name := strings.ToLower(row.BotLogin)
	gid := row.BotGitdb
	if gid == 0 {
		var err error
		if gid, name, err = gu.ProvisionUser(ctx, row.BotLogin); err != nil {
			return err
		}
	}
	if err := gu.LinkIdentity(ctx, name, iss, row.Bot.String()); err != nil {
		return err
	}
	return s.store.Queries().ActionsBotGitdb(ctx, db.ActionsBotGitdbParams{Bot: row.Bot, GitdbID: gid, Issuer: iss})
}

var errNoGitUsers = errors.New("this gitdb can't make users")

// personalOrgInGitdb makes sure of a user's personal org in gitdb, which
// gitdb makes with the user, so it makes the user if gitdb hasn't one yet:
// someone signed in by an identity provider has none until
// sync-gitdb-users runs. A plain org by that name would hold the login,
// and gitdb would never take the user, as its users and orgs share one
// namespace. The user's gitdb id isn't recorded here: sync-gitdb-users
// finds the user and records it. Where gitdb already has a plain org
// named so, as one made before this was so, that org is used.
func (s *Server) personalOrgInGitdb(ctx context.Context, org string) error {
	gu, ok := s.git.(interface {
		ProvisionUser(ctx context.Context, login string) (int64, string, error)
	})
	if !ok {
		return s.git.CreateOrg(ctx, org)
	}
	_, _, err := gu.ProvisionUser(ctx, org)
	var pr *Problem
	if errors.As(err, &pr) && pr.Status == http.StatusNotFound {
		return s.git.CreateOrg(ctx, org)
	}
	return err
}

// agentInGitdb makes and links the agent's gitdb account, if it hasn't
// one for this issuer, as the Actions bot's is.
func (s *Server) agentInGitdb(ctx context.Context, row db.AgentTaskGitRow) error {
	iss := s.issuer.URL()
	if row.AgentGitdb != 0 && row.AgentIssuer == iss {
		return nil
	}
	gu, ok := s.git.(gitUsers)
	if !ok {
		return errNoGitUsers
	}
	name, gid := strings.ToLower(row.AgentLogin), row.AgentGitdb
	if gid == 0 {
		var err error
		if gid, name, err = gu.ProvisionUser(ctx, row.AgentLogin); err != nil {
			return err
		}
	}
	if err := gu.LinkIdentity(ctx, name, iss, row.AgentID.String()); err != nil {
		return err
	}
	return s.store.Queries().AgentGitdb(ctx, db.AgentGitdbParams{Agent: row.AgentID, GitdbID: gid, Issuer: iss})
}
