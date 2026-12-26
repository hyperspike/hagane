package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestTrustBoundary (security-signals.md §6): agent-bob's run writes to
// the public site until it has read both an outside org's issues and the
// private widgets; then the write is refused, with an approval bob gives
// for that one call, a finding and an audit record. agent-fan-out refuses
// the run's next new repo past its threshold.
func TestTrustBoundary(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	agent, bob, alice := h.as(fixture.TokenAgentBob), h.as(fixture.TokenBob), h.as(fixture.TokenAlice)
	sql := func(q string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// An org bob isn't in, with a public repo; and write on the site for
	// bob and his agent.
	sql(`INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org)
		VALUES ('88888888-8888-4888-8888-888888888888', $1, 'outside', 'Outside', 'outside')`, fixture.EnterpriseAcme)
	sql(`INSERT INTO repos (id, enterprise_id, org_id, name, visibility, default_branch, object_format, created_at, updated_at)
		VALUES ('99999999-9999-4999-8999-999999999999', $1, '88888888-8888-4888-8888-888888888888', 'lib', 'public', 'main', 'sha1', now(), now())`,
		fixture.EnterpriseAcme)
	sql(`INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT $1, p.id, r.id FROM (VALUES ($2::uuid), ($3::uuid)) AS p(id)
		JOIN roles r ON r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'write'`,
		fixture.RepoSite, fixture.Bob, fixture.AgentBob)
	issue := func(title string, eds ...client.RequestEditorFn) *client.CreateIssueResponse {
		t.Helper()
		r, err := agent.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: title}, eds...)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	if r := issue("before anything"); r.StatusCode() != 201 {
		t.Fatalf("an untainted run's write: %d %s", r.StatusCode(), r.Body)
	}
	l, err := agent.ListIssuesWithResponse(ctx, "outside", "lib", nil)
	want(t, "the outside org's issues", l, err, 200)
	if r := issue("untrusted, nothing private"); r.StatusCode() != 201 {
		t.Fatalf("untrusted alone: %d %s", r.StatusCode(), r.Body)
	}
	g, err := agent.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the private widgets", g, err, 200)
	// Writing to the private widgets is as narrow as what it read.
	w, err := agent.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "narrow"})
	want(t, "a write to widgets", w, err, 201)

	r := issue("both")
	if r.StatusCode() != 403 || code(t, r.Body) != "trust_boundary" {
		t.Fatalf("both: %d %s", r.StatusCode(), r.Body)
	}
	var prob struct {
		ApprovalID string `json:"approval_id"`
		Detail     string `json:"detail"`
	}
	if err := json.Unmarshal(r.Body, &prob); err != nil || prob.ApprovalID == "" {
		t.Fatalf("problem %s", r.Body)
	}
	aid := uuid.MustParse(prob.ApprovalID)
	var findings, audits, notices int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM security_findings WHERE rule_id = 'agent-trust-boundary' AND principal_id = $1 AND mode = 'enforce' AND response = 'refused'),
		(SELECT count(*) FROM audit_log WHERE event = 'security.refused.trust_boundary' AND approval_id = $2 AND on_behalf_login = 'bob'),
		(SELECT count(*) FROM security_notices n JOIN security_findings f ON f.id = n.finding_id
		  WHERE f.rule_id = 'agent-trust-boundary' AND n.principal_id = $3 AND n.reason = 'human')`,
		fixture.AgentBob, aid, fixture.Bob).Scan(&findings, &audits, &notices); err != nil {
		t.Fatal(err)
	}
	if findings != 1 || audits != 1 || notices != 1 {
		t.Fatalf("findings %d, audit records %d, bob told %d", findings, audits, notices)
	}

	// Bob approves that one call; the agent repeats it, and it's made.
	withApproval := func(id string) client.RequestEditorFn {
		return func(_ context.Context, req *http.Request) error { req.Header.Set("Approval-Id", id); return nil }
	}
	if a, err := bob.ApproveApprovalWithResponse(ctx, aid, client.ApprovalDecision{}); err != nil || a.StatusCode() != 200 {
		t.Fatalf("approve: %v %d", err, a.StatusCode())
	}
	if r := issue("both", withApproval(prob.ApprovalID)); r.StatusCode() != 201 {
		t.Fatalf("approved: %d %s", r.StatusCode(), r.Body)
	}
	// Only that call: another is refused again, and the approval is spent.
	if r := issue("another"); r.StatusCode() != 403 {
		t.Fatalf("after: %d", r.StatusCode())
	}
	if r := issue("both", withApproval(prob.ApprovalID)); r.StatusCode() != 403 || code(t, r.Body) != "approval_used" {
		t.Fatalf("spent: %d %s", r.StatusCode(), r.Body)
	}

	// A run outlives its credential: renewed under the same run (as an
	// outside agent's is), the new token is as tainted as the old.
	sql(`INSERT INTO credentials (principal_id, kind, secret_hash, run, expires_at)
		VALUES ($1, 'token', $2, 'wag:agent-bob', now() + interval '1 hour')`, fixture.AgentBob, fixture.Hash("tok-agent-bob-first"))
	first := h.as("tok-agent-bob-first")
	if r, err := first.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "a new run"}); err != nil || r.StatusCode() != 201 {
		t.Fatalf("a new run's write: %v %d", err, r.StatusCode())
	}
	if _, err := first.ListIssuesWithResponse(ctx, "outside", "lib", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := first.GetRepositoryWithResponse(ctx, "acme", "widgets"); err != nil {
		t.Fatal(err)
	}
	// Renewal: the run moves to a new credential (runs are unique to one).
	sql(`UPDATE credentials SET run = '', revoked_at = now() WHERE secret_hash = $1`, fixture.Hash("tok-agent-bob-first"))
	sql(`INSERT INTO credentials (principal_id, kind, secret_hash, run, expires_at)
		VALUES ($1, 'token', $2, 'wag:agent-bob', now() + interval '1 hour')`, fixture.AgentBob, fixture.Hash("tok-agent-bob-renewed"))
	rn, err := h.as("tok-agent-bob-renewed").CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "renewed"})
	if err != nil || rn.StatusCode() != 403 || code(t, rn.Body) != "trust_boundary" {
		t.Fatalf("the renewed credential: %v %d %s", err, rn.StatusCode(), rn.Body)
	}

	// Notify: the call is made, and the finding stays one.
	notify := client.SecurityRuleNotify
	u, err := alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "agent-trust-boundary", nil, client.UpdateSecurityRule{Mode: &notify})
	want(t, "notify", u, err, 200)
	if r := issue("notified"); r.StatusCode() != 201 {
		t.Fatalf("notify: %d %s", r.StatusCode(), r.Body)
	}

	// Fan-out: the run has called three repos; at two, a fourth is refused
	// and the three it has go on.
	u, err = alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "agent-fan-out", nil, client.UpdateSecurityRule{Thresholds: &[]int{3}})
	want(t, "fan-out at 3", u, err, 200)
	hb, err := agent.GetRepositoryWithResponse(ctx, "acme", "handbook")
	if err != nil || hb.StatusCode() != 403 || code(t, hb.Body) != "agent_fan_out" {
		t.Fatalf("a fourth repo: %v %d %s", err, hb.StatusCode(), hb.Body)
	}
	if again, _ := agent.GetRepositoryWithResponse(ctx, "acme", "widgets"); again.StatusCode() != 200 {
		t.Fatalf("a repo it had: %d", again.StatusCode())
	}
	// Fail closed: without the run's state the agent's call is refused,
	// a read too; bob's calls don't need it.
	sql(`REVOKE EXECUTE ON FUNCTION hagane_taint_enter(text, uuid, uuid, int, timestamptz, interval) FROM hagane_app`)
	down, err := agent.GetRepositoryWithResponse(ctx, "acme", "widgets")
	if err != nil || down.StatusCode() != 503 || code(t, down.Body) != "trust_boundary_unavailable" {
		t.Fatalf("without the run's state: %v %d %s", err, down.StatusCode(), down.Body)
	}
	sql(`GRANT EXECUTE ON FUNCTION hagane_taint_enter(text, uuid, uuid, int, timestamptz, interval) TO hagane_app`)

	// bob's own calls are no agent's.
	if b, _ := bob.GetRepositoryWithResponse(ctx, "acme", "handbook"); b.StatusCode() != 200 {
		t.Fatalf("bob: %d", b.StatusCode())
	}
}
