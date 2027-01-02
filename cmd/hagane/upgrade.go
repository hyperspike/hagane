package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/codeboard/migrations"
	"github.com/hyperspike/hagane/internal/gitdb"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/restore"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/upgrade"
	"github.com/hyperspike/hagane/internal/version"
)

const upgradeUsage = `usage: hagane upgrade check [--json] [--allow-no-backup] [--summary-file FILE]
       hagane upgrade plan [--allow-no-backup]`

// exitError ends the process with its code, having said what it had to.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit %d", int(e)) }

// upgradeCmd is the pre-flight check, run by the new release's binary with
// the cell's config, before anything changes. It only reads. check exits
// 0 for an online upgrade, 10 for one that needs maintenance, 1 when it's
// blocked; plan prints the steps.
func upgradeCmd(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != "check" && args[0] != "plan") {
		return errors.New(upgradeUsage)
	}
	fs := flag.NewFlagSet("upgrade "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	noBackup := fs.Bool("allow-no-backup", false, "warn, not block, when the cell can't be restored")
	summaryFile := fs.String("summary-file", "", "also write the plan and what didn't pass, as JSON of at most 4 KiB, here: "+
		"/dev/termination-log, for forge-operator to read without pod logs")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || (args[0] == "plan" && (*asJSON || *summaryFile != "")) {
		return errors.New(upgradeUsage)
	}
	f := gatherUpgrade(ctx, *noBackup)
	r := upgrade.Check(f, upgrade.This)
	if *summaryFile != "" {
		if err := os.WriteFile(*summaryFile, r.Summarize(upgrade.SummaryMax), 0o644); err != nil { // #nosec G306 G703 -- the operator's -summary-file (the kubelet's /dev/termination-log); the summary holds no secrets
			return fmt.Errorf("summary: %w", err)
		}
	}
	switch {
	case *asJSON:
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(r); err != nil {
			return err
		}
	case args[0] == "plan":
		printPlan(out, r)
		return nil
	default:
		printUpgrade(out, r)
	}
	if c := r.Plan.ExitCode(); c != 0 {
		return exitError(c)
	}
	return nil
}

func gatherUpgrade(ctx context.Context, allowNoBackup bool) upgrade.Facts {
	now := time.Now()
	f := upgrade.Facts{Release: version.Release, Revision: version.Revision(), UpgradesFrom: version.UpgradesFrom,
		AllowNoBackup: allowNoBackup, Now: now, GitdbConfigured: os.Getenv("HAGANE_GITDB_ADDR") != ""}
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "HAGANE_") {
			f.Env = append(f.Env, k)
		}
	}

	if f.GitdbConfigured {
		f.Gitdb = gatherGitdb(ctx)
	}
	hagane := upgrade.Database{Name: "hagane", Configured: true}
	migrateDSN := os.Getenv("HAGANE_MIGRATE_DATABASE_URL")
	var pool *pgxpool.Pool
	if migrateDSN == "" {
		hagane.Err = errors.New("HAGANE_MIGRATE_DATABASE_URL is unset")
	} else if p, err := pgxpool.New(ctx, migrateDSN); err != nil {
		hagane.Err = err
	} else {
		pool = p
		defer pool.Close()
		ms, err := store.Migrations()
		if err != nil {
			hagane.Err = err
		} else {
			hagane = upgrade.ReadDatabase(ctx, pool, upgrade.Source{Name: "hagane", VersionTable: "goose_db_version",
				Migrations: ms, Extensions: upgrade.This.Extensions["hagane"]})
		}
	}
	f.Databases = append(f.Databases, hagane)
	f.Databases = append(f.Databases, otherDatabase(ctx, "signals", signalsMigrateDSN(), signals.VersionTable, signals.Migrations()))
	f.Databases = append(f.Databases, otherDatabase(ctx, "graph", os.Getenv("HAGANE_GRAPH_MIGRATE_DATABASE_URL"), "goose_db_version", migrations.FS))

	if pool != nil && hagane.Err == nil {
		if ps, err := store.Processes(ctx, pool); err == nil {
			f.Processes = ps
		}
		if n, err := upgrade.InFlight(ctx, pool); err == nil {
			f.InFlight = n
		}
		if st, err := maintenance.Read(ctx, pool); err == nil {
			f.Maintenance = maintenance.State{Mode: st.Effective(now), Reason: st.Reason}
		}
	}

	if st, _, err := backupStatus(ctx); err != nil {
		f.Backups.Err = err
	} else {
		for _, a := range st.Archives {
			f.Backups.Configured = f.Backups.Configured || a.Archiving
		}
		f.Backups.Restorable, f.Backups.RestorableAge = st.Restorable, st.RestorableAge
		for _, c := range st.Cuts {
			if c.Complete && c.Created.After(f.Backups.NewestCut) {
				f.Backups.NewestCut = c.Created
			}
		}
	}
	f.Restore = restoreGate(ctx)
	f.Services = upgradeServices(ctx)
	return f
}

