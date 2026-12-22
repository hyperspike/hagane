// Package integration tests the service against a real PostgreSQL with
// pgvector. Set TEST_DATABASE_URL to a role that may create databases; each
// test gets a fresh, migrated database that is dropped afterwards.
package integration

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

func newDB(t *testing.T) *pgxpool.Pool { return testdb.New(t) }

// tree is the standard fixture: the repos of testdb's fixture, acme
// (org) -> platform -> payments and billing, granted as Hagane would.
//
// Code under test runs as the database roles production uses: the graph on
// the app role (RLS applies), the indexer on the worker role.
type tree struct {
	db       *testdb.DB
	pool     *pgxpool.Pool // app role
	embedder *embeddings.Fake
	owner    access.Caller // maintainer of acme, cascading
}

func newTree(t *testing.T) *tree {
	t.Helper()
	d := testdb.NewDB(t)
	// The fake embedder stands in for the default model so the migration's
	// registry row and HNSW index are exercised as in production.
	fake := embeddings.NewFake("nomic-embed-text", 768)
	return &tree{db: d, pool: d.App, embedder: fake, owner: testdb.Member("Owner", "acme", testdb.Maintainer, true)}
}

// member is a principal with one grant.
func (tr *tree) member(_ *testing.T, name, scope string, role testdb.Role, cascade bool) access.Caller {
	return testdb.Member(name, scope, role, cascade)
}

// fakeMinSimilarity separates texts sharing words from unrelated texts for
// the bag-of-words fake (unrelated texts score near 0 +- 0.04 at 768 dims).
const fakeMinSimilarity = 0.15
