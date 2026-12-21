package analyze

import (
	"strings"
	"testing"
	"testing/fstest"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/findings"
)

func fn(key, name string, start, end int, attrs map[string]any) codegraph.Node {
	return codegraph.Node{Key: key, Kind: "function", Name: name, StartLine: start, EndLine: end, Attrs: attrs}
}

func edge(src, dst, kind string, line int) codegraph.Edge {
	return codegraph.Edge{Src: src, Dst: dst, Kind: kind, Line: line}
}

func graphFixture() []codegraph.File {
	return []codegraph.File{
		{Path: "api/h.go", Language: "go", Nodes: []codegraph.Node{
			{Key: "api::route:GET /x", Kind: "route", Name: "GET /x", StartLine: 5, EndLine: 5},
			fn("api::handle", "handle", 10, 20, nil),
			fn("api::helper", "helper", 30, 40, nil),
			fn("api::unreached", "unreached", 50, 60, nil),
			fn("api::impl", "impl", 70, 80, nil),
			fn("api::store", "store", 90, 95, nil),
			fn("api::TestX", "TestX", 100, 110, map[string]any{"test": true}),
			fn("api::config", "config", 120, 125, nil),
		}, Edges: []codegraph.Edge{
			edge("api::route:GET /x", "api::handle", "calls", 5),
			edge("api::handle", "api::helper", "calls", 12),
			edge("api::helper", "schema.sql::public.users", "references", 33),
			edge("api::unreached", "schema.sql::public.users", "references", 52),
			edge("api::impl", "p.proto::Svc.Get", "implements", 70),
			edge("api::impl", "api::store", "indirect_call", 72),
			edge("api::store", "schema.sql::public.orders", "references", 92),
			edge("api::TestX", "api::helper", "calls", 101),
			edge("api::config", "env:APP_DB_URL", "references", 121),
			edge("api::config", "env:APP_API_TOKN", "references", 122),
			edge("api::TestX", "env:TEST_ONLY_TOKEN", "configures", 105),
		}},
		{Path: "schema.sql", Language: "sql", Nodes: []codegraph.Node{
			{Key: "schema.sql::public.users", Kind: "table", Name: "users"},
			{Key: "schema.sql::public.orders", Kind: "table", Name: "orders"},
		}},
		{Path: "p.proto", Language: "protobuf", Nodes: []codegraph.Node{
			{Key: "p.proto::Svc.Get", Kind: "rpc", Name: "Get", QualifiedName: "pkg.Svc.Get"},
		}},
		{Path: ".env", Language: "dotenv", Nodes: []codegraph.Node{
			{Key: "env:APP_DB_URL", Kind: "env", Name: "APP_DB_URL"},
			{Key: "env:APP_API_TOKEN", Kind: "env", Name: "APP_API_TOKEN"},
			{Key: "env:APP_API_TOKN", Kind: "env", Name: "APP_API_TOKN"},
			{Key: "env:DOC_SECRET", Kind: "env", Name: "DOC_SECRET"},
			{Key: "env:POSTGRES_PASSWORD", Kind: "env", Name: "POSTGRES_PASSWORD"},
			{Key: "env:APP_COLOR", Kind: "env", Name: "APP_COLOR"},
			{Key: "env:REGISTRY_TOKEN", Kind: "env", Name: "REGISTRY_TOKEN"},
			{Key: "env:TEST_ONLY_TOKEN", Kind: "env", Name: "TEST_ONLY_TOKEN"},
		}},
		{Path: "compose.yaml", Language: "yaml", Nodes: []codegraph.Node{
			{Key: "compose.yaml::services.app", Kind: "service", Name: "app"},
			{Key: "compose.yaml::services.db", Kind: "service", Name: "db"},
		}, Edges: []codegraph.Edge{
			edge("compose.yaml::services.app", "env:APP_DB_URL", "configures", 4),
			edge("compose.yaml::services.app", "env:APP_API_TOKEN", "configures", 5),
			edge("compose.yaml::services.app", "env:DOC_SECRET", "configures", 6),
			edge("compose.yaml::services.app", "env:APP_COLOR", "configures", 7),
			edge("compose.yaml::services.db", "env:POSTGRES_PASSWORD", "configures", 12),
		}},
		{Path: ".github/workflows/ci.yml", Language: "yaml", Nodes: []codegraph.Node{
			{Key: ".github/workflows/ci.yml::jobs.push", Kind: "job", Name: "push"},
		}, Edges: []codegraph.Edge{
			edge(".github/workflows/ci.yml::jobs.push", "env:APP_DB_URL", "configures", 8),
			edge(".github/workflows/ci.yml::jobs.push", "env:REGISTRY_TOKEN", "configures", 9),
		}},
		{Path: "README.md", Language: "markdown", Nodes: []codegraph.Node{
			{Key: "README.md::setup", Kind: "section", Name: "setup"},
		}, Edges: []codegraph.Edge{
			edge("README.md::setup", "env:DOC_SECRET", "references", 3),
		}},
	}
}

