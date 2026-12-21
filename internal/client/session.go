package client

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Session modes: what one coding session's client does.
const (
	// ModeRun serves the MCP tools and keeps the graph in sync.
	ModeRun = "run"
	// ModeMCP serves the MCP tools only.
	ModeMCP = "mcp"
	// ModeWatch keeps the graph in sync, with no MCP server.
	ModeWatch = "watch"
)

// SessionConfig configures one coding session's client: what
// `codeboard client run`, `mcp` and `watch` run in process, and what a
// daemon runs for each shim connection.
type SessionConfig struct {
	// Dir is any directory in the repository.
	Dir string
	// Server, Scope and Repo override Getenv's CODEBOARD_SERVER,
	// CODEBOARD_SCOPE and CODEBOARD_REPO when set (command-line flags).
	Server, Scope, Repo string
	// Getenv reads every other setting (SessionEnv); default none.
	Getenv Getenv
	Mode   string
	// Transport carries MCP to the agent host; default stdio.
	Transport mcp.Transport
	// Shared is what this session shares with others in the process;
	// default its own.
	Shared    *Shared
	Logger    *slog.Logger
	UserAgent string
	Version   string
	// Started, when set, is told the session's agent identity once it is
	// registered (nil if it runs without one), before MCP is served.
	Started func(*Identity)
}

// ErrSettings marks a session that cannot start for its settings (no
// server or token), as opposed to a failure while running.
var ErrSettings = errors.New("client settings")

type settingsError struct{ msg string }

func (e *settingsError) Error() string   { return e.msg }
func (e *settingsError) Is(t error) bool { return t == ErrSettings }

// Settings is where and as whom a session connects.
type Settings struct {
	Server, Scope, Repo, Token, CAFile string
}

// ResolveSettings reads c's settings and opens its repository, failing
// with ErrSettings for missing or invalid ones. A daemon calls it before
// accepting a shim, so the shim reports the problem itself.
func ResolveSettings(c SessionConfig) (Settings, *Repo, error) {
	getenv := c.getenv()
	s := Settings{Server: firstNonEmpty(c.Server, getenv("CODEBOARD_SERVER")),
		Scope: firstNonEmpty(c.Scope, getenv("CODEBOARD_SCOPE")), Repo: firstNonEmpty(c.Repo, getenv("CODEBOARD_REPO")),
		Token: getenv("CODEBOARD_TOKEN"), CAFile: getenv("CODEBOARD_CA_FILE")}
	switch {
	case s.Server == "":
		return s, nil, &settingsError{"--server or CODEBOARD_SERVER is required"}
	case s.Token == "":
		return s, nil, &settingsError{"CODEBOARD_TOKEN is not set; create a token with `codeboard token create` or in the portal"}
	case s.Scope == "" && c.Mode != ModeMCP:
		return s, nil, &settingsError{"--scope or CODEBOARD_SCOPE is required"}
	case getenv("CODEBOARD_AGENT_TOKEN") != "" && getenv("CODEBOARD_AGENT_EPHEMERAL") == "1":
		return s, nil, &settingsError{"CODEBOARD_AGENT_TOKEN and CODEBOARD_AGENT_EPHEMERAL cannot both be set"}
	}
	repo, err := OpenRepo(firstNonEmpty(c.Dir, "."))
	if err != nil {
		return s, nil, &settingsError{err.Error()}
	}
	if s.Repo == "" {
		s.Repo = filepath.Base(repo.Root)
	}
	return s, repo, nil
}

func (c SessionConfig) getenv() Getenv {
	if c.Getenv == nil {
		return func(string) string { return "" }
	}
	return c.Getenv
}

