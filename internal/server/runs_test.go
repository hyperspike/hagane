package server_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestAgentRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	na := client.CreateAgent{Login: "bob-coder", Repositories: ptr([]client.AgentRepository{{Repository: "widgets", Role: "write"}})}
	r, err := bob.CreateAgentWithResponse(ctx, "acme", na)
	want(t, "bob creates an agent", r, err, 201)

	// A token per run.
	tr, err := bob.CreateAgentTokenWithResponse(ctx, "acme", "bob-coder", client.CreateWorkloadToken{Run: ptr("bad run")})
	want(t, "a run that isn't a name", tr, err, 400)
	tr, err = bob.CreateAgentTokenWithResponse(ctx, "acme", "bob-coder", client.CreateWorkloadToken{Run: ptr("session-42")})
	want(t, "a token for run session-42", tr, err, 201)
	if tr.JSON201.Run == nil || *tr.JSON201.Run != "session-42" {
		t.Fatalf("token %+v", tr.JSON201)
	}
	run42 := tr.JSON201.Token
	again, err := bob.CreateAgentTokenWithResponse(ctx, "acme", "bob-coder", client.CreateWorkloadToken{Run: ptr("session-42")})
	want(t, "a second token for the run", again, err, 409)
	other, err := bob.CreateAgentTokenWithResponse(ctx, "acme", "bob-coder", client.CreateWorkloadToken{Run: ptr("session-43")})
	want(t, "a token for another run", other, err, 201)
	tl, err := bob.ListAgentTokensWithResponse(ctx, "acme", "bob-coder")
	want(t, "its tokens", tl, err, 200)
	if len(tl.JSON200.Items) != 2 || tl.JSON200.Items[0].Run == nil || tl.JSON200.Items[1].Run == nil {
		t.Fatalf("tokens %+v", tl.JSON200.Items)
	}

	// What it does is audited under the run.
	for _, name := range []string{"agent/one", "agent/two"} {
		c, err := h.as(run42).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: name, From: "main"})
		want(t, "run 42 creates "+name, c, err, 201)
	}
	c, err := h.as(other.JSON201.Token).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "agent/three", From: "main"})
	want(t, "run 43 creates a branch", c, err, 201)
	c, err = bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "bob", From: "main"})
	want(t, "bob creates one himself", c, err, 201)

	l, err := alice.ListEnterpriseAuditLogWithResponse(ctx, "acme", &client.ListEnterpriseAuditLogParams{Run: ptr("session-42")})
	want(t, "the run's records", l, err, 200)
	if len(l.JSON200.Items) != 2 {
		t.Fatalf("records %+v", l.JSON200.Items)
	}
	for _, e := range l.JSON200.Items {
		if e.Event != "branch.created" || e.Actor != "bob-coder" || e.OnBehalfOf != "bob" || e.Run == nil || *e.Run != "session-42" {
			t.Fatalf("record %+v", e)
		}
	}
	ol, err := bob.ListOrgAuditLogWithResponse(ctx, "acme", &client.ListOrgAuditLogParams{Run: ptr("session-43")})
	want(t, "a member reads the org's log", ol, err, 403)
	ol, err = alice.ListOrgAuditLogWithResponse(ctx, "acme", &client.ListOrgAuditLogParams{Run: ptr("session-43")})
	want(t, "the org's records of run 43", ol, err, 200)
	if len(ol.JSON200.Items) != 1 {
		t.Fatalf("records %+v", ol.JSON200.Items)
	}
	all, err := alice.ListEnterpriseAuditLogWithResponse(ctx, "acme", &client.ListEnterpriseAuditLogParams{Event: ptr("branch.created")})
	want(t, "every branch.created", all, err, 200)
	if len(all.JSON200.Items) != 4 || all.JSON200.Items[0].Run != nil {
		t.Fatalf("records %+v", all.JSON200.Items)
	}

	// The chain still verifies, the run hashed in.
	v, err := alice.VerifyEnterpriseAuditLogWithResponse(ctx, "acme", nil)
	want(t, "verify", v, err, 200)
	if !v.JSON200.Verified {
		t.Fatalf("verify %+v", v.JSON200)
	}
	x, err := alice.ExportEnterpriseAuditLogWithResponse(ctx, "acme", &client.ExportEnterpriseAuditLogParams{Format: ptr(client.ExportEnterpriseAuditLogParamsFormatCsv),
		Run: ptr("session-42")})
	want(t, "export the run as CSV", x, err, 200)
	lines := strings.Split(strings.TrimSpace(string(x.Body)), "\n")
	// run, then ent-audit's shredded, after the chain's columns.
	if len(lines) != 3 || !strings.HasSuffix(lines[0], ",run,shredded") || !strings.HasSuffix(lines[1], ",session-42,") {
		t.Fatalf("csv %s", x.Body)
	}
}
