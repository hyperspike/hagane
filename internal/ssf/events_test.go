package ssf

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store/db"
)

func TestEventFor(t *testing.T) {
	t.Parallel()
	p := uuid.New()
	at := time.Unix(1_800_000_000, 0)
	row := func(event, op, cred string, detail string, inOrg bool) db.SSFTxBatchRow {
		return db.SSFTxBatchRow{Event: event, Operation: op, CredentialKind: cred, Detail: []byte(detail), InOrg: inOrg,
			PrincipalID: p, At: at, Severity: "high", Rule: "impossible-travel"}
	}
	for _, c := range []struct {
		name string
		r    db.SSFTxBatchRow
		want string // "" for none
		key  string // a claim the body must have
		val  any
	}{
		{"finding raised", row("security.finding.raised", "detect", "", `{}`, false), RiskLevelChange, "risk_reason", "impossible-travel"},
		{"finding confirmed, a token's", row("security.finding.confirmed", "confirmEnterpriseSecurityFinding", "token", `{}`, false), CredentialCompromise, "credential_type", "hagane-api-token"},
		{"finding confirmed, a session's", row("security.finding.confirmed", "confirmEnterpriseSecurityFinding", "session", `{}`, false), RiskLevelChange, "principal", "USER"},
		{"finding dismissed", row("security.finding.dismissed", "dismissOrgSecurityFinding", "", `{}`, false), RiskLevelChange, "risk_reason", "impossible-travel"},
		{"person frozen by the detector", row("security.frozen", "detect", "", `{}`, false), AccountDisabled, "reason", "hijacking"},
		{"person frozen by an owner", row("security.frozen", "freezeEnterpriseMember", "", `{"login":"alice"}`, false), AccountDisabled, "event_timestamp", at.Unix()},
		{"person frozen in one org", row("security.frozen", "freezeOrgMember", "", `{}`, true), "", "", nil},
		{"person thawed", row("security.unfrozen", "unfreezeEnterpriseMember", "", `{}`, false), AccountEnabled, "", nil},
		{"session frozen", row("security.frozen", "freezeEnterpriseMemberCredential", "session", `{"credential_id":"x"}`, false), SessionRevoked, "initiating_entity", "admin"},
		{"token frozen by an owner", row("security.frozen", "freezeEnterpriseMemberCredential", "token", `{"credential_id":"x"}`, false), CredentialChange, "change_type", "revoke"},
		{"token frozen by the detector", row("security.frozen", "detect", "token", `{}`, false), CredentialCompromise, "credential_type", "hagane-api-token"},
		{"ssh key thawed", row("security.unfrozen", "unfreezeEnterpriseMemberCredential", "ssh_key", `{"credential_id":"x"}`, false), CredentialChange, "change_type", "update"},
		{"session thawed", row("security.unfrozen", "unfreezeEnterpriseMemberCredential", "session", `{"credential_id":"x"}`, false), "", "", nil},
		{"credential revoked", row("security.credential.revoked", "revokeEnterpriseMemberCredential", "token", `{}`, false), CredentialChange, "credential_type", "hagane-api-token"},
		{"session revoked", row("user.session.revoked", "revokeUserSession", "", `{}`, false), SessionRevoked, "initiating_entity", "user"},
		{"sessions revoked", row("user.sessions.revoked", "revokeOtherUserSessions", "", `{}`, false), SessionsRevoked, "", nil},
		{"anything else", row("repo.created", "createRepository", "", `{}`, false), "", "", nil},
	} {
		typ, body, ok := eventFor(c.r)
		if typ != c.want || ok != (c.want != "") {
			t.Errorf("%s: %q %v, want %q", c.name, typ, ok, c.want)
			continue
		}
		if c.key != "" && body[c.key] != c.val {
			t.Errorf("%s: %s is %v, want %v (%v)", c.name, c.key, body[c.key], c.val, body)
		}
	}
	// Nobody (not a user of the enterprise): no event.
	r := row("security.frozen", "detect", "", `{}`, false)
	r.PrincipalID = uuid.Nil
	if _, _, ok := eventFor(r); ok {
		t.Error("an event about nobody")
	}
	if s := subjectFor("https://h.example", p, "", true); s["format"] != "iss_sub" || s["sub"] != p.String() {
		t.Errorf("subject %v", s)
	}
	// The address is an alias only when the stream's owner turned it on.
	if s := subjectFor("https://h.example", p, "a@h.example", false); s["format"] != "iss_sub" || s["email"] != nil {
		t.Errorf("subject without email %v", s)
	}
	s := subjectFor("https://h.example", p, "a@h.example", true)
	if ids, _ := s["identifiers"].([]any); s["format"] != "aliases" || len(ids) != 2 || ids[1].(map[string]any)["email"] != "a@h.example" {
		t.Errorf("subject with email %v", s)
	}
	if got := Delivered([]string{SessionRevoked, "https://x.example/e", SessionRevoked}); len(got) != 1 {
		t.Errorf("delivered %v", got)
	}
}

// A person's risk level is their open findings' highest; a change is sent
// only when it is not what the receiver was last told.
func TestRiskLevels(t *testing.T) {
	t.Parallel()
	f1, f2 := uuid.New(), uuid.New()
	rec := func(event string, f uuid.UUID, sev string) db.SSFTxBatchRow {
		return db.SSFTxBatchRow{Event: event, FindingID: f, Severity: sev}
	}
	var k Risk
	step := func(r db.SSFTxBatchRow) map[string]any {
		t.Helper()
		k.Read(r)
		body := map[string]any{}
		if !k.Change(body) {
			return nil
		}
		return body
	}
	same := func(got map[string]any, cur, prev string) bool {
		if cur == "" {
			return got == nil
		}
		p, has := got["previous_level"]
		return got != nil && got["current_level"] == cur && ((prev == "" && !has) || p == prev)
	}
	for i, c := range []struct {
		r         db.SSFTxBatchRow
		cur, prev string // "" cur: nothing sent
	}{
		// A low finding, never told: LOW is no news.
		{rec("security.finding.raised", f1, "low"), "", ""},
		// Medium: MEDIUM, and the previous level is unknown.
		{rec("security.finding.raised", f2, "medium"), "MEDIUM", ""},
		// Confirmed, the medium one is HIGH.
		{rec("security.finding.confirmed", f2, "medium"), "HIGH", "MEDIUM"},
		// Confirmed again (or another confirmed at HIGH): no change.
		{rec("security.finding.confirmed", f2, "medium"), "", ""},
		// The low one dismissed: still HIGH.
		{rec("security.finding.dismissed", f1, "low"), "", ""},
		// The high one resolved: LOW, from HIGH.
		{rec("security.finding.resolved", f2, "medium"), "LOW", "HIGH"},
		// A finding the stream never read dismissed: no change.
		{rec("security.finding.dismissed", uuid.New(), "high"), "", ""},
	} {
		if got := step(c.r); !same(got, c.cur, c.prev) {
			t.Fatalf("step %d (%s): %v, want %q from %q", i, c.r.Event, got, c.cur, c.prev)
		}
	}
	// A high finding confirmed: raised at HIGH, confirming it is no change.
	k = Risk{}
	if got := step(rec("security.finding.raised", f1, "high")); !same(got, "HIGH", "") {
		t.Fatalf("raised high: %v", got)
	}
	if got := step(rec("security.finding.confirmed", f1, "high")); got != nil {
		t.Fatalf("confirmed high: %v, want nothing", got)
	}
}
