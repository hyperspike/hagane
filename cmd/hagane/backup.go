package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/backup"
	"github.com/hyperspike/hagane/internal/gitdb"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
)

// backupConfig reads HAGANE_BACKUP_CUT_INTERVAL (0 or off: no cuts) and
// HAGANE_BACKUP_WINDOW, as Go durations or a number of days ("14d").
func backupConfig() (interval, window time.Duration, err error) {
	interval, window = backup.DefaultInterval, backup.DefaultWindow
	if v := os.Getenv("HAGANE_BACKUP_CUT_INTERVAL"); v != "" {
		if v == "off" {
			interval = 0
		} else if interval, err = days(v); err != nil || interval < 0 || interval > 0 && interval < time.Minute {
			return 0, 0, errors.New("HAGANE_BACKUP_CUT_INTERVAL must be off, 0, or a duration of a minute or more (such as 1h)")
		}
	}
	if v := os.Getenv("HAGANE_BACKUP_WINDOW"); v != "" {
		if window, err = days(v); err != nil || window < time.Hour {
			return 0, 0, errors.New("HAGANE_BACKUP_WINDOW must be a duration of an hour or more (such as 14d or 336h)")
		}
	}
	return interval, window, nil
}

// days parses a Go duration, or a whole number of days such as "14d".
func days(v string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(v, "d"); ok {
		d, err := strconv.Atoi(n)
		if err != nil {
			return 0, err
		}
		return time.Duration(d) * 24 * time.Hour, nil
	}
	return time.ParseDuration(v)
}

// backupDatabases are the databases a cut names a point in: Hagane's, the
// signals database (sigs, when on), the code graph's (when
// HAGANE_GRAPH_DATABASE_URL is set) and gitdb's (when it's real).
func backupDatabases(ctx context.Context, pool *pgxpool.Pool, sigs *signals.Store, git server.Git) (map[string]backup.Database, func(), error) {
	dbs := map[string]backup.Database{backup.Hagane: backup.PG{Pool: pool, Prefix: "hagane"}}
	done := func() {}
	if sigs != nil {
		dbs[backup.Signals] = backup.PG{Pool: sigs.Pool, Prefix: "signals"}
	}
	if dsn := os.Getenv("HAGANE_GRAPH_DATABASE_URL"); dsn != "" {
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			return nil, nil, fmt.Errorf("graph database: %w", err)
		}
		cfg.MaxConns = 1
		gp, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			return nil, nil, fmt.Errorf("graph database: %w", err)
		}
		dbs[backup.Graph] = backup.PG{Pool: gp, Prefix: "cb"}
		done = gp.Close
	}
	if g, ok := git.(*gitdb.Git); ok {
		dbs[backup.Gitdb] = gitdb.Backup{G: g}
	}
	return dbs, done, nil
}

// runBackups makes and checks cuts (docs/design/backup-restore.md) until
// ctx ends, unless HAGANE_BACKUP_CUT_INTERVAL is off.
func runBackups(ctx context.Context, pool *pgxpool.Pool, sigs *signals.Store, git server.Git, anchors backup.Manifests, interval, window time.Duration) error {
	if interval == 0 {
		slog.Warn("backup: HAGANE_BACKUP_CUT_INTERVAL is off, so no cuts: a restore can't land on one moment in every database")
		return nil
	}
	dbs, done, err := backupDatabases(ctx, pool, sigs, git)
	if err != nil {
		return err
	}
	if anchors == nil {
		slog.Warn("backup: no HAGANE_AUDIT_ANCHOR_BUCKET, so cuts' manifests are kept only in the database")
	}
	names := slices.Sorted(maps.Keys(dbs))
	slog.Info("backup cuts", "every", interval, "window", window, "databases", strings.Join(names, ","))
	w := backup.New(pool, backup.Options{Databases: dbs, Manifests: anchors, Interval: interval, Window: window})
	go func() {
		defer done()
		w.Run(ctx)
	}()
	return nil
}

// backupCmd is hagane backup status: each database's WAL archive, and the
// cuts inside the window, with the same settings as serve.
func backupCmd(ctx context.Context, args []string) error {
	if len(args) != 1 || args[0] != "status" {
		return errors.New("usage: hagane backup status")
	}
	_, window, err := backupConfig()
	if err != nil {
		return err
	}
	dsn, err := env("HAGANE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	sigs, closeSignals, err := openSignals(ctx, dsn)
	if err != nil {
		return err
	}
	defer closeSignals()
	var git server.Git
	if os.Getenv("HAGANE_GITDB_ADDR") != "" {
		g, err := dialGitdb(nil)
		if err != nil {
			return err
		}
		git = g
	}
	dbs, done, err := backupDatabases(ctx, pool, sigs, git)
	if err != nil {
		return err
	}
	defer done()
	st, err := backup.New(pool, backup.Options{Databases: dbs, Window: window}).Status(ctx)
	if err != nil {
		return err
	}
	printBackupStatus(os.Stdout, st, slices.Sorted(maps.Keys(dbs)), time.Now())
	if !st.Restorable {
		return errors.New("not every database can be restored")
	}
	return nil
}

func printBackupStatus(out io.Writer, st backup.Status, names []string, now time.Time) {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "DATABASE\tARCHIVING\tLAST ARCHIVED\tAT\tBEHIND\tFAILED")
	for _, n := range names {
		if err, ok := st.Errors[n]; ok {
			_, _ = fmt.Fprintf(tw, "%s\tunknown: %v\t\t\t\t\n", n, err)
			continue
		}
		a := st.Archives[n]
		behind := "nothing restorable"
		if d, ok := a.Behind(); ok {
			behind = d.Round(time.Second).String()
		}
		at := ""
		if !a.LastAt.IsZero() {
			at = a.LastAt.UTC().Format(time.RFC3339)
		}
		on := "off"
		if a.Archiving {
			on = "on"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\n", n, on, a.LastWAL, at, behind, a.Failed)
	}
	_ = tw.Flush()
	if st.Restorable {
		_, _ = fmt.Fprintf(out, "\nEvery database can be restored to %s (%s ago).\n",
			now.Add(-st.RestorableAge).UTC().Format(time.RFC3339), st.RestorableAge.Round(time.Second))
	} else {
		_, _ = fmt.Fprintln(out, "\nNot every database can be restored: one isn't archiving its WAL, or couldn't be read.")
	}
	_, _ = fmt.Fprintln(out)
	tw = tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "CUT\tCOMPLETE\tRESTORABLE\tMISSING")
	for _, c := range st.Cuts {
		var missing []string
		for _, n := range names {
			p, ok := c.Points[n]
			switch {
			case !ok:
				missing = append(missing, n+": no point")
			case p.Error != "":
				missing = append(missing, n+": "+p.Error)
			case c.Restorable == nil && !st.Archives[n].Has(p.WALFile):
				missing = append(missing, n+": "+p.WALFile+" not archived")
			}
		}
		restorable := "no"
		if c.Restorable != nil {
			restorable = "since " + c.Restorable.UTC().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%v\t%s\t%s\n", c.Name, c.Complete, restorable, strings.Join(missing, "; "))
	}
	_ = tw.Flush()
	if len(st.Cuts) == 0 {
		_, _ = fmt.Fprintln(out, "No cuts inside the window.")
	}
}
