package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/detect"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Findings, rules, members' credentials and freezes (security-signals.md
// §5): an enterprise's security readers see all of its findings, an org's
// those whose every signal was in the org. The database checks the
// permission again; the handlers name things.

// --- findings ---

type findingNamer struct {
	principals map[uuid.UUID]db.SignalPrincipalsRow
	orgs       map[uuid.UUID]string
	repos      map[string]string // by id: a summary's repos, as owner/name
}

// summaryRepos are the repo ids a finding's summary names: the values a
// distinct or first_seen rule over repos counted.
func summaryRepos(summary map[string]any) []string {
	if summary["field"] != "repo" {
		return nil
	}
	var out []string
	if v, ok := summary["value"].(string); ok {
		out = append(out, v)
	}
	if vs, ok := summary["values"].([]any); ok {
		for _, v := range vs {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// nameRepos puts names for the repo ids in summary, where the reader may
// see them.
func (n findingNamer) nameRepos(summary map[string]any) {
	if len(n.repos) == 0 || summary["field"] != "repo" {
		return
	}
	name := func(v any) any {
		if s, ok := v.(string); ok && n.repos[s] != "" {
			return n.repos[s]
		}
		return v
	}
	for _, k := range []string{"value", "baseline"} {
		if v, ok := summary[k]; ok {
			summary[k] = name(v)
		}
	}
	if vs, ok := summary["values"].([]any); ok {
		named := make([]any, len(vs))
		for i, v := range vs {
			named[i] = name(v)
		}
		summary["values"] = named
	}
}

func findingNames(ctx context.Context, rows []db.SecurityFinding) (findingNamer, error) {
	n := findingNamer{principals: map[uuid.UUID]db.SignalPrincipalsRow{}, orgs: map[uuid.UUID]string{}, repos: map[string]string{}}
	if len(rows) == 0 {
		return n, nil
	}
	var ps, os, rs []uuid.UUID
	for _, f := range rows {
		_, summary := signalsFrom(f.Evidence)
		for _, v := range summaryRepos(summary) {
			if id, err := uuid.Parse(v); err == nil {
				rs = append(rs, id)
			}
		}
		for _, p := range []*uuid.UUID{f.PrincipalID, f.DecidedBy} {
			if p != nil {
				ps = append(ps, *p)
			}
		}
		if f.OrgID != nil {
			os = append(os, *f.OrgID)
		}
	}
	pr, err := q(ctx).SignalPrincipals(ctx, ps)
	if err != nil {
		return n, internalError(err)
	}
	for _, p := range pr {
		n.principals[p.ID] = p
	}
	or, err := q(ctx).SignalOrgs(ctx, os)
	if err != nil {
		return n, internalError(err)
	}
	for _, o := range or {
		n.orgs[o.ID] = o.Login
	}
	if len(rs) > 0 {
		rr, err := q(ctx).SignalRepos(ctx, rs)
		if err != nil {
			return n, internalError(err)
		}
		for _, r := range rr {
			n.repos[r.ID.String()] = r.FullName
		}
	}
	return n, nil
}

func (n findingNamer) toAPI(f db.SecurityFinding) api.SecurityFinding {
	sigs, summary := signalsFrom(f.Evidence)
	n.nameRepos(summary)
	out := api.SecurityFinding{Id: f.ID, Rule: f.RuleID, Severity: api.SecurityFindingSeverity(f.Severity), Group: f.GroupKey,
		Mode: api.SecurityFindingMode(f.Mode), Run: f.Run, SourceIp: f.SourceIp, FirstAt: f.FirstAt.UTC(), LastAt: f.LastAt.UTC(),
		Count: f.Count, Evidence: api.SecurityEvidence{Signals: sigs, Summary: summary}, Response: f.Response,
		State: api.SecurityFindingState(f.State), Note: f.Note}
	if r, ok := detect.Builtin(f.RuleID); ok {
		out.RuleName = r.Name
	}
	if f.PrincipalID != nil {
		p := n.principals[*f.PrincipalID]
		out.Actor, out.ActorKind = p.Login, p.Kind
	}
	if f.CredentialID != nil {
		out.CredentialId = f.CredentialID.String()
	} else if id, ok := strings.CutPrefix(f.GroupKey, "credential:"); ok {
		// An SSH key's: credential_id references credentials only.
		out.CredentialId = id
	}
	if f.OrgID != nil {
		out.Org = n.orgs[*f.OrgID]
	}
	if f.DecidedBy != nil {
		out.DecidedBy = n.principals[*f.DecidedBy].Login
	}
	if f.DecidedAt != nil {
		out.DecidedAt = f.DecidedAt.UTC()
	}
	return out
}

type findingFilter struct {
	state, rule, actor string
	cursor             api.CursorParam
	limit              api.LimitParam
}

func (s *Server) findingPage(ctx context.Context, eid uuid.UUID, oid *uuid.UUID, f findingFilter) (api.SecurityFindingPage, error) {
	page := api.SecurityFindingPage{Items: []api.SecurityFinding{}}
	lim := limitOr(f.limit)
	p := db.SecurityFindingsParams{OrgID: oid, State: f.state, Rule: f.rule, Lim: int32(lim + 1)} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if f.actor != "" {
		ids, err := q(ctx).SignalPrincipalByLogin(ctx, db.SignalPrincipalByLoginParams{EnterpriseID: eid, Login: f.actor})
		if err != nil {
			return page, internalError(err)
		}
		if len(ids) == 0 {
			return page, nil
		}
		p.PrincipalID = &ids[0]
	}
	at, id, err := findingCursor(f.cursor)
	if err != nil {
		return page, err
	}
	p.BeforeAt, p.BeforeID = at, id
	rows, err := q(ctx).SecurityFindings(ctx, p)
	if err != nil {
		return page, internalError(err)
	}
	page, err = s.pageOfFindings(ctx, rows, lim)
	if err != nil {
		return page, err
	}
	// Works-council mode: the evidence is shown when a finding is opened.
	on, err := perPerson(ctx, eid)
	if err != nil {
		return page, err
	}
	if !on {
		for i := range page.Items {
			withoutEvidence(&page.Items[i])
		}
	}
	return page, nil
}

// withoutEvidence leaves of a finding's evidence only how much there was.
func withoutEvidence(f *api.SecurityFinding) {
	f.Evidence = api.SecurityEvidence{Signals: []int64{}, Summary: map[string]any{"withheld": true}}
}

// openFinding is a finding for an owner opening it: in works-council
// mode, the read is audited (security.evidence.viewed).
func (s *Server) openFinding(ctx context.Context, eid uuid.UUID, oid *uuid.UUID, id uuid.UUID) (api.SecurityFinding, error) {
	f, err := s.finding(ctx, oid, id)
	if err != nil {
		return f, err
	}
	on, err := perPerson(ctx, eid)
	if err != nil {
		return f, err
	}
	if !on {
		st := stateFrom(ctx)
		st.wrote, st.resource = true, "security_finding:"+id.String()
		st.detail = map[string]any{"rule": f.Rule, "actor": f.Actor, "signals": len(f.Evidence.Signals)}
	}
	return f, nil
}

func findingCursor(c api.CursorParam) (*time.Time, *uuid.UUID, error) {
	after, err := cursorOr(string(c))
	if err != nil || after == "" {
		return nil, nil, err
	}
	a, b, ok := strings.Cut(after, "/")
	t, terr := time.Parse(time.RFC3339Nano, a)
	id, ierr := uuid.Parse(b)
	if !ok || terr != nil || ierr != nil {
		return nil, nil, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
	}
	return &t, &id, nil
}

func (s *Server) pageOfFindings(ctx context.Context, rows []db.SecurityFinding, lim int) (api.SecurityFindingPage, error) {
	page := api.SecurityFindingPage{Items: []api.SecurityFinding{}}
	if len(rows) > lim {
		last := rows[lim-1]
		page.NextCursor = encodeCursor(last.LastAt.UTC().Format(time.RFC3339Nano) + "/" + last.ID.String())
		rows = rows[:lim]
	}
	n, err := findingNames(ctx, rows)
	if err != nil {
		return page, err
	}
	for _, f := range rows {
		page.Items = append(page.Items, n.toAPI(f))
	}
	return page, nil
}

func (s *Server) finding(ctx context.Context, oid *uuid.UUID, id uuid.UUID) (api.SecurityFinding, error) {
	f, err := q(ctx).SecurityFinding(ctx, db.SecurityFindingParams{OrgID: oid, ID: id})
	if store.NotFound(err) {
		return api.SecurityFinding{}, problem(http.StatusNotFound, "not_found", "No such finding.")
	}
	if err != nil {
		return api.SecurityFinding{}, internalError(err)
	}
	n, err := findingNames(ctx, []db.SecurityFinding{f})
	if err != nil {
		return api.SecurityFinding{}, err
	}
	return n.toAPI(f), nil
}

// decideFinding moves a finding to next: dismissed (a false positive, which for
// a first_seen rule makes its value known), confirmed or resolved.
func (s *Server) decideFinding(ctx context.Context, oid *uuid.UUID, id uuid.UUID, next string, body *api.SecurityDecision) (api.SecurityFinding, error) {
	note := ""
	if body != nil {
		note = body.Note
	}
	if len(note) > 4096 {
		return api.SecurityFinding{}, problem(http.StatusBadRequest, "invalid_note", "A note is at most 4096 bytes.")
	}
	r, err := q(ctx).DecideFinding(ctx, db.DecideFindingParams{OrgID: oid, ID: id, State: next, Note: note, At: s.now()})
	if err != nil {
		return api.SecurityFinding{}, internalError(err)
	}
	switch r.Result {
	case "not_found":
		return api.SecurityFinding{}, problem(http.StatusNotFound, "not_found", "No such finding.")
	case "state":
		return api.SecurityFinding{}, problem(http.StatusConflict, "finding_state", "The finding is "+r.Was+" already.")
	}
	st := stateFrom(ctx)
	st.resource = "security_finding:" + id.String()
	st.detail = map[string]any{"rule": r.RuleID, "from": r.Was, "to": next}
	f, err := s.finding(ctx, oid, id)
	if err != nil {
		return f, err
	}
	if p := principalFrom(ctx); p != nil {
		if on, err := perPerson(ctx, uuid.MustParse(p.Enterprise)); err != nil {
			return f, err
		} else if !on {
			withoutEvidence(&f)
		}
	}
	return f, nil
}

func (s *Server) ListEnterpriseSecurityFindings(ctx context.Context, req api.ListEnterpriseSecurityFindingsRequestObject) (api.ListEnterpriseSecurityFindingsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	p := req.Params
	page, err := s.findingPage(ctx, eid, nil, findingFilter{state: string(p.State), rule: p.Rule, actor: p.Actor, cursor: p.Cursor, limit: p.Limit})
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseSecurityFindings200JSONResponse(page), nil
}

func (s *Server) GetEnterpriseSecurityFinding(ctx context.Context, req api.GetEnterpriseSecurityFindingRequestObject) (api.GetEnterpriseSecurityFindingResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	f, err := s.openFinding(ctx, eid, nil, req.FindingId)
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseSecurityFinding200JSONResponse(f), nil
}

func (s *Server) DismissEnterpriseSecurityFinding(ctx context.Context, req api.DismissEnterpriseSecurityFindingRequestObject) (api.DismissEnterpriseSecurityFindingResponseObject, error) {
	if _, err := enterpriseID(ctx, req.Enterprise); err != nil {
		return nil, err
	}
	f, err := s.decideFinding(ctx, nil, req.FindingId, "dismissed", req.Body)
	if err != nil {
		return nil, err
	}
	return api.DismissEnterpriseSecurityFinding200JSONResponse(f), nil
}

func (s *Server) ConfirmEnterpriseSecurityFinding(ctx context.Context, req api.ConfirmEnterpriseSecurityFindingRequestObject) (api.ConfirmEnterpriseSecurityFindingResponseObject, error) {
	if _, err := enterpriseID(ctx, req.Enterprise); err != nil {
		return nil, err
	}
	f, err := s.decideFinding(ctx, nil, req.FindingId, "confirmed", req.Body)
	if err != nil {
		return nil, err
	}
	return api.ConfirmEnterpriseSecurityFinding200JSONResponse(f), nil
}

func (s *Server) ResolveEnterpriseSecurityFinding(ctx context.Context, req api.ResolveEnterpriseSecurityFindingRequestObject) (api.ResolveEnterpriseSecurityFindingResponseObject, error) {
	if _, err := enterpriseID(ctx, req.Enterprise); err != nil {
		return nil, err
	}
	f, err := s.decideFinding(ctx, nil, req.FindingId, "resolved", req.Body)
	if err != nil {
		return nil, err
	}
	return api.ResolveEnterpriseSecurityFinding200JSONResponse(f), nil
}

func (s *Server) ListOrgSecurityFindings(ctx context.Context, req api.ListOrgSecurityFindingsRequestObject) (api.ListOrgSecurityFindingsResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	eid, err := q(ctx).OrgEnterprise(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	p := req.Params
	page, err := s.findingPage(ctx, eid, &oid, findingFilter{state: string(p.State), rule: p.Rule, actor: p.Actor, cursor: p.Cursor, limit: p.Limit})
	if err != nil {
		return nil, err
	}
	return api.ListOrgSecurityFindings200JSONResponse(page), nil
}

func (s *Server) GetOrgSecurityFinding(ctx context.Context, req api.GetOrgSecurityFindingRequestObject) (api.GetOrgSecurityFindingResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	eid, err := q(ctx).OrgEnterprise(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	f, err := s.openFinding(ctx, eid, &oid, req.FindingId)
	if err != nil {
		return nil, err
	}
	return api.GetOrgSecurityFinding200JSONResponse(f), nil
}

func (s *Server) DismissOrgSecurityFinding(ctx context.Context, req api.DismissOrgSecurityFindingRequestObject) (api.DismissOrgSecurityFindingResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	f, err := s.decideFinding(ctx, &oid, req.FindingId, "dismissed", req.Body)
	if err != nil {
		return nil, err
	}
	return api.DismissOrgSecurityFinding200JSONResponse(f), nil
}

func (s *Server) ConfirmOrgSecurityFinding(ctx context.Context, req api.ConfirmOrgSecurityFindingRequestObject) (api.ConfirmOrgSecurityFindingResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	f, err := s.decideFinding(ctx, &oid, req.FindingId, "confirmed", req.Body)
	if err != nil {
		return nil, err
	}
	return api.ConfirmOrgSecurityFinding200JSONResponse(f), nil
}

func (s *Server) ResolveOrgSecurityFinding(ctx context.Context, req api.ResolveOrgSecurityFindingRequestObject) (api.ResolveOrgSecurityFindingResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	f, err := s.decideFinding(ctx, &oid, req.FindingId, "resolved", req.Body)
	if err != nil {
		return nil, err
	}
	return api.ResolveOrgSecurityFinding200JSONResponse(f), nil
}

// --- members' credentials ---

// memberCredentialsOf is a member's credentials, as the enterprise's
// (oid nil) or an org's security readers see them, and the member's id.
func (s *Server) memberCredentialsOf(ctx context.Context, oid *uuid.UUID, login string) (api.MemberCredentialList, uuid.UUID, error) {
	rows, err := q(ctx).MemberCredentials(ctx, db.MemberCredentialsParams{OrgID: oid, Login: login})
	if err != nil {
		return api.MemberCredentialList{}, uuid.Nil, internalError(err)
	}
	if len(rows) == 0 || !rows[0].Found {
		return api.MemberCredentialList{}, uuid.Nil, problem(http.StatusNotFound, "not_found", "No such member.")
	}
	out := api.MemberCredentialList{Items: []api.MemberCredential{}}
	var pid uuid.UUID
	for _, r := range rows {
		if r.Kind == "member" {
			pid = r.ID
			out.Login, out.Frozen, out.FrozenReason, out.OrgFrozen = r.Name, isSet(r.FrozenAt), r.FrozenReason, r.OrgFrozen
			out.FrozenAt = when(r.FrozenAt)
			continue
		}
		out.Items = append(out.Items, api.MemberCredential{Id: r.ID, Kind: api.MemberCredentialKind(r.Kind), Name: r.Name,
			CreatedAt: r.CreatedAt.UTC(), LastUsedAt: when(r.LastUsedAt), ExpiresAt: when(r.ExpiresAt), Frozen: isSet(r.FrozenAt),
			FrozenAt: when(r.FrozenAt), FrozenReason: r.FrozenReason, OrgFrozen: r.OrgFrozen})
	}
	return out, pid, nil
}

// withUses adds each credential's last 30 days of use to l, as your own
// security page has them (getMySecuritySummary), when the enterprise's
// owners may see people's signals.
// With oid, the uses on that org's resources, which only SSH keys' name.
func (s *Server) withUses(ctx context.Context, eid, pid uuid.UUID, oid *uuid.UUID, l *api.MemberCredentialList) error {
	if s.sigStore == nil || pid == uuid.Nil {
		return nil
	}
	if on, err := perPerson(ctx, eid); err != nil || !on {
		return err
	}
	since := s.now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -(summaryDays - 1))
	var uses []signals.Use
	var err error
	if oid != nil {
		uses, err = s.sigStore.OrgUses(ctx, eid, pid, *oid, since, summaryDays)
	} else {
		uses, err = s.sigStore.Uses(ctx, eid, pid, since, summaryDays)
	}
	if err != nil {
		return internalError(err)
	}
	by := make(map[uuid.UUID][]int, len(uses))
	for _, u := range uses {
		by[u.CredentialID] = u.Hours
	}
	for i := range l.Items {
		h, ok := by[l.Items[i].Id]
		// On an org's page only an SSH key's use names the org: a
		// token's or session's line would say it was never used.
		if oid != nil && l.Items[i].Kind != api.MemberCredentialKindSshKey {
			continue
		}
		if !ok {
			h = make([]int, summaryDays)
		}
		l.Items[i].Hours = h
	}
	return nil
}

// isSet says whether a coalesced time is one.
func isSet(t time.Time) bool { return t.After(time.Unix(0, 0)) }

// when is a coalesced time, zero for none.
func when(t time.Time) time.Time {
	if !isSet(t) {
		return time.Time{}
	}
	return t.UTC()
}

func (s *Server) revokeMemberCredential(ctx context.Context, oid *uuid.UUID, login string, id uuid.UUID) error {
	r, err := q(ctx).RevokeMemberCredential(ctx, db.RevokeMemberCredentialParams{OrgID: oid, Login: login, ID: id, At: s.now()})
	if err != nil {
		return internalError(err)
	}
	if r.Result == "not_found" {
		return problem(http.StatusNotFound, "not_found", "The member has no such credential.")
	}
	st := stateFrom(ctx)
	st.resource = "credential:" + id.String()
	st.detail = map[string]any{"login": login, "kind": r.Kind}
	return nil
}

// setFrozen freezes or thaws a member (id nil) or one of their
// credentials, in the enterprise (oid nil) or an org.
func (s *Server) setFrozen(ctx context.Context, oid *uuid.UUID, login string, id *uuid.UUID, freeze bool, reason, state string) (api.FreezeResult, error) {
	if len(reason) > 1024 {
		return api.FreezeResult{}, problem(http.StatusBadRequest, "invalid_reason", "A reason is at most 1024 bytes.")
	}
	if state == "" {
		state = "resolved"
	}
	r, err := q(ctx).SetFrozen(ctx, db.SetFrozenParams{OrgID: oid, Login: login, CredentialID: id, Freezing: freeze, Reason: reason,
		State: state, At: s.now()})
	if err != nil {
		return api.FreezeResult{}, internalError(err)
	}
	switch r.Result {
	case "not_found":
		if id != nil {
			return api.FreezeResult{}, problem(http.StatusNotFound, "not_found", "The member has no such credential.")
		}
		return api.FreezeResult{}, problem(http.StatusNotFound, "not_found", "No such member.")
	case "unchanged":
		return api.FreezeResult{Changed: false}, nil
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + r.PrincipalID.String()
	st.detail = map[string]any{"login": login}
	if id != nil {
		st.detail["credential_id"] = id.String()
	}
	if reason != "" {
		st.detail["reason"] = reason
	}
	if r.FindingID != uuid.Nil {
		st.detail["finding_id"], st.detail["finding_state"] = r.FindingID.String(), state
	}
	return api.FreezeResult{Changed: true}, nil
}

func freezeReason(b *api.FreezeRequest) string {
	if b == nil {
		return ""
	}
	return b.Reason
}

func unfreezeState(b *api.UnfreezeRequest) string {
	if b == nil {
		return ""
	}
	return string(b.FindingState)
}

func (s *Server) ListEnterpriseMemberCredentials(ctx context.Context, req api.ListEnterpriseMemberCredentialsRequestObject) (api.ListEnterpriseMemberCredentialsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	l, pid, err := s.memberCredentialsOf(ctx, nil, req.Login)
	if err != nil {
		return nil, err
	}
	if err := s.withUses(ctx, eid, pid, nil, &l); err != nil {
		return nil, err
	}
	return api.ListEnterpriseMemberCredentials200JSONResponse(l), nil
}

func (s *Server) RevokeEnterpriseMemberCredential(ctx context.Context, req api.RevokeEnterpriseMemberCredentialRequestObject) (api.RevokeEnterpriseMemberCredentialResponseObject, error) {
	if _, err := enterpriseID(ctx, req.Enterprise); err != nil {
		return nil, err
	}
	if err := s.revokeMemberCredential(ctx, nil, req.Login, req.CredentialId); err != nil {
		return nil, err
	}
	return api.RevokeEnterpriseMemberCredential204Response{}, nil
}

func (s *Server) FreezeEnterpriseMemberCredential(ctx context.Context, req api.FreezeEnterpriseMemberCredentialRequestObject) (api.FreezeEnterpriseMemberCredentialResponseObject, error) {
	if _, err := enterpriseID(ctx, req.Enterprise); err != nil {
		return nil, err
	}
	id := req.CredentialId
	r, err := s.setFrozen(ctx, nil, req.Login, &id, true, freezeReason(req.Body), "")
	if err != nil {
		return nil, err
	}
	return api.FreezeEnterpriseMemberCredential200JSONResponse(r), nil
}

func (s *Server) UnfreezeEnterpriseMemberCredential(ctx context.Context, req api.UnfreezeEnterpriseMemberCredentialRequestObject) (api.UnfreezeEnterpriseMemberCredentialResponseObject, error) {
	if _, err := enterpriseID(ctx, req.Enterprise); err != nil {
		return nil, err
	}
	id := req.CredentialId
	r, err := s.setFrozen(ctx, nil, req.Login, &id, false, "", unfreezeState(req.Body))
	if err != nil {
		return nil, err
	}
	return api.UnfreezeEnterpriseMemberCredential200JSONResponse(r), nil
}

func (s *Server) FreezeEnterpriseMember(ctx context.Context, req api.FreezeEnterpriseMemberRequestObject) (api.FreezeEnterpriseMemberResponseObject, error) {
	if _, err := enterpriseID(ctx, req.Enterprise); err != nil {
		return nil, err
	}
	if p := principalFrom(ctx); p != nil && strings.EqualFold(p.Login, req.Login) {
		return nil, problem(http.StatusConflict, "self", "You can't freeze yourself.")
	}
	r, err := s.setFrozen(ctx, nil, req.Login, nil, true, freezeReason(req.Body), "")
	if err != nil {
		return nil, err
	}
	return api.FreezeEnterpriseMember200JSONResponse(r), nil
}

func (s *Server) UnfreezeEnterpriseMember(ctx context.Context, req api.UnfreezeEnterpriseMemberRequestObject) (api.UnfreezeEnterpriseMemberResponseObject, error) {
	if _, err := enterpriseID(ctx, req.Enterprise); err != nil {
		return nil, err
	}
	r, err := s.setFrozen(ctx, nil, req.Login, nil, false, "", unfreezeState(req.Body))
	if err != nil {
		return nil, err
	}
	return api.UnfreezeEnterpriseMember200JSONResponse(r), nil
}

func (s *Server) ListOrgMemberCredentials(ctx context.Context, req api.ListOrgMemberCredentialsRequestObject) (api.ListOrgMemberCredentialsResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	l, pid, err := s.memberCredentialsOf(ctx, &oid, req.Login)
	if err != nil {
		return nil, err
	}
	eid, err := q(ctx).OrgEnterprise(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	if err := s.withUses(ctx, eid, pid, &oid, &l); err != nil {
		return nil, err
	}
	return api.ListOrgMemberCredentials200JSONResponse(l), nil
}

func (s *Server) RevokeOrgMemberCredential(ctx context.Context, req api.RevokeOrgMemberCredentialRequestObject) (api.RevokeOrgMemberCredentialResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.revokeMemberCredential(ctx, &oid, req.Login, req.CredentialId); err != nil {
		return nil, err
	}
	return api.RevokeOrgMemberCredential204Response{}, nil
}

func (s *Server) FreezeOrgMemberCredential(ctx context.Context, req api.FreezeOrgMemberCredentialRequestObject) (api.FreezeOrgMemberCredentialResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	id := req.CredentialId
	r, err := s.setFrozen(ctx, &oid, req.Login, &id, true, freezeReason(req.Body), "")
	if err != nil {
		return nil, err
	}
	return api.FreezeOrgMemberCredential200JSONResponse(r), nil
}

func (s *Server) UnfreezeOrgMemberCredential(ctx context.Context, req api.UnfreezeOrgMemberCredentialRequestObject) (api.UnfreezeOrgMemberCredentialResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	id := req.CredentialId
	r, err := s.setFrozen(ctx, &oid, req.Login, &id, false, "", unfreezeState(req.Body))
	if err != nil {
		return nil, err
	}
	return api.UnfreezeOrgMemberCredential200JSONResponse(r), nil
}

func (s *Server) FreezeOrgMember(ctx context.Context, req api.FreezeOrgMemberRequestObject) (api.FreezeOrgMemberResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if p := principalFrom(ctx); p != nil && strings.EqualFold(p.Login, req.Login) {
		return nil, problem(http.StatusConflict, "self", "You can't freeze yourself.")
	}
	r, err := s.setFrozen(ctx, &oid, req.Login, nil, true, freezeReason(req.Body), "")
	if err != nil {
		return nil, err
	}
	return api.FreezeOrgMember200JSONResponse(r), nil
}

func (s *Server) UnfreezeOrgMember(ctx context.Context, req api.UnfreezeOrgMemberRequestObject) (api.UnfreezeOrgMemberResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	r, err := s.setFrozen(ctx, &oid, req.Login, nil, false, "", unfreezeState(req.Body))
	if err != nil {
		return nil, err
	}
	return api.UnfreezeOrgMember200JSONResponse(r), nil
}

// --- yours ---

func (s *Server) GetMySecurity(ctx context.Context, _ api.GetMySecurityRequestObject) (api.GetMySecurityResponseObject, error) {
	fr, err := q(ctx).MyFreezes(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	ns, err := q(ctx).MySecurityNotices(ctx, 100)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.MySecurity{Freezes: []api.MyFreeze{}, Notices: []api.SecurityNotice{}}
	for _, f := range fr {
		m := api.MyFreeze{Org: f.Scope, FrozenAt: f.FrozenAt.UTC(), Reason: f.Reason, Appealed: f.Appealed}
		if f.CredentialID != uuid.Nil {
			m.CredentialId = f.CredentialID.String()
		}
		out.Freezes = append(out.Freezes, m)
	}
	out.Frozen = len(out.Freezes) > 0
	for _, n := range ns {
		a := api.SecurityNotice{Id: n.ID, Reason: api.SecurityNoticeReason(n.Reason), At: n.At.UTC(), Read: isSet(n.ReadAt), Rule: n.RuleID,
			Severity: n.Severity, AppealFrom: n.AppealLogin, AppealMessage: n.AppealMessage,
			PasskeyEvent: api.SecurityNoticePasskeyEvent(n.PasskeyEvent), Actor: n.ActorLogin}
		if n.FindingID != uuid.Nil {
			a.FindingId = n.FindingID.String()
		}
		if n.ImpersonationID != uuid.Nil {
			a.Impersonation.Id, a.Impersonation.By, a.Impersonation.Mode = n.ImpersonationID, n.ImpersonatorLogin, api.ImpersonationMode(n.ImpersonationMode)
			a.Impersonation.Reason, a.Impersonation.EndsAt = n.ImpersonationReason, n.ImpersonationEndsAt.UTC()
		}
		if n.PasskeyCheckID != uuid.Nil {
			a.PasskeyCheckId = n.PasskeyCheckID.String()
		}
		out.Notices = append(out.Notices, a)
	}
	return api.GetMySecurity200JSONResponse(out), nil
}

func (s *Server) ListMySecurityFindings(ctx context.Context, req api.ListMySecurityFindingsRequestObject) (api.ListMySecurityFindingsResponseObject, error) {
	lim := limitOr(req.Params.Limit)
	at, id, err := findingCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).MySecurityFindings(ctx, db.MySecurityFindingsParams{BeforeAt: at, BeforeID: id, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page, err := s.pageOfFindings(ctx, rows, lim)
	if err != nil {
		return nil, err
	}
	return api.ListMySecurityFindings200JSONResponse(page), nil
}

func (s *Server) CreateSecurityAppeal(ctx context.Context, req api.CreateSecurityAppealRequestObject) (api.CreateSecurityAppealResponseObject, error) {
	msg := ""
	if req.Body != nil {
		msg = strings.TrimSpace(req.Body.Message)
	}
	if msg == "" || len(msg) > 4096 {
		return nil, problem(http.StatusBadRequest, "invalid_message", "An appeal says why, in at most 4096 bytes.")
	}
	r, err := q(ctx).SecurityAppeal(ctx, db.SecurityAppealParams{Message: msg, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch r.Result {
	case "not_frozen":
		return nil, problem(http.StatusConflict, "not_frozen", "Nothing of yours is frozen.")
	case "appealed":
		return nil, problem(http.StatusConflict, "appealed", "You've appealed this freeze already; the enterprise's owners have been told.")
	}
	st := stateFrom(ctx)
	st.resource = "security_appeal:" + r.AppealID.String()
	return api.CreateSecurityAppeal204Response{}, nil
}
