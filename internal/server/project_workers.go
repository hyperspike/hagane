package server

import (
	"context"
	"log/slog"
	"time"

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
	for {
		n, err := s.archiveBatch(ctx)
		if err != nil || n < 500 {
			return err
		}
	}
}

func (s *Server) archiveBatch(ctx context.Context) (int32, error) {
	tx, qs, err := s.store.Tx(ctx, store.Caller{}, false)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	n, err := qs.AutoArchiveProjectItems(ctx, db.AutoArchiveProjectItemsParams{Now: s.now(), Lim: 500})
	if err != nil {
		return 0, err
	}
	return n, tx.Commit(ctx)
}
