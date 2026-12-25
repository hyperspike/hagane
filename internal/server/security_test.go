package server_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signals"
)

// fanOut writes n git.access signals of bob's token, each to a repo of its
// own, in acme, as gitdb's stream would: what repo-fan-out counts.
func fanOut(t *testing.T, h *harness, n int, cred *uuid.UUID) {
	t.Helper()
	eid, oid, bob := uuid.MustParse(fixture.EnterpriseAcme), uuid.MustParse(fixture.OrgAcme), uuid.MustParse(fixture.Bob)
	at := time.Now().UTC().Add(-time.Minute)
	batch := make([]signals.Signal, 0, n)
	for i := range n {
		repo := uuid.New()
		batch = append(batch, signals.Signal{At: at.Add(time.Duration(i) * time.Millisecond), EnterpriseID: eid, OrgID: &oid, RepoID: &repo,
			Class: signals.GitAccess, PrincipalID: &bob, PrincipalKind: "user", CredentialID: cred, Outcome: signals.Allowed,
			SourceIP: "203.0.113.9", Detail: map[string]any{"kind": "clone"}})
	}
	if err := h.srv.Signals.Insert(ctx, batch); err != nil {
		t.Fatal(err)
	}
}

// TestSecurityFindings: the detector raises repo-fan-out once for bob's
// sixty clones, as a notify finding; the owners read it (the org's too),
// bob reads his own and was told, and an owner dismisses it, once.
func TestSecurityFindings(t *testing.T) {
	h := newSignalsHarness(t)
	srv := h.srv.Server
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	// The detector starts where its cursor says.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO gitdb_cursors VALUES ('signals.detect', $1, now())`,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)+"/0"); err != nil {
		t.Fatal(err)
	}
	fanOut(t, h, 60, nil)
	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Read again, nothing new is raised: the counts are rebuilt, not raised.
	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	l, err := alice.ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", nil)
	want(t, "the owner's findings", l, err, 200)
	if len(l.JSON200.Items) != 1 {
		t.Fatalf("findings %+v", l.JSON200.Items)
	}
	f := l.JSON200.Items[0]
	if f.Rule != "repo-fan-out" || f.Actor != "bob" || f.Org != "acme" || f.State != client.SecurityFindingOpen || f.Mode != "notify" ||
		f.Response != "notified" || f.Severity != "high" || f.Count < 50 || len(f.Evidence.Signals) < 50 || f.Group != "principal:"+fixture.Bob {
		t.Fatalf("finding %+v", f)
	}
	g, err := alice.GetOrgSecurityFindingWithResponse(ctx, "acme", f.Id)
	want(t, "the org's owner reads it", g, err, 200)
	o, err := alice.ListOrgSecurityFindingsWithResponse(ctx, "acme", &client.ListOrgSecurityFindingsParams{Rule: ptr("repo-fan-out"), Actor: ptr("bob")})
	want(t, "the org's findings", o, err, 200)
	if len(o.JSON200.Items) != 1 {
		t.Fatalf("org findings %+v", o.JSON200.Items)
	}
	e, err := bob.ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", nil)
	want(t, "bob, the enterprise's", e, err, 403)

	// Bob was told, and reads it as his.
	m, err := h.ui(fixture.SessionBob).GetMySecurityWithResponse(ctx)
	want(t, "bob's security page", m, err, 200)
	if m.JSON200.Frozen || len(m.JSON200.Notices) != 1 || m.JSON200.Notices[0].Reason != "subject" || m.JSON200.Notices[0].FindingId != f.Id.String() {
		t.Fatalf("bob's %+v", m.JSON200)
	}
	mf, err := h.ui(fixture.SessionBob).ListMySecurityFindingsWithResponse(ctx, nil)
	want(t, "bob's findings", mf, err, 200)
	if len(mf.JSON200.Items) != 1 {
		t.Fatalf("bob's findings %+v", mf.JSON200.Items)
	}
	// High: mailed, link only.
	var due int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM security_notices WHERE email = 'due'`).Scan(&due); err != nil || due == 0 {
		t.Fatalf("due %d %v", due, err)
	}
	if err := srv.Emails(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM security_notices WHERE email = 'due'`).Scan(&due); err != nil || due != 0 {
		t.Fatalf("still due %d %v", due, err)
	}

	// Dismissed, once.
	d, err := alice.DismissEnterpriseSecurityFindingWithResponse(ctx, "acme", f.Id, client.SecurityDecision{Note: ptr("a mirror")})
	want(t, "dismiss", d, err, 200)
	if d.JSON200.State != client.SecurityFindingDismissed || d.JSON200.DecidedBy != "alice" || d.JSON200.Note != "a mirror" {
		t.Fatalf("dismissed %+v", d.JSON200)
	}
	d, err = alice.DismissEnterpriseSecurityFindingWithResponse(ctx, "acme", f.Id, client.SecurityDecision{})
	want(t, "dismissed already", d, err, 409)
	if !audited(t, h, "security.finding.raised") || !audited(t, h, "security.finding.dismissed") {
		t.Fatal("not audited")
	}
}

