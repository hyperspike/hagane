package server_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/codeboard/advisory"
	"github.com/hyperspike/hagane/internal/fixture"
)

func advisoryState(s client.UpdateSecurityAdvisoryState) *client.UpdateSecurityAdvisoryState {
	return &s
}

// seesAdvisory says whether c gets the advisory, and finds it in the list.
func seesAdvisory(t *testing.T, c *client.ClientWithResponses, repo, id string) bool {
	t.Helper()
	g, err := c.GetSecurityAdvisoryWithResponse(ctx, "acme", repo, id, nil)
	if err != nil || (g.StatusCode() != 200 && g.StatusCode() != 404) {
		t.Fatalf("get %s: %v %d %s", id, err, g.StatusCode(), g.Body)
	}
	l, err := c.ListSecurityAdvisoriesWithResponse(ctx, "acme", repo, nil)
	if err != nil || l.StatusCode() != 200 && l.StatusCode() != 404 {
		t.Fatalf("list: %v %d", err, l.StatusCode())
	}
	listed := l.JSON200 != nil && slices.ContainsFunc(l.JSON200.Items, func(a client.SecurityAdvisory) bool { return a.GhsaId == id })
	if listed != (g.StatusCode() == 200) {
		t.Fatalf("%s: get %d but listed %v", id, g.StatusCode(), listed)
	}
	return listed
}

// advisoryInbox is c's inbox entries about advisories.
func advisoryInbox(t *testing.T, c *client.ClientWithResponses) []client.Notification {
	t.Helper()
	var out []client.Notification
	for _, n := range nonAccess(t, c) {
		if n.Subject == client.SubjectAdvisory {
			out = append(out, n)
		}
	}
	return out
}

