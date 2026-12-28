package actions

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Housekeeping (S4 A7, 00062): one round stops zombie and timed-out tasks,
// cancels abandoned jobs, removes ephemeral and offline runners, and
// deletes expired artifacts and runs past retention; then the blobs no
// row names any more. Servers take turns: a round another is having is
// skipped.

// DeploymentRuleTimeouts names, to the maintenance mode's gate, the part
// of a round that times out deployments' protection rules.
const DeploymentRuleTimeouts = "deployment_rule_timeouts"

// HousekeepLimit is the most of each kind one round handles.
const HousekeepLimit = 500

// Housekept is what a round did: the runs' and the cache's.
type Housekept struct {
	db.ActionsHousekeepRow
	Cache db.ActionsCacheHousekeepRow
}

// Housekeep runs one round.
func (s *Service) Housekeep(ctx context.Context) (Housekept, error) {
	rows, err := s.q().ActionsHousekeep(ctx, db.ActionsHousekeepParams{Now: s.now(), Lim: HousekeepLimit})
	if err != nil {
		return Housekept{}, err
	}
	var out Housekept
	if len(rows) == 1 {
		out.ActionsHousekeepRow = rows[0]
	}
	if out.Cache, err = s.cacheHousekeep(ctx); err != nil {
		return out, err
	}
	// Agent tasks nobody claimed in a day, or whose token ran out, fail.
	if _, err := s.q().AgentTasksExpire(ctx, db.AgentTasksExpireParams{Now: s.now(), Lim: HousekeepLimit}); err != nil {
		return out, err
	}
	// Held agent tasks that may go now, the month having turned (00162),
	// and how many are still held.
	if _, err := s.q().AgentTasksReleaseAll(ctx, s.now()); err != nil {
		return out, err
	}
	held, err := s.q().AgentTasksHeld(ctx)
	if err != nil {
		return out, err
	}
	by := map[string]int64{}
	for _, h := range held {
		by[h.Reason] = h.N
	}
	metrics.AgentTasksHeld(by)
	// Protection rules that didn't answer in time reject their deployments,
	// but not while the maintenance mode refuses the rules' answers
	// (deployment_rule_timeouts isn't a draining worker).
	if metrics.WorkerMay(DeploymentRuleTimeouts) {
		if _, err := s.q().DeploymentRulesExpire(ctx, s.now()); err != nil {
			return out, err
		}
	}
	// Deployments rejected since (or waiting 30 days) fail their jobs, and
	// those whose wait timers have run go ahead.
	if _, err := s.q().DeploymentsSettle(ctx, db.DeploymentsSettleParams{Now: s.now()}); err != nil {
		return out, err
	}
	for _, round := range []func() (int32, error){
		// LFS files that only a pull request closed long ago brought.
		func() (int32, error) {
			return s.q().LFSExpire(ctx, db.LFSExpireParams{Now: s.now(), Lim: HousekeepLimit})
		},
		// And uploads to the store itself, finished or not, a day later.
		func() (int32, error) {
			return s.q().LFSForgetUploads(ctx, db.LFSForgetUploadsParams{Now: s.now(), Lim: HousekeepLimit})
		},
	} {
		for {
			n, err := round()
			if err != nil {
				return out, err
			}
			if n < HousekeepLimit {
				break
			}
		}
	}
	return out, s.collectBlobs(ctx)
}

// collectBlobs deletes the blobs blob_garbage lists once they have been
// garbage for longer than the restore window (the Actions cache's at
// once); one the store fails to delete is tried again next round.
func (s *Service) collectBlobs(ctx context.Context) error {
	if s.blobs == nil {
		return nil
	}
	// Without a window, all of it, whatever the clocks: garbage is stamped
	// by the database's, the window counts on the service's.
	before := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	if s.blobWindow > 0 {
		before = s.now().Add(-s.blobWindow)
	}
	for {
		keys, err := s.q().BlobGarbage(ctx, db.BlobGarbageParams{Lim: HousekeepLimit, Before: before})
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
		var n Housekept
		err := metrics.Run(ctx, "actions_housekeeping", func(ctx context.Context) (err error) { n, err = s.Housekeep(ctx); return err })
		switch {
		case err != nil && !errors.Is(err, context.Canceled):
			slog.Warn("actions: housekeeping", "err", err)
		case n != (Housekept{}):
			slog.Info("actions: housekeeping", "zombies", n.Zombies, "timed_out", n.TimedOut, "abandoned", n.Abandoned,
				"runners", n.Runners, "artifacts", n.Artifacts, "runs", n.Runs,
				"caches_abandoned", n.Cache.Abandoned, "caches_unused", n.Cache.Unused, "caches_evicted", n.Cache.Evicted)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
