package rego

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
)

const ex = codegraph.ProvenanceExtracted

func TestRego(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", Extractor{}, golang.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const a = "policy/authz.rego::"
	const more = "policy/authz_more.rego::"
	const lib = "policy/lib/roles.rego::"
	const tst = "policy/authz_test.rego::"
	g.WantNodes(t, map[string]string{
		a + "data.authz":         "package",
		a + "allow":              "rule",
		a + "owners":             "rule",
		a + "deny":               "rule",
		a + "else_rule":          "rule",
		lib + "is_admin":         "function",
		lib + "known":            "rule",
		lib + "data.lib.roles":   "package",
		tst + "test_allow_admin": "rule",
	})
	if _, ok := g.Nodes[a+"default"]; ok {
		t.Error("default is not a rule")
	}
	for k, want := range map[string]string{
		a + "allow":              "Allow a request",
		a + "owners":             "Owners of the resource.",
		a + "data.authz":         "Authorization for the shop API.",
		lib + "is_admin":         "",
		tst + "test_allow_admin": "",
	} {
		if got := g.Nodes[k].Summary; got != want {
			t.Errorf("%s summary %q, want %q", k, got, want)
		}
	}
	for k, want := range map[string]string{
		a + "allow":      "allow",
		a + "owners":     "owners contains name",
		lib + "is_admin": "is_admin(user)",
	} {
		if got := g.Nodes[k].Signature; got != want {
			t.Errorf("%s signature %q, want %q", k, got, want)
		}
	}
	if n := g.Nodes[a+"allow"]; n.StartLine != 12 || n.EndLine != 22 {
		t.Errorf("allow lines %d-%d", n.StartLine, n.EndLine)
	}
	if g.Nodes[tst+"test_allow_admin"].Attrs["test"] != true {
		t.Error("test rule not marked")
	}
	g.WantEdges(t, map[string]string{
		"policy/authz.rego -imports-> " + lib + "data.lib.roles":   ex,
		"policy/authz_test.rego -imports-> " + a + "data.authz":    ex,
		"policy/authz_test.rego -imports-> " + more + "data.authz": ex,
		a + "allow -calls-> " + lib + "is_admin":                   ex,
		a + "allow -references-> " + a + "owners":                  ex,
		a + "allow -references-> " + lib + "known":                 ex,
		a + "deny -references-> " + a + "allow":                    ex,
		a + "uses_self -references-> " + a + "owners":              ex,
		more + "audit -references-> " + a + "owners":               ex,
		lib + "is_admin -references-> " + lib + "known":            ex,
		tst + "test_allow_admin -references-> " + a + "allow":      ex,
	})
	for k, e := range g.Edges {
		// name and msg are locals; owner is declared by some.
		if e.Src == a+"owners" && e.Kind != "contains" || e.Dst == a+"deny" && e.Kind != "contains" {
			t.Errorf("unexpected edge %s", k)
		}
	}
}
