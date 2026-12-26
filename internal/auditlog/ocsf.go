package auditlog

import (
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/signals"
)

// Signals go to streams shaped as OCSF 1.3 events (security-signals.md
// §2.6): API Activity (class 6003) for git access, refusals and downloads,
// a read in each case, and Authentication (3002) for credential.use and auth.grant. What OCSF has no place for is under unmapped, as
// the API's Signal detail.

const ocsfVersion = "1.3.0"

// Names resolves the ids in a batch of signals to logins and names.
type Names struct {
	Principals, Orgs, Repos map[uuid.UUID]string
}

func (n Names) of(m map[uuid.UUID]string, id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return m[*id]
}

// OCSF is g as an OCSF API Activity event, in enterprise (its slug).
func OCSF(g signals.Signal, enterprise string, n Names) map[string]any {
	status, statusID, severity := "Success", 1, 1
	switch g.Outcome {
	case signals.Refused:
		status, statusID, severity = "Failure", 2, 2
	case signals.Error:
		status, statusID, severity = "Failure", 2, 1
	}
	e := map[string]any{
		"class_uid": 6003, "class_name": "API Activity", "category_uid": 6, "category_name": "Application Activity",
		"activity_id": 2, "activity_name": "Read", "type_uid": 600302, "type_name": "API Activity: Read",
		"time": g.At.UnixMilli(), "severity_id": severity, "status": status, "status_id": statusID,
		"metadata": map[string]any{
			"version": ocsfVersion, "uid": strconv.FormatInt(g.ID, 10), "log_name": g.Class,
			"logged_time": g.RecordedAt.UnixMilli(),
			"product":     map[string]any{"name": "Hagane", "vendor_name": "Hagane"},
			"tenant_uid":  enterprise,
		},
		"api": map[string]any{"operation": g.Class, "service": map[string]any{"name": "hagane"}},
	}
	if g.Class == signals.CredentialUse || g.Class == signals.AuthGrant {
		// A sign-in from a new place (or the hour's first from one): OCSF
		// Authentication, a logon.
		delete(e, "api")
		for k, v := range map[string]any{"class_uid": 3002, "class_name": "Authentication", "category_uid": 3,
			"category_name": "Identity & Access Management", "activity_id": 1, "activity_name": "Logon", "type_uid": 300201,
			"type_name": "Authentication: Logon", "service": map[string]any{"name": "hagane"}} {
			e[k] = v
		}
		if k, ok := g.Detail["credential_kind"].(string); ok {
			e["auth_protocol"] = k
		}
		if g.Class == signals.AuthGrant {
			// RFC 7523's JWT bearer grant, of the WAG profile.
			e["auth_protocol"] = "wag"
		}
	}
	if g.SourceIP != "" {
		e["src_endpoint"] = map[string]any{"ip": g.SourceIP}
	}
	if g.UserAgent != "" {
		e["http_request"] = map[string]any{"user_agent": g.UserAgent}
	}
	actor := map[string]any{}
	if g.PrincipalID != nil {
		user := map[string]any{"uid": g.PrincipalID.String(), "name": n.of(n.Principals, g.PrincipalID), "type": g.PrincipalKind}
		actor["user"] = user
	}
	if g.OnBehalfOf != nil {
		actor["invoked_by"] = n.of(n.Principals, g.OnBehalfOf)
	}
	if g.CredentialID != nil {
		actor["session"] = map[string]any{"uid": g.CredentialID.String()}
	}
	if len(actor) > 0 {
		e["actor"] = actor
	}
	if g.RepoID != nil {
		e["resources"] = []map[string]any{{"uid": g.RepoID.String(), "name": n.of(n.Repos, g.RepoID), "type": "repository"}}
	}
	unmapped := map[string]any{"enterprise": enterprise}
	for k, v := range g.Detail {
		unmapped[k] = v
	}
	if g.OrgID != nil {
		unmapped["org"] = n.of(n.Orgs, g.OrgID)
	}
	if g.Run != "" {
		unmapped["run"] = g.Run
	}
	if g.Outcome == signals.Refused {
		if r, ok := g.Detail["reason"].(string); ok {
			e["status_detail"] = r
		}
	}
	e["unmapped"] = unmapped
	return e
}

// Finding is a security finding as a stream carries it.
type Finding struct {
	ID                                        uuid.UUID
	RaisedAt, FirstAt, LastAt                 time.Time
	Rule, Severity, Mode, State, Response     string
	GroupKey, Principal, PrincipalKind, Human string
	PrincipalID, CredentialID                 *uuid.UUID
	Org, Run, SourceIP                        string
	Count                                     int64
	Evidence                                  map[string]any
}

var ocsfSeverity = map[string]int{"low": 2, "medium": 3, "high": 4, "critical": 5}

// FindingOCSF is f as an OCSF Detection Finding (class 2004), created.
func FindingOCSF(f Finding, enterprise string) map[string]any {
	e := map[string]any{
		"class_uid": 2004, "class_name": "Detection Finding", "category_uid": 2, "category_name": "Findings",
		"activity_id": 1, "activity_name": "Create", "type_uid": 200401, "type_name": "Detection Finding: Create",
		"time": f.RaisedAt.UnixMilli(), "severity_id": ocsfSeverity[f.Severity], "severity": f.Severity,
		"status": "New", "status_id": 1,
		"metadata": map[string]any{
			"version": ocsfVersion, "uid": f.ID.String(), "log_name": "security.finding",
			"product":    map[string]any{"name": "Hagane", "vendor_name": "Hagane"},
			"tenant_uid": enterprise,
		},
		"finding_info": map[string]any{
			"uid": f.ID.String(), "title": f.Rule, "analytic": map[string]any{"uid": f.Rule, "name": f.Rule, "type_id": 1, "type": "Rule"},
			"first_seen_time": f.FirstAt.UnixMilli(), "last_seen_time": f.LastAt.UnixMilli(), "created_time": f.RaisedAt.UnixMilli(),
		},
		"count": f.Count,
	}
	if f.Mode == "enforce" {
		e["action"], e["action_id"] = f.Response, 99
	}
	if f.SourceIP != "" {
		e["src_endpoint"] = map[string]any{"ip": f.SourceIP}
	}
	if f.PrincipalID != nil {
		actor := map[string]any{"user": map[string]any{"uid": f.PrincipalID.String(), "name": f.Principal, "type": f.PrincipalKind}}
		if f.Human != "" {
			actor["invoked_by"] = f.Human
		}
		if f.CredentialID != nil {
			actor["session"] = map[string]any{"uid": f.CredentialID.String()}
		}
		e["actor"] = actor
	}
	unmapped := map[string]any{"enterprise": enterprise, "group": f.GroupKey, "mode": f.Mode, "state": f.State}
	if f.Org != "" {
		unmapped["org"] = f.Org
	}
	if f.Run != "" {
		unmapped["run"] = f.Run
	}
	if sigs, ok := f.Evidence["signals"]; ok {
		unmapped["signals"] = sigs
	}
	if sum, ok := f.Evidence["summary"]; ok {
		unmapped["summary"] = sum
	}
	e["unmapped"] = unmapped
	return e
}