// TestPrivateVulnerabilityReports: reporting is off until a manager turns
// it on; a report is its reporter's and the managers' only, through every
// read, until it is accepted, a collaborator added and it is published;
// its conversation stays theirs; and the inbox, audit log and events say
// what happened.
func TestPrivateVulnerabilityReports(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, carol, anon := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol), h.as("")
	agent := h.as(fixture.TokenAgentBob)
	report := client.CreateSecurityAdvisory{Summary: "Path traversal in the archive route", Description: ptr("The " + secretWord + " path escapes the root."),
		CvssVectorString: ptr("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:N/A:N"), CweIds: &[]string{"CWE-22"},
		Vulnerabilities: &[]client.AdvisoryVulnerability{{Package: client.AdvisoryPackage{Ecosystem: client.EcosystemGo, Name: "github.com/acme/site"},
			VulnerableVersionRange: ptr(">= 1.0.0, < 1.4.2"), PatchedVersions: ptr("1.4.2")}}}

	r, err := dave.ReportSecurityVulnerabilityWithResponse(ctx, "acme", "site", report)
	want(t, "reporting is off", r, err, 409)
	g, err := anon.GetPrivateVulnerabilityReportingWithResponse(ctx, "acme", "site")
	want(t, "anyone reads the setting", g, err, 200)
	if g.JSON200.Enabled {
		t.Fatal("on by default")
	}
	e, err := bob.EnablePrivateVulnerabilityReportingWithResponse(ctx, "acme", "site")
	if err != nil || e.StatusCode() != 403 {
		t.Fatalf("bob, a reader, turns it on: %v %d", err, e.StatusCode())
	}
	e, err = agent.EnablePrivateVulnerabilityReportingWithResponse(ctx, "acme", "widgets")
	if err != nil || e.StatusCode() < 400 {
		t.Fatalf("an agent turns it on: %v %d", err, e.StatusCode())
	}
	e, err = alice.EnablePrivateVulnerabilityReportingWithResponse(ctx, "acme", "site")
	want(t, "alice turns it on", e, err, 200)
	if !audited(t, h, "repo.vulnreporting.enabled") {
		t.Error("not audited")
	}

	// A token without repo:advisories couldn't read the report back.
	r, err = h.as(fixture.TokenBobReadOnly).ReportSecurityVulnerabilityWithResponse(ctx, "acme", "site", report)
	if err != nil || r.StatusCode() != 403 {
		t.Fatalf("a repo:read token reports: %v %d %s", err, r.StatusCode(), r.Body)
	}
	r, err = agent.ReportSecurityVulnerabilityWithResponse(ctx, "acme", "site", report)
	if err != nil || r.StatusCode() < 400 {
		t.Fatalf("an agent reports: %v %d", err, r.StatusCode())
	}
	r, err = dave.ReportSecurityVulnerabilityWithResponse(ctx, "acme", "site", report)
	want(t, "dave reports", r, err, 201)
	a := *r.JSON201
	id := a.GhsaId
	if a.State != client.AdvisoryTriage || !a.Reported || a.Author == nil || a.Author.Login != "dave" || deref(a.Severity) != client.SeverityHigh ||
		a.Cvss == nil || a.Cvss.Score != 7.5 {
		t.Fatalf("report %+v", a)
	}
	if !audited(t, h, "advisory.reported") {
		t.Error("not audited")
	}
	for _, rec := range h.srv.Audit(t) {
		if b, _ := json.Marshal(rec); strings.Contains(string(b), secretWord) {
			t.Errorf("the audit record has the report's text: %s", b)
		}
	}

	// Who sees it.
	for _, tc := range []struct {
		who  string
		c    *client.ClientWithResponses
		sees bool
	}{{"dave, its reporter", dave, true}, {"alice, a manager", alice, true}, {"bob, a writer elsewhere", bob, false},
		{"carol, of another enterprise", carol, false}, {"anonymous", anon, false}, {"agent-bob", agent, false}} {
		if got := seesAdvisory(t, tc.c, "site", id); got != tc.sees {
			t.Errorf("%s sees it: %v", tc.who, got)
		}
	}
	// The sweep finds it where it is readable...
	if reads := h.sweepWith(fixture.TokenDave, map[string]string{"ghsa_id": id}, 1); !slices.Contains(reads, "getSecurityAdvisory") {
		t.Fatalf("the sweep doesn't find dave's own report: %v", reads)
	}
	// ...and nowhere else.
	for _, tok := range []string{fixture.TokenBob, fixture.TokenCarol, "", fixture.TokenAgentBob} {
		if leaks := h.sweepWith(tok, map[string]string{"ghsa_id": id}, 1); len(leaks) > 0 {
			t.Errorf("%q reads the report through %v", tok, leaks)
		}
	}
	if got := advisoryInbox(t, alice); len(got) != 1 || got[0].Reason != client.ReasonSecurity || deref(got[0].AdvisoryGhsaId) != id ||
		got[0].Event != "advisory.reported" || got[0].Repository != "acme/site" {
		t.Fatalf("alice's inbox %+v", got)
	}
	if got := advisoryInbox(t, dave); len(got) != 0 {
		t.Fatalf("dave told of his own report: %+v", got)
	}
	// A manager may route them to their Hagane conversation.
	chs, err := alice.GetChatSettingsWithResponse(ctx)
	want(t, "alice's chat settings", chs, err, 200)
	set := *chs.JSON200
	set.ChatReasons = &[]client.NotificationReason{client.ReasonSecurity}
	us, err := alice.SetChatSettingsWithResponse(ctx, set)
	want(t, "route security to chat", us, err, 200)
	route := client.ListNotificationsParamsRouteRouteChat
	ch, err := alice.ListNotificationsWithResponse(ctx, &client.ListNotificationsParams{Route: &route})
	want(t, "alice's Hagane conversation", ch, err, 200)
	if len(ch.JSON200.Items) != 1 || deref(ch.JSON200.Items[0].AdvisoryGhsaId) != id {
		t.Fatalf("alice's Hagane conversation: %+v", ch.JSON200.Items)
	}

	// The conversation, and who may do what.
	c, err := alice.CreateSecurityAdvisoryCommentWithResponse(ctx, "acme", "site", id, client.CreateSecurityAdvisoryComment{Body: "Thanks, confirmed."})
	want(t, "alice comments", c, err, 201)
	if got := advisoryInbox(t, dave); len(got) != 1 || got[0].Reason != client.ReasonAuthor || got[0].Event != "advisory.commented" {
		t.Fatalf("dave's inbox %+v", got)
	}
	cs, err := dave.ListSecurityAdvisoryCommentsWithResponse(ctx, "acme", "site", id, nil)
	want(t, "dave reads it", cs, err, 200)
	if len(cs.JSON200.Items) != 1 || cs.JSON200.Items[0].Author.Login != "alice" {
		t.Fatalf("comments %+v", cs.JSON200.Items)
	}
	cs, err = bob.ListSecurityAdvisoryCommentsWithResponse(ctx, "acme", "site", id, nil)
	want(t, "bob doesn't", cs, err, 404)
	sum := "Path traversal in /archive"
	u, err := dave.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "site", id, client.UpdateSecurityAdvisory{Summary: &sum})
	want(t, "dave edits his report", u, err, 200)
	u, err = dave.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "site", id, client.UpdateSecurityAdvisory{State: advisoryState(client.UpdateAdvisoryDraft)})
	want(t, "dave accepts his own", u, err, 403)
	u, err = alice.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "site", id, client.UpdateSecurityAdvisory{State: advisoryState(client.UpdateAdvisoryPublished)})
	want(t, "publishing a report before accepting it", u, err, 409)

	// A collaborator.
	k, err := alice.AddSecurityAdvisoryCollaboratorWithResponse(ctx, "acme", "site", id, "carol")
	if err != nil || k.StatusCode() != 400 && k.StatusCode() != 404 {
		t.Fatalf("carol, who can't be found or see it: %v %d %s", err, k.StatusCode(), k.Body)
	}
	k, err = alice.AddSecurityAdvisoryCollaboratorWithResponse(ctx, "acme", "site", id, "bob")
	want(t, "bob added", k, err, 200)
	if k.JSON200.Collaborators == nil || len(*k.JSON200.Collaborators) != 1 || (*k.JSON200.Collaborators)[0].Login != "bob" {
		t.Fatalf("collaborators %+v", k.JSON200.Collaborators)
	}
	if !seesAdvisory(t, bob, "site", id) {
		t.Fatal("bob, a collaborator, doesn't see it")
	}
	if got := advisoryInbox(t, bob); len(got) != 1 || got[0].Reason != client.ReasonParticipating {
		t.Fatalf("bob's inbox %+v", got)
	}
	if seesAdvisory(t, h.as(fixture.TokenBobReadOnly), "site", id) {
		t.Fatal("bob's repo:read app sees what bob collaborates on")
	}

	// Accepted, published.
	u, err = alice.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "site", id, client.UpdateSecurityAdvisory{State: advisoryState(client.UpdateAdvisoryDraft)})
	want(t, "alice accepts it", u, err, 200)
	if u.JSON200.State != client.AdvisoryDraft || u.JSON200.AcceptedAt == nil {
		t.Fatalf("accepted %+v", u.JSON200)
	}
	desc := "Fixed in 1.4.2."
	u, err = bob.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "site", id, client.UpdateSecurityAdvisory{Description: &desc})
	want(t, "bob edits the draft", u, err, 200)
	u, err = alice.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "site", id, client.UpdateSecurityAdvisory{State: advisoryState(client.UpdateAdvisoryPublished)})
	want(t, "alice publishes it", u, err, 200)
	if u.JSON200.State != client.AdvisoryPublished || u.JSON200.PublishedAt == nil || u.JSON200.Publisher == nil || u.JSON200.Publisher.Login != "alice" {
		t.Fatalf("published %+v", u.JSON200)
	}
	for _, c := range []*client.ClientWithResponses{carol, anon, agent} {
		if !seesAdvisory(t, c, "site", id) {
			t.Fatal("a published advisory isn't public")
		}
	}
	pub, err := anon.GetSecurityAdvisoryWithResponse(ctx, "acme", "site", id, nil)
	want(t, "anonymous reads it", pub, err, 200)
	if pub.JSON200.Author != nil || pub.JSON200.Collaborators != nil || pub.JSON200.Description != desc {
		t.Fatalf("what everyone sees %+v", pub.JSON200)
	}
	cs, err = carol.ListSecurityAdvisoryCommentsWithResponse(ctx, "acme", "site", id, nil)
	want(t, "the conversation stays private", cs, err, 404)
	u, err = bob.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "site", id, client.UpdateSecurityAdvisory{Description: &desc})
	want(t, "bob edits it published", u, err, 403)
	u, err = alice.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "site", id, client.UpdateSecurityAdvisory{State: advisoryState(client.UpdateAdvisoryClosed)})
	want(t, "closing a published one", u, err, 409)
	if got := advisoryInbox(t, dave); len(got) != 1 || got[0].Event != "advisory.published" {
		t.Fatalf("dave's inbox %+v", got)
	}
	ev, err := alice.ListRepoEventsWithResponse(ctx, "acme", "site", nil)
	want(t, "events", ev, err, 200)
	var types []string
	for _, x := range ev.JSON200.Items {
		types = append(types, x.Type)
	}
	if slices.Contains(types, "repository_advisory.reported") || !slices.Contains(types, "repository_advisory.published") {
		t.Fatalf("events %v", types)
	}

	// The OSV record reads back with the code graph's own parser.
	o, err := anon.GetSecurityAdvisoryOSVWithResponse(ctx, "acme", "site", id)
	want(t, "osv", o, err, 200)
	rec, err := advisory.Parse(o.Body)
	if err != nil {
		t.Fatalf("osv %s: %v", o.Body, err)
	}
	if rec.ID != id || rec.Summary != sum || len(rec.Affected) != 1 || rec.Affected[0].Package != "github.com/acme/site" || rec.DatabaseSeverity != "HIGH" ||
		len(rec.Affected[0].Ranges) != 1 || len(rec.Affected[0].Ranges[0].Events) != 2 || rec.Affected[0].Ranges[0].Events[1].Version != "1.4.2" {
		t.Fatalf("osv %+v", rec)
	}
	if affected, ok := advisory.Affects(rec.Affected[0].Ecosystem, "1.4.1", rec.Affected[0].Ranges, nil); !ok || !affected {
		t.Fatalf("1.4.1 isn't affected: %v %v", affected, ok)
	}
	if affected, _ := advisory.Affects(rec.Affected[0].Ecosystem, "1.4.2", rec.Affected[0].Ranges, nil); affected {
		t.Fatal("1.4.2 is affected")
	}
}

