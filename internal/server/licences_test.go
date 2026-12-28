package server_test

import (
	"encoding/csv"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/sbom"
	"github.com/hyperspike/hagane/internal/server"
)

// TestLicenceCompliance: the enterprise's and the org's licence policies,
// most restrictive winning, decide a branch's dependency licences; a pull
// request's new ones are listed, and block merging only where a ruleset's
// licence_compliance rule applies, and until the head's graph is of its
// head; policy changes are audited.
func TestLicenceCompliance(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	W := fixture.RepoWidgets

	// No policy yet; only those who read the org's rulesets see it.
	g, err := alice.GetOrgLicencePolicyWithResponse(ctx, "acme")
	want(t, "no policy", g, err, 200)
	if g.JSON200.Set {
		t.Fatalf("no policy: %+v", g.JSON200)
	}
	if r, err := bob.GetOrgLicencePolicyWithResponse(ctx, "acme"); err != nil || r.StatusCode() == 200 {
		t.Fatalf("bob reads the policy: %v %d", err, r.StatusCode())
	}
	bad, err := alice.SetOrgLicencePolicyWithResponse(ctx, "acme", client.SetLicencePolicy{Unlisted: client.LicenceAllow,
		Unknown: client.LicenceAllow, Rules: []client.LicencePolicyRule{{Licence: "MIT OR", Action: client.LicenceDeny}}})
	want(t, "not an expression", bad, err, 400)
	if !strings.Contains(string(bad.Body), "rules[0].licence") {
		t.Fatalf("not an expression: %s", bad.Body)
	}
	if r, err := bob.SetOrgLicencePolicyWithResponse(ctx, "acme", client.SetLicencePolicy{Unlisted: client.LicenceDeny,
		Unknown: client.LicenceAllow, Rules: []client.LicencePolicyRule{}}); err != nil || r.StatusCode() == 200 {
		t.Fatalf("bob sets the policy: %v %d", err, r.StatusCode())
	}

	ent, err := alice.SetEnterpriseLicencePolicyWithResponse(ctx, "acme", client.SetLicencePolicy{Unlisted: client.LicenceAllow,
		Unknown: client.LicenceReview, Rules: []client.LicencePolicyRule{{Licence: "gpl-3.0", Action: client.LicenceDeny, Note: ptr("copyleft")}}})
	want(t, "the enterprise's", ent, err, 200)
	if p := ent.JSON200.Policy; !ent.JSON200.Set || p.Rules[0].Licence != "GPL-3.0-only" || p.UpdatedBy == nil || *p.UpdatedBy != "alice" {
		t.Fatalf("the enterprise's: %+v", ent.JSON200)
	}
	org, err := alice.SetOrgLicencePolicyWithResponse(ctx, "acme", client.SetLicencePolicy{Unlisted: client.LicenceDeny,
		Unknown: client.LicenceAllow, Ignored: &[]string{"go:example.com/vendored"},
		Rules: []client.LicencePolicyRule{{Licence: "MIT", Action: client.LicenceAllow}, {Licence: "Apache-2.0", Action: client.LicenceAllow},
			{Licence: "GPL-3.0-only", Action: client.LicenceAllow}, {Licence: "LGPL-2.1-only", Action: client.LicenceReview}}})
	want(t, "the org's", org, err, 200)
	if o := org.JSON200; !o.Set || len(o.Policy.Rules) != 4 || o.Enterprise == nil || len(o.Enterprise.Rules) != 1 {
		t.Fatalf("the org's: %+v", o)
	}

	// main: cobra (MIT) declares pflag (BSD-3-Clause), which the org's
	// unlisted denies; a vendored one the org ignores.
	tip := h.srv.Git.Tip(W, "main")
	mainDeps := []sbom.Dep{
		{Key: "dep:go:github.com/spf13/cobra", Ecosystem: "go", Name: "github.com/spf13/cobra", Direct: true, Versions: []string{"v1.8.1"},
			Licences: map[string]string{"v1.8.1": "MIT"}, Manifests: []string{"go.mod"}},
		{Key: "dep:go:github.com/spf13/pflag", Ecosystem: "go", Name: "github.com/spf13/pflag", Versions: []string{"v1.0.5"},
			Licences: map[string]string{"v1.0.5": "BSD-3-Clause"}},
		{Key: "dep:go:example.com/vendored", Ecosystem: "go", Name: "example.com/vendored", Direct: true, Versions: []string{"v1.0.0"},
			Licences: map[string]string{"v1.0.0": "BSD-3-Clause"}, Manifests: []string{"go.mod"}},
		{Key: "dep:npm:@acme/ui", Ecosystem: "npm", Name: "@acme/ui", Direct: true, Scopes: []string{"dev"}, Versions: []string{"2.0.0"},
			Licences: map[string]string{"2.0.0": "MIT OR GPL-3.0-only"}, Manifests: []string{"web/package.json"}},
	}
	mainEdges := []sbom.Edge{{From: "dep:go:github.com/spf13/cobra", To: "dep:go:github.com/spf13/pflag"}}
	gm := server.SampleGraph("main", tip, fixture.Now)
	gm.SBOM = sbom.Doc{Commit: tip, Created: fixture.Now, Deps: mainDeps, Edges: mainEdges}
	h.srv.Graph.Put(W, "main", gm)

	rep, err := bob.GetGraphLicencesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "the report", rep, err, 200)
	r := rep.JSON200
	if r.CommitId != tip || len(r.Policies) != 2 || r.Policies[0].Level != client.LicencePolicyEnterprise || r.Summary.Dependencies != 4 ||
		r.Summary.Denied != 1 || r.Summary.Allowed != 3 {
		t.Fatalf("report: %+v", r)
	}
	if d := r.Dependencies[0]; d.Name != "github.com/spf13/pflag" || d.Decision.Action != client.LicenceDeny ||
		d.Decision.By != client.LicenceByUnlisted || d.Decision.Level == nil || *d.Decision.Level != client.LicenceLevelOrg ||
		!slices.Equal(d.Via, []string{"go:github.com/spf13/cobra"}) || d.Direct {
		t.Fatalf("pflag: %+v", d)
	}
	for _, d := range r.Dependencies[1:] {
		if d.Name == "@acme/ui" && (d.Scope != client.LicenceScopeOptional || d.Decision.By != client.LicenceByRule || !slices.Equal(d.Manifests, []string{"web/package.json"})) {
			t.Fatalf("@acme/ui: %+v", d)
		}
		if d.Name == "example.com/vendored" && d.Decision.Action != client.LicenceAllow {
			t.Fatalf("vendored, ignored by the org: %+v", d)
		}
	}
	if r.Licences[0].Licence != "BSD-3-Clause" || r.Licences[0].Dependencies != 2 || r.Licences[0].Action != client.LicenceDeny {
		t.Fatalf("licences: %+v", r.Licences)
	}
	if r, err := dave.GetGraphLicencesWithResponse(ctx, "acme", "widgets", nil); err != nil || r.StatusCode() != 404 {
		t.Fatalf("dave: %v %d", err, r.StatusCode())
	}

	// The export, as CSV: a cell a spreadsheet would read as a formula is
	// quoted.
	ex, err := bob.ExportGraphLicencesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "csv", ex, err, 200)
	if hd := ex.HTTPResponse.Header; !strings.HasPrefix(hd.Get("Content-Type"), "text/csv") ||
		hd.Get("Content-Disposition") != `attachment; filename=widgets-`+tip[:12]+`-licences.csv` {
		t.Fatalf("csv headers %v", hd)
	}
	rows, err := csv.NewReader(strings.NewReader(string(ex.Body))).ReadAll()
	if err != nil || len(rows) != 5 || rows[0][0] != "ecosystem" || rows[1][1] != "github.com/spf13/pflag" || rows[1][4] != "deny" {
		t.Fatalf("csv %v %q", err, rows)
	}
	if !slices.ContainsFunc(rows, func(r []string) bool { return r[1] == "'@acme/ui" }) {
		t.Fatalf("csv formula cells: %q", rows)
	}
	js, err := bob.ExportGraphLicencesWithResponse(ctx, "acme", "widgets", &client.ExportGraphLicencesParams{Format: ptr(client.ExportGraphLicencesParamsFormatJson)})
	want(t, "json", js, err, 200)
	if !strings.Contains(string(js.Body), `"denied": 1`) {
		t.Fatalf("json %s", js.Body)
	}

	// A pull request bringing in a GPL dependency, one whose licence isn't
	// known, and a bump of cobra under the same licence.
	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "deps", From: "main"})
	want(t, "branch", br, err, 201)
	head := h.srv.Git.Push(W, "deps", "deps", map[string]string{"go.mod": "module widgets\n"})
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "deps", Head: "deps", Base: "main"})
	want(t, "open", cr, err, 201)
	n := cr.JSON201.Number
	headDeps := slices.Clone(mainDeps)
	headDeps[0].Versions, headDeps[0].Licences = []string{"v1.9.0"}, map[string]string{"v1.9.0": "MIT"}
	headDeps = append(headDeps,
		sbom.Dep{Key: "dep:go:example.com/gpl", Ecosystem: "go", Name: "example.com/gpl", Direct: true, Versions: []string{"v0.1.0"},
			Licences: map[string]string{"v0.1.0": "GPL-3.0-only"}, Manifests: []string{"go.mod"}},
		sbom.Dep{Key: "dep:go:example.com/new", Ecosystem: "go", Name: "example.com/new", Direct: true, Versions: []string{"v0.2.0"},
			Manifests: []string{"go.mod"}})
	putHead := func(commit string, deps []sbom.Dep) {
		gh := server.SampleGraph("deps", commit, fixture.Now)
		gh.SBOM = sbom.Doc{Commit: commit, Created: fixture.Now, Deps: deps, Edges: mainEdges}
		h.srv.Graph.Put(W, "deps", gh)
	}
	putHead(head, headDeps)
	licencesOf := func() client.PullLicences {
		t.Helper()
		r, err := bob.GetPullLicencesWithResponse(ctx, "acme", "widgets", n)
		want(t, "pull licences", r, err, 200)
		return *r.JSON200
	}
	blockers := func() []client.MergeBlocker {
		t.Helper()
		r, err := bob.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "pull", r, err, 200)
		if r.JSON200.MergeBlockers == nil {
			return nil
		}
		var out []client.MergeBlocker
		for _, b := range *r.JSON200.MergeBlockers {
			if b.Kind == client.BlockerLicences {
				out = append(out, b)
			}
		}
		return out
	}
	pl := licencesOf()
	if pl.State != client.PullLicencesChecked || len(pl.Changes) != 2 || pl.Summary.Added != 2 || pl.Summary.Denied != 1 || pl.Summary.Review != 1 ||
		pl.Blocking || len(pl.Rulesets) != 0 {
		t.Fatalf("pull licences: %+v", pl)
	}
	if c := pl.Changes[0]; c.Dependency.Name != "example.com/gpl" || c.Dependency.Decision.Level == nil ||
		*c.Dependency.Decision.Level != client.LicenceLevelEnterprise || c.Change != client.LicenceAdded {
		t.Fatalf("the GPL one: %+v", c)
	}
	if c := pl.Changes[1]; c.Dependency.Name != "example.com/new" || c.Dependency.Decision.By != client.LicenceByUnknown {
		t.Fatalf("the unknown one: %+v", c)
	}
	if b := blockers(); len(b) != 0 {
		t.Fatalf("no rule, yet blocked: %+v", b)
	}

	// With the rule, the GPL one blocks.
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "licences",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules:      []client.RulesetRule{{Type: client.RuleLicenceCompliance}}})
	want(t, "the ruleset", rs, err, 201)
	if pl := licencesOf(); !pl.Blocking || !slices.Equal(pl.Rulesets, []string{"licences"}) {
		t.Fatalf("with the rule: %+v", pl)
	}
	b := blockers()
	if len(b) != 1 || !strings.Contains(b[0].Message, "go:example.com/gpl@v0.1.0 (GPL-3.0-only)") || b[0].Ruleset != "licences" {
		t.Fatalf("blockers: %+v", b)
	}
	m, err := alice.MergePullWithResponse(ctx, "acme", "widgets", n, nil, client.MergePull{Method: ptr(client.MergeMethodMerge), Sha: &head})
	if err != nil || m.StatusCode() == 200 {
		t.Fatalf("merged past a denied licence: %v %d %s", err, m.StatusCode(), m.Body)
	}

	// A push the graph hasn't caught up with: not checked, so it waits.
	head2 := h.srv.Git.Push(W, "deps", "drop gpl", map[string]string{"go.mod": "module widgets // no gpl\n"})
	if pl := licencesOf(); pl.State != client.PullLicencesStale || !pl.Blocking || pl.HeadCommitId == nil || *pl.HeadCommitId != head {
		t.Fatalf("stale: %+v", pl)
	}
	if b := blockers(); len(b) != 1 || !strings.Contains(b[0].Message, "aren't checked yet") {
		t.Fatalf("stale blockers: %+v", b)
	}
	// Its graph without the GPL one: only the unknown one, for review,
	// which never blocks.
	putHead(head2, append(slices.Clone(headDeps[:len(headDeps)-2]), headDeps[len(headDeps)-1]))
	if pl := licencesOf(); pl.State != client.PullLicencesChecked || pl.Blocking || pl.Summary.Review != 1 || pl.Summary.Denied != 0 {
		t.Fatalf("fixed: %+v", pl)
	}
	if b := blockers(); len(b) != 0 {
		t.Fatalf("fixed, yet blocked: %+v", b)
	}

	// Removing the org's policy: audited; the enterprise's still applies.
	d, err := alice.DeleteOrgLicencePolicyWithResponse(ctx, "acme")
	want(t, "delete", d, err, 204)
	d, err = alice.DeleteOrgLicencePolicyWithResponse(ctx, "acme")
	want(t, "delete again", d, err, 404)
	if rep, err := bob.GetGraphLicencesWithResponse(ctx, "acme", "widgets", nil); err != nil || rep.StatusCode() != 200 ||
		len(rep.JSON200.Policies) != 1 || rep.JSON200.Summary.Denied != 0 {
		t.Fatalf("the enterprise's alone: %v %+v", err, rep.JSON200)
	}
	var events []string
	for _, a := range h.srv.Audit(t) {
		if strings.HasPrefix(a.Event, "licence.policy.") {
			events = append(events, a.Event+" "+strings.SplitN(a.Resource, ":", 2)[0])
		}
	}
	if !slices.Equal(events, []string{"licence.policy.set enterprise", "licence.policy.set org", "licence.policy.deleted org"}) {
		t.Fatalf("audit: %v", events)
	}
}