// TestSecurityRules: the built-ins are listed in notify with their
// recommended modes; an owner tunes one, and an enforcing repo-fan-out
// freezes the credential it saw.
func TestSecurityRules(t *testing.T) {
	h := newSignalsHarness(t)
	srv := h.srv.Server
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	l, err := alice.ListEnterpriseSecurityRulesWithResponse(ctx, "acme")
	want(t, "rules", l, err, 200)
	var fan *client.SecurityRule
	for i, r := range l.JSON200.Items {
		if r.Mode != client.SecurityRuleNotify {
			t.Fatalf("rule %s in %s", r.Id, r.Mode)
		}
		if r.Id == "repo-fan-out" {
			fan = &l.JSON200.Items[i]
		}
	}
	if fan == nil || fan.RecommendedMode != client.SecurityRuleEnforce || len(fan.Limits) != 4 || fan.Limits[0].Threshold != 50 {
		t.Fatalf("repo-fan-out %+v", fan)
	}
	mode := client.SecurityRuleEnforce
	u, err := alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "repo-fan-out", nil,
		client.UpdateSecurityRule{Mode: &mode, Thresholds: &[]int{0, 0, 20}})
	want(t, "tune", u, err, 200)
	if u.JSON200.Mode != client.SecurityRuleEnforce || u.JSON200.Limits[2].Threshold != 20 || u.JSON200.Limits[0].Threshold != 50 {
		t.Fatalf("tuned %+v", u.JSON200)
	}
	b, err := bob.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "repo-fan-out", nil, client.UpdateSecurityRule{Mode: &mode})
	want(t, "bob tunes", b, err, 403)
	x, err := alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "no-such-rule", nil, client.UpdateSecurityRule{Mode: &mode})
	want(t, "no such rule", x, err, 404)
	ex, err := alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "repo-fan-out", nil, client.UpdateSecurityRule{Exclusions: &[]string{"nobody"}})
	want(t, "an unknown exclusion", ex, err, 400)

	c, err := alice.ListEnterpriseMemberCredentialsWithResponse(ctx, "acme", "bob")
	want(t, "bob's credentials", c, err, 200)
	if c.JSON200.Login != "bob" || c.JSON200.Frozen || !slices.ContainsFunc(c.JSON200.Items, func(m client.MemberCredential) bool {
		return m.Id == tokenID(t, h, fixture.TokenBob)
	}) {
		t.Fatalf("credentials %+v", c.JSON200)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO gitdb_cursors VALUES ('signals.detect', $1, now())`,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)+"/0"); err != nil {
		t.Fatal(err)
	}
	frozenCred := tokenID(t, h, fixture.TokenBob)
	fanOut(t, h, 25, &frozenCred)
	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	f, err := alice.ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", nil)
	want(t, "findings", f, err, 200)
	if len(f.JSON200.Items) != 1 || f.JSON200.Items[0].Response != "froze_credential" || f.JSON200.Items[0].CredentialId != frozenCred.String() {
		t.Fatalf("enforced %+v", f.JSON200.Items)
	}
	var frozen bool
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT frozen_at IS NOT NULL FROM credentials WHERE id = $1`, frozenCred).Scan(&frozen); err != nil || !frozen {
		t.Fatalf("not frozen %v", err)
	}
	if !audited(t, h, "security.frozen") || !audited(t, h, "security.rule.updated") {
		t.Fatal("not audited")
	}
}

