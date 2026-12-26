package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

const bugForm = `name: Bug
description: It broke
title: "[bug] "
labels: [Bug, kind/a, nosuch]
assignees: [alice, carol, nobody]
body:
  - type: markdown
    attributes: {value: "**Thanks** <script>alert(1)</script>"}
  - type: dropdown
    attributes: {label: Where, options: [here, there], default: 1}
`

func TestTemplates(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	git := h.srv.Git
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave) // dave reads site, and can't triage
	get := func() client.RepoTemplates {
		t.Helper()
		html := client.GetRepoTemplatesParamsRenderRenderHTML
		r, err := dave.GetRepoTemplatesWithResponse(ctx, "acme", "site", &client.GetRepoTemplatesParams{Render: &html})
		want(t, "templates", r, err, 200)
		return *r.JSON200
	}
	if got := get(); len(got.Issues) != 0 || !got.BlankIssuesEnabled || got.PullRequest != nil {
		t.Errorf("none: %+v", got)
	}
	git.Push(fixture.RepoSite, "main", "templates", map[string]string{
		".github/ISSUE_TEMPLATE/bug.yml":    bugForm,
		".github/ISSUE_TEMPLATE/idea.md":    "---\nname: Idea\nabout: Something new\n---\nWhy?\n",
		".github/ISSUE_TEMPLATE/torn.yml":   "name: Torn\n",
		".github/ISSUE_TEMPLATE/config.yml": "blank_issues_enabled: false\ncontact_links: [{name: Forum, url: 'https://forum.example', about: Ask}]\n",
		"docs/ISSUE_TEMPLATE/later.md":      "not read: .github comes first",
		"docs/pull_request_template.md":     "## Why\n",
	})
	got := get()
	names := []string{}
	for _, i := range got.Issues {
		names = append(names, i.Name)
	}
	if !slices.Equal(names, []string{"Bug", "Idea", "Torn"}) || got.BlankIssuesEnabled || len(got.ContactLinks) != 1 {
		t.Fatalf("templates: %+v", got)
	}
	if e := got.Issues[2].Error; e == nil || !strings.Contains(*e, "body is missing") {
		t.Errorf("a broken template's error: %v", e)
	}
	if got.PullRequest == nil || got.PullRequest.Body != "## Why\n" || got.PullRequest.Path != "docs/pull_request_template.md" {
		t.Errorf("pull request: %+v", got.PullRequest)
	}
	f := *got.Issues[0].Fields
	if h := f[0].Html; h == nil || !strings.Contains(*h, "<strong>Thanks</strong>") || strings.Contains(*h, "<script") {
		t.Errorf("markdown element: %v", h)
	}
	if f[1].Default == nil || *f[1].Default != "there" {
		t.Errorf("dropdown: %+v", f[1])
	}

	for _, l := range []string{"bug", "kind/a", "kind/b"} {
		ex := strings.HasPrefix(l, "kind/")
		r, err := alice.CreateLabelWithResponse(ctx, "acme", "site", client.CreateLabel{Name: l, Color: "#d73a4a", Exclusive: &ex})
		want(t, "label", r, err, 201)
	}
	open := func(c *client.ClientWithResponses, b client.CreateIssue, code int) client.Issue {
		t.Helper()
		b.Title = "x"
		r, err := c.CreateIssueWithResponse(ctx, "acme", "site", b)
		want(t, "open", r, err, code)
		if code != 201 {
			return client.Issue{}
		}
		return *r.JSON201
	}
	labels := func(i client.Issue) (out []string) {
		for _, l := range i.Labels {
			out = append(out, l.Name)
		}
		slices.Sort(out)
		return out
	}
	bug, torn, gone := "bug.yml", "torn.yml", "../../README.md"

	h.unread(alice)
	i := open(dave, client.CreateIssue{Template: &bug}, 201)
	if got := labels(i); !slices.Equal(got, []string{"bug", "kind/a"}) {
		t.Errorf("labels by someone who can't triage: %v", got)
	}
	if len(i.Assignees) != 1 || i.Assignees[0].Login != "alice" {
		t.Errorf("assignees: %+v (carol can't be assigned)", i.Assignees)
	}
	if got := h.unread(alice); len(got) != 1 || !strings.Contains(got[0], "assigned") {
		t.Errorf("alice is told: %v", got)
	}
	tl, err := dave.ListIssueTimelineWithResponse(ctx, "acme", "site", i.Number, nil)
	want(t, "timeline", tl, err, 200)
	if n := len(tl.JSON200.Items); n != 3 {
		t.Errorf("timeline has %d entries, want 2 labeled and 1 assigned", n)
	}
	// On a confidential issue, being assigned would let one see it.
	git.Push(fixture.RepoSite, "main", "to dave", map[string]string{".github/ISSUE_TEMPLATE/leak.md": "---\nname: Leak\nassignees: [alice, dave]\n---\n"})
	leak := "leak.md"
	if i := open(h.as(fixture.TokenCarol), client.CreateIssue{Template: &leak, Confidential: ptr(true)}, 201); len(i.Assignees) != 1 || i.Assignees[0].Login != "alice" {
		t.Errorf("confidential: assigned %+v, want alice alone", i.Assignees)
	}
	open(dave, client.CreateIssue{Template: &bug, Labels: &[]string{"bug"}}, 403) // their own still need triage
	open(dave, client.CreateIssue{Template: &torn}, 400)
	open(dave, client.CreateIssue{Template: &gone}, 400)

	i = open(alice, client.CreateIssue{Template: &bug, Labels: &[]string{"kind/b"}, Assignees: &[]string{"alice"}}, 201)
	if got := labels(i); !slices.Equal(got, []string{"bug", "kind/b"}) || len(i.Assignees) != 1 {
		t.Errorf("one's own label wins its scope: %v, %+v", got, i.Assignees)
	}
}
