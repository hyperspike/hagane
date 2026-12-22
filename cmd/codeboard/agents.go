package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
)

const agentsUsage = `usage: codeboard agents sweep [--retire-after 90d]

  sweep   end lapsed agent sessions and retire agents now: ephemeral ones
          without a session, and others idle for the retirement period
          with no live session. serve does this hourly; this runs it once
          as the operator (DATABASE_URL) and prints what changed`

// retireAfter reads CODEBOARD_AGENT_RETIRE_AFTER (default 90 days).
func retireAfter() (time.Duration, error) {
	v := os.Getenv("CODEBOARD_AGENT_RETIRE_AFTER")
	if v == "" {
		return agents.DefaultRetireAfter, nil
	}
	d, err := parseDays(v)
	if err != nil || d < agents.MinRetireAfter {
		return 0, fmt.Errorf("CODEBOARD_AGENT_RETIRE_AFTER=%q must be a duration of at least 7 days, such as 90d or 2160h", v)
	}
	return d, nil
}

// parseDays accepts Go durations and whole days ("90d").
func parseDays(v string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(strings.TrimSpace(v), "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days <= 0 {
			return 0, errors.New("bad day count")
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return time.ParseDuration(v)
}

func agentsCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "sweep" {
		return errors.New(agentsUsage)
	}
	def, err := retireAfter()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("agents sweep", flag.ExitOnError)
	after := fs.String("retire-after", "", "retirement period (default CODEBOARD_AGENT_RETIRE_AFTER or 90d)")
	_ = fs.Parse(args[1:])
	period := def
	if *after != "" {
		if period, err = parseDays(*after); err != nil || period < agents.MinRetireAfter {
			return errors.New("--retire-after must be at least 7 days, such as 90d")
		}
	}
	return withPool(ctx, func(pool *pgxpool.Pool) error {
		res, st, err := agents.New(pool).Sweep(ctx, period)
		if err != nil {
			return err
		}
		if res.Skipped {
			fmt.Println("another sweep is running; nothing done")
			return nil
		}
		fmt.Printf("sessions ended: %d\nephemeral agents retired: %d\nidle agents retired: %d (period %s)\n",
			res.SessionsEnded, res.EphemeralRetired, res.IdleRetired, period)
		fmt.Printf("live agents: %d (idle over 7d: %d, 30d: %d, 60d: %d)\n", st.LiveAgents, st.Idle7d, st.Idle30d, st.Idle60d)
		fmt.Printf("unacknowledged signals waiting on agents idle over 7d: %d, 30d: %d, 60d: %d\n",
			st.Waiting7d, st.Waiting30d, st.Waiting60d)
		return nil
	})
}
