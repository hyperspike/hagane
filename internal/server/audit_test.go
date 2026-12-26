package server_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestAuditLog(t *testing.T) {
	t.Parallel()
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

func TestAuditExport(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	// The actor controls its user agent, and an auditor opens CSV in a
	// spreadsheet.
	c, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Exported"},
		func(_ context.Context, r *http.Request) error {
			r.Header.Set("User-Agent", "=cmd|' /C calc'!A0")
			return nil
		})
	want(t, "create a team", c, err, 201)
	for _, b := range []string{"x1", "x2"} {
		r, err := h.as(fixture.TokenBob).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: b, From: "main"})
		want(t, "bob creates "+b, r, err, 201)
	}

	j, err := alice.ExportEnterpriseAuditLogWithResponse(ctx, "acme", &client.ExportEnterpriseAuditLogParams{Limit: ptr(2)})
	want(t, "export", j, err, 200)
	lines := strings.Split(strings.TrimSpace(string(j.Body)), "\n")
	if len(lines) != 2 || j.HTTPResponse.Header.Get("Content-Type") != "application/x-ndjson" ||
		j.HTTPResponse.Header.Get("X-Hagane-Next-Seq") != "3" {
		t.Fatalf("export %q %v", j.Body, j.HTTPResponse.Header)
	}
	var first client.AuditEvent
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil || first.Seq != 1 || first.Event != "team.created" {
		t.Fatalf("first %+v %v", first, err)
	}
	rest, err := alice.ExportEnterpriseAuditLogWithResponse(ctx, "acme", &client.ExportEnterpriseAuditLogParams{FromSeq: ptr(int64(3))})
	want(t, "the rest", rest, err, 200)
	if n := strings.Count(string(rest.Body), "\n"); n != 1 || rest.HTTPResponse.Header.Get("X-Hagane-Next-Seq") != "0" {
		t.Fatalf("rest %q", rest.Body)
	}

	cs, err := alice.ExportEnterpriseAuditLogWithResponse(ctx, "acme", &client.ExportEnterpriseAuditLogParams{
		Format: ptr(client.ExportEnterpriseAuditLogParamsFormatCsv), Event: ptr("team.")})
	want(t, "csv", cs, err, 200)
	recs, err := csv.NewReader(bytes.NewReader(cs.Body)).ReadAll()
	if err != nil || len(recs) != 2 || recs[0][0] != "seq" || recs[1][2] != "team.created" {
		t.Fatalf("csv %q %v", cs.Body, err)
	}
	if ua := recs[1][14]; ua != "'=cmd|' /C calc'!A0" {
		t.Fatalf("user agent cell %q", ua)
	}

	o, err := alice.ExportOrgAuditLogWithResponse(ctx, "acme", nil)
	want(t, "the org's export", o, err, 200)
	if n := strings.Count(string(o.Body), "\n"); n != 3 {
		t.Fatalf("org export %q", o.Body)
	}
	for _, c := range []struct {
		who, token string
		want       int
	}{{"a member", fixture.TokenDave, 403}, {"an agent", fixture.TokenAgentBob, 403}} {
		r, err := h.as(c.token).ExportEnterpriseAuditLogWithResponse(ctx, "acme", nil)
		want(t, c.who+" exports", r, err, c.want)
	}
}

