package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/metrics"
)

// GitdbState is gitdb's read-only switch and version (gitdb's
// AdminService.GetVersion).
type GitdbState struct {
	Version, Revision string
	// Schema is gitdb's database schema, BinarySchema the one the router
	// that answered was built for, and MinBinary the oldest build's schema
	// that may run against the database.
	Schema, BinarySchema, MinBinary int64
	ReadOnly                        bool
	// Source says who turned read-only on: "hagane" for Hagane's window.
	Source, Reason string
	Since          time.Time
}

// GitdbSwitch is a Git that can say and set gitdb's read-only: *gitdb.Git.
type GitdbSwitch interface {
	GitdbState(ctx context.Context) (GitdbState, error)
	// SetGitdbReadOnly turns it on with reason, or off when Hagane turned it
	// on; an operator's gitdb-admin readonly is left alone.
	SetGitdbReadOnly(ctx context.Context, on bool, reason string) error
}

// gitdbSource is the source *gitdb.Git records (gitdb.GitdbSource).
const gitdbSource = "hagane"

// RunGitdbMaintenance keeps gitdb's read-only in step with the cell's
// maintenance window: on while the operator's window is read-only, off when
// it ends. Pushes with gitdb's own credentials (its tokens, SVIDs) never
// reach Hagane, so gitdb has to refuse them itself. It runs on one replica
// (the leader), in every mode, every few seconds and at each change.
func (s *Server) RunGitdbMaintenance(ctx context.Context, every time.Duration) {
	if _, ok := s.git.(GitdbSwitch); !ok || s.maint == nil {
		return
	}
	changed := make(chan struct{}, 1)
	s.maint.OnChange(func(maintenance.State) {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	for {
		err := metrics.Run(ctx, "maintenance_gitdb", func(ctx context.Context) error {
			_, err := s.leader(ctx, "maintenance.gitdb", s.SyncGitdb)
			return err
		})
		if err != nil && ctx.Err() == nil {
			slog.Warn("maintenance: gitdb's read-only", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(every):
		}
	}
}

// SyncGitdb turns gitdb's read-only on or off to match the cell's window, once.
func (s *Server) SyncGitdb(ctx context.Context) error {
	sw, ok := s.git.(GitdbSwitch)
	if !ok || s.maint == nil {
		return nil
	}
	st := s.maint.State()
	want := st.Mode == maintenance.ReadOnly && st.Source == maintenance.FromOperator
	g, err := sw.GitdbState(ctx)
	if err != nil {
		return err
	}
	switch {
	case want && !g.ReadOnly:
		slog.Info("maintenance: gitdb read-only", "reason", st.Reason)
		return sw.SetGitdbReadOnly(ctx, true, st.Reason)
	case !want && g.ReadOnly && g.Source == gitdbSource:
		slog.Info("maintenance: gitdb writable")
		return sw.SetGitdbReadOnly(ctx, false, "")
	}
	return nil
}
