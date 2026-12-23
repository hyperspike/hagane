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

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/issuer"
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
// task stops, its git access does too.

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

// gitExchangeTTL bounds the git tokens a job's token is exchanged for: a
// clone or push authenticates once, when it starts.
const gitExchangeTTL = 5 * time.Minute

// GitProxy serves git over HTTPS, proxied to gitdb's router at target.
func (s *Server) GitProxy(target *url.URL) http.Handler {
	rp := &httputil.ReverseProxy{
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
		if _, pw, ok := r.BasicAuth(); ok && strings.HasPrefix(pw, actions.JobTokenPrefix) {
			tok, code := s.exchangeJobToken(r.Context(), pw, owner+"/"+repo, service == "git-receive-pack")
			if code != 0 {
				if code == http.StatusUnauthorized {
					w.Header().Set("WWW-Authenticate", `Basic realm="hagane"`)
				}
				http.Error(w, http.StatusText(code), code)
				return
			}
			r = r.Clone(r.Context())
			r.SetBasicAuth("x-access-token", tok)
		}
		rp.ServeHTTP(w, r)
	})
}

// exchangeJobToken is the bot's git token for a job's token, used on
// path; push asks to write. A status is returned instead when the token
// isn't a running task's (401) or isn't for path (404), or Hagane can't
// sign (503).
func (s *Server) exchangeJobToken(ctx context.Context, secret, path string, push bool) (string, int) {
	if s.issuer == nil {
		return "", http.StatusServiceUnavailable
	}
	q := s.store.Queries()
	row, err := q.ActionsGit(ctx, db.ActionsGitParams{Secret: hashSecret(secret), Now: s.now()})
	if store.NotFound(err) {
		return "", http.StatusUnauthorized
	}
	if err != nil {
		slog.ErrorContext(ctx, "git proxy: a job token", "err", err)
		return "", http.StatusInternalServerError
	}
	if !strings.EqualFold(row.RepoPath, path) || row.RepoGitdb == 0 {
		return "", http.StatusNotFound
	}
	canPush := slices.Contains(row.Perms, "repo.branches.write")
	if push && !canPush {
		return "", http.StatusForbidden
	}
	if err := s.actionsBotInGitdb(ctx, row); err != nil {
		slog.ErrorContext(ctx, "git proxy: the Actions bot in gitdb", "err", err)
		return "", http.StatusServiceUnavailable
	}
	scope := map[string]any{"repos": []int64{row.RepoGitdb}}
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
