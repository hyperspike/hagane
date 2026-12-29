package ssf

import (
	"encoding/json"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store/db"
)

// Event types Hagane sends as a transmitter, besides those it acts on as
// a receiver (above).
const (
	RiskLevelChange = CAEP + "risk-level-change"
	StreamUpdated   = "https://schemas.openid.net/secevent/ssf/event-type/stream-updated"

	// DeliveryPoll is RFC 8936's delivery method.
	DeliveryPoll = "urn:ietf:rfc:8936"
)

// Supported are the event types a stream may ask for: what Hagane's own
// security events map to (eventFor). Verification is sent whenever a
// receiver asks for it, whatever its stream requested.
var Supported = []string{SessionRevoked, SessionsRevoked, CredentialChange, CredentialCompromise, RiskLevelChange,
	AccountDisabled, AccountEnabled}

// Delivered is what of requested a stream gets: those Hagane sends.
func Delivered(requested []string) []string {
	out := []string{}
	for _, e := range requested {
		if slices.Contains(Supported, e) && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// riskLevel is a finding's severity as CAEP's risk levels.
func riskLevel(severity string) string {
	switch severity {
	case "high", "critical":
		return "HIGH"
	case "medium":
		return "MEDIUM"
	}
	return "LOW"
}

var levelRank = map[string]int{"LOW": 1, "MEDIUM": 2, "HIGH": 3}

// Risk is what a stream knows of a person's risk (ssf_tx_risk, 00645):
// the level of each of their findings it has read and that is still open
// or confirmed, and the level it last told the receiver ("" for none).
type Risk struct {
	Findings map[string]string
	Told     string
}

// Level is the person's risk level: their findings' highest, LOW with
// none.
func (k Risk) Level() string {
	level := "LOW"
	for _, l := range k.Findings {
		if levelRank[l] > levelRank[level] {
			level = l
		}
	}
	return level
}

// Read takes a finding's record into k: raised, the finding is at its
// severity's level; confirmed, HIGH; dismissed or resolved, it is gone.
func (k *Risk) Read(r db.SSFTxBatchRow) {
	if r.FindingID == uuid.Nil {
		return
	}
	if k.Findings == nil {
		k.Findings = map[string]string{}
	}
	id := r.FindingID.String()
	switch r.Event {
	case "security.finding.raised":
		k.Findings[id] = riskLevel(r.Severity)
	case "security.finding.confirmed":
		k.Findings[id] = "HIGH"
	case "security.finding.dismissed", "security.finding.resolved":
		delete(k.Findings, id)
	}
}

// Change is CAEP risk-level-change's levels for body, now that k has read
// a record: ok false when the person's level is what the receiver was
// last told, so there is no change to send (nor, never told, when it is
// LOW: the receiver assumes nothing else). previous_level is the level
// told before; never told, it is omitted, which CAEP says is unknown.
func (k *Risk) Change(body map[string]any) bool {
	level := k.Level()
	if level == k.Told || (k.Told == "" && level == "LOW") {
		return false
	}
	body["current_level"] = level
	if k.Told != "" {
		body["previous_level"] = k.Told
	}
	k.Told = level
	return true
}

// credentialType is a credential's kind as CAEP's credential_type: a
// session isn't one (its events are session-revoked), and API tokens and
// SSH keys have no registered type, so they're named as Hagane's, which
// CAEP allows by agreement with the receiver.
func credentialType(kind string) string {
	switch kind {
	case "token":
		return "hagane-api-token"
	case "ssh_key":
		return "ssh-key"
	}
	return ""
}

// initiator is CAEP's initiating_entity for an audit record: the
// detector's (policy), a person's own (user), or an admin's.
func initiator(r db.SSFTxBatchRow) string {
	switch {
	case r.Operation == "detect":
		return "policy"
	case r.Event == "user.session.revoked" || r.Event == "user.sessions.revoked":
		return "user"
	}
	return "admin"
}

// eventFor is the SET event an audit record makes (docs/design/
// step-up-ssf-dbsc.md §2, Transmitting's table), and its claims; ok false for none.
// Only enterprise-wide events about a person (a user) make one.
func eventFor(r db.SSFTxBatchRow) (typ string, body map[string]any, ok bool) {
	if r.PrincipalID == uuid.Nil {
		return "", nil, false
	}
	var d map[string]any
	_ = json.Unmarshal(r.Detail, &d)
	_, credential := d["credential_id"].(string)
	body = map[string]any{"event_timestamp": r.At.Unix(), "initiating_entity": initiator(r)}
	credOf := func(change string) (string, map[string]any, bool) {
		if r.CredentialKind == "session" {
			return SessionRevoked, body, true
		}
		t := credentialType(r.CredentialKind)
		if t == "" {
			return "", nil, false
		}
		body["credential_type"], body["change_type"] = t, change
		return CredentialChange, body, true
	}
	switch r.Event {
	case "security.finding.raised", "security.finding.dismissed", "security.finding.resolved":
		// The levels are the person's, which the stream keeps (risk).
		body["principal"], body["risk_reason"] = "USER", r.Rule
		return RiskLevelChange, body, true
	case "security.finding.confirmed":
		if t := credentialType(r.CredentialKind); t != "" {
			// RISC credential-compromise has no initiating_entity.
			return CredentialCompromise, map[string]any{"credential_type": t, "event_timestamp": r.At.Unix(),
				"reason_admin": map[string]any{"en": "A security finding (" + r.Rule + ") about this credential was confirmed."}}, true
		}
		body["principal"], body["risk_reason"] = "USER", r.Rule
		return RiskLevelChange, body, true
	case "security.frozen":
		if r.InOrg {
			return "", nil, false // one org's freeze: the account is otherwise as it was
		}
		if credential || r.CredentialKind != "" {
			if r.Operation == "detect" && r.CredentialKind != "session" {
				if t := credentialType(r.CredentialKind); t != "" {
					return CredentialCompromise, map[string]any{"credential_type": t, "event_timestamp": r.At.Unix()}, true
				}
			}
			return credOf("revoke")
		}
		out := map[string]any{"event_timestamp": r.At.Unix()}
		if r.Operation == "detect" {
			out["reason"] = "hijacking"
		}
		return AccountDisabled, out, true
	case "security.unfrozen":
		if r.InOrg {
			return "", nil, false
		}
		if credential || r.CredentialKind != "" {
			if r.CredentialKind == "session" {
				return "", nil, false // a session thawed wasn't revoked
			}
			return credOf("update")
		}
		return AccountEnabled, map[string]any{"event_timestamp": r.At.Unix()}, true
	case "security.credential.revoked":
		return credOf("revoke")
	case "user.session.revoked":
		return SessionRevoked, body, true
	case "user.sessions.revoked":
		return SessionsRevoked, map[string]any{"event_timestamp": r.At.Unix()}, true
	}
	return "", nil, false
}

// subjectFor is a person as a SET's sub_id: Hagane's iss_sub (their id),
// with their address as an alias when the stream's owner turned
// include_email on and Hagane knows one.
func subjectFor(issuer string, id uuid.UUID, email string, includeEmail bool) map[string]any {
	s := map[string]any{"format": "iss_sub", "iss": issuer, "sub": id.String()}
	if email == "" || !includeEmail {
		return s
	}
	return map[string]any{"format": "aliases", "identifiers": []any{s, map[string]any{"format": "email", "email": email}}}
}