// Watch holds the watcher for repo synced with s, starting it if needed
// (WatcherPool.Acquire).
func (sh *Shared) Watch(repo *Repo, s Settings, getenv Getenv, follower *Identity, userAgent string, logger *slog.Logger) (*Syncer, func(), error) {
	rt, err := sh.Transports.Get(s.Server, s.CAFile, s.Token)
	if err != nil {
		return nil, nil, &settingsError{"CODEBOARD_CA_FILE: " + err.Error()}
	}
	store, err := DefaultStateStore()
	if err != nil {
		return nil, nil, err
	}
	guard, err := DefaultGuard(repo.GitDir)
	if err != nil {
		return nil, nil, err
	}
	key := WatchKey{GitDir: repo.GitDir, Server: s.Server, CAFile: s.CAFile, Scope: s.Scope, Repo: s.Repo, TokenFP: fingerprint(s.Token)}
	syncer, release := sh.Watchers.Acquire(key, follower, func(id *Identity) *Syncer {
		return buildSyncer(repo, s, getenv, rt, store, &guard, id, userAgent, logger)
	})
	return syncer, release, nil
}

// NewSyncer is a Syncer for repo with s, acting as the user alone (no
// agent): `codeboard client sync`.
func NewSyncer(repo *Repo, s Settings, getenv Getenv, userAgent string, logger *slog.Logger) (*Syncer, error) {
	rt, err := TransportWithCA(s.CAFile)
	if err != nil {
		return nil, &settingsError{"CODEBOARD_CA_FILE: " + err.Error()}
	}
	store, err := DefaultStateStore()
	if err != nil {
		return nil, err
	}
	guard, err := DefaultGuard(repo.GitDir)
	if err != nil {
		return nil, err
	}
	return buildSyncer(repo, s, getenv, rt, store, &guard, &Identity{}, userAgent, logger), nil
}

func buildSyncer(repo *Repo, s Settings, getenv Getenv, rt http.RoundTripper, store StateStore, guard *Guard, id *Identity,
	userAgent string, logger *slog.Logger) *Syncer {
	api := &API{Base: s.Server, Token: s.Token, UserAgent: userAgent, Identity: id,
		HTTP: &http.Client{Timeout: 5 * time.Minute, Transport: rt}}
	sy := &Syncer{Repo: repo, Store: store, Scope: s.Scope, RepoName: s.Repo, Logger: logger, API: api,
		Source: LoadSourceOptionsFrom(repo.Root, getenv), Guard: guard,
		NoReport: reportOff(getenv), NoDecisions: decisionsOff(getenv), NoAnalyze: analyzeOff(getenv), ModCache: GoModCache(getenv)}
	if localGraphOn(getenv) {
		if l, err := NewLocalGraph(sy); err != nil {
			logger.Warn("local graph index off", "err", err)
		} else {
			sy.Local = l
		}
	}
	return sy
}

