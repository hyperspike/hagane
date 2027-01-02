package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/backup"
	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/support"
)

// supportCmd is hagane support bundle (docs/design/shipping.md, §4): a
// .tar.gz of the cell's versions, settings, databases, backlogs, services,
// licence, backups and metrics, redacted, for a support engineer. It only
// reads, and sends nothing anywhere.
//
//	hagane support bundle [-o file|-] [--logs DIR|-] [--names]
func supportCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "bundle" {
		return errors.New("usage: hagane support bundle [-o file|-] [--logs DIR|-] [--names]")
	}
	fs := flag.NewFlagSet("support bundle", flag.ContinueOnError)
	out := fs.String("o", "", "where to write it (default hagane-support-<time>.tar.gz; - for stdout)")
	logs := fs.String("logs", "", "log files to include, redacted: a directory, or - for stdin")
	names := fs.Bool("names", false, "keep the names of people, orgs and repos (they're hashed otherwise)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	now := time.Now()
	dsn, err := env("HAGANE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	// The owner sees past row security, for the backlogs' counts.
	owner := pool
	if m := os.Getenv("HAGANE_MIGRATE_DATABASE_URL"); m != "" {
		if p, err := pgxpool.New(ctx, m); err == nil {
			defer p.Close()
			owner = p
		}
	}

	var hide []string
	if !*names {
		hide = bundleNames(ctx, owner)
	}
	b := support.New(support.NewRedactor(hide))
	b.AddJSON("version.json", "the binary: release, commit, Go, platform, newest migration", versionInfo())
	b.Add("config.txt", "every HAGANE_ setting: values only where they can't be secret", support.Config(os.Environ()))
	dbs := map[string]any{"hagane": databaseInfo(ctx, owner)}
	for name, key := range map[string]string{"graph": "HAGANE_GRAPH_DATABASE_URL", "signals": "HAGANE_SIGNALS_DATABASE_URL"} {
		if d := os.Getenv(key); d != "" {
			if p, err := pgxpool.New(ctx, d); err != nil {
				dbs[name] = map[string]string{"error": err.Error()}
			} else {
				dbs[name] = databaseInfo(ctx, p)
				p.Close()
			}
		}
	}
	b.AddJSON("databases.json", "each database: version, migrations, size, largest tables, connections, long transactions", dbs)
	b.AddJSON("work.json", "backlogs: jobs, webhook deliveries, emails, imports, exports, agent tasks", workInfo(ctx, owner))
	b.AddJSON("services.json", "each configured service: reachable or not", servicesInfo(ctx))
	b.AddJSON("licence.json", "the licence: state, seats, expiry", licenceInfo(ctx, pool, now))
	b.Add("backup.txt", "hagane backup status", backupText(ctx, pool))
	if l := os.Getenv("HAGANE_METRICS_LISTEN"); l != "" {
		b.Add("metrics.txt", "a scrape of HAGANE_METRICS_LISTEN", scrape(ctx, l))
	}
	if *logs != "" {
		if err := addLogs(b, *logs); err != nil {
			return err
		}
	}

	var w io.Writer = os.Stdout
	if *out != "-" {
		name := *out
		if name == "" {
			name = "hagane-support-" + now.UTC().Format("20060102T150405Z") + ".tar.gz"
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- the operator's -o file, or a fixed name in the working directory
		if err != nil {
			return err
		}
		defer func() {
			if err := f.Close(); err == nil {
				fmt.Fprintln(os.Stderr, "wrote", name, "- read it before you share it")
			}
		}()
		w = f
	}
	return b.Write(w, now)
}

// bundleNames are the names the redactor hides: logins, orgs, repos.
func bundleNames(ctx context.Context, pool *pgxpool.Pool) []string {
	rows, err := pool.Query(ctx, `SELECT login FROM principals UNION SELECT login FROM orgs UNION SELECT name FROM repos LIMIT 200000`)
	if err != nil {
		return []string{}
	}
	names, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	if names == nil {
		names = []string{}
	}
	return names
}

func versionInfo() map[string]any {
	v := map[string]any{"go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "newest_migration": store.NewestMigration()}
	if bi, ok := debug.ReadBuildInfo(); ok {
		v["module"] = bi.Main.Version
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision", "vcs.time", "vcs.modified":
				v[s.Key] = s.Value
			}
		}
	}
	if h, err := os.Hostname(); err == nil {
		v["host"] = h
	}
	return v
}

// query runs one read for the bundle: its rows as maps, or its error.
func query(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) any {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := pool.Query(ctx, sql, args...)
	if err != nil {
		return map[string]string{"error": err.Error()}
	}
	out, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		return map[string]string{"error": err.Error()}
	}
	return out
}

