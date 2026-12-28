package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/gitdb"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/server"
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

// signInRefused is sign-in's question: can the database not be written
// just now? Then signing in and out goes through the maintenance window
// (or, without Valkey, is refused). Draining, or with the database kept
// writable (an expired licence), sign-in writes as ever.
func signInRefused(w *maintenance.Watcher) func() (string, bool) {
	return func() (string, bool) {
		st := w.State()
		return st.Message(), st.Mode == maintenance.ReadOnly && !st.KeepDatabase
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
       hagane maintenance status [--json]`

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
	var gitdbOf func() (server.GitdbState, error)
	if os.Getenv("HAGANE_GITDB_ADDR") != "" {
		gitdbOf = gitdbState(ctx)
	}
	if len(args) == 2 && args[0] == "status" && args[1] == "--json" {
		return maintenanceJSON(ctx, pool, os.Stdout, time.Now(), gitdbOf)
	}
	if err := runMaintenance(ctx, pool, args, os.Stdout, time.Now); err != nil {
		return err
	}
	if gitdbOf != nil {
		fmt.Println(gitdbLine(args[0], gitdbOf))
	}
	return nil
}

// maintenanceStatus is status --json, for forge-operator: the window as
// every process sees it now, and gitdb's read-only when gitdb is set.
type maintenanceStatus struct {
	Mode         string         `json:"mode"` // off, draining or read-only
	Reason       string         `json:"reason,omitempty"`
	StartedBy    string         `json:"started_by,omitempty"`
	StartedAt    time.Time      `json:"started_at,omitzero"`
	ReadOnlyFrom time.Time      `json:"read_only_from,omitzero"` // while draining
	WritesBackBy time.Time      `json:"writes_back_by,omitzero"`
	Gitdb        *gitdbReadOnly `json:"gitdb,omitempty"`
}

type gitdbReadOnly struct {
	ReadOnly bool      `json:"read_only"`
	Source   string    `json:"source,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	Since    time.Time `json:"since,omitzero"`
	// Error is why gitdb couldn't say; read_only is then unknown.
	Error string `json:"error,omitempty"`
}

func maintenanceJSON(ctx context.Context, pool *pgxpool.Pool, out io.Writer, now time.Time, gitdbOf func() (server.GitdbState, error)) error {
	st, err := maintenance.Read(ctx, pool)
	if err != nil {
		return err
	}
	mode := st.Effective(now)
	ms := maintenanceStatus{Mode: mode.String()}
	if mode != maintenance.Off {
		ms.Reason, ms.StartedBy, ms.StartedAt, ms.WritesBackBy = st.Reason, st.StartedBy, st.StartedAt, st.Until
		if mode == maintenance.Draining {
			ms.ReadOnlyFrom = st.DrainUntil
		}
	}
	if gitdbOf != nil {
		g, err := gitdbOf()
		switch {
		case errors.Is(err, gitdb.ErrNoGetVersion):
			ms.Gitdb = &gitdbReadOnly{Error: "gitdb is too old for a read-only of its own"}
		case err != nil:
			ms.Gitdb = &gitdbReadOnly{Error: err.Error()}
		default:
			ms.Gitdb = &gitdbReadOnly{ReadOnly: g.ReadOnly, Source: g.Source, Reason: g.Reason, Since: g.Since}
		}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(ms)
}

// gitdbState asks gitdb for its read-only, as the forge's service account.
func gitdbState(ctx context.Context) func() (server.GitdbState, error) {
	return func() (server.GitdbState, error) {
		g, err := dialGitdb(nil)
		if err != nil {
			return server.GitdbState{}, err
		}
		defer g.Close()
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return g.GitdbState(ctx)
	}
}

// gitdbLine says what gitdb's read-only is, after the subcommand. serve's
// leader turns it on and off with the window (RunGitdbMaintenance), so on
// and off say it follows.
func gitdbLine(sub string, state func() (server.GitdbState, error)) string {
	st, err := state()
	var now string
	switch {
	case errors.Is(err, gitdb.ErrNoGetVersion):
		return "gitdb: too old for a read-only of its own; pushes with gitdb's own credentials go on (upgrade gitdb)"
	case err != nil:
		return "gitdb: couldn't ask: " + err.Error()
	case st.ReadOnly:
		now = fmt.Sprintf("read-only (%s: %s) since %s", st.Source, st.Reason, st.Since.UTC().Format(time.RFC3339))
	default:
		now = "writable"
	}
	switch sub {
	case "on":
		return "gitdb: " + now + "; serve turns its read-only on within seconds of the window becoming read-only"
	case "off":
		return "gitdb: " + now + "; serve turns its read-only off within seconds (only what Hagane turned on)"
	}
	return "gitdb: " + now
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
	if w := windowWarning(ctx); w != "" {
		fmt.Fprintln(out, "warning:", w)
	}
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

// windowWarning is what to tell the operator about signing in during the
// window (decision 11), or "": without Valkey nobody new signs in, and
// without AOF a Valkey restart forgets who signed out.
func windowWarning(ctx context.Context) string {
	cfg := cache.ConfigFromEnv()
	if cfg.URL == "" {
		return "HAGANE_VALKEY_URL is unset: nobody can sign in while the cell is read-only."
	}
	c, err := cache.Open(ctx, cfg)
	if err != nil {
		return "Valkey is unreachable (" + err.Error() + "): nobody can sign in while the cell is read-only."
	}
	defer c.Close()
	return aofWarning(c.Client.Do(ctx, c.Client.B().ConfigGet().Parameter("appendonly").Build()).AsStrMap())
}

// aofWarning reads CONFIG GET appendonly's answer.
func aofWarning(cfg map[string]string, err error) string {
	switch {
	case err != nil:
		return "couldn't read Valkey's appendonly setting (" + err.Error() + "): make sure Valkey persists with AOF, " +
			"or a restart during maintenance makes sign-outs made then undone."
	case cfg["appendonly"] != "yes":
		return "Valkey's appendonly is off: a restart during maintenance makes sign-outs made then undone. " +
			"Turn it on (CONFIG SET appendonly yes) for the window."
	}
	return ""
}
