package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/window"
)

// The maintenance window (docs/design/maintenance-and-upgrades.md, decision
// 11): while the database can't be written, sessions signed in then are
// read from Valkey, credentials signed out or revoked then are refused by
// the deny list there, and the operations marked x-maintenance: window
// (revoking) keep what they'd write there too. FlushWindow writes it all
// once the cell can.

// inWindow is whether this request writes to the window, not Postgres.
func inWindow(ctx context.Context) bool { v, _ := ctx.Value(windowKey).(bool); return v }

// throughWindow is whether an operation marked exempt may run now through
// the window: the database can't be written and the window can keep it.
func (s *Server) throughWindow(exempt string) bool {
	return exempt == "window" && s.win != nil && !s.writable()
}

// windowRevoke revokes credential id through the window.
func (s *Server) windowRevoke(ctx context.Context, id uuid.UUID) error {
	if err := s.win.Deny(ctx, id, s.now()); err != nil {
		return windowDown(err)
	}
	s.auth.drop("c:" + id.String())
	return nil
}

// windowDown is the 503 when Valkey can't keep what the window must.
func windowDown(err error) *Problem {
	slog.Error("maintenance window: valkey", "err", err)
	p := problem(http.StatusServiceUnavailable, "maintenance",
		"Hagane is in maintenance, and can't keep this change for later just now either. Try again in a minute.")
	p.Header = http.Header{"Retry-After": {"60"}}
	return p
}

// windowLookup is lookup for a secret Postgres doesn't know: a session
// signed in during the window. Nil when it isn't one.
func (s *Server) windowLookup(ctx context.Context, hash []byte) (*Principal, *Credential, error) {
	now := s.now()
	ws, ok, err := s.win.Session(ctx, hash, now)
	if err != nil || !ok {
		if err != nil {
			slog.Warn("maintenance window: reading a session", "err", err)
		}
		return nil, nil, nil
	}
	row, err := s.store.Queries().WindowPrincipal(ctx, ws.PrincipalID)
	if store.NotFound(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if denied, err := s.win.Denied(ctx, ws.ID); err != nil || denied {
		return nil, nil, nil
	}
	if err := s.win.Touch(ctx, ws, now); err != nil {
		slog.Warn("maintenance window: touching a session", "err", err)
	}
	p := &Principal{ID: ws.PrincipalID.String(), Login: row.Login, Kind: row.Kind, Enterprise: row.EnterpriseID.String(),
		GitdbUser: row.GitdbUser, Frozen: row.Frozen, FrozenReason: row.FrozenReason}
	return p, &Credential{ID: ws.ID.String(), Kind: "session", Principal: p.ID, Window: ws.ProviderID.String()}, nil
}

// windowOpen is whether requests must ask the window: the database can't
// be written (another replica may have just signed someone in or out), or
// the window still holds something.
func (s *Server) windowOpen() bool { return s.win != nil && (!s.writable() || s.win.Pending()) }

// denied is whether a credential Postgres knows was signed out or revoked
// during the window (windowOpen). If Valkey can't answer, it's refused.
func (s *Server) denied(ctx context.Context, id uuid.UUID) bool {
	d, err := s.win.Denied(ctx, id)
	if err != nil {
		slog.Warn("maintenance window: reading the deny list", "err", err)
		return true
	}
	return d
}

// queueAudit keeps an API audit record for the flush.
func (s *Server) queueAudit(ctx context.Context, arg db.InsertAuditParams) error {
	if err := s.win.Audit(ctx, window.AuditAPI, arg); err != nil {
		return windowDown(err)
	}
	return nil
}

// RunWindow keeps the window's Pending up to date and flushes it, on the
// leader, every few seconds, until ctx ends.
func (s *Server) RunWindow(ctx context.Context, every time.Duration) {
	if s.win == nil {
		return
	}
	go s.win.Run(ctx)
	for {
		err := metrics.Run(ctx, "maintenance_flush", func(ctx context.Context) error {
			_, err := s.leader(ctx, "maintenance.flush", s.FlushWindow)
			return err
		})
		if err != nil && ctx.Err() == nil {
			slog.Warn("maintenance window: flush", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// FlushWindow writes what the window kept to Postgres, when the cell can
// write: serve runs it on the leader, every few seconds, and it does
// nothing while nothing waits.
func (s *Server) FlushWindow(ctx context.Context) error {
	if s.win == nil || !s.writable() {
		return nil
	}
	s.win.Refresh(ctx)
	if !s.win.Pending() {
		return nil
	}
	f := windowFlusher{st: s.store, q: s.store.Queries()}
	n, d, a, err := s.win.Flush(ctx, f)
	if n+d+a > 0 {
		slog.Info("maintenance window: flushed", "sessions", n, "revoked", d, "audit_records", a)
		s.auth.drop("*")
	}
	return err
}

type windowFlusher struct {
	st *store.Store
	q  *db.Queries
}

func (f windowFlusher) Session(ctx context.Context, ws window.Session, revoked time.Time) error {
	arg := db.WindowSessionParams{ID: ws.ID, PrincipalID: ws.PrincipalID, ProviderID: ws.ProviderID,
		SecretHash: ws.SecretHash, CreatedAt: ws.CreatedAt, ExpiresAt: ws.ExpiresAt, LastUsedAt: ws.LastUsedAt,
		Amr: ws.AMR, Acr: ws.ACR, SourceIp: ws.SourceIP, UserAgent: ws.UserAgent,
		SamlNameID: ws.SAMLNameID, SamlSessionIndex: ws.SAMLSessionIndex}
	if arg.Amr == nil {
		arg.Amr = []string{}
	}
	if ws.IdleTimeout > 0 {
		arg.IdleTimeout = pgtype.Interval{Microseconds: ws.IdleTimeout.Microseconds(), Valid: true}
	}
	if !revoked.IsZero() {
		arg.RevokedAt = &revoked
	}
	return f.q.WindowSession(ctx, arg)
}

func (f windowFlusher) Revoke(ctx context.Context, id uuid.UUID, at time.Time) error {
	return f.q.WindowRevoke(ctx, db.WindowRevokeParams{ID: id, At: at})
}

func (f windowFlusher) Audit(ctx context.Context, r window.Record) error {
	switch r.Kind {
	case window.AuditAuth:
		var arg db.AuditAuthParams
		if err := json.Unmarshal(r.Body, &arg); err != nil {
			return err
		}
		return f.q.AuditAuth(ctx, arg)
	case window.AuditAPI:
		var arg db.InsertAuditParams
		if err := json.Unmarshal(r.Body, &arg); err != nil {
			return err
		}
		// As its actor, for the audit log's tenant rule.
		var c store.Caller
		if arg.ActorID != nil {
			c.PrincipalID = arg.ActorID.String()
		}
		tx, q, err := f.st.Tx(ctx, c, false)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := q.InsertAudit(ctx, arg); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	return fmt.Errorf("maintenance window: an audit record of kind %q", r.Kind)
}
