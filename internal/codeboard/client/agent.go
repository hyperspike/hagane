package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/genproto/googleapis/rpc/errdetails"

	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
)

// Identity is the agent and session this client acts as. Every request
// the client sends reads it, so a re-registration takes effect at once.
type Identity struct {
	mu      sync.RWMutex
	token   string
	session string
	handle  string
	// follow, when set, is another Identity whose headers requests carry
	// instead: a daemon's shared watcher acts as one of the sessions
	// attached to its worktree.
	follow atomic.Pointer[Identity]
}

// Follow makes requests read o's agent and session (nil: none of its own
// either, so requests carry only the user's credential).
func (i *Identity) Follow(o *Identity) {
	if o == i {
		o = nil
	}
	i.follow.Store(o)
}

// Handle is the agent's @person/agent-serial, or "" before registration.
func (i *Identity) Handle() string {
	if i == nil {
		return ""
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.handle
}

// Session is the current session id, or "".
func (i *Identity) Session() string {
	if i == nil {
		return ""
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.session
}

// SetToken sets an agent credential with no session (for one-off calls
// such as rotating an enrolled agent's credential).
func (i *Identity) SetToken(token string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.token = token
}

func (i *Identity) set(token, session, handle string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.token, i.session, i.handle = token, session, handle
}

func (i *Identity) headers() (token, session string) {
	if i == nil {
		return "", ""
	}
	if f := i.follow.Load(); f != nil {
		return f.headers()
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.token, i.session
}

// AgentRecord is what the client keeps for one worktree: the agent's
// credential and handle. It lives in a 0600 file in the user's cache
// directory; the worktree's path is used only to name the file.
type AgentRecord struct {
	Server  string `json:"server"`
	AgentID string `json:"agent_id"`
	Token   string `json:"token"`
	Handle  string `json:"handle"`
}

// AgentStore keeps AgentRecords, one per (server, worktree).
type AgentStore struct{ Dir string }

// DefaultAgentStore is the store in the user's cache directory.
func DefaultAgentStore() (AgentStore, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return AgentStore{}, err
	}
	return AgentStore{Dir: filepath.Join(dir, "codeboard", "agents")}, nil
}

func (s AgentStore) path(server, worktree string) string {
	sum := sha256.Sum256([]byte(server + "\x00" + worktree))
	return filepath.Join(s.Dir, hex.EncodeToString(sum[:12]))
}

// Lock serializes registration among the sessions of one worktree, so
// they share one agent instead of racing to create two.
func (s AgentStore) Lock(server, worktree string) (func(), error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.path(server, worktree)+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock agent record: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// Load returns the record, or an empty one.
func (s AgentStore) Load(server, worktree string) (AgentRecord, error) {
	b, err := os.ReadFile(s.path(server, worktree) + ".json")
	if errors.Is(err, fs.ErrNotExist) {
		return AgentRecord{}, nil
	}
	if err != nil {
		return AgentRecord{}, err
	}
	var rec AgentRecord
	if err := json.Unmarshal(b, &rec); err != nil || rec.Server != server {
		return AgentRecord{}, nil
	}
	return rec, nil
}

// Save writes the record atomically with mode 0600.
func (s AgentStore) Save(server, worktree string, rec AgentRecord) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	rec.Server = server
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".agent-*")
	if err != nil {
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), s.path(server, worktree)+".json")
}

