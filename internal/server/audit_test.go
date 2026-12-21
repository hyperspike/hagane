package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestAuditLog(t *testing.T) {
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)

	c, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Audited"})
	want(t, "create a team", c, err, 201)
	m, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{Role: ptr("member")})
	want(t, "set dave", m, err, 200)
	b, err := h.as(fixture.TokenBob).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "audit", From: "main"})
	want(t, "bob creates a branch", b, err, 201)

	l, err := alice.ListEnterpriseAuditLogWithResponse(ctx, "acme", nil)
	want(t, "the enterprise owner reads", l, err, 200)
	items := l.JSON200.Items
	if len(items) != 3 || items[0].Event != "branch.created" || items[0].Actor != "bob" || items[0].Org != "acme" ||
		items[2].Event != "team.created" || items[0].Seq != 3 || items[2].Seq != 1 {
		t.Fatalf("records %+v", items)
	}
	if items[1].Detail["login"] != "dave" || items[1].Detail["role"] != "member" || items[1].SourceIp != "127.0.0.1" {
		t.Fatalf("set dave %+v", items[1])
	}
	if items[0].PrevHash != items[1].Hash || items[2].PrevHash != "0000000000000000000000000000000000000000000000000000000000000000" {
		t.Fatal("the records aren't chained")
	}

	// Filters and pages.
	f, err := alice.ListEnterpriseAuditLogWithResponse(ctx, "acme", &client.ListEnterpriseAuditLogParams{Event: ptr("team.")})
	want(t, "team. events", f, err, 200)
	if len(f.JSON200.Items) != 1 || f.JSON200.Items[0].Event != "team.created" {
		t.Fatalf("team. %+v", f.JSON200.Items)
	}
	f, err = alice.ListEnterpriseAuditLogWithResponse(ctx, "acme", &client.ListEnterpriseAuditLogParams{Actor: ptr("BOB")})
	want(t, "bob's", f, err, 200)
	if len(f.JSON200.Items) != 1 {
		t.Fatalf("bob's %+v", f.JSON200.Items)
	}
	p, err := alice.ListEnterpriseAuditLogWithResponse(ctx, "acme", &client.ListEnterpriseAuditLogParams{Limit: ptr(client.LimitParam(2))})
	want(t, "a page", p, err, 200)
	p2, err := alice.ListEnterpriseAuditLogWithResponse(ctx, "acme", &client.ListEnterpriseAuditLogParams{
		Limit: ptr(client.LimitParam(2)), Cursor: p.JSON200.NextCursor})
	want(t, "the next page", p2, err, 200)
	if len(p.JSON200.Items) != 2 || len(p2.JSON200.Items) != 1 || p2.JSON200.Items[0].Seq != 1 {
		t.Fatalf("pages %+v %+v", p.JSON200.Items, p2.JSON200.Items)
	}

	// Who may read.
	for _, c := range []struct {
		who, token string
		want       int
	}{{"a member", fixture.TokenDave, 403}, {"an agent", fixture.TokenAgentBob, 403}, {"another enterprise", fixture.TokenCarol, 404}} {
		r, err := h.as(c.token).ListEnterpriseAuditLogWithResponse(ctx, "acme", nil)
		want(t, c.who+" reads the enterprise's", r, err, c.want)
	}
	o, err := alice.ListOrgAuditLogWithResponse(ctx, "acme", nil)
	want(t, "the org owner reads the org's", o, err, 200)
	if len(o.JSON200.Items) != 3 {
		t.Fatalf("org records %+v", o.JSON200.Items)
	}
	do, err := h.as(fixture.TokenDave).ListOrgAuditLogWithResponse(ctx, "acme", nil)
	want(t, "a member reads the org's", do, err, 403)

	// The chain holds, and shows a change made behind the API's back.
	v, err := alice.VerifyEnterpriseAuditLogWithResponse(ctx, "acme", nil)
	want(t, "verify", v, err, 200)
	if !v.JSON200.Verified || v.JSON200.Checked != 3 || v.JSON200.LastHash != items[0].Hash {
		t.Fatalf("verify %+v", v.JSON200)
	}
	su := h.srv.DB.Super
	if _, err := su.Exec(ctx, `UPDATE audit_log SET event = 'x' WHERE seq = 2`); err == nil {
		t.Fatal("the owner changed an audit record")
	}
	tx, err := su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('hagane.audit_maintenance', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE audit_log SET detail = '{"login": "mallory"}' WHERE seq = 2 AND enterprise_id = $1`,
		fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	v, err = alice.VerifyEnterpriseAuditLogWithResponse(ctx, "acme", nil)
	want(t, "verify, tampered", v, err, 200)
	if v.JSON200.Verified || v.JSON200.BrokenAt == nil || *v.JSON200.BrokenAt != 2 {
		t.Fatalf("verify, tampered %+v", v.JSON200)
	}
	v, err = alice.VerifyEnterpriseAuditLogWithResponse(ctx, "acme", &client.VerifyEnterpriseAuditLogParams{FromSeq: ptr(int64(3))})
	want(t, "verify after the change", v, err, 200)
	if !v.JSON200.Verified || v.JSON200.Checked != 1 {
		t.Fatalf("verify from 3 %+v", v.JSON200)
	}
}
