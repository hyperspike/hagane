package server

// The SPA's sync hub (docs/design/chat.md, Sync): one websocket per tab at
// /api/ui/sync, outside the spec, signed in by the session cookie. The tab
// says what to follow and the hub sends what streamChat would, as one JSON
// message each; writes stay REST. Every read is a short transaction as the
// session's principal, as streamChat's are, and the session is looked up
// again every syncRecheck, so a signed-out or frozen one is closed.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
)

const (
	// syncRecheck is how often a socket's session is looked up again.
	syncRecheck = time.Minute
	// syncReadLimit bounds a message from the tab: a follow is small.
	syncReadLimit = 4096
	// syncMaxFollow is the most conversations a socket follows at once.
	syncMaxFollow = 50
	// syncFor is how long a socket lasts; the tab reconnects from its cursor.
	syncFor = time.Hour
	// syncBurst messages from a tab in syncWindow close its socket.
	syncBurst, syncWindow = 20, 10 * time.Second
)

// syncIn is a message from the tab. follow replaces what the socket
// follows (an empty list stops); cursor is from an earlier event.
type syncIn struct {
	Type          string      `json:"type"`
	Conversations []uuid.UUID `json:"conversations"`
	Cursor        string      `json:"cursor"`
	// Projects to hear of (LD1): any change to them sends a project message.
	Projects []uuid.UUID `json:"projects"`
}

// syncProject tells the tab the projects it follows changed: it reads the
// one it shows again. It says nothing of what changed.
type syncProject struct {
	Type     string      `json:"type"` // project
	Projects []uuid.UUID `json:"projects"`
}

// syncMaxProjects is the most projects a socket follows at once.
const syncMaxProjects = 10

