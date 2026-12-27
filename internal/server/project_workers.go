package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// RunProjectArchives runs the projects' auto_archive workflows every so
// often, until ctx ends.
func (s *Server) RunProjectArchives(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := metrics.Run(ctx, "project_archives", s.ArchiveProjectItems); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "projects: archiving items", "err", err)
		}
		if err := metrics.Run(ctx, "cadences", s.AdvanceCadences); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "projects: advancing cadences", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ArchiveProjectItems archives what the auto_archive workflows match, a
// batch at a time. Archiving sends no event, as GitHub's workflow does
// none either; the items' updated_at says when.
func (s *Server) ArchiveProjectItems(ctx context.Context) error {
	// Each batch goes on after the last item the one before archived, so a
	// run asks of each item once.
	var after *uuid.UUID
	now := s.now()
	for {
		r, err := s.archiveBatch(ctx, now, after)
		if err != nil || r.Archived < archiveBatch {
			return err
		}
		after = &r.LastID
	}
}

const archiveBatch = 500

func (s *Server) archiveBatch(ctx context.Context, now time.Time, after *uuid.UUID) (db.AutoArchiveProjectItemsRow, error) {
	tx, qs, err := s.store.Tx(ctx, store.Caller{}, false)
	if err != nil {
		return db.AutoArchiveProjectItemsRow{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	r, err := qs.AutoArchiveProjectItems(ctx, db.AutoArchiveProjectItemsParams{Now: now, After: after, Lim: archiveBatch})
	if err != nil {
		return r, err
	}
	return r, tx.Commit(ctx)
}