// RunSession runs one session until ctx ends or, with MCP, the agent host
// disconnects.
func RunSession(ctx context.Context, c SessionConfig) error {
	getenv := c.getenv()
	st, repo, err := ResolveSettings(c)
	if err != nil {
		return err
	}
	server, scope, repoName, token := st.Server, st.Scope, st.Repo, st.Token
	logger := c.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	shared := c.Shared
	if shared == nil {
		shared = NewShared(ctx, logger)
	}
	rt, err := shared.Transports.Get(server, st.CAFile, token)
	if err != nil {
		return &settingsError{"CODEBOARD_CA_FILE: " + err.Error()}
	}
	guard, err := DefaultGuard(repo.GitDir)
	if err != nil {
		return err
	}
	identity := &Identity{}
	api := &API{Base: server, Token: token, UserAgent: c.UserAgent, Identity: identity,
		HTTP: &http.Client{Timeout: 5 * time.Minute, Transport: rt}}
	hostSession := getenv("CLAUDE_CODE_SESSION_ID")

	agent, err := NewAgentFrom(api, server, repo, repoName, scope, getenv, logger)
	if err != nil {
		return &settingsError{err.Error()}
	}
	registered := true
	if err := agent.Register(ctx); err != nil {
		if getenv("CODEBOARD_AGENT_TOKEN") != "" {
			return err
		}
		// Signals and agent attribution need the agent; graph sync and the
		// forwarded tools work without it.
		logger.Warn("running without an agent identity", "err", err)
		registered = false
	} else {
		actx, stop := context.WithCancel(ctx)
		done := make(chan struct{}, 2)
		go func() { agent.Run(actx); done <- struct{}{} }()
		inbox, err := DefaultInbox(repo.GitDir)
		if err != nil {
			stop()
			<-done
			return err
		}
		// The hook finds this session through the agent host's session id
		// (Claude Code sets it for MCP servers and hooks alike).
		go func() { agent.Subscribe(actx, inbox, hostSession); done <- struct{}{} }()
		defer func() { stop(); <-done; <-done }()
	}
	if c.Started != nil {
		if registered {
			c.Started(identity)
		} else {
			c.Started(nil)
		}
	}

	var syncer *Syncer
	if c.Mode != ModeMCP {
		var follower *Identity
		if registered {
			follower = identity
		}
		s, release, err := shared.Watch(repo, st, getenv, follower, c.UserAgent, logger)
		if err != nil {
			return err
		}
		defer release()
		syncer = s
	}
	if c.Mode == ModeWatch {
		<-ctx.Done()
		return nil
	}

	opts := ProxyOptions{Server: server, Token: token, UserAgent: c.UserAgent, Version: c.Version, Logger: logger,
		HTTPTransport: rt, Identity: identity, Guard: &guard, SessionID: hostSession, Transport: c.Transport,
		Tools: shared.Tools, RepoRoot: repo.Root, Syncer: syncer,
		OpenSyncer: func(dir, scopeName, name string) (*Syncer, error) {
			r, err := OpenRepo(dir)
			if err != nil {
				return nil, err
			}
			s, err := syncSettings(st, repo, r, scopeName, name)
			if err != nil {
				return nil, err
			}
			store, err := DefaultStateStore()
			if err != nil {
				return nil, err
			}
			g, err := DefaultGuard(r.GitDir)
			if err != nil {
				return nil, err
			}
			return buildSyncer(r, s, getenv, rt, store, &g, identity, c.UserAgent, logger), nil
		},
		Defaults: func() map[string]string {
			d := map[string]string{"scope": scope, "repo": repoName}
			if h, err := repo.Head(); err == nil && h.Ref != "HEAD" {
				d["ref"] = h.Ref
			}
			return d
		}}
	// Pull request tools, when a GitHub token is set and origin is on
	// GitHub.
	if gh := GitHubFrom(repo, getenv); gh != nil {
		opts.PRs = gh
	}
	return ServeMCP(ctx, opts)
}

// NewAgentFrom configures repo's worktree agent from getenv's
// CODEBOARD_AGENT_* settings.
func NewAgentFrom(api *API, server string, repo *Repo, repoName, scope string, getenv Getenv, logger *slog.Logger) (*Agent, error) {
	store, err := DefaultAgentStore()
	if err != nil {
		return nil, err
	}
	a := &Agent{API: api, Store: store, Server: server, Worktree: repo.GitDir, Name: getenv("CODEBOARD_AGENT_NAME"),
		Repo: repoName, EnvToken: getenv("CODEBOARD_AGENT_TOKEN"), Ephemeral: getenv("CODEBOARD_AGENT_EPHEMERAL") == "1",
		Logger: logger,
		Branch: func() string {
			if h, err := repo.Head(); err == nil && h.Ref != "HEAD" {
				return h.Ref
			}
			return ""
		}}
	if scope != "" {
		a.Scopes = []string{scope}
	}
	if a.EnvToken != "" && a.Ephemeral {
		return nil, errors.New("CODEBOARD_AGENT_TOKEN and CODEBOARD_AGENT_EPHEMERAL cannot both be set")
	}
	return a, nil
}

// syncSettings are the settings a codeboard_sync of r runs with in a
// session of sessionRepo with st: the scope and repository name given, else
// the session's scope, and the session's repository name for its own
// worktree or the directory's name for another.
func syncSettings(st Settings, sessionRepo, r *Repo, scope, name string) (Settings, error) {
	s := st
	s.Scope = firstNonEmpty(scope, st.Scope)
	switch {
	case name != "":
		s.Repo = name
	case r.GitDir == sessionRepo.GitDir:
		s.Repo = st.Repo
	default:
		s.Repo = filepath.Base(r.Root)
	}
	if s.Scope == "" {
		return s, errors.New("scope is required: this session has none")
	}
	return s, nil
}