// syncProblem tells the tab a follow was refused.
type syncProblem struct {
	Type   string `json:"type"` // error
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// syncInbox tells the tab its principal's inbox changed.
type syncInbox struct {
	Type string `json:"type"` // inbox
}

// ServeSync is the hub's handler, behind sessionAuth.
func (s *Server) ServeSync(w http.ResponseWriter, r *http.Request) {
	p, cr := principalFrom(r.Context()), credentialFrom(r.Context())
	if p == nil || cr == nil || p.Frozen != "" {
		writeProblem(w, r, problem(http.StatusUnauthorized, "unauthenticated", "Sign in."))
		return
	}
	// Impersonating, chat is read a page load at a time.
	if p.Impersonation != nil {
		writeProblem(w, r, impersonatingProblem())
		return
	}
	cookie, _ := r.Cookie("__Host-session")
	// The origin must be the forge's own (the library's default).
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(syncReadLimit)
	ctx, cancel := context.WithTimeout(context.WithValue(r.Context(), mountKey, "/api/ui"), syncFor)
	defer cancel()
	// A close that fails leaves nothing to do: the deferred CloseNow ends
	// the socket either way.
	context.AfterFunc(ctx, func() { _ = conn.Close(websocket.StatusGoingAway, "reconnect") })
	caller := store.Caller{PrincipalID: p.ID, ClientIP: clientIP(r)}
	caller.CredentialID, caller.SessionProvider = cr.dbIDs()

	// The session ends: the socket goes.
	go func() {
		t := time.NewTicker(syncRecheck)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				q, c, err := s.lookup(ctx, cookie.Value)
				if err == nil && (q == nil || c == nil || q.Frozen != "" || q.ID != p.ID) {
					_ = conn.Close(websocket.StatusPolicyViolation, "signed out")
					cancel()
					return
				}
			}
		}
	}()

	send := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		wctx, done := context.WithTimeout(ctx, 10*time.Second)
		defer done()
		return conn.Write(wctx, websocket.MessageText, b)
	}
	// Your inbox changed (00230): the tab reads it again, for your Hagane
	// conversation and the badge. Woken by NOTIFY hagane_chat with your id.
	me, _ := uuid.Parse(p.ID)
	go func() {
		woken, done := s.chat.subscribe(me)
		defer done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-woken:
				if err := send(syncInbox{Type: "inbox"}); err != nil {
					return
				}
				// At most one a second, however busy the inbox.
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
		}
	}()
	stop := context.CancelFunc(func() {})
	defer func() { stop() }()
	stopProjects := context.CancelFunc(func() {})
	defer func() { stopProjects() }()
	var sent []time.Time
	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			return
		}
		now := time.Now()
		sent = append(slices.DeleteFunc(sent, func(t time.Time) bool { return now.Sub(t) > syncWindow }), now)
		if len(sent) > syncBurst {
			_ = conn.Close(websocket.StatusPolicyViolation, "too many messages")
			return
		}
		var in syncIn
		if json.Unmarshal(b, &in) != nil || in.Type != "follow" {
			_ = send(syncProblem{Type: "error", Code: "invalid_request", Detail: `Send {"type":"follow","conversations":[...]}.`})
			continue
		}
		stop()
		stopProjects()
		if len(in.Projects) > 0 {
			projects := slices.Compact(slices.SortedFunc(slices.Values(in.Projects), compareUUID))
			if len(projects) > syncMaxProjects {
				_ = send(syncProblem{Type: "error", Code: "invalid_request", Detail: "Follow at most 10 projects."})
				continue
			}
			readable, err := s.syncProjects(ctx, caller, projects)
			if err != nil || len(readable) != len(projects) {
				_ = send(syncProblem{Type: "error", Code: "not_found", Detail: "A project followed can't be read."})
				continue
			}
			pctx, cancelProjects := context.WithCancel(ctx)
			stopProjects = cancelProjects
			go s.followProjects(pctx, caller, projects, send)
		}
		convs := slices.Compact(slices.SortedFunc(slices.Values(in.Conversations), compareUUID))
		if len(convs) == 0 {
			continue
		}
		if len(convs) > syncMaxFollow {
			_ = send(syncProblem{Type: "error", Code: "invalid_request", Detail: "Follow at most 50 conversations."})
			continue
		}
		f, err := s.syncStart(ctx, caller, convs, in.Cursor)
		if err != nil {
			var pr *Problem
			if errors.As(err, &pr) {
				_ = send(syncProblem{Type: "error", Code: pr.Code, Detail: pr.Detail})
			} else {
				slog.Warn("sync: follow", "err", err)
				_ = send(syncProblem{Type: "error", Code: "internal", Detail: "Following failed: try again."})
			}
			continue
		}
		fctx, cancelFollow := context.WithCancel(ctx)
		stop = cancelFollow
		go func() {
			// streamFor bounds a stream, not a socket: follow on.
			for fctx.Err() == nil {
				if err := s.followChat(fctx, caller, f, func(e api.ChatEvent) error { return send(e) }); err != nil {
					return
				}
				if fctx.Err() == nil {
					if _, err := s.syncStart(fctx, caller, f.convs, f.at.String()); err != nil {
						_ = send(syncProblem{Type: "error", Code: "not_found", Detail: "A conversation followed can't be read any more."})
						return
					}
				}
			}
		}()
	}
}

// syncStart is startChatFollow in a short transaction of its own.
func (s *Server) syncStart(ctx context.Context, caller store.Caller, convs []uuid.UUID, cursor string) (*chatFollow, error) {
	tx, qs, err := s.store.Tx(ctx, caller, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return s.startChatFollow(context.WithValue(ctx, txKey, &reqTx{tx: tx, q: qs, caller: caller}), convs, cursor)
}

// syncProjects is which of projects the caller reads, in a short
// transaction of its own.
func (s *Server) syncProjects(ctx context.Context, caller store.Caller, projects []uuid.UUID) ([]uuid.UUID, error) {
	tx, qs, err := s.store.Tx(ctx, caller, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return qs.ProjectsReadable(ctx, projects)
}

// followProjects sends a project message when any of projects changes, at
// most one a second, until ctx ends. Each wake is checked against what the
// caller still reads: a project they lose stops being followed, and the tab
// is told it can't be read.
func (s *Server) followProjects(ctx context.Context, caller store.Caller, projects []uuid.UUID, send func(any) error) {
	woken, done := s.chat.subscribe(projects...)
	defer done()
	for {
		select {
		case <-ctx.Done():
			return
		case <-woken:
		}
		readable, err := s.syncProjects(ctx, caller, projects)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("sync: projects", "err", err)
			}
			return
		}
		if len(readable) < len(projects) {
			_ = send(syncProblem{Type: "error", Code: "not_found", Detail: "A project followed can't be read any more."})
			return
		}
		if err := send(syncProject{Type: "project", Projects: readable}); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
