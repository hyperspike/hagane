package integration

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestStatementIDsMatchPgStatStatements: the query identifier EXPLAIN
// (VERBOSE, GENERIC_PLAN) computes for a sqlc statement is the one
// pg_stat_statements records when the app sends it through pgx, with real
// parameters, so `codeboard db top` can name statements PostgreSQL 18
// stores without their "-- name:" comment. Needs pg_stat_statements
// preloaded (deploy/postgres/Dockerfile); skips without it.
func TestStatementIDsMatchPgStatStatements(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	var preload string
	if err := f.db.Admin.QueryRow(ctx, `SELECT current_setting('shared_preload_libraries')`).Scan(&preload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preload, "pg_stat_statements") {
		t.Skip("pg_stat_statements is not preloaded")
	}
	if _, err := f.db.Admin.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_stat_statements`); err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	if _, _, err := f.graphs.FindNodes(ctx, f.writer, ref, "run", nil, "", 10); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.graphs.Node(ctx, f.writer, ref, "lib.go::Run", 10); err != nil {
		t.Fatal(err)
	}

	ids, failed, err := postgres.StatementIDs(ctx, f.db.Admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) < 200 {
		t.Fatalf("learned %d query ids (%d failed to plan)", len(ids), failed)
	}
	t.Logf("query ids for %d sqlc statements; %d could not be planned", len(ids), failed)
	rows, err := f.db.Admin.Query(ctx, `SELECT queryid FROM pg_stat_statements
		WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var seen []string
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if n, ok := ids[id]; ok {
			seen = append(seen, n)
		}
	}
	for _, want := range []string{"FindCodeNodes", "GetCodeNodeByKey", "UpsertCodeNodes"} {
		if !slices.Contains(seen, want) {
			t.Errorf("pg_stat_statements has no row named %s; named: %v", want, seen)
		}
	}
}
