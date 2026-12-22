package actions

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/hyperspike/hagane/internal/store/db"
)

// Housekeeping (S4 A7, 00062): one round stops zombie and timed-out tasks,
// cancels abandoned jobs, removes ephemeral and offline runners, and
// deletes expired artifacts and runs past retention; then the blobs no
// row names any more. Servers take turns: a round another is having is
// skipped.

// HousekeepLimit is the most of each kind one round handles.
const HousekeepLimit = 500

// Housekept is what a round did.
type Housekept = db.ActionsHousekeepRow

// Housekeep runs one round.
func (s *Service) Housekeep(ctx context.Context) (Housekept, error) {
	rows, err := s.q().ActionsHousekeep(ctx, db.ActionsHousekeepParams{Now: s.now(), Lim: HousekeepLimit})
	if err != nil {
		return Housekept{}, err
	}
	var out Housekept
	if len(rows) == 1 {
		out = rows[0]
	}
	return out, s.collectBlobs(ctx)
}

// collectBlobs deletes the blobs blob_garbage lists; one the store fails
// to delete is tried again next round.
func (s *Service) collectBlobs(ctx context.Context) error {
	if s.blobs == nil {
		return nil
	}
	for {
		keys, err := s.q().BlobGarbage(ctx, HousekeepLimit)
		if err != nil || len(keys) == 0 {
			return err
		}
		done := make([]string, 0, len(keys))
		var errs []error
		for _, k := range keys {
			if err := s.blobs.Delete(ctx, k); err != nil {
				errs = append(errs, err)
				continue
			}
			done = append(done, k)
		}
		if err := s.q().BlobGarbageDone(ctx, done); err != nil {
			return err
		}
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
		if len(keys) < HousekeepLimit {
			return nil
		}
	}
}

// RunHousekeeping has a round every interval until ctx ends.
func (s *Service) RunHousekeeping(ctx context.Context, every time.Duration) {
	for {
		n, err := s.Housekeep(ctx)
		switch {
		case err != nil && !errors.Is(err, context.Canceled):
			slog.Warn("actions: housekeeping", "err", err)
		case n != (Housekept{}):
			slog.Info("actions: housekeeping", "zombies", n.Zombies, "timed_out", n.TimedOut, "abandoned", n.Abandoned,
				"runners", n.Runners, "artifacts", n.Artifacts, "runs", n.Runs)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