func signalsMigrateDSN() string {
	dsn, err := signalsDSN("HAGANE_SIGNALS_MIGRATE_DATABASE_URL", os.Getenv("HAGANE_MIGRATE_DATABASE_URL"))
	if err != nil {
		return ""
	}
	return dsn
}

func otherDatabase(ctx context.Context, name, dsn, table string, fsys fs.FS) upgrade.Database {
	if dsn == "" {
		return upgrade.Database{Name: name}
	}
	ms, err := upgrade.Unannotated(fsys)
	if err != nil {
		return upgrade.Database{Name: name, Configured: true, Err: err}
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return upgrade.Database{Name: name, Configured: true, Err: err}
	}
	defer pool.Close()
	return upgrade.ReadDatabase(ctx, pool, upgrade.Source{Name: name, VersionTable: table, Migrations: ms,
		Extensions: upgrade.This.Extensions[name]})
}

// restoreGate is serve's gate on an unreconciled restore, asked as the
// check: nil when there's nothing to compare.
func restoreGate(ctx context.Context) error {
	dsn := os.Getenv("HAGANE_DATABASE_URL")
	if dsn == "" || os.Getenv("HAGANE_AUDIT_ANCHOR_BUCKET") == "" {
		return nil
	}
	anchors, err := anchorStore(ctx)
	if err != nil {
		return err
	}
	if anchors == nil {
		return nil
	}
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	return restore.Gate(ctx, pool, anchors)
}

// upgradeServices asks the services the cell is configured with whether
// they answer: Valkey, Bao and the registry door block when they don't,
// the results cache only warns.
func upgradeServices(ctx context.Context) []upgrade.Service {
	var out []upgrade.Service
	ping := func(name, prefix string, required bool) {
		cfg := cache.ConfigFromEnvPrefix(prefix)
		if cfg.URL == "" {
			return
		}
		c, err := cache.Open(ctx, cfg)
		if err == nil {
			err = c.Ping(ctx)
			c.Close()
		}
		out = append(out, upgrade.Service{Name: name, Required: required, Err: err})
	}
	ping("valkey", "HAGANE_VALKEY", true)
	ping("valkey (results cache)", "HAGANE_VALKEY_CACHE", false)
	client := &http.Client{Timeout: 5 * time.Second}
	reach := func(name, base, path string, client *http.Client, err error) {
		if base == "" {
			return
		}
		var req *http.Request
		if err == nil {
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path, nil) // #nosec G704 -- base is a service URL from the cell's own environment
		}
		if err == nil {
			var resp *http.Response
			if resp, err = client.Do(req); err == nil { // #nosec G704 -- base is a service URL from the cell's own environment
				_ = resp.Body.Close()
			}
		}
		out = append(out, upgrade.Service{Name: name, Required: true, Err: err})
	}
	bao, err := secrets.BaoClient(5 * time.Second)
	reach("bao", os.Getenv("HAGANE_BAO_ADDR"), "/v1/sys/health", bao, err)
	reach("registry", os.Getenv("HAGANE_REGISTRY_URL"), "/v2/", client, nil)
	return out
}

func printUpgrade(out io.Writer, r upgrade.Report) {
	fmt.Fprintf(out, "Hagane %s", r.Release)
	if r.UpgradesFrom != "" {
		fmt.Fprintf(out, ", which upgrades from %s", r.UpgradesFrom)
	}
	fmt.Fprint(out, "\n\n")
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "CHECK\tSTATUS\tDETAIL")
	for _, x := range r.Results {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", x.Check, x.Status, x.Detail)
		for _, it := range x.Items {
			_, _ = fmt.Fprintf(tw, "\t\t  %s\n", it)
		}
	}
	_ = tw.Flush()
	fmt.Fprintf(out, "\nPlan: %s\n", r.Plan)
	printPlan(out, r)
}

func printPlan(out io.Writer, r upgrade.Report) {
	for i, s := range r.Steps {
		fmt.Fprintf(out, "%d. %s\n", i+1, s)
	}
}

// gatherGitdb asks gitdb's AdminService.GetVersion, as the forge's service
// account.
func gatherGitdb(ctx context.Context) upgrade.Gitdb {
	g, err := dialGitdb(nil)
	if err != nil {
		return upgrade.Gitdb{Err: err}
	}
	defer g.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	st, err := g.GitdbState(ctx)
	switch {
	case errors.Is(err, gitdb.ErrNoGetVersion):
		return upgrade.Gitdb{TooOld: true}
	case err != nil:
		return upgrade.Gitdb{Err: err}
	}
	return upgrade.Gitdb{Version: st.Version, Schema: st.Schema, BinarySchema: st.BinarySchema, MinBinary: st.MinBinary,
		ReadOnly: st.ReadOnly, Source: st.Source, Reason: st.Reason}
}