func databaseInfo(ctx context.Context, pool *pgxpool.Pool) map[string]any {
	return map[string]any{
		"server": query(ctx, pool, `SELECT version() AS version, current_database() AS database, pg_size_pretty(pg_database_size(current_database())) AS size,
			pg_is_in_recovery() AS standby, current_setting('max_connections') AS max_connections`),
		"migrations": query(ctx, pool, `SELECT max(version_id) AS applied, count(*) FILTER (WHERE NOT is_applied) AS rolled_back FROM goose_db_version`),
		"largest_tables": query(ctx, pool, `SELECT c.relname AS table, pg_size_pretty(pg_total_relation_size(c.oid)) AS size, c.reltuples::bigint AS rows_estimate
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind = 'r' AND n.nspname = 'public' ORDER BY pg_total_relation_size(c.oid) DESC LIMIT 20`),
		"connections": query(ctx, pool, `SELECT coalesce(state, 'unknown') AS state, usename AS role, count(*) AS n
			FROM pg_stat_activity WHERE datname = current_database() GROUP BY 1, 2 ORDER BY 3 DESC`),
		// Their age and state, never their SQL: it can hold names.
		"long_transactions": query(ctx, pool, `SELECT pid, usename AS role, state, wait_event_type, now() - xact_start AS age
			FROM pg_stat_activity WHERE datname = current_database() AND xact_start < now() - interval '60 seconds' ORDER BY xact_start LIMIT 20`),
		"replication": query(ctx, pool, `SELECT application_name, state, write_lag, flush_lag, replay_lag FROM pg_stat_replication`),
		"extensions":  query(ctx, pool, `SELECT extname AS name, extversion AS version FROM pg_extension ORDER BY 1`),
		"archiver":    query(ctx, pool, `SELECT archived_count, failed_count, last_archived_time, last_failed_time FROM pg_stat_archiver`),
	}
}

func workInfo(ctx context.Context, pool *pgxpool.Pool) map[string]any {
	return map[string]any{
		"workflow_jobs": query(ctx, pool, `SELECT status, count(*) AS n, min(created_at) AS oldest FROM workflow_jobs
			WHERE status IN ('blocked', 'queued', 'running') GROUP BY 1`),
		"webhook_deliveries": query(ctx, pool, `SELECT state, count(*) AS n, min(created_at) AS oldest FROM webhook_deliveries
			WHERE state <> 'delivered' GROUP BY 1`),
		"email_queue":  query(ctx, pool, `SELECT count(*) AS n, max(attempts) AS most_attempts FROM email_queue`),
		"import_repos": query(ctx, pool, `SELECT state, count(*) AS n FROM import_repos WHERE state IN ('planning', 'importing', 'failed') GROUP BY 1`),
		"org_exports":  query(ctx, pool, `SELECT state, count(*) AS n FROM org_exports WHERE state IN ('queued', 'running', 'failed') GROUP BY 1`),
		"agent_tasks":  query(ctx, pool, `SELECT state, count(*) AS n FROM agent_tasks GROUP BY 1`),
		"leader_locks": query(ctx, pool, `SELECT objid, granted FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`),
	}
}

// servicesInfo dials each service the settings name: reachable or not.
func servicesInfo(ctx context.Context) map[string]any {
	out := map[string]any{}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(k, "HAGANE_") || !(strings.HasSuffix(k, "_URL") || strings.HasSuffix(k, "_ADDR")) || v == "" {
			continue
		}
		host := v
		if u, err := url.Parse(v); err == nil && u.Host != "" {
			host = u.Host
			if u.Port() == "" {
				port := map[string]string{"https": "443", "http": "80", "postgres": "5432", "postgresql": "5432", "redis": "6379",
					"rediss": "6379", "valkey": "6379", "smtp": "25", "smtps": "465", "s3": ""}[u.Scheme]
				if port == "" {
					out[k] = "not dialled: " + u.Scheme
					continue
				}
				host = net.JoinHostPort(u.Hostname(), port)
			}
		} else if !strings.Contains(v, ":") {
			continue
		}
		d := net.Dialer{Timeout: 3 * time.Second}
		start := time.Now()
		c, err := d.DialContext(ctx, "tcp", host)
		if err != nil {
			out[k] = "unreachable: " + err.Error()
			continue
		}
		_ = c.Close()
		out[k] = fmt.Sprintf("reachable in %s", time.Since(start).Round(time.Millisecond))
	}
	return out
}

