package auditlog_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/signals/signalstest"
)

// TestStreamsCarrySignals: a stream's classes pick the audit log, signal
// classes, or both. Signals go as OCSF events, from when the stream began
// carrying them; a stream without audit moves past the audit log unsent.
func TestStreamsCarrySignals(t *testing.T) {
	d := seeded(t)
	su := d.Super
	sig, _ := signalstest.New(t)
	for _, e := range []string{"a.one", "a.two"} {
		record(t, su, fixture.Now, e)
	}
	acme, other := uuid.MustParse(fixture.EnterpriseAcme), uuid.MustParse(fixture.EnterpriseOther)
	org, repo, alice := uuid.MustParse(fixture.OrgAcme), uuid.MustParse(fixture.RepoWidgets), uuid.MustParse(fixture.Alice)
	if err := sig.Insert(ctx, []signals.Signal{
		{At: fixture.Now, EnterpriseID: acme, OrgID: &org, RepoID: &repo, PrincipalID: &alice, PrincipalKind: "user",
			Class: signals.GitAccess, Outcome: signals.Allowed, SourceIP: "203.0.113.9", UserAgent: "git/2.47",
			Detail: map[string]any{"kind": "clone"}},
		{At: fixture.Now, EnterpriseID: acme, OrgID: &org, RepoID: &repo, Class: signals.GitRefused, Outcome: signals.Refused,
			Detail: map[string]any{"reason": "not_found"}},
		{At: fixture.Now, EnterpriseID: acme, RepoID: &repo, PrincipalID: &alice, PrincipalKind: "user", Class: signals.LFSDownload,
			Outcome: signals.Allowed},
		{At: fixture.Now, EnterpriseID: other, Class: signals.GitAccess, Outcome: signals.Allowed},
	}); err != nil {
		t.Fatal(err)
	}

	gitOnly, both, auditOnly := &sink{}, &sink{}, &sink{}
	var srv []*httptest.Server
	for _, s := range []*sink{gitOnly, both, auditOnly} {
		ts := httptest.NewTLSServer(s)
		t.Cleanup(ts.Close)
		srv = append(srv, ts)
	}
	g := stream(t, su, "git", "https", srv[0].URL, true)
	b := stream(t, su, "both", "splunk_hec", srv[1].URL+"/services/collector", true)
	stream(t, su, "audit", "https", srv[2].URL, true)
	since := time.Now().Add(-time.Hour)
	for id, classes := range map[uuid.UUID][]string{g: {"git.access", "git.refused"}, b: {"audit", "lfs.download", "git.access"}} {
		if _, err := su.Exec(ctx, `UPDATE audit_streams SET classes = $2, signals_at = $3 WHERE id = $1`, id, classes, since); err != nil {
			t.Fatal(err)
		}
	}

	// Rows recorded under a minute ago wait.
	now := time.Now()
	w := auditlog.New(d.App, auditlog.Options{HTTP: srv[0].Client(), Now: func() time.Time { return now }, Secrets: streamKey, Signals: sig})
	if _, err := w.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	if len(gitOnly.lines) != 0 || len(both.lines) != 2 || len(auditOnly.lines) != 2 {
		t.Fatalf("too soon: git %v, both %v, audit %v", gitOnly.lines, both.lines, auditOnly.lines)
	}
	var delivered int64
	if err := su.QueryRow(ctx, `SELECT delivered_seq FROM audit_streams WHERE id = $1`, g).Scan(&delivered); err != nil || delivered != 2 {
		t.Fatalf("the git stream's audit place: %d %v", delivered, err)
	}

	now = time.Now().Add(2 * time.Minute)
	if n, err := w.Deliver(ctx); err != nil || n != 4 {
		t.Fatalf("deliver signals: %d %v", n, err)
	}
	if len(gitOnly.lines) != 2 || gitOnly.headers[0].Get("X-Hagane-Content") != "signals" || gitOnly.headers[0].Get("X-Hagane-Seq-Range") != "" {
		t.Fatalf("git stream %+v %v", gitOnly.lines, gitOnly.headers)
	}
	clone, refusal := gitOnly.lines[0], gitOnly.lines[1]
	if clone["class_uid"] != float64(6003) || clone["status"] != "Success" || clone["metadata"].(map[string]any)["log_name"] != "git.access" ||
		clone["actor"].(map[string]any)["user"].(map[string]any)["name"] != "alice" ||
		clone["resources"].([]any)[0].(map[string]any)["name"] != "acme/widgets" ||
		clone["src_endpoint"].(map[string]any)["ip"] != "203.0.113.9" ||
		clone["unmapped"].(map[string]any)["org"] != "acme" || clone["unmapped"].(map[string]any)["kind"] != "clone" {
		t.Fatalf("clone %+v", clone)
	}
	if refusal["status"] != "Failure" || refusal["status_detail"] != "not_found" || refusal["actor"] != nil {
		t.Fatalf("refusal %+v", refusal)
	}
	// Splunk: the audit records, then its two classes' signals.
	if len(both.lines) != 4 || both.lines[2]["sourcetype"] != "hagane:signal" ||
		both.lines[3]["event"].(map[string]any)["metadata"].(map[string]any)["log_name"] != "lfs.download" {
		t.Fatalf("both %+v", both.lines)
	}
	if len(auditOnly.lines) != 2 {
		t.Fatalf("audit stream got signals: %+v", auditOnly.lines)
	}
	// Delivered once.
	if n, err := w.Deliver(ctx); err != nil || n != 0 {
		t.Fatalf("deliver again: %d %v", n, err)
	}
}

