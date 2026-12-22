package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

const (
	// DefaultRetireAfter is the starting retirement period. It is a setting
	// (CODEBOARD_AGENT_RETIRE_AFTER) to be revisited with the metrics below.
	DefaultRetireAfter = 90 * 24 * time.Hour
	// MinRetireAfter is the shortest period cb_sweep_agents accepts.
	MinRetireAfter = 7 * 24 * time.Hour
	// SweepEvery is how often serve sweeps.
	SweepEvery = time.Hour
)

// Observer records the measurements the retirement period is reviewed
// with (docs/decisions/client-identity.md, "Retirement"). Implementations
// must be safe for concurrent use.
type Observer interface {
	// AgentReattached is called when a client re-attaches to an agent that
	// had been idle for idle.
	AgentReattached(idle time.Duration)
	// AgentReplacedRetired is called when a new agent takes the name of
	// the same principal's agent that retired sinceRetired ago: usually a
	// worktree coming back after its agent was retired.
	AgentReplacedRetired(sinceRetired time.Duration)
	// AgentSweep reports one sweep and the counts after it.
	AgentSweep(SweepResult, Stats)
}

// SweepResult is what one sweep changed.
type SweepResult struct {
	Skipped          bool  `json:"skipped"`
	SessionsEnded    int64 `json:"sessions_ended"`
	EphemeralRetired int64 `json:"ephemeral_retired"`
	IdleRetired      int64 `json:"idle_retired"`
}

// Stats are totals across tenants, for process metrics only.
type Stats struct {
	LiveAgents int64 `json:"live_agents"`
	Idle7d     int64 `json:"idle_7d"`
	Idle30d    int64 `json:"idle_30d"`
	Idle60d    int64 `json:"idle_60d"`
	// Waiting* count unacknowledged deliveries to agents idle that long.
	Waiting7d  int64 `json:"waiting_7d"`
	Waiting30d int64 `json:"waiting_30d"`
	Waiting60d int64 `json:"waiting_60d"`
}

// Sweep ends lapsed sessions and retires agents: ephemeral ones without a
// session, and others idle for retireAfter (at least MinRetireAfter)
// without a live session. One replica sweeps at a time; the others report
// Skipped.
func (s *Service) Sweep(ctx context.Context, retireAfter time.Duration) (SweepResult, Stats, error) {
	if retireAfter < MinRetireAfter {
		return SweepResult{}, Stats{}, fmt.Errorf("retirement period %s is shorter than the minimum %s", retireAfter, MinRetireAfter)
	}
	var (
		res SweepResult
		st  Stats
	)
	err := postgres.WithTx(ctx, s.pool, uuid.Nil, func(tx postgres.Tx) error {
		raw, err := tx.Q.SweepAgents(ctx, retireAfter.Seconds())
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return err
		}
		raw, err = tx.Q.AgentStats(ctx)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &st)
	})
	if err == nil && s.Observer != nil {
		s.Observer.AgentSweep(res, st)
	}
	return res, st, err
}

// RunSweeps sweeps every interval until ctx ends, logging what changed.
func (s *Service) RunSweeps(ctx context.Context, retireAfter, interval time.Duration, logger *slog.Logger) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	sweep := func() {
		res, st, err := s.Sweep(ctx, retireAfter)
		switch {
		case err != nil && ctx.Err() == nil:
			logger.Error("agent sweep", "err", err)
		case err == nil && !res.Skipped && (res.SessionsEnded+res.EphemeralRetired+res.IdleRetired) > 0:
			logger.Info("agent sweep", "sessions_ended", res.SessionsEnded, "ephemeral_retired", res.EphemeralRetired,
				"idle_retired", res.IdleRetired, "live_agents", st.LiveAgents)
		}
	}
	sweep()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sweep()
		}
	}
}
