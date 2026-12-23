package integration

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestCodeGraphPurge: purging a repo (migration 00064) removes every row
// the graph database holds for it, its history included, and nothing of
// another repo's. Only an admin of the repo may purge it.
func TestCodeGraphPurge(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const scope, other = "acme/platform/payments", "acme/platform/billing"
	payments, billing := testdb.RepoID(scope), testdb.RepoID(other)
	for _, ref := range []string{"main", "feature"} {
		f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: ref, Extractor: "codeboard/1",
			Commit: c1, Full: true, Files: repoV1()})
	}
	// A second ingest, so the change log has rows.
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "main", Extractor: "codeboard/1",
		Commit: c2, BaseCommit: c1, Full: true,
		Files: append(repoV1(), goFile("extra.go", []string{"Extra"}, map[string]string{"Extra": "lib.go::Run"}))})
	billingWriter := f.member(t, "Billing writer", other, testdb.Writer, false)
	f.ingest(t, billingWriter, codegraph.IngestInput{RepoID: billing, OrgID: testdb.OrgID(other), Repo: "billing",
		Ref: "main", Extractor: "codeboard/1", Commit: c1, Full: true, Files: repoV1()})
	fs := findings.New(f.pool, f.graphs)
	if _, err := fs.Upload(ctx, f.writer, findings.UploadInput{RepoID: payments, Ref: "main", Commit: c2,
		Runs: []findings.Run{{Tool: "gosec", Findings: []findings.Finding{{RuleID: "G104", Level: findings.LevelWarn,
			Category: findings.Security, Path: "a.go", StartLine: 1, Message: "Errors unhandled"}}}}}); err != nil {
		t.Fatal(err)
	}

	// Code search's text, a blob of it shared with billing, and an issue's
	// embedding.
	text := f.graphs
	for repo, m := range map[uuid.UUID]map[string]string{payments: {"a.go": "package a\n", "shared.txt": "both\n"},
		billing: {"shared.txt": "both\n"}} {
		fs := fstest.MapFS{}
		for k, v := range m {
			fs[k] = &fstest.MapFile{Data: []byte(v)}
		}
		w := access.Caller{ID: uuid.New(), Kind: "service", Grants: access.Grants{WriteRepos: []uuid.UUID{repo}}}
		if _, err := text.IndexText(ctx, w, repo, "main", c1, fs); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.db.Admin.Exec(ctx, `INSERT INTO embedding_models (name, dimensions) VALUES ('purge-test', 3)
		ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Admin.Exec(ctx, `INSERT INTO issue_embeddings (issue_id, repo_id, pull, model, dimensions, text_hash, embedding)
		VALUES ($1, $2, false, 'purge-test', 3, sha256('x'), '[1,0,0]')`, uuid.New(), payments); err != nil {
		t.Fatal(err)
	}

	// Rows by table for a repo, over every table with a repo_id.
	var tables []string
	if err := f.db.Admin.QueryRow(ctx, `SELECT array_agg(c.table_name::text ORDER BY c.table_name)
		FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'public' AND t.table_type = 'BASE TABLE' AND c.column_name = 'repo_id'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	rows := func(repo uuid.UUID) map[string]int {
		t.Helper()
		out := map[string]int{}
		for _, tb := range append(slices.Clone(tables), "code_repos") {
			col := "repo_id"
			if tb == "code_repos" {
				col = "id"
			}
			var n int
			// Partitions count through their parents.
			if err := f.db.Admin.QueryRow(ctx, `SELECT count(*) FROM ONLY `+tb+` WHERE `+col+` = $1`, repo).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				out[tb] = n
			}
		}
		return out
	}
	before, billingBefore := rows(payments), rows(billing)
	for _, tb := range []string{"code_repos", "code_graphs", "code_graph_commits", "code_graph_changes", "code_findings",
		"code_finding_uploads", "code_text_refs", "code_text_files", "issue_embeddings"} {
		if before[tb] == 0 {
			t.Fatalf("no %s rows to purge: %v", tb, before)
		}
	}

	maintainer := f.member(t, "Payments maintainer", scope, testdb.Maintainer, false)
	billingAdmin := f.member(t, "Billing maintainer", other, testdb.Maintainer, false)
	if _, err := f.graphs.PurgeRepo(ctx, f.writer, payments); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("a writer purged: %v", err)
	}
	if _, err := f.graphs.PurgeRepo(ctx, billingAdmin, payments); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("another repo's admin purged: %v", err)
	}
	if had, err := f.graphs.PurgeRepo(ctx, maintainer, payments); err != nil || !had {
		t.Fatalf("purge: %v %v", had, err)
	}
	if got := rows(payments); len(got) != 0 {
		t.Fatalf("left after the purge: %v", got)
	}
	if got := rows(billing); len(got) != len(billingBefore) || got["code_nodes"] != billingBefore["code_nodes"] {
		t.Fatalf("billing changed: %v, was %v", got, billingBefore)
	}
	if had, err := f.graphs.PurgeRepo(ctx, maintainer, payments); err != nil || had {
		t.Fatalf("purge again: %v %v", had, err)
	}
	// The history's guards still hold outside a purge, even for the owner.
	if _, err := f.db.Admin.Exec(ctx, `DELETE FROM code_graph_commits WHERE repo_id = $1`, billing); err == nil {
		t.Fatal("deleted the ingest history outside a purge")
	}

	// The repo comes back with a full ingest.
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "main", Extractor: "codeboard/1",
		Commit: c1, Full: true, Files: repoV1()})

	// TenantRepos lists both repos, by id.
	repos, err := f.graphs.TenantRepos(ctx, uuid.Nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	var ids []uuid.UUID
	for _, r := range repos {
		ids = append(ids, r.ID)
	}
	if want := []uuid.UUID{payments, billing}; len(ids) != 2 || !slices.Contains(ids, payments) || !slices.Contains(ids, billing) ||
		!slices.IsSortedFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) }) {
		t.Fatalf("tenant repos %v, want %v", ids, want)
	}
	if org, ok, err := f.graphs.RepoOrg(ctx, f.writer, payments); err != nil || !ok || org != testdb.OrgID(scope) {
		t.Fatalf("repo org: %v %v %v", org, ok, err)
	}

	// An org's purge needs admin on it.
	if err := f.graphs.PurgeOrg(ctx, maintainer, testdb.OrgID(scope)); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("a repo admin purged the org: %v", err)
	}
	if err := f.graphs.PurgeOrg(ctx, f.owner, testdb.OrgID(scope)); err != nil {
		t.Fatal(err)
	}
}