// TestStreamsCarryFindings: security.finding sends each finding once, as
// raised, as an OCSF Detection Finding; credential.use goes as an OCSF
// Authentication.
func TestStreamsCarryFindings(t *testing.T) {
	d := seeded(t)
	su := d.Super
	sig, _ := signalstest.New(t)
	acme, alice := uuid.MustParse(fixture.EnterpriseAcme), uuid.MustParse(fixture.Alice)
	cred := uuid.New()
	if err := sig.Insert(ctx, []signals.Signal{
		{At: fixture.Now, EnterpriseID: acme, PrincipalID: &alice, PrincipalKind: "user", CredentialID: &cred,
			Class: signals.CredentialUse, Outcome: signals.Allowed, SourceIP: "203.0.113.9",
			Detail: map[string]any{"credential_kind": "token", "network": "203.0.113.0/24", "ua_family": "git/2"}},
	}); err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-time.Hour)
	if _, err := su.Exec(ctx, `INSERT INTO security_findings (enterprise_id, rule_id, severity, group_key, mode, principal_id,
		source_ip, first_at, last_at, count, evidence, response, raised_at)
		VALUES ($1, 'repo-fan-out', 'high', 'principal:' || $2::text, 'enforce', $2::uuid, '203.0.113.9', $3, $3, 51,
		'{"signals": [1, 2], "summary": {"repos": 51}}', 'froze_credential', $3),
		($1, 'new-network', 'medium', 'credential:x', 'notify', NULL, '', $4, $4, 1, '{}', 'notified', $4)`,
		acme, alice, since.Add(time.Minute), since.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	s := &sink{}
	ts := httptest.NewTLSServer(s)
	t.Cleanup(ts.Close)
	id := stream(t, su, "security", "https", ts.URL, true)
	if _, err := su.Exec(ctx, `UPDATE audit_streams SET classes = '{security.finding,credential.use}' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	// It starts on findings from when it began carrying them.
	if _, err := su.Exec(ctx, `UPDATE audit_streams SET signals_at = $2, findings_at = $2 WHERE id = $1`, id, since); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(2 * time.Minute)
	w := auditlog.New(d.App, auditlog.Options{HTTP: ts.Client(), Now: func() time.Time { return now }, Secrets: streamKey, Signals: sig})
	if n, err := w.Deliver(ctx); err != nil || n != 2 {
		t.Fatalf("deliver: %d %v", n, err)
	}
	if len(s.lines) != 2 || s.headers[0].Get("X-Hagane-Content") != "signals" || s.headers[1].Get("X-Hagane-Content") != "findings" {
		t.Fatalf("lines %+v, headers %v", s.lines, s.headers)
	}
	use, f := s.lines[0], s.lines[1]
	if use["class_uid"] != float64(3002) || use["activity_name"] != "Logon" || use["auth_protocol"] != "token" {
		t.Fatalf("sign-in %+v", use)
	}
	info := f["finding_info"].(map[string]any)
	if f["class_uid"] != float64(2004) || f["severity_id"] != float64(4) || info["title"] != "repo-fan-out" ||
		f["actor"].(map[string]any)["user"].(map[string]any)["name"] != "alice" || f["action"] != "froze_credential" ||
		f["unmapped"].(map[string]any)["summary"].(map[string]any)["repos"] != float64(51) {
		t.Fatalf("finding %+v", f)
	}
	if n, err := w.Deliver(ctx); err != nil || n != 0 {
		t.Fatalf("deliver again: %d %v", n, err)
	}
}