// TestFreezing: an owner freezes bob, who can do nothing but read his
// security page and appeal, by session; thawed, he works again. A frozen
// token is refused while bob's session works; an org freeze holds him out
// of the org only.
func TestFreezing(t *testing.T) {
	h := newSignalsHarness(t)
	alice, bob, bobUI := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.ui(fixture.SessionBob)

	fz, err := alice.FreezeEnterpriseMemberWithResponse(ctx, "acme", "bob", client.FreezeRequest{Reason: ptr("odd clones")})
	want(t, "freeze bob", fz, err, 200)
	if !fz.JSON200.Changed {
		t.Fatal("unchanged")
	}
	fz, err = alice.FreezeEnterpriseMemberWithResponse(ctx, "acme", "bob", client.FreezeRequest{})
	want(t, "again", fz, err, 200)
	if fz.JSON200.Changed {
		t.Fatal("changed twice")
	}
	self, err := alice.FreezeEnterpriseMemberWithResponse(ctx, "acme", "alice", client.FreezeRequest{})
	want(t, "alice herself", self, err, 409)
	r, err := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "frozen bob reads", r, err, 403)
	if code(t, r.Body) != "frozen" {
		t.Fatalf("code %s", r.Body)
	}
	m, err := bobUI.GetMySecurityWithResponse(ctx)
	want(t, "his page, by session", m, err, 200)
	if !m.JSON200.Frozen || len(m.JSON200.Freezes) != 1 || m.JSON200.Freezes[0].Reason != "odd clones" || m.JSON200.Freezes[0].Org != "" {
		t.Fatalf("page %+v", m.JSON200)
	}
	a, err := bobUI.CreateSecurityAppealWithResponse(ctx, client.SecurityAppeal{Message: "it was me, a mirror"})
	want(t, "appeal", a, err, 204)
	a, err = bobUI.CreateSecurityAppealWithResponse(ctx, client.SecurityAppeal{Message: "again"})
	want(t, "appeal again", a, err, 409)
	am, err := h.ui(fixture.SessionAlice).GetMySecurityWithResponse(ctx)
	want(t, "alice is told", am, err, 200)
	if len(am.JSON200.Notices) != 1 || am.JSON200.Notices[0].Reason != "appeal" || am.JSON200.Notices[0].AppealFrom != "bob" {
		t.Fatalf("alice's %+v", am.JSON200.Notices)
	}
	c, err := alice.ListEnterpriseMemberCredentialsWithResponse(ctx, "acme", "bob")
	want(t, "bob's credentials", c, err, 200)
	if !c.JSON200.Frozen || c.JSON200.FrozenReason != "odd clones" {
		t.Fatalf("list %+v", c.JSON200)
	}
	uf, err := alice.UnfreezeEnterpriseMemberWithResponse(ctx, "acme", "bob", client.UnfreezeRequest{})
	want(t, "thaw", uf, err, 200)
	r, err = bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "thawed bob reads", r, err, 200)

	// One token.
	token := tokenID(t, h, fixture.TokenBob)
	fc, err := alice.FreezeEnterpriseMemberCredentialWithResponse(ctx, "acme", "bob", token, client.FreezeRequest{})
	want(t, "freeze the token", fc, err, 200)
	r, err = bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the frozen token", r, err, 403)
	s, err := bobUI.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob's session", s, err, 200)
	ufc, err := alice.UnfreezeEnterpriseMemberCredentialWithResponse(ctx, "acme", "bob", token, client.UnfreezeRequest{})
	want(t, "thaw the token", ufc, err, 200)

	// In acme only.
	of, err := alice.FreezeOrgMemberWithResponse(ctx, "acme", "bob", client.FreezeRequest{})
	want(t, "freeze in acme", of, err, 200)
	r, err = bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob in acme", r, err, 403)
	me, err := bob.GetAuthenticatedUserWithResponse(ctx)
	want(t, "bob outside acme", me, err, 200)
	oc, err := alice.ListOrgMemberCredentialsWithResponse(ctx, "acme", "bob")
	want(t, "the org's view", oc, err, 200)
	if !oc.JSON200.OrgFrozen || oc.JSON200.Frozen {
		t.Fatalf("org view %+v", oc.JSON200)
	}
	uo, err := alice.UnfreezeOrgMemberWithResponse(ctx, "acme", "bob", client.UnfreezeRequest{})
	want(t, "thaw in acme", uo, err, 200)
	r, err = bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "bob back in acme", r, err, 200)

	// Bob can't freeze anyone.
	bf, err := bob.FreezeOrgMemberWithResponse(ctx, "acme", "alice", client.FreezeRequest{})
	want(t, "bob freezes", bf, err, 403)
	for _, e := range []string{"security.frozen", "security.unfrozen", "security.appealed"} {
		if !audited(t, h, e) {
			t.Fatalf("%s not audited", e)
		}
	}
}

