package codegraph

import (
	"maps"
	"strings"
	"testing"
)

func TestRustCrates(t *testing.T) {
	got := RustCrates(map[string]string{
		"Cargo.toml":                  "root-app", // a root package: everything not in a member
		"crates/api/Cargo.toml":       "api",
		"crates/api/inner/Cargo.toml": "api-inner", // nested: the deepest wins
		"crates/db-store/Cargo.toml":  "db-store",
	}, []string{"src/main.rs", "crates/api/src/lib.rs", "crates/api/inner/src/lib.rs", "crates/db-store/src/x/y.rs",
		"crates/api/README.md", "dep:cargo:serde"})
	want := map[string]string{"src/main.rs": "root_app", "crates/api/src/lib.rs": "api", "crates/api/inner/src/lib.rs": "api_inner",
		"crates/db-store/src/x/y.rs": "db_store"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if RustCrates(nil, []string{"a.rs"}) != nil {
		t.Error("no manifests, no crates")
	}
}

// crate: patterns name every file of a crate, and keep file-level rules
// within a crate.
func TestCratePatterns(t *testing.T) {
	g := ModuleGraph{Edges: []ModuleEdge{
		{From: "crates/api/src/lib.rs", To: "crates/api/src/routes.rs", File: "crates/api/src/lib.rs", Line: 1},
		{From: "crates/api/src/routes.rs", To: "crates/db/src/lib.rs", File: "crates/api/src/routes.rs", Line: 2},
		{From: "crates/db/src/lib.rs", To: "dep:cargo:sqlx", File: "crates/db/src/lib.rs", Line: 1},
		{From: "crates/core/src/domain.rs", To: "crates/core/src/infra.rs", File: "crates/core/src/domain.rs", Line: 3},
	}}
	g.Crates = RustCrates(map[string]string{"crates/api/Cargo.toml": "api", "crates/db/Cargo.toml": "db", "crates/core/Cargo.toml": "core-lib"},
		g.moduleKeys())
	check := func(line string) RuleResult {
		t.Helper()
		r, ok := ParseRule(1, line)
		if !ok || r.Error != "" {
			t.Fatalf("%q: %+v", line, r)
		}
		return CheckRules([]Rule{r}, g, nil, 0)[0]
	}
	// Transitively, through routes.rs.
	if res := check("forbid crate:api -> crate:db"); res.Status != RuleViolated || res.Total != 2 {
		t.Errorf("crate forbid: %+v", res)
	}
	if res := check("forbid direct crate:api -> dep:cargo:sqlx"); res.Status != RuleHolds {
		t.Errorf("only db uses sqlx directly: %+v", res)
	}
	if res := check("allow dep:cargo:sqlx <- crate:db"); res.Status != RuleHolds {
		t.Errorf("allow by crate: %+v", res)
	}
	// Hyphens and underscores alike, and globs.
	if res := check("forbid crate:core-lib -> crate:api"); res.Status != RuleHolds {
		t.Errorf("hyphenated: %+v", res)
	}
	if res := check("forbid crate:c* -> crate:a*"); res.Status != RuleHolds {
		t.Errorf("glob: %+v", res)
	}
	// Layering inside one crate still works with paths.
	if res := check("forbid crates/core/src/domain.rs -> crates/core/src/infra.rs"); res.Status != RuleViolated {
		t.Errorf("within a crate: %+v", res)
	}
	// A crate nobody has is an invalid rule, as a missing path is.
	if res := check("forbid crate:gone -> crate:db"); res.Status != RuleInvalid || !strings.Contains(res.Error, "crate:gone") {
		t.Errorf("unknown crate: %+v", res)
	}
	// Components by crate.
	res := CheckRules(ParseRules("component web crate:api\ncomponent data crate:db\n"), g, nil, 0)
	if res[0].Status != RuleViolated || !strings.Contains(res[0].Violations[0].Why, "component data") {
		t.Errorf("component drift by crate: %+v", res)
	}
}

func TestCratePatternSyntax(t *testing.T) {
	for _, bad := range []string{"forbid crate: -> a", "forbid crate:a/b -> c", "forbid crate:[ -> c"} {
		if r, _ := ParseRule(1, bad); r.Error == "" {
			t.Errorf("%q accepted", bad)
		}
	}
}
