package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/metrics"
)

// maintenanceWatcher is the process's maintenance mode, read-only from
// the start when HAGANE_READ_ONLY says so.
func maintenanceWatcher() (*maintenance.Watcher, error) {
	switch v := os.Getenv("HAGANE_READ_ONLY"); v {
	case "", "0", "off":
		return maintenance.New(false), nil
	case "1", "on":
		return maintenance.New(true), nil
	default:
		return nil, fmt.Errorf("HAGANE_READ_ONLY %q is neither on nor off", v)
	}
}

// startMaintenance reads the mode, follows it, pauses workers by it and
// reports it as metrics.
func startMaintenance(ctx context.Context, w *maintenance.Watcher, pool *pgxpool.Pool) {
	w.OnChange(func(st maintenance.State) { metrics.Maintenance(int(st.Mode), st.Until) })
	w.Attach(ctx, pool)
	st := w.State()
	metrics.Maintenance(int(st.Mode), st.Until)
	metrics.SetWorkerGate(func(name string) bool { return maintenance.WorkerMay(name, w.State()) })
	go w.Run(ctx)
}

// refusingUnlessKept is refusing, except while the database is kept
// writable (an expired licence): for signing in and out.
func refusingUnlessKept(w *maintenance.Watcher) func() (string, bool) {
	return func() (string, bool) {
		st := w.State()
		return st.Message(), !st.Writable() && !st.KeepDatabase
	}
}

// refusing is a surface's question: are writes refused just now, and why.
func refusing(w *maintenance.Watcher) func() (string, bool) {
	return func() (string, bool) {
		st := w.State()
		return st.Message(), !st.Writable()
	}
}

const maintenanceUsage = `usage: hagane maintenance on --reason "…" [--drain 10m] [--until 30m] [--wait]
       hagane maintenance off
       hagane maintenance status`

// maintenanceCmd is the operator's command, as the schema owner
// (HAGANE_MIGRATE_DATABASE_URL). forge-operator runs it.
func maintenanceCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(maintenanceUsage)
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	return runMaintenance(ctx, pool, args, os.Stdout, time.Now)
}

func runMaintenance(ctx context.Context, pool *pgxpool.Pool, args []string, out io.Writer, now func() time.Time) error {
	switch args[0] {
	case "status":
		if len(args) != 1 {
			return errors.New(maintenanceUsage)
		}
		st, err := maintenance.Read(ctx, pool)
		if err != nil {
			return err
		}
		printMaintenance(out, st, now())
		return nil
	case "off":
		if len(args) != 1 {
			return errors.New(maintenanceUsage)
		}
		st, err := maintenance.Set(ctx, pool, maintenance.Change{Mode: maintenance.Off, By: operatorName()}, now())
		if err != nil {
			return err
		}
		printMaintenance(out, st, now())
		return nil
	case "on":
	default:
		return errors.New(maintenanceUsage)
	}
	fs := flag.NewFlagSet("maintenance on", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	reason := fs.String("reason", "", "why, shown to everyone")
	drain := fs.Duration("drain", 10*time.Minute, "how long running work may finish before the cell is read-only; 0 for at once")
	until := fs.Duration("until", 0, "when writes should be back, from now; shown to people and in Retry-After")
	wait := fs.Bool("wait", false, "wait until the cell is read-only: every running Actions job finished, or the drain over")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return errors.New(maintenanceUsage)
	}
	c := maintenance.Change{Mode: maintenance.Draining, Reason: *reason, Drain: *drain, By: operatorName()}
	if *until > 0 {
		c.Until = now().Add(*until)
	}
	st, err := maintenance.Set(ctx, pool, c, now())
	if err != nil {
		return err
	}
	printMaintenance(out, st, now())
	if !*wait || st.Effective(now()) == maintenance.ReadOnly {
		return nil
	}
	// Draining ends early once no Actions job runs; otherwise at the
	// drain's end, which every process works out for itself.
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		running, err := runningJobs(ctx, pool)
		if err != nil {
			return err
		}
		cur, err := maintenance.Read(ctx, pool)
		if err != nil {
			return err
		}
		switch {
		case cur.Mode == maintenance.Off:
			return errors.New("maintenance was turned off while draining")
		case cur.Effective(now()) == maintenance.ReadOnly:
			fmt.Fprintf(out, "read-only: the drain ended with %d Actions jobs still running\n", running)
			return nil
		case running == 0:
			c.Mode, c.Drain = maintenance.ReadOnly, 0
			if _, err := maintenance.Set(ctx, pool, c, now()); err != nil {
				return err
			}
			fmt.Fprintln(out, "read-only: every Actions job has finished")
			return nil
		}
		fmt.Fprintf(out, "draining: %d Actions jobs running\n", running)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// runningJobs counts the Actions tasks a runner holds.
func runningJobs(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var n int
	err := pool.QueryRow(ctx, `SELECT count(*) FROM job_tasks WHERE status = 'running'`).Scan(&n)
	return n, err
}

func printMaintenance(out io.Writer, st maintenance.Status, now time.Time) {
	mode := st.Effective(now)
	if mode == maintenance.Off {
		fmt.Fprintln(out, "maintenance: off")
		return
	}
	fmt.Fprintf(out, "maintenance: %s, since %s, by %s\n  reason: %s\n", mode, st.StartedAt.Format(time.RFC3339), st.StartedBy, st.Reason)
	if mode == maintenance.Draining {
		fmt.Fprintf(out, "  read-only from: %s (in %s)\n", st.DrainUntil.Format(time.RFC3339), st.DrainUntil.Sub(now).Round(time.Second))
	}
	if !st.Until.IsZero() {
		fmt.Fprintf(out, "  writes back by: %s\n", st.Until.Format(time.RFC3339))
	}
}

// operatorName is who ran the command: HAGANE_OPERATOR (forge-operator
// sets it), or the OS user.
func operatorName() string {
	if v := strings.TrimSpace(os.Getenv("HAGANE_OPERATOR")); v != "" {
		return v
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "operator"
}
