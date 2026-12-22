package client

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
)

// Local delivery (docs/decisions/client-identity.md, "Local delivery").
//
// The client process keeps the signal stream open and appends what it
// receives to a queue file for its session. `codeboard client hook`, a
// separate short-lived process started by the agent host, finds the session
// it belongs to and drains that queue into the agent's context. Files live
// under the user's cache directory, keyed by a hash of the worktree's git
// directory; nothing here leaves the machine.

// SessionRecord describes one live client session for the hook.
type SessionRecord struct {
	SessionID string `json:"session_id"`
	Agent     string `json:"agent"`
	PID       int    `json:"pid"`
	// HostSessions are the agent host's session ids this client session
	// serves (Claude Code's CLAUDE_CODE_SESSION_ID at start, plus any the
	// hook adopted after /clear).
	HostSessions []string  `json:"host_sessions"`
	StartedAt    time.Time `json:"started_at"`
}

// QueuedSignal is a delivered signal waiting for the hook.
type QueuedSignal struct {
	ID            string `json:"id"`
	Seq           int64  `json:"seq"`
	Scope         string `json:"scope"`
	From          string `json:"from"`
	FromName      string `json:"from_name"`
	ToKind        string `json:"to_kind"`
	ToThisSession bool   `json:"to_this_session"`
	ReplyTo       string `json:"reply_to,omitempty"`
	Subject       string `json:"subject"`
	Body          string `json:"body"`
	SentAt        string `json:"sent_at"`
}

// Inbox is the local queue directory for one worktree.
type Inbox struct{ Dir string }

// DefaultInbox is the inbox for the worktree whose git directory is gitDir.
func DefaultInbox(gitDir string) (Inbox, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return Inbox{}, err
	}
	return InboxIn(filepath.Join(dir, "codeboard", "sessions"), gitDir), nil
}

// InboxIn is the inbox for gitDir under base.
func InboxIn(base, gitDir string) Inbox {
	sum := sha256.Sum256([]byte(filepath.Clean(gitDir)))
	return Inbox{Dir: filepath.Join(base, hex.EncodeToString(sum[:12]))}
}

func (b Inbox) meta(session string) string   { return filepath.Join(b.Dir, session+".json") }
func (b Inbox) queue(session string) string  { return filepath.Join(b.Dir, session+".jsonl") }
func (b Inbox) shown(session string) string  { return filepath.Join(b.Dir, session+".shown") }
func (b Inbox) cursor(session string) string { return filepath.Join(b.Dir, session+".cursor") }

// Open records a session. It also removes records of sessions whose
// process is gone.
func (b Inbox) Open(rec SessionRecord) error {
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		return err
	}
	b.prune()
	return writeJSON0600(b.meta(rec.SessionID), rec)
}

// Close removes a session's files.
func (b Inbox) Close(session string) {
	for _, p := range []string{b.meta(session), b.queue(session), b.shown(session), b.cursor(session)} {
		_ = os.Remove(p)
	}
}

// Append queues a signal for a session.
func (b Inbox) Append(session string, s QueuedSignal) error {
	f, err := os.OpenFile(b.queue(session), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	line, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := lockFile(f); err != nil {
		return err
	}
	defer unlockFile(f)
	_, err = f.Write(append(line, '\n'))
	return err
}

// Cursor is the last seq the session's stream received, for resuming.
func (b Inbox) Cursor(session string) int64 {
	raw, err := os.ReadFile(b.cursor(session))
	if err != nil {
		return 0
	}
	var n int64
	_, _ = fmt.Sscan(strings.TrimSpace(string(raw)), &n)
	return n
}

// SetCursor records the last seq received.
func (b Inbox) SetCursor(session string, seq int64) error {
	return os.WriteFile(b.cursor(session), []byte(fmt.Sprint(seq)), 0o600)
}

// Sessions lists the live sessions recorded for this worktree.
func (b Inbox) Sessions() []SessionRecord {
	entries, err := os.ReadDir(b.Dir)
	if err != nil {
		return nil
	}
	var out []SessionRecord
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var rec SessionRecord
		raw, err := os.ReadFile(filepath.Join(b.Dir, e.Name()))
		if err != nil || json.Unmarshal(raw, &rec) != nil || rec.SessionID == "" {
			continue
		}
		if alive(rec.PID) {
			out = append(out, rec)
		}
	}
	return out
}

func (b Inbox) prune() {
	entries, err := os.ReadDir(b.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var rec SessionRecord
		raw, err := os.ReadFile(filepath.Join(b.Dir, e.Name()))
		if err == nil && json.Unmarshal(raw, &rec) == nil && rec.SessionID != "" && !alive(rec.PID) {
			b.Close(rec.SessionID)
		}
	}
}

