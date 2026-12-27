package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Collecting while running (R4, docs/design/registry.md §8, 00229): a blob
// in distribution's bucket that no repo's layers, no manifest and no
// queued deletion names, and that no push holds a lease on, is deleted
// there by Hagane.

// storageBlob is a blob's bytes in distribution's storage layout, which
// is the same on a filesystem and in S3.
var storageBlob = regexp.MustCompile(`^docker/registry/v2/blobs/sha256/[0-9a-f]{2}/([0-9a-f]{64})/data$`)

// collectBatch is how many blobs are checked against Postgres at once.
const collectBatch = 500

// Collected is what one collection did.
type Collected struct {
	Blobs, Deleted int
}

// CollectStorage deletes from the bucket the blobs nothing names: one pass
// over it. Without a bucket it does nothing.
func (s *Server) CollectStorage(ctx context.Context) (Collected, error) {
	var out Collected
	if s.registry == nil || s.registry.Bucket == nil {
		return out, nil
	}
	l, ok := s.registry.Bucket.(blobstore.Lister)
	if !ok {
		return out, errors.New("registry: the bucket can't be listed")
	}
	grace := s.registry.CollectGrace
	if grace == 0 {
		grace = time.Hour
	}
	now := s.now()
	// A layer freed less than a day ago may still be named by a push, and
	// a database restored to within the backup window may name more.
	freedSince := now.Add(-24*time.Hour - s.registry.Window)
	var batch []string
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		unnamed, err := s.store.Queries().PackageUnnamed(ctx, db.PackageUnnamedParams{Digests: batch, FreedSince: freedSince, Now: now})
		batch = batch[:0]
		if err != nil {
			return err
		}
		for _, d := range unnamed {
			gone, err := s.collectBlob(ctx, d, freedSince, now)
			if err != nil {
				return err
			}
			if gone {
				out.Deleted++
			}
		}
		return nil
	}
	err := l.List(ctx, func(o blobstore.Object) error {
		m := storageBlob.FindStringSubmatch(o.Key)
		if m == nil {
			return nil
		}
		out.Blobs++
		if grace > 0 && time.Since(o.Modified) < grace {
			return nil
		}
		batch = append(batch, "sha256:"+m[1])
		if len(batch) < collectBatch {
			return nil
		}
		return flush()
	})
	if err == nil {
		err = flush()
	}
	return out, err
}

// collectBlob deletes digest's bytes under its lock, if nothing names it
// still: a push's lease waits until it's gone, and then stores it again.
func (s *Server) collectBlob(ctx context.Context, digest string, freedSince, now time.Time) (bool, error) {
	tx, qs, err := s.store.Tx(ctx, store.Caller{}, false)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	unnamed, err := qs.PackageCollect(ctx, db.PackageCollectParams{Digest: digest, FreedSince: freedSince, Now: now})
	if err != nil || !unnamed {
		return false, err
	}
	hex := digest[len("sha256:"):]
	if err := s.registry.Bucket.Delete(ctx, fmt.Sprintf("docker/registry/v2/blobs/sha256/%s/%s/data", hex[:2], hex)); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// RunPackageCollect collects every interval until ctx ends.
func (s *Server) RunPackageCollect(ctx context.Context, every time.Duration) {
	if s.registry == nil || s.registry.Bucket == nil {
		return
	}
	for {
		var c Collected
		if err := metrics.Run(ctx, "package_collect", func(ctx context.Context) (err error) { c, err = s.CollectStorage(ctx); return err }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("registry: collecting", "err", err)
		} else if c.Deleted > 0 {
			slog.Info("registry: collected", "blobs", c.Blobs, "deleted", c.Deleted)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
