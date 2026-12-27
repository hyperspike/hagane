package server_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestContributorStats: a year of the default branch by week, its
// authors matched to people by an address their provider vouches for.
func TestContributorStats(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, carol := h.as(fixture.TokenBob), h.as(fixture.TokenCarol)
	get := func(c *client.ClientWithResponses, status int) *client.ContributorStats {
		t.Helper()
		r, err := c.GetContributorStatsWithResponse(ctx, "acme", "widgets")
		want(t, "stats", r, err, status)
		return r.JSON200
	}
	s := get(bob, 200)
	if len(s.Weeks) != 53 || s.CommitId == "" || s.Truncated || len(s.Authors) != 1 || s.Authors[0].Name != "Alice" || s.Authors[0].User != nil ||
		len(s.Authors[0].Weeks) != 53 {
		t.Fatalf("stats %+v", s)
	}
	var sum int64
	for _, w := range s.Weeks {
		sum += w.Commits
		if w.Week.Weekday() != 1 {
			t.Errorf("a week from %v", w.Week)
		}
	}
	if sum == 0 || sum != s.Authors[0].Commits {
		t.Errorf("%d commits, alice %d", sum, s.Authors[0].Commits)
	}
	get(carol, 404)

	// Alice's provider vouches for the commits' address: she is named. A
	// branch that moves is walked again. (The fake's pushes are dated
	// apart from the harness's clock, so the counts aren't compared.)
	idp := uuid.New()
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id) VALUES ($1, $2, 'acme', 'https://a.example', 'x')`,
		idp, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO external_identities (provider_id, subject, principal_id, email) VALUES ($1, 'alice', $2, 'Alice@acme.test')`,
		idp, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	h.srv.Git.Push(fixture.RepoWidgets, "main", "One more", map[string]string{"more.txt": "x"})
	s2 := get(bob, 200)
	if s2.CommitId == s.CommitId || s2.Authors[0].User == nil || s2.Authors[0].User.Login != "alice" {
		t.Fatalf("after %+v %+v, before %d", s2.Authors, s2.Authors[0].User, s.Authors[0].Commits)
	}
}

// TestRenderNotebook: a notebook is rendered whole, its scripts never run.
func TestRenderNotebook(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	nb := `{"nbformat": 4, "metadata": {"kernelspec": {"language": "python"}}, "cells": [
	 {"cell_type": "markdown", "source": "# Notes"},
	 {"cell_type": "code", "execution_count": 1, "source": "1 + 1", "outputs": [
	   {"output_type": "execute_result", "data": {"text/plain": "2", "text/html": "<script>x()</script>"}},
	   {"output_type": "display_data", "data": {"text/html": "<img src=x onerror=alert(1)>"}}]}]}` + strings.Repeat(" ", 2<<20)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "A notebook", map[string]string{"nb/a.ipynb": nb, "nb/bad.ipynb": "{"})
	r, err := bob.GetRenderedFileWithResponse(ctx, "acme", "widgets", &client.GetRenderedFileParams{Path: "nb/a.ipynb"})
	want(t, "notebook", r, err, 200)
	html := r.JSON200.Html
	if !strings.Contains(html, `user-content-notes`) || !strings.Contains(html, `<pre>2</pre>`) || !strings.Contains(html, `&lt;img src=x`) ||
		strings.Contains(html, "<script") || strings.Contains(html, "<img src=x") {
		t.Errorf("rendered %s", html)
	}
	bad, err := bob.GetRenderedFileWithResponse(ctx, "acme", "widgets", &client.GetRenderedFileParams{Path: "nb/bad.ipynb"})
	want(t, "not a notebook", bad, err, 400)
}