// Take returns a session's queued signals not yet shown, marks them shown,
// and filters out those addressed to another session when agentOnly.
func (b Inbox) Take(session string, agentOnly bool) ([]QueuedSignal, error) {
	f, err := os.Open(b.queue(session))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if err := lockFile(f); err != nil {
		return nil, err
	}
	defer unlockFile(f)
	shown := map[string]bool{}
	if raw, err := os.ReadFile(b.shown(session)); err == nil {
		for _, id := range strings.Fields(string(raw)) {
			shown[id] = true
		}
	}
	var out []QueuedSignal
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var s QueuedSignal
		if json.Unmarshal(sc.Bytes(), &s) != nil || shown[s.ID] {
			continue
		}
		if agentOnly && s.ToThisSession {
			continue
		}
		shown[s.ID] = true
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, sc.Err()
	}
	ids := make([]string, 0, len(shown))
	for id := range shown {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return out, os.WriteFile(b.shown(session), []byte(strings.Join(ids, "\n")), 0o600)
}

// Resolve finds the session a hook with hostSession belongs to: the one
// that recorded the host id; otherwise, when exactly one session is live,
// that one (and it adopts the host id, so later hooks match directly).
// agentOnly is true when the session was not matched exactly: the hook then
// shows only signals that any session of the agent may show.
func (b Inbox) Resolve(hostSession string) (session string, agentOnly bool, ok bool) {
	live := b.Sessions()
	for _, rec := range live {
		if hostSession != "" && slices.Contains(rec.HostSessions, hostSession) {
			return rec.SessionID, false, true
		}
	}
	if len(live) == 1 {
		rec := live[0]
		if hostSession != "" {
			rec.HostSessions = append(rec.HostSessions, hostSession)
			_ = writeJSON0600(b.meta(rec.SessionID), rec)
		}
		return rec.SessionID, false, true
	}
	if len(live) > 1 {
		// Several sessions and no match: show agent-level signals from the
		// newest, never one addressed to a particular session.
		newest := live[0]
		for _, rec := range live[1:] {
			if rec.StartedAt.After(newest.StartedAt) {
				newest = rec
			}
		}
		return newest.SessionID, true, true
	}
	return "", false, false
}

// Subscribe keeps the signal stream open until ctx ends, queueing every
// delivery for the current session. It reconnects with jittered backoff
// from the stored cursor, and registers again when the server refuses the
// session (it ended during a long sleep).
func (a *Agent) Subscribe(ctx context.Context, inbox Inbox, hostSession string) {
	logger := a.logger()
	backoff := time.Second
	opened := ""
	defer func() {
		if opened != "" {
			inbox.Close(opened)
		}
	}()
	for ctx.Err() == nil {
		session := a.API.Identity.Session()
		if session != opened {
			if opened != "" {
				inbox.Close(opened)
			}
			rec := SessionRecord{SessionID: session, Agent: a.API.Identity.Handle(), PID: os.Getpid(), StartedAt: time.Now()}
			if hostSession != "" {
				rec.HostSessions = []string{hostSession}
			}
			if err := inbox.Open(rec); err != nil {
				logger.Warn("record session for the hook", "err", err)
			}
			opened = session
		}
		err := a.API.Subscribe(ctx, inbox.Cursor(session), func(s *codeboardv1.Signal) error {
			if err := inbox.Append(session, queued(s)); err != nil {
				return err
			}
			backoff = time.Second
			return inbox.SetCursor(session, s.GetSeq())
		})
		if ctx.Err() != nil {
			return
		}
		var re *AgentRefused
		if errors.As(err, &re) {
			logger.Info("signal stream refused; registering again", "reason", re.Reason)
			if rerr := a.reregister(ctx, session); rerr != nil {
				logger.Error("register agent", "err", rerr)
			} else {
				continue
			}
		} else if err != nil {
			logger.Debug("signal stream ended", "err", err)
		}
		wait := backoff + time.Duration(rand.Int64N(int64(backoff))) //nolint:gosec // G404: retry jitter, not a secret
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func queued(s *codeboardv1.Signal) QueuedSignal {
	from := s.GetFrom().GetAgent()
	if from == "" {
		from = s.GetFrom().GetPerson()
	}
	return QueuedSignal{ID: s.GetId(), Seq: s.GetSeq(), Scope: s.GetScope(), From: from, FromName: s.GetFrom().GetName(),
		ToKind: s.GetToKind(), ToThisSession: s.GetToThisSession(), ReplyTo: s.GetReplyTo(), Subject: s.GetSubject(),
		Body: s.GetBody(), SentAt: s.GetSentAt()}
}

func writeJSON0600(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(b)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func lockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }
func unlockFile(f *os.File)     { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
