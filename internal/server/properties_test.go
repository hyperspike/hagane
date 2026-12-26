package server_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func props(t *testing.T, body []byte) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("properties %s: %v", body, err)
	}
	return out
}

func TestCustomProperties(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	// Defining them.
	tier := client.CreatePropertyDefinition{Name: "tier", Type: client.PropertyTypeSingleSelect,
		AllowedValues: &[]string{"critical", "standard"}, Required: ptr(true), DefaultValue: "standard"}
	c, err := bob.CreatePropertyDefinitionWithResponse(ctx, "acme", tier)
	want(t, "a member defines a property", c, err, 403)
	c, err = alice.CreatePropertyDefinitionWithResponse(ctx, "acme", tier)
	want(t, "the enterprise owner does", c, err, 201)
	if a := h.srv.Last(t); a.Event != "property.created" || a.Resource != "property:tier" {
		t.Fatalf("audit %+v", a)
	}
	c, err = alice.CreatePropertyDefinitionWithResponse(ctx, "acme", tier)
	want(t, "again", c, err, 409)
	team := client.CreatePropertyDefinition{Name: "team", Type: client.PropertyTypeString,
		EditableBy: ptr(client.PropertyEditableByRepoAdmins)}
	c, err = alice.CreatePropertyDefinitionWithResponse(ctx, "acme", team)
	want(t, "a property repo admins set", c, err, 201)
	for what, d := range map[string]client.CreatePropertyDefinition{
		"a required property without a default": {Name: "x", Type: client.PropertyTypeString, Required: ptr(true)},
		"a select without values":               {Name: "x", Type: client.PropertyTypeMultiSelect},
		"a default not allowed":                 {Name: "x", Type: client.PropertyTypeSingleSelect, AllowedValues: &[]string{"a"}, DefaultValue: "b"},
	} {
		c, err = alice.CreatePropertyDefinitionWithResponse(ctx, "acme", d)
		want(t, what, c, err, 400)
	}
	l, err := bob.ListPropertyDefinitionsWithResponse(ctx, "acme")
	want(t, "a member lists them", l, err, 200)
	if len(l.JSON200.Items) != 2 || l.JSON200.Items[0].Name != "team" {
		t.Fatalf("definitions %+v", l.JSON200.Items)
	}

	// A repo's values: the defaults until set.
	g, err := bob.GetPropertiesWithResponse(ctx, "acme", "widgets")
	want(t, "a writer reads widgets' properties", g, err, 200)
	if p := props(t, g.Body); len(p) != 1 || p["tier"] != "standard" {
		t.Fatalf("properties %v", p)
	}
	rep := func(as *client.ClientWithResponses, repo, body string) *client.ReplacePropertiesResponse {
		r, err := as.ReplacePropertiesWithBodyWithResponse(ctx, "acme", client.RepoParam(repo), "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := rep(bob, "widgets", `{"team":"core"}`); r.StatusCode() != 403 {
		t.Fatalf("a writer sets a property: %d %s", r.StatusCode(), r.Body)
	}
	if r := rep(alice, "widgets", `{"tier":"critical","team":"core"}`); r.StatusCode() != 403 {
		t.Fatalf("a repo admin sets an enterprise-set property: %d %s", r.StatusCode(), r.Body)
	}
	if r := rep(alice, "widgets", `{"tier":"standard","team":"core"}`); r.StatusCode() != 200 || props(t, r.Body)["team"] != "core" {
		t.Fatalf("a repo admin sets team, tier as it was: %d %s", r.StatusCode(), r.Body)
	}
	if a := h.srv.Last(t); a.Event != "repo.properties.updated" {
		t.Fatalf("audit %+v", a)
	}
	if r := rep(alice, "widgets", `{"nope":"x"}`); r.StatusCode() != 400 {
		t.Fatalf("an undefined property: %d %s", r.StatusCode(), r.Body)
	}

	// The enterprise sets any, in bulk.
	set := client.SetEnterpriseRepoProperties{Repositories: []string{"acme/widgets"}, Properties: map[string]any{"tier": "critical"}}
	s, err := bob.SetEnterpriseRepoPropertiesWithResponse(ctx, "acme", set)
	want(t, "a member sets repos' properties", s, err, 403)
	s, err = alice.SetEnterpriseRepoPropertiesWithResponse(ctx, "acme", set)
	want(t, "the enterprise owner does", s, err, 204)
	set.Properties = map[string]any{"tier": "gold"}
	s, err = alice.SetEnterpriseRepoPropertiesWithResponse(ctx, "acme", set)
	want(t, "a value not allowed", s, err, 400)
	set.Repositories = []string{"acme/nope"}
	s, err = alice.SetEnterpriseRepoPropertiesWithResponse(ctx, "acme", set)
	want(t, "a repo that isn't there", s, err, 404)

	// Rulesets select on them.
	rs := branchRuleset("critical-main", []string{"~DEFAULT_BRANCH", "release-*"}, nil, client.Deletion)
	rs.Conditions.RepositoryProperty = &client.PropertyCondition{Include: &[]client.PropertyTarget{{Name: "tier", Values: []string{"critical"}}}}
	o, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", rs)
	want(t, "an org ruleset by property alone", o, err, 201)
	if o.JSON201.Conditions.RepositoryName != nil || o.JSON201.Conditions.RepositoryProperty == nil {
		t.Fatalf("conditions %+v", o.JSON201.Conditions)
	}
	bad := rs
	bad.Conditions.RepositoryProperty = &client.PropertyCondition{Include: &[]client.PropertyTarget{{Name: "tier", Values: []string{"gold"}}}}
	b, err := alice.CreateOrgRulesetWithResponse(ctx, "acme", bad)
	want(t, "a value the property hasn't", b, err, 400)
	rr := branchRuleset("x", []string{"~ALL"}, nil, client.Deletion)
	rr.Conditions.RepositoryProperty = rs.Conditions.RepositoryProperty
	br, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", rr)
	want(t, "a repo ruleset by property", br, err, 400)

	d, err := bob.DeleteBranchWithResponse(ctx, "acme", "widgets", "release-1", nil)
	want(t, "deleting release-1 in a critical repo", d, err, 403)
	if code(t, d.Body) != "ruleset_violation" {
		t.Fatalf("code %s", d.Body)
	}
	cb, err := alice.CreateBranchWithResponse(ctx, "acme", "site", client.CreateBranch{Name: "release-1", From: "main"})
	want(t, "a release branch in site", cb, err, 201)
	d, err = alice.DeleteBranchWithResponse(ctx, "acme", "site", "release-1", nil)
	want(t, "deleting it in a standard repo", d, err, 204)

	// Moving a repo out of the ruleset is the enterprise's call.
	set = client.SetEnterpriseRepoProperties{Repositories: []string{"acme/widgets"}, Properties: map[string]any{"tier": nil}}
	s, err = alice.SetEnterpriseRepoPropertiesWithResponse(ctx, "acme", set)
	want(t, "unsetting widgets' tier", s, err, 204)
	d, err = bob.DeleteBranchWithResponse(ctx, "acme", "widgets", "release-1", nil)
	want(t, "deleting release-1 once widgets is standard", d, err, 204)

	// A property a ruleset selects on stays; a value a repo holds stays.
	dd, err := alice.DeletePropertyDefinitionWithResponse(ctx, "acme", "tier")
	want(t, "deleting tier", dd, err, 409)
	set.Properties = map[string]any{"tier": "critical"}
	s, err = alice.SetEnterpriseRepoPropertiesWithResponse(ctx, "acme", set)
	want(t, "widgets back to critical", s, err, 204)
	u, err := alice.UpdatePropertyDefinitionWithResponse(ctx, "acme", "tier", client.UpdatePropertyDefinition{AllowedValues: &[]string{"standard"}})
	want(t, "dropping critical", u, err, 409)
	u, err = alice.UpdatePropertyDefinitionWithResponse(ctx, "acme", "tier", client.UpdatePropertyDefinition{AllowedValues: &[]string{"critical", "standard", "low"}})
	want(t, "adding low", u, err, 200)
	dd, err = alice.DeletePropertyDefinitionWithResponse(ctx, "acme", "team")
	want(t, "deleting team", dd, err, 204)
	g, err = alice.GetPropertiesWithResponse(ctx, "acme", "widgets")
	want(t, "widgets' properties", g, err, 200)
	if p := props(t, g.Body); len(p) != 1 || p["tier"] != "critical" {
		t.Fatalf("properties %v", p)
	}
}
