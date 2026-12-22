package client

import (
	"context"
	"errors"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Session modes: what one coding session's client does.
const (
	// ModeRun serves the MCP tools and keeps the local index.
	ModeRun = "run"
	// ModeMCP serves the MCP tools only, forwarding every call.
	ModeMCP = "mcp"
)

// SessionConfig configures one coding session's client: what
// `codeboard client run` and `mcp` run in process, and what a daemon runs
// for each shim connection.
type SessionConfig struct {
	// Dir is any directory in the repository.
	Dir string
	// URL and Repo (owner/repo) override Getenv's HAGANE_URL and
	// HAGANE_REPO when set (command-line flags).
	URL, Repo string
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
	// Started, when set, is called once the session is set up, before MCP
	// is served.
	Started func()
}

// ErrSettings marks a session that cannot start for its settings (no
// URL, token or repository), as opposed to a failure while running.
var ErrSettings = errors.New("client settings")

type settingsError struct{ msg string }

func (e *settingsError) Error() string   { return e.msg }
func (e *settingsError) Is(t error) bool { return t == ErrSettings }

// ResolveSettings reads c's settings and opens its repository, failing
// with ErrSettings for missing or invalid ones. A daemon calls it before
// accepting a shim, so the shim reports the problem itself.
func ResolveSettings(c SessionConfig) (Settings, *Repo, error) {
	getenv := c.getenv()
	s := Settings{URL: firstNonEmpty(c.URL, getenv("HAGANE_URL")), Token: getenv("HAGANE_TOKEN"), CAFile: getenv("HAGANE_CA_FILE")}
	switch {
	case s.URL == "":
		return s, nil, &settingsError{"--url or HAGANE_URL is required"}
	case s.Token == "":
		return s, nil, &settingsError{"HAGANE_TOKEN is not set; create a personal access token in Hagane's settings, or use an agent's credential"}
	}
	repo, err := OpenRepo(firstNonEmpty(c.Dir, "."))
	if err != nil {
		return s, nil, &settingsError{err.Error()}
	}
	if full := firstNonEmpty(c.Repo, getenv("HAGANE_REPO")); full != "" {
		if s.Owner, s.Repo, err = ParseFullName(full); err != nil {
			return s, nil, &settingsError{"HAGANE_REPO: " + err.Error()}
		}
	} else if s.Owner, s.Repo, err = repo.RemoteRepo(s.URL); err != nil {
		return s, nil, &settingsError{err.Error()}
	}
	return s, repo, nil
}

func (c SessionConfig) getenv() Getenv {
	if c.Getenv == nil {
		return func(string) string { return "" }
	}
	return c.Getenv
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// Watch holds the indexer for repo, starting it if needed
// (WatcherPool.Acquire); pin holds it for the daemon's watch list rather
// than a session. It is nil, with nothing to release, when getenv turns
// the local index off.
func (sh *Shared) Watch(repo *Repo, s Settings, getenv Getenv, pin bool, logger *slog.Logger) (*Indexer, func(), error) {
	if !localGraphOn(getenv) {
		return nil, func() {}, nil
	}
	guard, err := DefaultGuard(repo.GitDir)
	if err != nil {
		return nil, nil, err
	}
	local, err := NewLocalGraph(repo, s, logger)
	if err != nil {
		return nil, nil, err
	}
	key := WatchKey{GitDir: repo.GitDir, URL: s.URL, Owner: s.Owner, Repo: s.Repo}
	x, release := sh.Watchers.Acquire(key, pin, func() *Indexer {
		return &Indexer{Repo: repo, Local: local, Logger: logger, Guard: &guard}
	})
	return x, release, nil
}

// RunSession runs one session until ctx ends or the agent host
// disconnects.
func RunSession(ctx context.Context, c SessionConfig) error {
	getenv := c.getenv()
	st, repo, err := ResolveSettings(c)
	if err != nil {
		return err
	}
	logger := c.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	shared := c.Shared
	if shared == nil {
		shared = NewShared(ctx, logger)
	}
	rt, err := shared.Transports.Get(st.URL, st.CAFile, st.Token)
	if err != nil {
		return &settingsError{"HAGANE_CA_FILE: " + err.Error()}
	}
	guard, err := DefaultGuard(repo.GitDir)
	if err != nil {
		return err
	}
	opts := ProxyOptions{Server: st.URL, Token: st.Token, UserAgent: c.UserAgent, Version: c.Version, Logger: logger,
		HTTPTransport: rt, Guard: &guard, SessionID: getenv("CLAUDE_CODE_SESSION_ID"), Transport: c.Transport,
		Tools: shared.Tools, RepoRoot: repo.Root,
		Defaults: func() map[string]string {
			d := map[string]string{"owner": st.Owner, "repo": st.Repo}
			if h, err := repo.Head(); err == nil && h.Ref != "HEAD" {
				d["ref"] = h.Ref
			}
			return d
		}}
	if c.Mode != ModeMCP {
		x, release, err := shared.Watch(repo, st, getenv, false, logger)
		if err != nil {
			return err
		}
		defer release()
		if x != nil {
			rest, err := st.REST(rt, c.UserAgent)
			if err != nil {
				return err
			}
			opts.Local, opts.Built = x.Local, &Built{REST: rest, Settings: st}
		}
	}
	if c.Started != nil {
		c.Started()
	}
	return ServeMCP(ctx, opts)
}