// TestSecurityAdvisoryDrafts: managers draft advisories, with the score and
// severity worked out from the vector; what is checked; writers can't, and
// don't see them; a closed draft reopens.
func TestSecurityAdvisoryDrafts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	draft := client.CreateSecurityAdvisory{Summary: "Token leak in logs", CvssVectorString: ptr("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H")}
	d, err := bob.CreateSecurityAdvisoryWithResponse(ctx, "acme", "widgets", draft)
	if err != nil || d.StatusCode() != 403 {
		t.Fatalf("bob, a writer, drafts: %v %d", err, d.StatusCode())
	}
	for what, b := range map[string]client.CreateSecurityAdvisory{
		"a CVSS 4.0 vector":                    {Summary: "x", CvssVectorString: ptr("CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N")},
		"a severity the vector disagrees with": {Summary: "x", Severity: ptr(client.SeverityLow), CvssVectorString: draft.CvssVectorString},
		"a > lower bound": {Summary: "x", Vulnerabilities: &[]client.AdvisoryVulnerability{{Package: client.AdvisoryPackage{Ecosystem: client.EcosystemNpm, Name: "left-pad"},
			VulnerableVersionRange: ptr("> 1.0.0")}}},
		"two lines": {Summary: "x\ny"},
	} {
		d, err := alice.CreateSecurityAdvisoryWithResponse(ctx, "acme", "widgets", b)
		want(t, what, d, err, 400)
	}
	d, err = alice.CreateSecurityAdvisoryWithResponse(ctx, "acme", "widgets", draft)
	want(t, "alice drafts", d, err, 201)
	a := *d.JSON201
	if a.State != client.AdvisoryDraft || a.Reported || deref(a.Severity) != client.SeverityCritical || a.Cvss == nil || a.Cvss.Score != 10 || !deref(a.ViewerCanManage) {
		t.Fatalf("draft %+v", a)
	}
	if !audited(t, h, "advisory.created") {
		t.Error("not audited")
	}
	if seesAdvisory(t, bob, "widgets", a.GhsaId) {
		t.Fatal("bob, a writer, sees the draft")
	}
	sev := client.UpdateSeverityMedium
	empty := ""
	u, err := alice.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "widgets", a.GhsaId, client.UpdateSecurityAdvisory{Severity: &sev, CvssVectorString: &empty})
	want(t, "a severity alone", u, err, 200)
	if deref(u.JSON200.Severity) != client.SeverityMedium || u.JSON200.Cvss != nil {
		t.Fatalf("severity %+v", u.JSON200)
	}
	u, err = alice.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "widgets", a.GhsaId, client.UpdateSecurityAdvisory{State: advisoryState(client.UpdateAdvisoryClosed)})
	want(t, "closed", u, err, 200)
	if u.JSON200.ClosedAt == nil {
		t.Fatalf("closed %+v", u.JSON200)
	}
	u, err = alice.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "widgets", a.GhsaId, client.UpdateSecurityAdvisory{State: advisoryState(client.UpdateAdvisoryTriage)})
	want(t, "a draft reopened as a report", u, err, 409)
	u, err = alice.UpdateSecurityAdvisoryWithResponse(ctx, "acme", "widgets", a.GhsaId, client.UpdateSecurityAdvisory{State: advisoryState(client.UpdateAdvisoryDraft)})
	want(t, "reopened", u, err, 200)
	if u.JSON200.State != client.AdvisoryDraft || u.JSON200.ClosedAt != nil {
		t.Fatalf("reopened %+v", u.JSON200)
	}
	l, err := alice.ListSecurityAdvisoriesWithResponse(ctx, "acme", "widgets", &client.ListSecurityAdvisoriesParams{State: ptr(client.ListAdvisoriesPublished)})
	want(t, "published only", l, err, 200)
	if len(l.JSON200.Items) != 0 {
		t.Fatalf("published %+v", l.JSON200.Items)
	}
}
