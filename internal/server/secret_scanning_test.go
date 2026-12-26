package server_test

import (
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestSecretScanningAPI: admins see gitdb's findings for a repo, close
// open and bypassed ones, set its level and approve a bypass; others
// don't, and settings changes are audited.
func TestSecretScanningAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const widgetsGitdb = 77
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE repos SET gitdb_id = $1 WHERE id = $2`, widgetsGitdb, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	h.srv.Git.Findings = map[int64][]server.SecretFinding{widgetsGitdb: {
		{ID: 1, Rule: "aws-access-token", Category: "credential", Path: "config.env", Line: 1, State: "blocked", Pusher: "alice", Created: time.Now()},
		{ID: 2, Rule: "aws-access-token", Category: "credential", Path: "config.env", Line: 1, State: "bypassed", BypassReason: "tests",
			Pusher: "alice", Commit: "abc", Created: time.Now()},
		{ID: 3, Rule: "us-ssn", Category: "pii", Path: "people.json", Line: 4, State: "open", Created: time.Now()},
	}}
	alice := h.as(fixture.TokenAlice)

	l, err := alice.ListSecretFindingsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "findings", l, err, 200)
	if len(l.JSON200.Items) != 3 || l.JSON200.Items[1].BypassReason == nil || *l.JSON200.Items[1].BypassReason != "tests" ||
		l.JSON200.Items[2].Category != client.FindingPII || l.JSON200.Items[2].Pusher != nil {
		t.Fatalf("findings: %+v", l.JSON200.Items)
	}
	open, err := alice.ListSecretFindingsWithResponse(ctx, "acme", "widgets", &client.ListSecretFindingsParams{State: ptr(client.FindingsOpen)})
	want(t, "open findings", open, err, 200)
	if len(open.JSON200.Items) != 1 || open.JSON200.Items[0].Id != 3 {
		t.Fatalf("open findings: %+v", open.JSON200.Items)
	}
	r, err := alice.ResolveSecretFindingWithResponse(ctx, "acme", "widgets", 2, client.ResolveSecretFinding{State: client.ResolveRevoked})
	want(t, "close a bypassed finding", r, err, 204)
	r, err = alice.ResolveSecretFindingWithResponse(ctx, "acme", "widgets", 1, client.ResolveSecretFinding{State: client.ResolveResolved})
	want(t, "close a blocked finding", r, err, 409)
	r, err = alice.ResolveSecretFindingWithResponse(ctx, "acme", "widgets", 9, client.ResolveSecretFinding{State: client.ResolveResolved})
	want(t, "a missing finding", r, err, 404)

	g, err := alice.GetSecretScanningWithResponse(ctx, "acme", "widgets")
	want(t, "level", g, err, 200)
	if g.JSON200.ProtectionLevel != client.ProtectionStandard {
		t.Fatalf("level: %+v", g.JSON200)
	}
	s, err := alice.SetSecretScanningWithResponse(ctx, "acme", "widgets", client.SecretScanning{ProtectionLevel: client.ProtectionRestricted})
	want(t, "restrict", s, err, 200)
	if h.srv.Git.Protection[widgetsGitdb] != "restricted" {
		t.Fatalf("gitdb has %q", h.srv.Git.Protection[widgetsGitdb])
	}
	h.srv.Git.Protection[widgetsGitdb] = "regulated"
	s, err = alice.SetSecretScanningWithResponse(ctx, "acme", "widgets", client.SecretScanning{ProtectionLevel: client.ProtectionStandard})
	want(t, "lower a regulated repo", s, err, 409)
	h.srv.Git.Protection[widgetsGitdb] = "restricted"

	a, err := alice.CreateBypassApprovalWithResponse(ctx, "acme", "widgets", client.CreateBypassApproval{Note: ptr("rotating"), ExpiresIn: ptr(3600)})
	want(t, "approve", a, err, 201)
	if a.JSON201.PushOption != "gitdb.secret-bypass-approval="+a.JSON201.Id || time.Until(a.JSON201.ExpiresAt) > time.Hour+time.Minute {
		t.Fatalf("approval: %+v", a.JSON201)
	}

	// Bob writes to widgets but isn't its admin.
	bob := h.as(fixture.TokenBob)
	bl, err := bob.ListSecretFindingsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "bob's findings", bl, err, 403)
	bs, err := bob.SetSecretScanningWithResponse(ctx, "acme", "widgets", client.SecretScanning{ProtectionLevel: client.ProtectionStandard})
	want(t, "bob sets the level", bs, err, 403)

	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event IN
		('repo.secretscanning.updated', 'repo.secretfinding.resolved', 'repo.secretbypass.approved')`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("audit: %d %v", n, err)
	}
}