func tokenID(t *testing.T, h *harness, secret string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT id FROM credentials WHERE secret_hash = $1`, fixture.Hash(secret)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func audited(t *testing.T, h *harness, event string) bool {
	t.Helper()
	return slices.ContainsFunc(h.srv.Audit(t), func(r server.AuditRecord) bool { return r.Event == event })
}

// TestMySecurityPage: your own signals (and your agents' for you, apart),
// the 30-day summary of your credentials' use, and sightings named by
// their network's provider. Session only.
func TestMySecurityPage(t *testing.T) {
	h := newGeoHarness(t)
	bob := h.as(fixture.TokenBob)
	for range 2 {
		r, err := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
		want(t, "bob reads", r, err, 200)
	}
	eid, oid, me, agent := uuid.MustParse(fixture.EnterpriseAcme), uuid.MustParse(fixture.OrgAcme), uuid.MustParse(fixture.Bob), uuid.MustParse(fixture.AgentBob)
	now := time.Now().UTC()
	if err := h.srv.Signals.Insert(ctx, []signals.Signal{
		{At: now.Add(-time.Minute), EnterpriseID: eid, OrgID: &oid, Class: signals.GitAccess, PrincipalID: &me, PrincipalKind: "user",
			Outcome: signals.Allowed, Detail: map[string]any{"kind": "clone"}},
		{At: now.Add(-time.Minute), EnterpriseID: eid, OrgID: &oid, Class: signals.GitAccess, PrincipalID: &agent, PrincipalKind: "agent",
			OnBehalfOf: &me, Outcome: signals.Allowed, Detail: map[string]any{"kind": "fetch"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Server.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}
	ui := h.ui(fixture.SessionBob)
	l, err := ui.ListMySignalsWithResponse(ctx, nil)
	want(t, "bob's signals", l, err, 200)
	classes := map[string]int{}
	for _, g := range l.JSON200.Items {
		if g.Actor != "bob" {
			t.Fatalf("not bob's %+v", g)
		}
		classes[g.Class]++
	}
	if classes["git.access"] != 1 || classes["credential.use"] != 1 {
		t.Fatalf("classes %v", classes)
	}
	a, err := ui.ListMySignalsWithResponse(ctx, &client.ListMySignalsParams{Agents: ptr(true)})
	want(t, "his agents'", a, err, 200)
	if len(a.JSON200.Items) != 1 || a.JSON200.Items[0].OnBehalfOf != "bob" || a.JSON200.Items[0].Detail["kind"] != "fetch" {
		t.Fatalf("agents' %+v", a.JSON200.Items)
	}
	s, err := ui.GetMySecuritySummaryWithResponse(ctx)
	want(t, "bob's summary", s, err, 200)
	if s.JSON200.Days != 30 || len(s.JSON200.Credentials) != 1 || s.JSON200.Credentials[0].CredentialId != tokenID(t, h, fixture.TokenBob) ||
		len(s.JSON200.Credentials[0].Hours) != 30 || s.JSON200.Credentials[0].Hours[29] != 1 {
		t.Fatalf("summary %+v", s.JSON200)
	}
	clones := int64(0)
	for _, c := range s.JSON200.Counts {
		if c.Class == "git.access" {
			clones += c.Count
		}
	}
	if clones != 2 { // his own and his agent's
		t.Fatalf("counts %+v", s.JSON200.Counts)
	}
	m, err := ui.ListMySightingsWithResponse(ctx, nil)
	want(t, "bob's sightings", m, err, 200)
	if len(m.JSON200.Items) != 1 || m.JSON200.Items[0].AsnName != "Loopback Net" || m.JSON200.Items[0].NetworkTags == nil {
		t.Fatalf("sightings %+v", m.JSON200.Items)
	}
}

// TestWorksCouncil: with per_person_views off, owners get findings only,
// their evidence when they open one (audited), and no one's signals or
// sightings; people still read their own.
func TestWorksCouncil(t *testing.T) {
	h := newSignalsHarness(t)
	alice := h.as(fixture.TokenAlice)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO gitdb_cursors VALUES ('signals.detect', $1, now())`,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)+"/0"); err != nil {
		t.Fatal(err)
	}
	fanOut(t, h, 60, nil)
	if err := h.srv.Server.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	off := false
	u, err := alice.UpdateSignalSettingsWithResponse(ctx, "acme", client.UpdateSignalSettings{PerPersonViews: &off})
	want(t, "works-council mode", u, err, 200)
	if u.JSON200.PerPersonViews {
		t.Fatalf("settings %+v", u.JSON200)
	}
	es, err := alice.ListEnterpriseSignalsWithResponse(ctx, "acme", nil)
	want(t, "the enterprise's signals", es, err, 403)
	if code(t, es.Body) != "per_person_views_off" {
		t.Fatalf("code %s", es.Body)
	}
	os, err := alice.ListOrgSignalsWithResponse(ctx, "acme", nil)
	want(t, "the org's signals", os, err, 403)
	si, err := alice.ListEnterpriseSightingsWithResponse(ctx, "acme", nil)
	want(t, "sightings", si, err, 403)

	l, err := alice.ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", nil)
	want(t, "findings", l, err, 200)
	if len(l.JSON200.Items) != 1 || len(l.JSON200.Items[0].Evidence.Signals) != 0 || l.JSON200.Items[0].Evidence.Summary["withheld"] != true {
		t.Fatalf("listed %+v", l.JSON200.Items)
	}
	if audited(t, h, "security.evidence.viewed") {
		t.Fatal("audited before it was opened")
	}
	g, err := alice.GetEnterpriseSecurityFindingWithResponse(ctx, "acme", l.JSON200.Items[0].Id)
	want(t, "opened", g, err, 200)
	if len(g.JSON200.Evidence.Signals) < 50 {
		t.Fatalf("opened %+v", g.JSON200.Evidence)
	}
	if !audited(t, h, "security.evidence.viewed") {
		t.Fatal("opening it isn't audited")
	}
	mine, err := h.ui(fixture.SessionBob).ListMySignalsWithResponse(ctx, nil)
	want(t, "bob's own", mine, err, 200)

	// With per-person views on, opening a finding isn't audited.
	on := true
	u, err = alice.UpdateSignalSettingsWithResponse(ctx, "acme", client.UpdateSignalSettings{PerPersonViews: &on})
	want(t, "back on", u, err, 200)
	n := 0
	for _, r := range h.srv.Audit(t) {
		if r.Event == "security.evidence.viewed" {
			n++
		}
	}
	g, err = alice.GetEnterpriseSecurityFindingWithResponse(ctx, "acme", l.JSON200.Items[0].Id)
	want(t, "opened again", g, err, 200)
	m := 0
	for _, r := range h.srv.Audit(t) {
		if r.Event == "security.evidence.viewed" {
			m++
		}
	}
	if m != n {
		t.Fatalf("audited with per-person views on: %d, %d", n, m)
	}
}
