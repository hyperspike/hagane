package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// TestLookupPlans reports how PostgreSQL plans code lookups for the app
// role, under forced RLS, on a graph of 20,000 nodes: today's queries and
// the indexed alternatives docs/decisions/code-lookups.md (phase 1)
// proposes, the latter as hypopg hypothetical indexes, which only EXPLAIN
// sees. It needs hypopg (deploy/postgres/Dockerfile) and skips without it.
//
// Under RLS a predicate can drive an index only when its operator is
// leakproof (docs/decisions/fuzzy-matching.md). texteq, text_lt/le/gt/ge
// and starts_with (^@) are; lower(), LIKE and ILIKE are not. The
// assertions pin what that means for each lookup; the logged plans and
// costs are the measurements the decision record quotes.
func TestLookupPlans(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	if _, err := f.db.Admin.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS hypopg`); err != nil {
		t.Skipf("hypopg is not installed: %v", err)
	}
	var files []codegraph.File
	for i := range 200 {
		funcs := make([]string, 100)
		for j := range funcs {
			funcs[j] = fmt.Sprintf("Handle%03dItem%03d", i, j)
		}
		files = append(files, goFile(fmt.Sprintf("pkg%03d/file.go", i), funcs, nil))
	}
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: files})
	if _, err := f.db.Admin.Exec(ctx, `ANALYZE code_nodes`); err != nil {
		t.Fatal(err)
	}

	type plan struct {
		index string  // the code_nodes index the plan reads, or "" for none
		cost  float64 // planner estimate
		ms    float64 // execution time, for queries that run as they are today
		shape string
	}
	explain := func(hypothetical, sql string, args ...any) plan {
		t.Helper()
		var p plan
		err := postgres.WithActorReadTx(ctx, f.pool, f.writer.Actor(), func(tx postgres.Tx) error {
			if hypothetical != "" {
				if _, err := tx.Exec(ctx, `SELECT * FROM hypopg_create_index($1)`, hypothetical); err != nil {
					return fmt.Errorf("hypopg: %w", err)
				}
				defer func() { _, _ = tx.Exec(ctx, `SELECT hypopg_reset()`) }()
			}
			// hypopg indexes exist for EXPLAIN only; the others run.
			opts := "FORMAT JSON"
			if hypothetical == "" {
				opts = "ANALYZE, FORMAT JSON"
			}
			var raw []byte
			if err := tx.QueryRow(ctx, "EXPLAIN ("+opts+") "+sql, args...).Scan(&raw); err != nil {
				return err
			}
			var out []struct {
				Plan          map[string]any
				ExecutionTime float64 `json:"Execution Time"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return err
			}
			var walk func(n map[string]any, depth int)
			var shape []string
			walk = func(n map[string]any, depth int) {
				node, _ := n["Node Type"].(string)
				// The RLS policy's subplan reads scope_access; only code_nodes'
				// own indexes answer the lookup.
				if idx, ok := n["Index Name"].(string); ok && p.index == "" && strings.Contains(idx, "code_nodes") {
					p.index = idx
				}
				shape = append(shape, strings.Repeat(" ", depth)+node)
				kids, _ := n["Plans"].([]any)
				for _, k := range kids {
					if m, ok := k.(map[string]any); ok {
						walk(m, depth+1)
					}
				}
			}
			walk(out[0].Plan, 0)
			p.cost, _ = out[0].Plan["Total Cost"].(float64)
			p.ms = out[0].ExecutionTime
			p.shape = strings.Join(shape, " > ")
			return nil
		})
		if err != nil {
			t.Fatalf("explain %s: %v", sql, err)
		}
		return p
	}
	g := r.GraphID
	report := func(name string, p plan) {
		t.Logf("%-36s cost %8.1f  %6.2f ms  index %-40q %s", name, p.cost, p.ms, p.index, p.shape)
	}

	// Exact key (resolveNode's first try): the unique (graph_id, key) index.
	key := explain("", `SELECT id FROM code_nodes WHERE graph_id = $1 AND key = $2`, g, "pkg100/file.go::Handle100Item050")
	report("key =", key)
	if key.index == "" {
		t.Errorf("a key lookup reads no index: %s", key.shape)
	}

	// Exact name today: lower(name) = $1 is not leakproof, so the
	// (graph_id, lower(name)) index cannot serve it under RLS.
	lowerEq := explain("", `SELECT id FROM code_nodes WHERE graph_id = $1 AND lower(name) = $2`, g, "handle100item050")
	report("lower(name) =", lowerEq)
	if lowerEq.index == "code_nodes_graph_name_idx" {
		t.Errorf("lower(name) = used code_nodes_graph_name_idx under RLS; revisit phase 1 of code-lookups.md")
	}

	// Exact name on a stored lowercase column: texteq is leakproof. name
	// stands in for the proposed name_lc (hypopg cannot add a column).
	eq := explain(`CREATE INDEX ON code_nodes (graph_id, name)`,
		`SELECT id FROM code_nodes WHERE graph_id = $1 AND name = $2`, g, "Handle100Item050")
	report("name = (hypothetical index)", eq)
	if !strings.Contains(eq.index, "name") {
		t.Errorf("a leakproof equality on an indexed column did not use the index: %s", eq.shape)
	}

	// Prefix: ^@ (starts_with) and a range are leakproof; a btree serves the
	// range in C collation.
	pre := explain(`CREATE INDEX ON code_nodes (graph_id, name COLLATE "C")`,
		`SELECT id FROM code_nodes WHERE graph_id = $1 AND name COLLATE "C" >= $2 AND name COLLATE "C" < $3`, g, "Handle100", "Handle101")
	report("name range (hypothetical C index)", pre)
	if !strings.Contains(pre.index, "name") {
		t.Errorf("a leakproof prefix range did not use the C-collation index: %s", pre.shape)
	}
	starts := explain(`CREATE INDEX ON code_nodes (graph_id, name COLLATE "C")`,
		`SELECT id FROM code_nodes WHERE graph_id = $1 AND name ^@ $2`, g, "Handle100")
	report("name ^@ (hypothetical C index)", starts)

	// Substring, as FindCodeNodes does it today: LIKE is not leakproof, so
	// the graph's rows are filtered one by one whatever index exists.
	like := explain("", `SELECT id FROM code_nodes WHERE graph_id = $1
		AND (lower(name) LIKE $2 OR lower(coalesce(qualified_name, '')) LIKE $2 OR lower(key) LIKE $2)
		ORDER BY degree DESC, key LIMIT 20`, g, "%item050%")
	report("substring LIKE (today)", like)

	// FileBlobOf: a file node by path, through (graph_id, file_path).
	blob := explain("", `SELECT attrs->>'blob' FROM code_nodes WHERE graph_id = $1 AND file_path = $2 AND kind = 'file'`, g, "pkg100/file.go")
	report("file node by path", blob)
	if blob.index == "" {
		t.Errorf("a file lookup by path reads no index: %s", blob.shape)
	}
	if like.index != "" && like.index != "code_nodes_graph_id_key_key" && like.index != "code_nodes_graph_file_idx" {
		t.Logf("substring LIKE read %s", like.index)
	}
}