func licenceInfo(ctx context.Context, pool *pgxpool.Pool, now time.Time) any {
	cur, err := licence.Load(ctx, db.New(pool), licence.Keys, now)
	if err != nil {
		return map[string]string{"error": err.Error()}
	}
	v := map[string]any{"state": cur.State, "read_only": cur.ReadOnly, "reason": cur.Reason, "seats": cur.Seats,
		"seats_used": cur.SeatsUsed, "tampered": cur.Tampered, "ends": cur.Ends, "trial_started": cur.TrialStarted}
	if l := cur.Licence; l != nil {
		v["customer"], v["id"], v["starts"], v["expires"] = l.Customer, l.ID, l.Starts, l.Expires
	}
	return v
}

func backupText(ctx context.Context, pool *pgxpool.Pool) string {
	_, window, err := backupConfig()
	if err != nil {
		return "error: " + err.Error() + "\n"
	}
	dsn := os.Getenv("HAGANE_DATABASE_URL")
	sigs, closeSignals, err := openSignals(ctx, dsn)
	if err != nil {
		return "error: " + err.Error() + "\n"
	}
	defer closeSignals()
	var git server.Git
	if os.Getenv("HAGANE_GITDB_ADDR") != "" {
		if g, err := dialGitdb(nil); err == nil {
			git = g
		}
	}
	dbs, done, err := backupDatabases(ctx, pool, sigs, git)
	if err != nil {
		return "error: " + err.Error() + "\n"
	}
	defer done()
	cats, err := backupCatalogs(ctx, dbs)
	if err != nil {
		return "error: " + err.Error() + "\n"
	}
	st, err := backup.New(pool, backup.Options{Databases: dbs, Window: window, Catalogs: cats}).Status(ctx)
	if err != nil {
		return "error: " + err.Error() + "\n"
	}
	var buf bytes.Buffer
	printBackupStatus(&buf, st, slices.Sorted(maps.Keys(dbs)), time.Now())
	return buf.String()
}

func scrape(ctx context.Context, listen string) string {
	host := listen
	if strings.HasPrefix(host, ":") {
		host = "127.0.0.1" + host
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/metrics", nil) // #nosec G704 -- host is this Hagane's own HAGANE_METRICS_LISTEN
	resp, err := http.DefaultClient.Do(req)                                                   // #nosec G704 -- host is this Hagane's own HAGANE_METRICS_LISTEN
	if err != nil {
		return "error: " + err.Error() + "\n"
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "error: " + err.Error() + "\n"
	}
	return string(body)
}

// addLogs adds log files, redacted, at most 64 MiB in all.
func addLogs(b *support.Bundle, from string) error {
	const most = 64 << 20
	if from == "-" {
		body, err := io.ReadAll(io.LimitReader(os.Stdin, most))
		if err != nil {
			return err
		}
		b.Add("logs/stdin.log", "logs from stdin, redacted", string(body))
		return nil
	}
	total := 0
	return filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || total >= most {
			return err
		}
		switch filepath.Ext(p) {
		case ".log", ".txt", ".json", ".jsonl", "":
		default:
			return nil
		}
		f, err := os.Open(p) // #nosec G122 G304 -- the log directory the operator names with -logs, read as the operator
		if err != nil {
			return err
		}
		defer f.Close()
		body, err := io.ReadAll(io.LimitReader(f, int64(most-total)))
		if err != nil {
			return err
		}
		total += len(body)
		rel, _ := filepath.Rel(from, p)
		if rel == "." {
			rel = filepath.Base(p)
		}
		b.Add("logs/"+filepath.ToSlash(rel), "a log file, redacted", string(body))
		return nil
	})
}
