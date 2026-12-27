package server_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestLintWorkflow: a workflow checked before it's pushed, its calls read
// at the ref as a run would read them, and the workflow directory the ref
// has compared.
func TestLintWorkflow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Reusable", map[string]string{
		".forgejo/workflows/build.yml": "on:\n  workflow_call:\n    inputs:\n      target: {type: string, required: true}\njobs:\n  b: {runs-on: x, steps: [{run: make}]}\n",
	})
	bob := h.as(fixture.TokenBob)
	lint := func(path, content, ref string) []string {
		t.Helper()
		body := client.LintWorkflow{Path: path, Content: content}
		if ref != "" {
			body.Ref = &ref
		}
		res, err := bob.LintWorkflowWithResponse(ctx, "acme", "widgets", body)
		want(t, "lint", res, err, 200)
		var out []string
		for _, p := range res.JSON200.Problems {
			out = append(out, fmt.Sprintf("%d:%d %s %s: %s", p.Line, p.Column, p.Severity, p.Rule, p.Message))
		}
		return out
	}

	good := "on: push\njobs:\n  a:\n    uses: ./.forgejo/workflows/build.yml\n    with: {target: all}\n"
	if ps := lint(".forgejo/workflows/ci.yml", good, ""); len(ps) > 0 {
		t.Fatalf("a good workflow: %v", ps)
	}

	bad := "on: push\njobs:\n  a:\n    uses: ./.forgejo/workflows/build.yml\n    with: {tagret: all}\n  b:\n    uses: ./.forgejo/workflows/gone.yml\n" +
		"  c:\n    uses: acme/secret/.github/workflows/x.yml@main\n"
	got := strings.Join(lint(".github/workflows/ci.yml", bad, "main"), "\n")
	for _, w := range []string{
		"0:0 warning path: Hagane reads only the first workflow directory a commit has, and this one has .forgejo/workflows",
		"4:11 error call: ./.forgejo/workflows/build.yml needs input target",
		"5:12 error call: ./.forgejo/workflows/build.yml has no input tagret; did you mean target?",
		"7:11 error call: uses: ./.forgejo/workflows/gone.yml: there's no .forgejo/workflows/gone.yml in acme/widgets at refs/heads/main",
		"9:11 error call: uses: acme/secret/.github/workflows/x.yml@main: there's no repository acme/secret",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("want %q in\n%s", w, got)
		}
	}

	// A checkout's own workflows: ./ calls read them, and they say which
	// workflow directory there will be.
	res0, err := bob.LintWorkflowWithResponse(ctx, "acme", "widgets", client.LintWorkflow{Path: ".github/workflows/ci.yml",
		Content:   "on: push\njobs:\n  a:\n    uses: ./.github/workflows/new.yml\n    with: {x: 1}\n",
		Workflows: &[]client.LintWorkflowFile{{Path: ".github/workflows/new.yml", Content: "on:\n  workflow_call:\n    inputs:\n      y: {type: number}\njobs:\n  b: {runs-on: x, steps: [{run: make}]}\n"}}})
	want(t, "lint a checkout", res0, err, 200)
	if ps := res0.JSON200.Problems; len(ps) != 1 || ps[0].Message != "./.github/workflows/new.yml has no input x" {
		t.Errorf("a checkout's: %+v", ps)
	}

	// A branch without the reusable workflow.
	if got := strings.Join(lint(".forgejo/workflows/ci.yml", good, "dev"), "\n"); !strings.Contains(got, "there's no .forgejo/workflows/build.yml in acme/widgets at refs/heads/dev") {
		t.Errorf("on dev: %s", got)
	}
	res, err := bob.LintWorkflowWithResponse(ctx, "acme", "widgets", client.LintWorkflow{Path: "x.yml", Content: good, Ref: new("nope")})
	want(t, "unknown ref", res, err, 400)
	res, err = bob.LintWorkflowWithResponse(ctx, "acme", "widgets", client.LintWorkflow{Path: "x.yml", Content: strings.Repeat("#", 256<<10+1)})
	want(t, "too large", res, err, 400)
	res, err = h.as(fixture.TokenCarol).LintWorkflowWithResponse(ctx, "acme", "widgets", client.LintWorkflow{Path: "x.yml", Content: good})
	want(t, "another enterprise", res, err, 404)

	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'workflow.linted' AND detail->>'path' = '.github/workflows/ci.yml'`).Scan(&n); err != nil || n != 2 {
		t.Errorf("audited %d (%v), want 2", n, err)
	}
}