func TestAuditSettingsAndStreams(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)

	g, err := alice.GetAuditSettingsWithResponse(ctx, "acme")
	want(t, "settings", g, err, 200)
	if g.JSON200.RetentionDays != nil || g.JSON200.AnchoredSeq != 0 {
		t.Fatalf("settings %+v", g.JSON200)
	}
	u, err := alice.UpdateAuditSettingsWithResponse(ctx, "acme", client.UpdateAuditSettings{RetentionDays: ptr(10)})
	want(t, "retention under 30 days", u, err, 400)
	u, err = dave.UpdateAuditSettingsWithResponse(ctx, "acme", client.UpdateAuditSettings{RetentionDays: ptr(90)})
	want(t, "a member sets retention", u, err, 403)
	u, err = alice.UpdateAuditSettingsWithResponse(ctx, "acme", client.UpdateAuditSettings{RetentionDays: ptr(90)})
	want(t, "the owner sets retention", u, err, 200)
	if u.JSON200.RetentionDays == nil || *u.JSON200.RetentionDays != 90 || u.JSON200.HeadSeq != 0 {
		t.Fatalf("settings %+v", u.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "audit.settings.updated" {
		t.Fatalf("audit %+v", a)
	}

	ns := client.CreateAuditStream{Name: "siem", Kind: client.Https, Url: "https://siem.example/ingest", Secret: "0123456789abcdef"}
	bad := ns
	bad.Url = "http://siem.example/ingest"
	cr, err := alice.CreateAuditStreamWithResponse(ctx, "acme", bad)
	want(t, "a plain http stream", cr, err, 400)
	cr, err = dave.CreateAuditStreamWithResponse(ctx, "acme", ns)
	want(t, "a member creates a stream", cr, err, 403)
	cr, err = h.as(fixture.TokenAgentBob).CreateAuditStreamWithResponse(ctx, "acme", ns)
	want(t, "an agent creates a stream", cr, err, 403)
	cr, err = alice.CreateAuditStreamWithResponse(ctx, "acme", ns)
	want(t, "the owner creates a stream", cr, err, 201)
	if s := cr.JSON201; s.DeliveredSeq != 1 || !s.Enabled || strings.Contains(string(cr.Body), "0123456789abcdef") {
		t.Fatalf("stream %s", cr.Body)
	}
	dup, err := alice.CreateAuditStreamWithResponse(ctx, "acme", ns)
	want(t, "the same name", dup, err, 409)
	ns.Name, ns.Backfill = "backfilled", ptr(true)
	bf, err := alice.CreateAuditStreamWithResponse(ctx, "acme", ns)
	want(t, "a backfilled stream", bf, err, 201)
	if bf.JSON201.DeliveredSeq != 0 {
		t.Fatalf("backfilled %+v", bf.JSON201)
	}

	if c := cr.JSON201.Classes; len(c) != 1 || c[0] != client.Audit || cr.JSON201.SignalsDeliveredAt != nil {
		t.Fatalf("default classes %s", cr.Body)
	}

	// Signals' classes, in a stream of their own or beside the audit log.
	ns.Name, ns.Backfill, ns.Classes = "signals", nil, &[]client.AuditStreamClass{client.GitRefused, client.GitAccess}
	sg, err := alice.CreateAuditStreamWithResponse(ctx, "acme", ns)
	want(t, "a stream of signals", sg, err, 201)
	if c := sg.JSON201.Classes; len(c) != 2 || c[0] != client.GitAccess || sg.JSON201.SignalsDeliveredAt == nil {
		t.Fatalf("signal stream %s", sg.Body)
	}
	if a := h.srv.Last(t); a.Event != "audit.stream.created" || len(a.Detail["classes"].([]any)) != 2 {
		t.Fatalf("audit %+v", a)
	}
	ns.Name, ns.Classes = "nothing", &[]client.AuditStreamClass{}
	no, err := alice.CreateAuditStreamWithResponse(ctx, "acme", ns)
	want(t, "no classes", no, err, 400)
	ns.Classes = &[]client.AuditStreamClass{"git.everything"}
	no, err = alice.CreateAuditStreamWithResponse(ctx, "acme", ns)
	want(t, "an unknown class", no, err, 400)
	ns.Classes = nil
	uc, err := alice.UpdateAuditStreamWithResponse(ctx, "acme", cr.JSON201.Id,
		client.UpdateAuditStream{Classes: &[]client.AuditStreamClass{client.LfsDownload, client.Audit}})
	want(t, "add a class", uc, err, 200)
	if c := uc.JSON200.Classes; len(c) != 2 || c[0] != client.Audit || c[1] != client.LfsDownload || uc.JSON200.SignalsDeliveredAt == nil {
		t.Fatalf("updated classes %+v", uc.JSON200)
	}
	if _, err := alice.DeleteAuditStreamWithResponse(ctx, "acme", sg.JSON201.Id); err != nil {
		t.Fatal(err)
	}

	id := cr.JSON201.Id
	up, err := alice.UpdateAuditStreamWithResponse(ctx, "acme", id, client.UpdateAuditStream{Enabled: ptr(false)})
	want(t, "disable it", up, err, 200)
	if up.JSON200.Enabled {
		t.Fatalf("stream %+v", up.JSON200)
	}
	l, err := alice.ListAuditStreamsWithResponse(ctx, "acme")
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 2 {
		t.Fatalf("streams %+v", l.JSON200.Items)
	}
	dl, err := alice.DeleteAuditStreamWithResponse(ctx, "acme", id)
	want(t, "delete it", dl, err, 204)
	gs, err := alice.GetAuditStreamWithResponse(ctx, "acme", id)
	want(t, "get it", gs, err, 404)
	o, err := h.as(fixture.TokenCarol).ListAuditStreamsWithResponse(ctx, "acme")
	want(t, "another enterprise lists", o, err, 404)

	an, err := alice.ListAuditAnchorsWithResponse(ctx, "acme", nil)
	want(t, "anchors", an, err, 200)
	if len(an.JSON200.Items) != 0 {
		t.Fatalf("anchors %+v", an.JSON200.Items)
	}
}
