package extract_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, src := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const goStore = `package store

const listEvents = ` + "`SELECT e.id FROM app.events e WHERE e.user_id = $1`" + `

func ListUsers() string {
	return "SELECT id, name FROM users ORDER BY name"
}

func Active() string {
	return "SELECT id " +
		"FROM active_users"
}

func Report() string {
	return "SELECT * FROM public.active_users UNION SELECT * FROM active_users"
}

func Prose() string {
	return "delete the users from the cache"
}
`

const pyStore = `def list_users(db):
    return db.execute("SELECT id " "FROM users")

def by_table(db, t):
    return db.execute(f"SELECT * FROM {t} WHERE id = 1")

def events(db):
    return db.execute("""
        INSERT INTO app.events (id) VALUES (%s)
    """)
`

const tsStore = "declare const sql: any;\n" +
	"export function listUsers() { return sql`SELECT id FROM users WHERE id = ${1}`; }\n" +
	"export function byTable(t: string) { return `SELECT * FROM ${t} WHERE id = 1`; }\n" +
	"export const activeQuery = 'SELECT * FROM active_users';\n"

// SQL in string literals references the tables it names, across
// languages, by the linker (docs/decisions/extraction-coverage.md).
func TestSQLInCodeReferencesTables(t *testing.T) {
	root := writeTree(t, map[string]string{
		"migrations/001_init.sql": "CREATE TABLE users (id uuid PRIMARY KEY, name text);\n" +
			"CREATE SCHEMA app;\nCREATE TABLE app.events (id uuid, user_id uuid);\n" +
			"CREATE VIEW active_users AS SELECT * FROM users;\n",
		"migrations/002_view.sql": "CREATE OR REPLACE VIEW active_users AS SELECT id FROM users;\n",
		"go.mod":                  "module example.com/shop\n\ngo 1.24\n",
		"store/store.go":          goStore,
		"store/q.py":              pyStore,
		"web/q.ts":                tsStore,
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	inf := codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"store::ListUsers -references-> migrations/001_init.sql::public.users":             inf,
		"store::Active -references-> migrations/002_view.sql::public.active_users":         inf,
		"store::listEvents -references-> migrations/001_init.sql::app.events":              inf,
		"store/q.py::list_users -references-> migrations/001_init.sql::public.users":       inf,
		"store/q.py::events -references-> migrations/001_init.sql::app.events":             inf,
		"web/q.ts::listUsers -references-> migrations/001_init.sql::public.users":          inf,
		"web/q.ts::activeQuery -references-> migrations/002_view.sql::public.active_users": inf,
	})
	// active_users is re-created by 002: only its view counts.
	g.WantEdges(t, map[string]string{
		"store::Report -references-> migrations/002_view.sql::public.active_users": inf,
	})
	g.NoEdges(t,
		"store::Report -references-> migrations/001_init.sql::public.active_users",
		"store::Prose -references-> migrations/001_init.sql::public.users",
		"store/q.py::by_table -references-> migrations/001_init.sql::public.users",
		"web/q.ts::byTable -references-> migrations/001_init.sql::public.users")
	if t.Failed() {
		g.Dump(t)
	}
}