func TestGraph(t *testing.T) {
	prior := []findings.Finding{
		{RuleID: ShellBuilt.Name, Level: findings.LevelWarn, Category: findings.Security, Path: "api/h.go", StartLine: 35, EndLine: 35,
			Message: "the script sh runs is built"},
		{RuleID: ShellBuilt.Name, Category: findings.Security, Path: "api/h.go", StartLine: 55, Message: "unreached"},
		{RuleID: ShellBuilt.Name, Category: findings.Security, Path: "api/h.go", StartLine: 36, Suppressed: true, Message: "suppressed"},
		{RuleID: "assign", Category: findings.Correctness, Path: "api/h.go", StartLine: 37, Message: "not a security rule"},
	}
	sqlc := extract.Options{FS: fstest.MapFS{"db/sqlc.yaml": {Data: []byte("version: 2\n")}}}
	got := Graph(sqlc, graphFixture(), prior)
	want := []struct {
		rule, path string
		line       int
		level      string
		has        string
	}{
		{RuleSecretUnread, "compose.yaml", 5, findings.LevelWarn, "APP_API_TOKEN is set here but no code in the repository reads it; the code reads APP_API_TOKN"},
		{RuleSecretUnread, "compose.yaml", 6, findings.LevelWarn, "DOC_SECRET is set here but no code in the repository reads it: a credential"},
		{RuleRawSQL, "api/h.go", 33, findings.LevelWarn, "helper writes SQL of its own (on users) rather than through sqlc, and a request reaches it: route GET /x: handle → helper"},
		{reachesPrefix + ShellBuilt.Name, "api/h.go", 35, findings.LevelWarn, "the script sh runs is built, and a request reaches it: route GET /x: handle → helper"},
		{RuleRawSQL, "api/h.go", 92, findings.LevelWarn, "a request reaches it: rpc pkg.Svc.Get: impl → store"},
	}
	if len(got) != len(want) {
		for _, f := range got {
			t.Logf("%s:%d %s %s", f.Path, f.StartLine, f.RuleID, f.Message)
		}
		t.Fatalf("%d findings, want %d", len(got), len(want))
	}
	for _, w := range want {
		found := false
		for _, f := range got {
			if f.RuleID == w.rule && f.Path == w.path && f.StartLine == w.line {
				found = true
				if f.Level != w.level || !strings.Contains(f.Message, w.has) || f.Category != GraphRules()[w.rule] {
					t.Errorf("%s at %s:%d: %+v", w.rule, w.path, w.line, f)
				}
			}
		}
		if !found {
			t.Errorf("no %s at %s:%d", w.rule, w.path, w.line)
		}
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].Path > got[i].Path || got[i-1].Path == got[i].Path && got[i-1].StartLine > got[i].StartLine {
			t.Errorf("not sorted: %v then %v", got[i-1], got[i])
		}
	}

	// Without sqlc, SQL of a function's own is how the repository works.
	for _, f := range Graph(extract.Options{FS: fstest.MapFS{}}, graphFixture(), nil) {
		if f.RuleID == RuleRawSQL {
			t.Errorf("raw SQL reported without sqlc: %+v", f)
		}
	}
}

func TestGraphChainShortened(t *testing.T) {
	f := codegraph.File{Path: "a.go", Language: "go", Nodes: []codegraph.Node{{Key: "r", Kind: "route", Name: "GET /"}}}
	prev := "r"
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		f.Nodes = append(f.Nodes, fn(n, n, 0, 0, nil))
		f.Edges = append(f.Edges, edge(prev, n, "calls", 1))
		prev = n
	}
	f.Edges = append(f.Edges, edge("h", "t", "references", 9))
	files := []codegraph.File{f, {Path: "s.sql", Language: "sql", Nodes: []codegraph.Node{{Key: "t", Kind: "table", Name: "t"}}}}
	got := Graph(extract.Options{FS: fstest.MapFS{"sqlc.json": {}}}, files, nil)
	if len(got) != 1 || !strings.HasSuffix(got[0].Message, "route GET /: a → b → (3 more) → f → g → h") {
		t.Fatalf("%+v", got)
	}
}

func TestEditDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{{"TOKEN", "TOKN", 1}, {"A", "A", 0}, {"KEY", "KYE", 2}, {"ABCDEF", "A", 3}} {
		if got := editDistance(tc.a, tc.b, 3); got != tc.want {
			t.Errorf("%s %s: %d", tc.a, tc.b, got)
		}
	}
}
