package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/webhook"
)

// Evidence, A1 (docs/design/evidence.md): GitHub's issue and pull request
// artifacts, versioned, on the issues and the pulls paths.

func artifactName(c *client.ClientWithResponses, t *testing.T, n int64, name string) client.IssueArtifactDetail {
	t.Helper()
	r, err := c.GetIssueArtifactWithResponse(ctx, "acme", "widgets", n, name, nil)
	want(t, "evidence "+name, r, err, 200)
	return *r.JSON200
}

func putArtifact(t *testing.T, c *client.ClientWithResponses, n int64, name string, body client.PutIssueArtifact, status int) *client.IssueArtifact {
	t.Helper()
	r, err := c.PutIssueArtifactWithResponse(ctx, "acme", "widgets", n, name, nil, body)
	want(t, "put "+name, r, err, status)
	if r.JSON201 != nil {
		return r.JSON201
	}
	return r.JSON200
}

// TestEvidenceVersions: evidence is created, by POST or by PUT to its
// name, every change a new version; old versions are read and restored;
// names are checked; it is deleted; the timeline says so.
func TestEvidenceVersions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	n := openIssue(t, bob, "widgets", "Ship it").Number

	cr, err := bob.CreateIssueArtifactWithResponse(ctx, "acme", "widgets", n, client.CreateIssueArtifact{Name: "Rollout plan",
		Type: ptr(client.ArtifactPlan), Body: ptr("- [ ] canary\n- [ ] all\n"), Description: ptr("how it ships")})
	want(t, "create", cr, err, 201)
	a := cr.JSON201
	if a.Number != 1 || a.Version != 1 || a.Type != client.ArtifactPlan || a.Creator.Login != "bob" || a.CommitOid != nil ||
		!strings.HasSuffix(a.HtmlUrl, "/acme/widgets/issues/"+itoa(n)+"#evidence-1") || !a.ViewerCan.Publish {
		t.Fatalf("created: %+v", a)
	}
	again, err := bob.CreateIssueArtifactWithResponse(ctx, "acme", "widgets", n, client.CreateIssueArtifact{Name: "rollout PLAN", Body: ptr("x")})
	want(t, "the same name, case ignored", again, err, 409)

	v2 := putArtifact(t, bob, n, "Rollout plan", client.PutIssueArtifact{Body: ptr("- [x] canary\n- [ ] all\n")}, 200)
	if v2.Version != 2 || v2.Description != "how it ships" {
		t.Fatalf("v2: %+v", v2)
	}
	link := putArtifact(t, bob, n, "Dashboard", client.PutIssueArtifact{Type: ptr(client.ArtifactLink), Url: ptr("https://grafana.example.com/d/1")}, 201)
	if link.Number != 2 || val(link.Url) != "https://grafana.example.com/d/1" || link.Body != "" {
		t.Fatalf("link: %+v", link)
	}

	// Refusals: a number for a name, a type changed, a stale If-Match, a
	// bad name, a link without a URL, Markdown too large.
	r, err := bob.PutIssueArtifactWithResponse(ctx, "acme", "widgets", n, "12", nil, client.PutIssueArtifact{Body: ptr("x")})
	want(t, "PUT to a number", r, err, 422)
	putArtifact(t, bob, n, "Rollout plan", client.PutIssueArtifact{Type: ptr(client.ArtifactGeneric), Body: ptr("x")}, 409)
	stale, err := bob.PutIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Rollout plan", &client.PutIssueArtifactParams{IfMatch: ptr(`"1"`)},
		client.PutIssueArtifact{Body: ptr("x")})
	want(t, "a stale If-Match", stale, err, 412)
	putArtifact(t, bob, n, "Rollout plan", client.PutIssueArtifact{Body: ptr("x")}, 200) // v3
	for _, bad := range []client.CreateIssueArtifact{
		{Name: "-dash first", Body: ptr("x")},
		{Name: "1234", Body: ptr("x")},
		{Name: "a/b", Body: ptr("x")},
		{Name: "no url", Type: ptr(client.ArtifactLink)},
		{Name: "bad url", Type: ptr(client.ArtifactLink), Url: ptr("javascript:alert(1)")},
		{Name: "big", Body: ptr(strings.Repeat("x", 1<<20+1))},
		{Name: "blank", Body: ptr("  ")},
	} {
		r, err := bob.CreateIssueArtifactWithResponse(ctx, "acme", "widgets", n, bad)
		want(t, "bad "+bad.Name, r, err, 400)
	}

	// The versions, newest first, and one of them whole.
	d := artifactName(bob, t, n, "1")
	if d.Artifact.Name != "Rollout plan" || d.TotalCount != 3 || len(d.Versions) != 3 || d.Versions[0].Version != 3 || d.Versions[2].Version != 1 ||
		d.Versions[0].Body != nil || d.Versions[0].Signature.State != client.SignatureUnsigned || d.Versions[0].Actor.Login != "bob" {
		t.Fatalf("detail: %+v", d)
	}
	v1, err := bob.GetIssueArtifactVersionWithResponse(ctx, "acme", "widgets", n, "Rollout plan", 1, &client.GetIssueArtifactVersionParams{Render: ptr(client.GetIssueArtifactVersionParamsRenderRenderHTML)})
	want(t, "version 1", v1, err, 200)
	if val(v1.JSON200.Body) != "- [ ] canary\n- [ ] all\n" || !strings.Contains(val(v1.JSON200.BodyHtml), "canary") || v1.JSON200.Size != 23 {
		t.Fatalf("v1: %+v", v1.JSON200)
	}
	missing, err := bob.GetIssueArtifactVersionWithResponse(ctx, "acme", "widgets", n, "Rollout plan", 9, nil)
	want(t, "no version 9", missing, err, 404)

	// Restoring v1 writes it again, as v4.
	rs, err := bob.RestoreIssueArtifactVersionWithResponse(ctx, "acme", "widgets", n, "Rollout plan", 1)
	want(t, "restore", rs, err, 201)
	if rs.JSON201.Version != 4 || rs.JSON201.Body != "- [ ] canary\n- [ ] all\n" {
		t.Fatalf("restored: %+v", rs.JSON201)
	}
	if d := artifactName(bob, t, n, "Rollout plan"); val(d.Versions[0].RestoredFrom) != 1 {
		t.Fatalf("v4's restored_from: %+v", d.Versions[0])
	}

	// A PATCH of the description alone makes no version.
	up, err := bob.UpdateIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Rollout plan", client.UpdateIssueArtifact{Description: ptr("now")})
	want(t, "patch", up, err, 200)
	if up.JSON200.Version != 4 || up.JSON200.Description != "now" {
		t.Fatalf("patched: %+v", up.JSON200)
	}

	// The list, by type.
	ls, err := bob.ListIssueArtifactsWithResponse(ctx, "acme", "widgets", n, &client.ListIssueArtifactsParams{Type: ptr(client.ArtifactLink)})
	want(t, "list links", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Name != "Dashboard" {
		t.Fatalf("links: %+v", ls.JSON200.Items)
	}

	del, err := bob.DeleteIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Dashboard")
	want(t, "delete", del, err, 204)
	gone, err := bob.GetIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Dashboard", nil)
	want(t, "deleted", gone, err, 404)
	// The name is free again, and the number isn't reused.
	if a := putArtifact(t, bob, n, "Dashboard", client.PutIssueArtifact{Body: ptr("now Markdown")}, 201); a.Number != 3 {
		t.Fatalf("a new Dashboard: %+v", a)
	}
	var kinds []string
	tl, err := bob.ListIssueTimelineWithResponse(ctx, "acme", "widgets", n, nil)
	want(t, "timeline", tl, err, 200)
	for _, it := range tl.JSON200.Items {
		if strings.HasPrefix(string(it.Kind), "evidence_") {
			kinds = append(kinds, string(it.Kind))
		}
	}
	if strings.Join(kinds, " ") != "evidence_created evidence_created evidence_deleted evidence_created" {
		t.Fatalf("timeline: %v", kinds)
	}
	var audited int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event LIKE 'issue.evidence.%'`).Scan(&audited); err != nil || audited < 8 {
		t.Fatalf("audited: %d %v", audited, err)
	}
	var events int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE type LIKE 'issue.evidence.%'`).Scan(&events); err != nil || events < 8 {
		t.Fatalf("outbox: %d %v", events, err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// TestEvidenceWhoMayWrite: its creator adds versions, as does one who can
// triage; someone else who may only open issues adds their own, not to
// another's. A locked issue takes evidence from those who can triage.
func TestEvidenceWhoMayWrite(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.super(`INSERT INTO repo_grants (repo_id, principal_id, role_id) SELECT $1, $2, id FROM roles WHERE enterprise_id IS NULL AND level = 'repo' AND name = 'read'`,
		fixture.RepoWidgets, fixture.Dave)
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	n := openIssue(t, bob, "widgets", "Whose").Number
	putArtifact(t, dave, n, "Dave notes", client.PutIssueArtifact{Body: ptr("mine")}, 201)
	putArtifact(t, dave, n, "Dave notes", client.PutIssueArtifact{Body: ptr("still mine")}, 200)
	putArtifact(t, bob, n, "Bobs", client.PutIssueArtifact{Body: ptr("his")}, 201)
	putArtifact(t, dave, n, "Bobs", client.PutIssueArtifact{Body: ptr("not mine")}, 403)
	d, err := dave.DeleteIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Bobs")
	want(t, "dave deletes bob's", d, err, 403)
	if a := artifactName(dave, t, n, "Bobs"); a.Artifact.ViewerCan.Publish {
		t.Fatalf("dave may publish bob's: %+v", a.Artifact.ViewerCan)
	}
	// Bob can triage, so he may.
	putArtifact(t, bob, n, "Dave notes", client.PutIssueArtifact{Body: ptr("edited by bob")}, 200)
	// Carol, in another enterprise, isn't told it exists.
	c, err := carol.ListIssueArtifactsWithResponse(ctx, "acme", "widgets", n, nil)
	want(t, "carol", c, err, 404)

	lk, err := alice.LockIssueWithResponse(ctx, "acme", "widgets", n, client.LockIssue{})
	want(t, "lock", lk, err, 200)
	putArtifact(t, dave, n, "Dave notes", client.PutIssueArtifact{Body: ptr("locked")}, 409)
	putArtifact(t, bob, n, "Dave notes", client.PutIssueArtifact{Body: ptr("locked, but bob triages")}, 200)
}

// TestPullEvidence: on a pull request a version names the head unless it
// says otherwise; a push makes it outdated, and the list leaves it out
// unless asked for all; an issue's number on the pulls path is a 404.
func TestPullEvidence(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	if err := h.srv.Pushes(ctx); err != nil { // the ref stream starts from now
		t.Fatal(err)
	}
	pr := h.openPull(t, bob, "ev-feature", false)
	issue := openIssue(t, bob, "widgets", "Not a pull").Number

	cr, err := bob.CreatePullArtifactWithResponse(ctx, "acme", "widgets", pr, client.CreateIssueArtifact{Name: "Test report", Body: ptr("all pass")})
	want(t, "create on the pull", cr, err, 201)
	head := val(cr.JSON201.CommitOid)
	if len(head) != 40 || cr.JSON201.Outdated || !strings.Contains(cr.JSON201.HtmlUrl, "/pulls/") {
		t.Fatalf("created: %+v", cr.JSON201)
	}
	bad, err := bob.CreatePullArtifactWithResponse(ctx, "acme", "widgets", pr, client.CreateIssueArtifact{Name: "Other", Body: ptr("x"),
		CommitOid: ptr(strings.Repeat("f", 40))})
	want(t, "a commit the repo hasn't", bad, err, 400)
	onIssue, err := bob.ListPullArtifactsWithResponse(ctx, "acme", "widgets", issue, nil)
	want(t, "an issue on the pulls path", onIssue, err, 404)
	// The issues path serves a pull request's too.
	both, err := bob.ListIssueArtifactsWithResponse(ctx, "acme", "widgets", pr, nil)
	want(t, "the pull on the issues path", both, err, 200)
	if len(both.JSON200.Items) != 1 {
		t.Fatalf("the issues path: %+v", both.JSON200.Items)
	}

	h.srv.Git.PushAs(fixture.RepoWidgets, "ev-feature", "More", map[string]string{"more.go": "package x\n"}, 43)
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	g, err := bob.GetPullArtifactWithResponse(ctx, "acme", "widgets", pr, "Test report", nil)
	want(t, "get", g, err, 200)
	if !g.JSON200.Artifact.Outdated || !g.JSON200.Versions[0].Outdated {
		t.Fatalf("after a push: %+v", g.JSON200)
	}
	cur, err := bob.ListPullArtifactsWithResponse(ctx, "acme", "widgets", pr, nil)
	want(t, "current", cur, err, 200)
	all, err := bob.ListPullArtifactsWithResponse(ctx, "acme", "widgets", pr, &client.ListPullArtifactsParams{CommitOid: ptr("all")})
	want(t, "all", all, err, 200)
	byOld, err := bob.ListPullArtifactsWithResponse(ctx, "acme", "widgets", pr, &client.ListPullArtifactsParams{CommitOid: ptr(head)})
	want(t, "by the old head", byOld, err, 200)
	if len(cur.JSON200.Items) != 0 || len(all.JSON200.Items) != 1 || len(byOld.JSON200.Items) != 1 {
		t.Fatalf("current %d, all %d, the old head's %d", len(cur.JSON200.Items), len(all.JSON200.Items), len(byOld.JSON200.Items))
	}
	// A new version names the new head.
	up, err := bob.PutPullArtifactWithResponse(ctx, "acme", "widgets", pr, "Test report", nil, client.PutIssueArtifact{Body: ptr("still pass")})
	want(t, "a new version", up, err, 200)
	if up.JSON200.Outdated || val(up.JSON200.CommitOid) == head {
		t.Fatalf("v2: %+v", up.JSON200)
	}
	var events int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE type IN ('pull.evidence.created', 'pull.evidence.versioned')`).Scan(&events); err != nil || events != 2 {
		t.Fatalf("pull events: %d %v", events, err)
	}
}

// TestEvidenceContent: a version's body as it was written, Markdown as
// text and HTML sandboxed, never rendered; a link has none.
func TestEvidenceContent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	n := openIssue(t, bob, "widgets", "Reports").Number
	const page = `<!doctype html><html><body><script>alert(1)</script><p>Report</p></body></html>`
	putArtifact(t, bob, n, "Coverage", client.PutIssueArtifact{Type: ptr(client.ArtifactEmbeddedHtml), Body: ptr(page)}, 201)
	putArtifact(t, bob, n, "Notes", client.PutIssueArtifact{Body: ptr("# Notes\n")}, 201)
	putArtifact(t, bob, n, "Site", client.PutIssueArtifact{Url: ptr("https://example.com"), Type: ptr(client.ArtifactLink)}, 201)

	get := func(name string) *http.Response {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.ts.URL+"/api/v1/repos/acme/widgets/issues/"+itoa(n)+"/artifacts/"+name+"/versions/1/content", nil)
		req.Header.Set("Authorization", "Bearer "+fixture.TokenBob)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}
	res := get("Coverage")
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || string(b) != page || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") ||
		!strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("html: %d %v %q", res.StatusCode, res.Header, b)
	}
	res = get("Notes")
	b, _ = io.ReadAll(res.Body)
	if res.StatusCode != 200 || string(b) != "# Notes\n" || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/markdown") {
		t.Fatalf("markdown: %d %v %q", res.StatusCode, res.Header, b)
	}
	if res := get("Site"); res.StatusCode != 404 {
		t.Fatalf("a link's content: %d", res.StatusCode)
	}
	// HTML is never rendered into body_html.
	g, err := bob.GetIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Coverage", &client.GetIssueArtifactParams{Render: ptr(client.GetIssueArtifactParamsRenderRenderHTML)})
	want(t, "get html", g, err, 200)
	if g.JSON200.Artifact.BodyHtml != nil {
		t.Fatalf("rendered HTML: %q", val(g.JSON200.Artifact.BodyHtml))
	}
}

// TestEvidenceHiddenFromAgents: on a repo that hides files from agents, an
// agent reads versions a person, it or its own run wrote, and no other.
func TestEvidenceHiddenFromAgents(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	n := openIssue(t, bob, "widgets", "Hidden").Number
	putArtifact(t, bob, n, "By bob", client.PutIssueArtifact{Body: ptr("a person's")}, 201)
	putArtifact(t, bob, n, "By a bot", client.PutIssueArtifact{Body: ptr("a bot's")}, 201)
	putArtifact(t, agent, n, "By the agent", client.PutIssueArtifact{Body: ptr("its own")}, 201)
	// As though another agent wrote it.
	h.super(`UPDATE evidence_versions v SET by_agent = true FROM evidence e WHERE e.id = v.artifact_id AND e.name = 'By a bot'`)

	seen := func() map[string]client.IssueArtifact {
		t.Helper()
		r, err := agent.ListIssueArtifactsWithResponse(ctx, "acme", "widgets", n, nil)
		want(t, "the agent's list", r, err, 200)
		out := map[string]client.IssueArtifact{}
		for _, a := range r.JSON200.Items {
			out[a.Name] = a
		}
		return out
	}
	if s := seen(); s["By a bot"].HiddenFromAgents || s["By a bot"].Body != "a bot's" {
		t.Fatalf("nothing hidden yet: %+v", s["By a bot"])
	}
	hideSecret(t, h, true)
	s := seen()
	if !s["By a bot"].HiddenFromAgents || s["By a bot"].Body != "" || s["By bob"].HiddenFromAgents || s["By bob"].Body != "a person's" ||
		s["By the agent"].HiddenFromAgents || s["By the agent"].Body != "its own" {
		t.Fatalf("hidden: %+v", s)
	}
	v, err := agent.GetIssueArtifactVersionWithResponse(ctx, "acme", "widgets", n, "By a bot", 1, nil)
	want(t, "a hidden version", v, err, 403)
	c, err := agent.GetIssueArtifactContentWithResponse(ctx, "acme", "widgets", n, "By a bot", 1)
	want(t, "a hidden version's content", c, err, 403)
	rs, err := agent.RestoreIssueArtifactVersionWithResponse(ctx, "acme", "widgets", n, "By a bot", 1)
	want(t, "restoring a hidden version", rs, err, 403)
	// Bob reads it all.
	if a := artifactName(bob, t, n, "By a bot"); a.Artifact.HiddenFromAgents || a.Artifact.Body != "a bot's" {
		t.Fatalf("bob's: %+v", a.Artifact)
	}
}

// TestEvidencePruning: versions older than the audit window go, the
// latest staying, and deleted evidence once the window has passed since;
// a legal hold keeps them; each repo's drop is audited.
func TestEvidencePruning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	n := openIssue(t, bob, "widgets", "Old").Number
	putArtifact(t, bob, n, "Plan", client.PutIssueArtifact{Body: ptr("v1")}, 201)
	putArtifact(t, bob, n, "Plan", client.PutIssueArtifact{Body: ptr("v2")}, 200)
	putArtifact(t, bob, n, "Plan", client.PutIssueArtifact{Body: ptr("v3")}, 200)
	putArtifact(t, bob, n, "Gone", client.PutIssueArtifact{Body: ptr("x")}, 201)
	d, err := bob.DeleteIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Gone")
	want(t, "delete", d, err, 204)
	old := h.now().Add(-2 * 365 * 24 * time.Hour)
	h.super(`UPDATE evidence_versions SET created_at = $1`, old)
	h.super(`UPDATE evidence SET deleted_at = $1 WHERE deleted_at IS NOT NULL`, old)

	hold, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeRepo, Org: ptr("acme"), Repo: ptr("widgets"), Reason: "case"})
	want(t, "hold", hold, err, 201)
	if got, err := h.srv.PruneEvidence(ctx); err != nil || got != 0 {
		t.Fatalf("held: %d %v", got, err)
	}
	rel, err := alice.ReleaseLegalHoldWithResponse(ctx, "acme", hold.JSON201.Id)
	want(t, "release", rel, err, 200)
	// Plan's v1 and v2; Gone goes whole.
	if got, err := h.srv.PruneEvidence(ctx); err != nil || got != 2 {
		t.Fatalf("pruned: %d %v", got, err)
	}
	a := artifactName(bob, t, n, "Plan")
	if a.TotalCount != 1 || a.Versions[0].Version != 3 || a.Artifact.Body != "v3" {
		t.Fatalf("after pruning: %+v", a)
	}
	var left, audited int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM evidence WHERE name = 'Gone'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("deleted evidence left: %d %v", left, err)
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'evidence.pruned'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("audited: %d %v", audited, err)
	}
	if got, err := h.srv.PruneEvidence(ctx); err != nil || got != 0 {
		t.Fatalf("again: %d %v", got, err)
	}
}

// TestEvidenceRetention: an org and its enterprise keep evidence longer
// than the audit window, the longest winning; only those who may set them.
func TestEvidenceRetention(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	g, err := alice.GetOrganizationEvidenceRetentionWithResponse(ctx, "acme")
	want(t, "get", g, err, 200)
	if g.JSON200.Days != nil || g.JSON200.WindowDays < 365 {
		t.Fatalf("default: %+v", g.JSON200)
	}
	u, err := alice.UpdateOrganizationEvidenceRetentionWithResponse(ctx, "acme", client.UpdateEvidenceRetention{Days: ptr(3650)})
	want(t, "set", u, err, 200)
	if val(u.JSON200.Days) != 3650 || u.JSON200.WindowDays != 3650 {
		t.Fatalf("set: %+v", u.JSON200)
	}
	b, err := bob.UpdateOrganizationEvidenceRetentionWithResponse(ctx, "acme", client.UpdateEvidenceRetention{Days: ptr(1)})
	if s := status(b, err); s != 403 && s != 404 {
		t.Fatalf("bob sets it: %d", s)
	}
	e, err := alice.UpdateEnterpriseEvidenceRetentionWithResponse(ctx, "acme", client.UpdateEvidenceRetention{Days: ptr(5000)})
	want(t, "enterprise", e, err, 200)
	if e.JSON200.WindowDays != 5000 {
		t.Fatalf("enterprise: %+v", e.JSON200)
	}
	if g, err := alice.GetOrganizationEvidenceRetentionWithResponse(ctx, "acme"); err != nil || g.JSON200.WindowDays != 5000 || val(g.JSON200.EnterpriseDays) != 5000 {
		t.Fatalf("the org's, after: %+v %v", g.JSON200, err)
	}
	off, err := alice.UpdateOrganizationEvidenceRetentionWithResponse(ctx, "acme", client.UpdateEvidenceRetention{})
	want(t, "unset", off, err, 200)
	if off.JSON200.Days != nil {
		t.Fatalf("unset: %+v", off.JSON200)
	}
}

// TestEvidenceWebhooks: a github hook gets issue_artifact and
// pull_request_artifact as GitHub sends them.
func TestEvidenceWebhooks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	rcv := newReceiver(t)
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, URL: "https://forge.example/",
		Now: func() time.Time { return fixture.Now.Add(time.Hour) }})
	r, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: rcv.URL + "/gh", Events: []string{"issue.*", "pull.*"},
		Format: ptr(client.WebhookGitHub)})
	want(t, "hook", r, err, 201)
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	n := openIssue(t, alice, "widgets", "Hooked").Number
	putArtifact(t, alice, n, "Plan", client.PutIssueArtifact{Body: ptr("v1")}, 201)
	putArtifact(t, alice, n, "Plan", client.PutIssueArtifact{Body: ptr("v2")}, 200)
	d, err := alice.DeleteIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Plan")
	want(t, "delete", d, err, 204)
	pr := h.openPull(t, alice, "hooked", false)
	pc, err := alice.CreatePullArtifactWithResponse(ctx, "acme", "widgets", pr, client.CreateIssueArtifact{Name: "Report", Body: ptr("ok")})
	want(t, "on the pull", pc, err, 201)
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, m := range rcv.take("/gh") {
		var body map[string]any
		if err := json.Unmarshal(m.body, &body); err != nil {
			t.Fatal(err)
		}
		if ev := m.header.Get("X-GitHub-Event"); strings.HasSuffix(ev, "_artifact") {
			got[ev+"."+fmt.Sprint(body["action"])] = body
		}
	}
	for k, check := range map[string][2]string{
		"issue_artifact.created":        {"issue.number", fmt.Sprint(n)},
		"issue_artifact.updated":        {"artifact.version", "2"},
		"issue_artifact.deleted":        {"artifact.name", "Plan"},
		"pull_request_artifact.created": {"pull_request.number", fmt.Sprint(pr)},
	} {
		if b, ok := got[k]; !ok || fmt.Sprint(at(b, check[0])) != check[1] {
			t.Errorf("%s: %v", k, b)
		}
	}
	if b := got["pull_request_artifact.created"]; b != nil && fmt.Sprint(at(b, "artifact.commit_oid")) == "<nil>" {
		t.Errorf("the pull's artifact has no commit: %v", b["artifact"])
	}
}

// TestEvidenceAttachments: an image in a Markdown version is as readable
// as the evidence: by those who read the issue while it lives, by no one
// else once it is deleted, and not by an agent the version is hidden from
// (00711). An HTML version links to none.
func TestEvidenceAttachments(t *testing.T) {
	t.Parallel()
	h := attachHarness{newHarness(t), t}
	bob, agent := h.as(tBob), h.as(fixture.TokenAgentBob)
	n := openIssue(t, bob, "widgets", "Pictures").Number
	pic := h.upload(bob, "widgets", "shot.png", pngBytes, 201)
	h.reads("not yet linked", "widgets", pic.Id, map[string]bool{tBob: true, tAlice: false, fixture.TokenAgentBob: false})

	putArtifact(t, bob, n, "Visual diff", client.PutIssueArtifact{Body: ptr("Before:\n\n" + pic.Markdown)}, 201)
	h.reads("in evidence", "widgets", pic.Id, map[string]bool{tBob: true, tAlice: true, fixture.TokenAgentBob: true, tDave: false, "": false})
	v, err := bob.GetIssueArtifactVersionWithResponse(ctx, "acme", "widgets", n, "Visual diff", 1,
		&client.GetIssueArtifactVersionParams{Render: ptr(client.GetIssueArtifactVersionParamsRenderRenderHTML)})
	want(t, "rendered", v, err, 200)
	if src := `src="/api/v1/repos/acme/widgets/attachments/` + pic.Id.String(); !strings.Contains(val(v.JSON200.BodyHtml), src) {
		t.Errorf("rendered: %s", val(v.JSON200.BodyHtml))
	}

	// Hidden from agents: as though a bot's job wrote it, on a repo that
	// hides files from agents.
	h.super(`UPDATE evidence_versions v SET by_agent = true FROM evidence e WHERE e.id = v.artifact_id AND e.name = 'Visual diff'`)
	hideSecret(t, h.harness, true)
	h.reads("hidden from agents", "widgets", pic.Id, map[string]bool{tAlice: true, fixture.TokenAgentBob: false})
	// Naming it in its own version doesn't link what it can't read.
	putArtifact(t, agent, n, "Its own", client.PutIssueArtifact{Body: ptr(pic.Markdown)}, 201)
	h.reads("in the agent's own", "widgets", pic.Id, map[string]bool{fixture.TokenAgentBob: false})
	del, err := agent.DeleteIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Its own")
	want(t, "the agent deletes its own", del, err, 204)
	hideSecret(t, h.harness, false)

	// An HTML version's text names no attachment.
	other := h.upload(bob, "widgets", "other.png", pngBytes, 201)
	putArtifact(t, bob, n, "Report", client.PutIssueArtifact{Type: ptr(client.ArtifactEmbeddedHtml), Body: ptr(`<img src="/attachments/` + other.Id.String() + `">`)}, 201)
	h.reads("named by HTML", "widgets", other.Id, map[string]bool{tBob: true, tAlice: false})

	// Deleted, the evidence takes its images with it.
	gone, err := bob.DeleteIssueArtifactWithResponse(ctx, "acme", "widgets", n, "Visual diff")
	want(t, "delete", gone, err, 204)
	h.reads("deleted", "widgets", pic.Id, map[string]bool{tAlice: false, fixture.TokenAgentBob: false})
}
