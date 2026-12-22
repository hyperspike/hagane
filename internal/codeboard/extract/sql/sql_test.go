package sql_test

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/sql"
)

// withGo runs the Go and SQL extractors together, as a client does, so
// sqlc queries link to their generated methods.
type withGo struct{}

func (withGo) Name() string { return "go+sql" }

func (withGo) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	res, err := extract.Extract(ctx, opts, golang.Extractor{}, sql.Extractor{})
	if err != nil {
		return nil, nil, err
	}
	return res.Files, res.Warnings, nil
}

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

const (
	m1 = "migrations/001_init.sql::"
	m2 = "migrations/002_more.sql::"
	q  = "queries/users.sql::"
)

func TestSchemaAndQueries(t *testing.T) {
	g := extracttest.Run(t, withGo{}, "testdata/repo")
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"migrations/001_init.sql":        "file",
		m1 + "public.users":              "table",
		m1 + "public.users.email":        "field",
		m1 + "public.user_state":         "type",
		m1 + "public.user_state.active":  "enum_member",
		m1 + "public.positive":           "type",
		m1 + "public.posts":              "table",
		m1 + "public.posts.author_id":    "field",
		m1 + "public.posts_author_idx":   "index",
		m1 + "public.Mixed Case":         "table",
		m1 + "public.Mixed Case.Key":     "field",
		m1 + "public.post_count":         "function",
		m1 + "public.touch":              "function",
		m1 + "public.posts.posts_touch":  "trigger",
		m1 + "public.posts.own_posts":    "policy",
		m1 + "public.recent_posts":       "view",
		m2 + "public.users.bio":          "field", // ALTER TABLE ... ADD COLUMN
		m2 + "public.recent":             "table",
		m2 + "archive.users":             "table",
		m2 + "public.touch":              "function",
		q + "GetUser":                    "query",
		q + "InsertPost":                 "query",
		"legacy/old.sql::GetUser":        "query",
		"other/mysql.sql":                "file",
		"internal/db::Queries.GetUser":   "method",
		"internal/db::Queries.ListPosts": "method",
	})
	for _, k := range []string{m1 + "public.only_in_down", m1 + "public.recent", m1 + "public.pgcrypto", m1 + "public.users.bio"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	g.WantEdges(t, map[string]string{
		"migrations/001_init.sql -contains-> " + m1 + "public.users":            ex,
		m1 + "public.users -contains-> " + m1 + "public.users.email":            ex,
		m1 + "public.users -contains-> " + m2 + "public.users.bio":              ex, // across files
		m1 + "public.users.state -references-> " + m1 + "public.user_state":     ex, // column types
		m1 + "public.posts.score -references-> " + m1 + "public.positive":       ex,
		m1 + "public.user_state -contains-> " + m1 + "public.user_state.banned": ex,
		// Foreign keys: the named column, the primary key, and one added
		// by a later ALTER TABLE.
		m1 + "public.posts.author_id -references-> " + m1 + "public.users.id": ex,
		m1 + "public.posts.owner_id -references-> " + m1 + "public.users.id":  ex,
		m1 + "public.posts.editor_id -references-> " + m1 + "public.users.id": ex,
		"migrations/002_more.sql -references-> " + m1 + "public.posts":        ex,
		// Function bodies, triggers, policies, indexes, views.
		m1 + "public.post_count -references-> " + m1 + "public.posts":             ex,
		m1 + "public.post_count -references-> " + m1 + "public.posts.author_id":   ex,
		m1 + "public.touch -references-> " + m1 + "public.users":                  ex,
		m1 + "public.posts.posts_touch -references-> " + m1 + "public.posts":      ex,
		m1 + "public.posts.posts_touch -calls-> " + m1 + "public.touch":           ex, // same file first
		m1 + "public.posts.own_posts -references-> " + m1 + "public.posts":        ex,
		m1 + "public.posts_author_idx -references-> " + m1 + "public.posts":       ex,
		m1 + "public.posts_author_idx -references-> " + m1 + "public.posts.title": ex,
		m1 + "public.recent_posts -references-> " + m1 + "public.posts":           ex,
		m1 + "public.recent_posts -references-> " + m1 + "public.users":           ex,
		m1 + "public.recent_posts -calls-> " + m1 + "public.post_count":           ex,
		// Queries: tables, columns, functions, and the generated Go method,
		// by sqlc.yaml (extracted) or by name without a config (inferred).
		q + "GetUser -references-> internal/db::Queries.GetUser":             ex,
		q + "GetUser -references-> " + m1 + "public.users":                   ex,
		q + "ListPosts -references-> " + m1 + "public.users.id":              ex,
		q + "ListPosts -calls-> " + m1 + "public.post_count":                 ex,
		q + "CountUsers -references-> " + m2 + "archive.users":               ex,
		q + "InsertPost -references-> " + m1 + "public.posts.title":          ex,
		"legacy/old.sql::GetUser -references-> internal/db::Queries.GetUser": inf,
	})
	g.NoEdges(t,
		m1+"public.post_count -references-> "+m1+"public.users",    // a PL/pgSQL variable
		m1+"public.recent_posts -references-> "+m2+"public.recent", // a CTE
		q+"ListPosts -references-> "+m1+"public.posts.id",          // through an alias
		q+"GetUser -references-> "+m2+"archive.users",              // public first
		q+"CountUsers -references-> "+m1+"public.users",
	)
	if n := g.Nodes[m1+"public.users"]; n.Summary != "People who can post." || n.StartLine != 7 || n.EndLine != 11 ||
		n.Signature != "TABLE users (id, email, state)" {
		t.Errorf("users: %+v", n)
	}
	if n := g.Nodes[m1+"public.users.email"]; n.Summary != "Login address." || n.Signature != "email text" || n.QualifiedName != "public.users.email" {
		t.Errorf("email: %+v", n)
	}
	if n := g.Nodes[m1+"public.post_count"]; n.Summary != "Counts a user's posts." || n.Signature != "FUNCTION post_count(p_user uuid) RETURNS integer" {
		t.Errorf("post_count: %+v", n)
	}
	if n := g.Nodes[q+"GetUser"]; n.Summary != "Looks a user up by id." || n.Signature != "GetUser :one" || n.StartLine != 2 || n.EndLine != 3 {
		t.Errorf("GetUser: %+v", n)
	}
	if s := g.Nodes["migrations/001_init.sql"].Summary; s != "The initial schema." {
		t.Errorf("file summary %q", s)
	}
}

// Alone, the SQL extractor resolves within SQL, and queries do not link.
func TestSQLAlone(t *testing.T) {
	g := extracttest.Run(t, sql.Extractor{}, "testdata/repo")
	g.WantEdges(t, map[string]string{q + "GetUser -references-> " + m1 + "public.users": ex})
	for k := range g.Edges {
		if g.NodeFile[g.Edges[k].Dst] == "" || g.Nodes[g.Edges[k].Dst].Kind == "method" {
			t.Errorf("edge to non-SQL node: %s", k)
		}
	}
}
