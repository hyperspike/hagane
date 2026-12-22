package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// Statement measurement (docs/decisions/code-lookups.md, phase 0).
// deploy/postgres/Dockerfile preloads pg_stat_statements, pg_stat_kcache
// and pg_qualstats and installs hypopg; managed PostgreSQL may offer some,
// all or none, and Codeboard runs without them. They are not part of the
// migrations, which must apply everywhere.

// observerRole reads statement statistics, query text of every role
// included (pg_read_all_stats), and pg_qualstats. No runtime role is a
// member: the statistics show other tenants' query shapes, and
// pg_qualstats can keep constants, which are search strings.
const observerRole = "codeboard_observer"

// preloaded are the extensions that work only when listed in
// shared_preload_libraries; hypopg needs no preload.
var statsExtensions = []struct {
	name    string
	preload bool
}{{"pg_stat_statements", true}, {"pg_stat_kcache", true}, {"pg_qualstats", true}, {"hypopg", false}}

// dbStatsSetup creates the measurement extensions the server offers, the
// observer role, and closes pg_qualstats (which PUBLIC may run by default)
// to everyone but that role. It needs a superuser: the extensions are not
// trusted.
func dbStatsSetup(ctx context.Context, pool *pgxpool.Pool) error {
	var preload string
	if err := pool.QueryRow(ctx, `SELECT current_setting('shared_preload_libraries')`).Scan(&preload); err != nil {
		return err
	}
	loaded := map[string]bool{}
	for _, l := range strings.Split(preload, ",") {
		loaded[strings.TrimSpace(l)] = true
	}
	for _, e := range statsExtensions {
		var available bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = $1)`, e.name).Scan(&available); err != nil {
			return err
		}
		switch {
		case !available:
			fmt.Printf("%-20s not installed on this server\n", e.name)
			continue
		case e.preload && !loaded[e.name]:
			fmt.Printf("%-20s installed but not in shared_preload_libraries; add it and restart\n", e.name)
			continue
		}
		var stmt string
		if err := pool.QueryRow(ctx, `SELECT format('CREATE EXTENSION IF NOT EXISTS %I', $1::text)`, e.name).Scan(&stmt); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", e.name, err)
		}
		fmt.Printf("%-20s ready\n", e.name)
	}
	if _, err := pool.Exec(ctx, `DO $$ BEGIN
		CREATE ROLE `+observerRole+` NOLOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
	EXCEPTION WHEN duplicate_object THEN NULL; END $$`); err != nil {
		return fmt.Errorf("create %s: %w", observerRole, err)
	}
	if _, err := pool.Exec(ctx, `GRANT pg_read_all_stats TO `+observerRole); err != nil {
		return err
	}
	// pg_qualstats' functions and views can return statement text, with
	// constants when track_constants is on: observer only.
	grants, err := pool.Query(ctx, `
		SELECT format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', p.oid::regprocedure),
		       format('GRANT EXECUTE ON FUNCTION %s TO %I', p.oid::regprocedure, $1::text)
		FROM pg_depend d JOIN pg_extension e ON e.oid = d.refobjid JOIN pg_proc p ON p.oid = d.objid
		WHERE d.deptype = 'e' AND e.extname = 'pg_qualstats'
		UNION ALL
		SELECT format('REVOKE ALL ON %s FROM PUBLIC', c.oid::regclass),
		       format('GRANT SELECT ON %s TO %I', c.oid::regclass, $1::text)
		FROM pg_depend d JOIN pg_extension e ON e.oid = d.refobjid JOIN pg_class c ON c.oid = d.objid
		WHERE d.deptype = 'e' AND e.extname = 'pg_qualstats'`, observerRole)
	if err != nil {
		return err
	}
	var stmts []string
	for grants.Next() {
		var revoke, grant string
		if err := grants.Scan(&revoke, &grant); err != nil {
			return err
		}
		stmts = append(stmts, revoke, grant)
	}
	if err := grants.Err(); err != nil {
		return err
	}
	for _, s := range stmts {
		if _, err := pool.Exec(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	fmt.Printf("%-20s ready (pg_read_all_stats%s); give an operator a login with: codeboard db create-login --role observer --user NAME\n",
		observerRole, map[bool]string{true: ", pg_qualstats", false: ""}[len(stmts) > 0])
	return nil
}

// dbTop prints the statements that took the most time, named by sqlc
// statement (postgres.StatementIDs), with CPU time and real disk reads when
// pg_stat_kcache is there, and with --advise pg_qualstats' index advice.
func dbTop(ctx context.Context, pool *pgxpool.Pool, args []string) error {
	fs := flag.NewFlagSet("db top", flag.ExitOnError)
	limit := fs.Int("limit", 25, "statements to show")
	advise := fs.Bool("advise", false, "also print pg_qualstats' index advice")
	reset := fs.Bool("reset", false, "then reset the statistics, so the next run covers only what follows")
	_ = fs.Parse(args)
	var haveStatements, haveKcache, haveQualstats bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('pg_stat_statements') IS NOT NULL,
		to_regprocedure('pg_stat_kcache()') IS NOT NULL, to_regprocedure('pg_qualstats_index_advisor(integer,integer,text[])') IS NOT NULL`).
		Scan(&haveStatements, &haveKcache, &haveQualstats); err != nil {
		return err
	}
	if !haveStatements {
		return errors.New("pg_stat_statements is not set up on this database; run codeboard db stats-setup")
	}
	names, failed, err := postgres.StatementIDs(ctx, pool)
	if err != nil {
		return err
	}
	kcacheCols, kcacheJoin := "0::float8, 0::float8, 0::bigint", ""
	if haveKcache {
		kcacheCols = "coalesce(k.exec_user_time, 0), coalesce(k.exec_system_time, 0), coalesce(k.exec_reads, 0)"
		kcacheJoin = "LEFT JOIN pg_stat_kcache() k ON k.queryid = s.queryid AND k.userid = s.userid AND k.dbid = s.dbid AND k.top = s.toplevel"
	}
	rows, err := pool.Query(ctx, `
		SELECT s.queryid, r.rolname, s.calls, s.total_exec_time, s.mean_exec_time, s.rows,
		       s.shared_blks_hit, s.shared_blks_read, `+kcacheCols+`,
		       left(regexp_replace(s.query, '\s+', ' ', 'g'), 60)
		FROM pg_stat_statements s JOIN pg_roles r ON r.oid = s.userid `+kcacheJoin+`
		WHERE s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
		ORDER BY s.total_exec_time DESC LIMIT $1`, *limit)
	if err != nil {
		return err
	}
	defer rows.Close()
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "statement\trole\tcalls\ttotal ms\tmean ms\trows/call\tcache hit\tcpu ms\tdisk read MB\t")
	for rows.Next() {
		var id int64
		var role, text string
		var calls, nrows, hit, read, diskReads int64
		var total, mean, user, sys float64
		if err := rows.Scan(&id, &role, &calls, &total, &mean, &nrows, &hit, &read, &user, &sys, &diskReads, &text); err != nil {
			return err
		}
		name, ok := names[id]
		if !ok {
			name = "? " + text // not a sqlc statement of this build
		}
		hitPct := "-"
		if hit+read > 0 {
			hitPct = fmt.Sprintf("%.1f%%", 100*float64(hit)/float64(hit+read))
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%.1f\t%.3f\t%.1f\t%s\t%.1f\t%.1f\t\n", name, role, calls, total, mean,
			float64(nrows)/float64(max(calls, 1)), hitPct, 1000*(user+sys), float64(diskReads)/(1<<20))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = w.Flush()
	if failed > 0 {
		fmt.Fprintf(os.Stderr, "%d sqlc statements could not be planned to learn their query id; they show as ?\n", failed)
	}
	if !*advise {
		return resetStats(ctx, pool, *reset, haveKcache, haveQualstats)
	}
	if !haveQualstats {
		return errors.New("pg_qualstats is not set up on this database; run codeboard db stats-setup")
	}
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT pg_qualstats_index_advisor(min_filter => 1000, min_selectivity => 30)::text`).Scan(&raw); err != nil {
		return err
	}
	var advice struct {
		Indexes []struct {
			DDL      string  `json:"ddl"`
			QueryIDs []int64 `json:"queryids"`
		} `json:"indexes"`
	}
	if err := json.Unmarshal(raw, &advice); err != nil {
		return err
	}
	fmt.Println("\nindex advice (pg_qualstats). Under forced RLS only a leakproof predicate can drive an index for")
	fmt.Println("codeboard_app; check each with hypopg as that role (integration/lookup_plans_test.go) before adding it:")
	for _, a := range advice.Indexes {
		var used []string
		for _, id := range a.QueryIDs {
			if n, ok := names[id]; ok {
				used = append(used, n)
			}
		}
		slices.Sort(used)
		fmt.Printf("  %s\n    for %s\n", a.DDL, strings.Join(slices.Compact(used), ", "))
	}
	return resetStats(ctx, pool, *reset, haveKcache, haveQualstats)
}

// resetStats, when asked, clears the statistics dbTop read: this
// database's pg_stat_statements rows, and pg_stat_kcache's and
// pg_qualstats', which only reset for the whole server.
func resetStats(ctx context.Context, pool *pgxpool.Pool, reset, kcache, qualstats bool) error {
	if !reset {
		return nil
	}
	stmts := []string{`SELECT pg_stat_statements_reset(0, (SELECT oid FROM pg_database WHERE datname = current_database()), 0)`}
	if kcache {
		stmts = append(stmts, `SELECT pg_stat_kcache_reset()`)
	}
	if qualstats {
		stmts = append(stmts, `SELECT pg_qualstats_reset()`)
	}
	for _, q := range stmts {
		if _, err := pool.Exec(ctx, q); err != nil {
			return fmt.Errorf("reset statistics: %w", err)
		}
	}
	fmt.Fprintln(os.Stderr, "statistics reset; the next db top covers what follows")
	return nil
}