// Clear removes the record (after the server refused its credential).
func (s AgentStore) Clear(server, worktree string) error {
	err := os.Remove(s.path(server, worktree) + ".json")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Agent registers this client as an agent and keeps its session live.
type Agent struct {
	API   *API
	Store AgentStore
	// Server and Worktree key the stored record; Worktree is the git
	// directory and never leaves the machine.
	Server, Worktree string
	// Name is the wanted name for a new agent (CODEBOARD_AGENT_NAME);
	// default Repo.
	Name   string
	Repo   string
	Branch func() string
	Scopes []string
	// EnvToken is an enrolled agent's credential (CODEBOARD_AGENT_TOKEN).
	// When set, no record is read or written, and a refused credential is
	// an error rather than a reason to register a new agent.
	EnvToken string
	// Ephemeral registers a new agent each run, retired when it ends.
	Ephemeral bool
	// HeartbeatEvery defaults to one minute, well inside the server's
	// five-minute session lifetime.
	HeartbeatEvery time.Duration
	Logger         *slog.Logger

	regMu sync.Mutex
}

// reregister registers again after the server refused session failed,
// unless another loop already did (the session has changed since).
func (a *Agent) reregister(ctx context.Context, failed string) error {
	a.regMu.Lock()
	defer a.regMu.Unlock()
	if a.API.Identity.Session() != failed {
		return nil
	}
	return a.register(ctx)
}

// Register creates or re-attaches to this worktree's agent and starts a
// session, then points the API's Identity at it.
func (a *Agent) Register(ctx context.Context) error {
	a.regMu.Lock()
	defer a.regMu.Unlock()
	return a.register(ctx)
}

func (a *Agent) register(ctx context.Context) error {
	logger := a.logger()
	if a.API.Identity == nil {
		a.API.Identity = &Identity{}
	}
	if a.EnvToken != "" || a.Ephemeral {
		res, err := a.API.Register(ctx, a.EnvToken, a.request())
		if err != nil {
			var re *AgentRefused
			if errors.As(err, &re) && a.EnvToken != "" {
				return fmt.Errorf("CODEBOARD_AGENT_TOKEN was refused (%s): enrol the agent again", re.Reason)
			}
			return err
		}
		a.API.Identity.set(firstNonEmpty(res.GetAgentToken(), a.EnvToken), res.GetSessionId(), res.GetAgent().GetHandle())
		logger.Info("agent session started", "agent", res.GetAgent().GetHandle(), "ephemeral", a.Ephemeral)
		return nil
	}
	unlock, err := a.Store.Lock(a.Server, a.Worktree)
	if err != nil {
		return err
	}
	defer unlock()
	rec, err := a.Store.Load(a.Server, a.Worktree)
	if err != nil {
		return err
	}
	res, err := a.API.Register(ctx, rec.Token, a.request())
	var re *AgentRefused
	if errors.As(err, &re) && rec.Token != "" {
		// Stale: never carry on under it. A new agent takes its place.
		logger.Warn("stored agent was refused; registering a new agent", "agent", rec.Handle, "reason", re.Reason)
		if err := a.Store.Clear(a.Server, a.Worktree); err != nil {
			return err
		}
		rec = AgentRecord{}
		res, err = a.API.Register(ctx, "", a.request())
	}
	if err != nil {
		return err
	}
	if res.GetCreated() {
		rec = AgentRecord{AgentID: res.GetAgent().GetId(), Token: res.GetAgentToken(), Handle: res.GetAgent().GetHandle()}
		if err := a.Store.Save(a.Server, a.Worktree, rec); err != nil {
			return fmt.Errorf("save the new agent's credential: %w", err)
		}
		logger.Info("registered a new agent", "agent", rec.Handle)
	}
	a.API.Identity.set(rec.Token, res.GetSessionId(), res.GetAgent().GetHandle())
	logger.Info("agent session started", "agent", res.GetAgent().GetHandle())
	return nil
}

// Run sends heartbeats until ctx ends, starting a new session when the
// server reports the old one ended (a sleeping laptop), and ends the
// session on the way out.
func (a *Agent) Run(ctx context.Context) {
	logger := a.logger()
	every := a.HeartbeatEvery
	if every <= 0 {
		every = time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if err := a.API.EndSession(end); err != nil {
				logger.Debug("end session", "err", err)
			}
			cancel()
			return
		case <-t.C:
		}
		session := a.API.Identity.Session()
		err := a.API.Heartbeat(ctx)
		var re *AgentRefused
		switch {
		case err == nil:
		case errors.As(err, &re):
			logger.Info("agent session refused; registering again", "reason", re.Reason)
			if err := a.reregister(ctx, session); err != nil && ctx.Err() == nil {
				logger.Error("register agent", "err", err)
			}
		case ctx.Err() == nil:
			logger.Warn("heartbeat", "err", err)
		}
	}
}

func (a *Agent) request() *codeboardv1.RegisterRequest {
	req := &codeboardv1.RegisterRequest{Name: firstNonEmpty(a.Name, a.Repo), Repo: a.Repo, Scopes: a.Scopes,
		Ephemeral: a.Ephemeral}
	if a.Branch != nil {
		req.Branch = a.Branch()
	}
	return req
}

func (a *Agent) logger() *slog.Logger {
	if a.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return a.Logger
}

// AgentRefused is a refused agent credential or session; Reason is one of
// the reason* values.
type AgentRefused struct{ Reason string }

func (e *AgentRefused) Error() string { return "agent credential or session refused: " + e.Reason }

// agentRefusal extracts an AgentRefused from a failed RPC.
func agentRefusal(err error) *AgentRefused {
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeUnauthenticated {
		return nil
	}
	for _, d := range ce.Details() {
		if m, derr := connectproto.UnmarshalErrorDetail(d); derr == nil {
			if info, ok := m.(*errdetails.ErrorInfo); ok && info.GetReason() != "" {
				switch info.GetReason() {
				case reasonUnknown, reasonRetired, reasonSessionEnded, reasonSessionOther:
					return &AgentRefused{Reason: info.GetReason()}
				}
			}
		}
	}
	return nil
}

// setAgentHeaders adds the identity's agent credential and session.
func setAgentHeaders(h http.Header, id *Identity) {
	token, session := id.headers()
	if token != "" {
		h.Set(headerAgentToken, token)
	}
	if session != "" {
		h.Set(headerSession, session)
	}
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// The agent headers and refusal reasons Codeboard's server used. The
// client is redone on Hagane's credentials in G4 (docs/design/s5-graph.md).
const (
	headerAgentToken = "Codeboard-Agent-Token"
	headerSession    = "Codeboard-Session"

	reasonUnknown      = "agent_unknown"
	reasonRetired      = "agent_retired"
	reasonSessionEnded = "session_ended"
	reasonSessionOther = "session_unknown"
)
