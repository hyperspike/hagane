package cedar

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
)

const ex = codegraph.ProvenanceExtracted

func TestCedar(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", Extractor{}, golang.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const sc = "authz/app.cedarschema::App::"
	const pol = "authz/policies.cedar::"
	const js = "authz/legacy.cedarschema.json::Legacy::"
	g.WantNodes(t, map[string]string{
		"authz/app.cedarschema::App": "namespace",
		sc + "Context":               "type",
		sc + "User":                  "entity",
		sc + "User.manager":          "field",
		sc + "User.address.city":     "field",
		sc + "Document.owner":        "field",
		sc + `Action::"view"`:        "action",
		sc + `Action::"read"`:        "action",
		pol + "owner-view":           "policy",
		pol + "policy1":              "policy",
		pol + "policy2":              "policy",
		js + "Account":               "entity",
		js + "Account.owner":         "field",
		js + `Action::"close"`:       "action",
	})
	for k, want := range map[string]string{
		pol + "owner-view":      `permit (App::User, in [App::Action::"view", App::Action::"edit"], App::Document)`,
		pol + "policy1":         `permit (in App::Group, action, resource)`,
		pol + "policy2":         `forbid (App::User, App::Action::"edit", resource)`,
		sc + "User":             "entity User in [Group]",
		sc + "User.manager":     "manager?: User",
		sc + "Document":         "entity Document tags String",
		js + "Account.nickname": "nickname?: String",
	} {
		if got := g.Nodes[k].Signature; got != want {
			t.Errorf("%s signature %q, want %q", k, got, want)
		}
	}
	for k, want := range map[string]string{
		pol + "owner-view":  "Owners may view their documents.",
		pol + "policy1":     "Admins may do anything",
		sc + "User":         "A person.",
		sc + "User.manager": "The user's manager",
	} {
		if got := g.Nodes[k].Summary; got != want {
			t.Errorf("%s summary %q, want %q", k, got, want)
		}
	}
	// Entity ids are data: they never leave the client.
	for k, n := range g.Nodes {
		if strings.Contains(k+n.Name+n.Signature+n.Summary, "mallory") || strings.Contains(k+n.Signature, "admins") {
			t.Errorf("%s carries an entity id", k)
		}
	}
	g.WantEdges(t, map[string]string{
		pol + "owner-view -references-> " + sc + "User":              ex,
		pol + "owner-view -references-> " + sc + `Action::"edit"`:    ex,
		pol + "owner-view -references-> " + sc + "Document.owner":    ex,
		pol + "policy1 -references-> " + sc + "Group":                ex,
		pol + "policy2 -references-> " + sc + "User.manager":         ex,
		sc + "User -references-> " + sc + "Group":                    ex,
		sc + "User.manager -references-> " + sc + "User":             ex,
		sc + `Action::"view" -references-> ` + sc + `Action::"read"`: ex,
		sc + `Action::"view" -references-> ` + sc + "Document":       ex,
		sc + `Action::"edit" -references-> ` + sc + "Context":        ex,
		js + "Account -references-> " + js + "Org":                   ex,
		js + "Account.owner -references-> " + sc + "User":            ex,
		js + `Action::"close" -references-> ` + js + "Account":       ex,
		// Code names actions by their UID.
		`authz::check -references-> ` + sc + `Action::"edit"`: codegraph.ProvenanceInferred,
	})
}
