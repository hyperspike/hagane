package auditlog

import (
	"strconv"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/signals"
)

// Signals go to streams shaped as OCSF 1.3 events (security-signals.md
// §2.6): API Activity (class 6003) for git access, refusals and downloads,
// a read in each case. What OCSF has no place for is under unmapped, as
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
