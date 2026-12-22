package portal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
	"github.com/hyperspike/hagane/internal/codeboard/search"
	"github.com/hyperspike/hagane/internal/codeboard/secrets"
)

// excerptChars is how much of a memory a card formats, and
// conflictExcerptChars how much of each side of a conflict.
const (
	excerptChars         = 400
	conflictExcerptChars = 300
)

// attributionOut is the public part of an attribution (Public drops
// credential and correlation identifiers).
func attributionOut(a memory.Attribution) apigen.Attribution {
	a = a.Public()
	out := apigen.Attribution{Summary: a.Summary(), Channel: a.Channel, AuthMethod: a.AuthMethod, ClientName: a.ClientName,
		ClientVersion: a.ClientVersion, ApplicationName: a.ApplicationName, Tool: a.Tool, ProtocolVersion: a.ProtocolVersion,
		ServerVersion: a.ServerVersion, Agent: a.Agent}
	if a.ClientName != "" {
		out.ClientNameLabel = a.ClientNameLabel()
	}
	return out
}

// --- session and account ------------------------------------------------------

func (s *apiServer) GetSession(ctx context.Context, _ apigen.GetSessionRequestObject) (apigen.GetSessionResponseObject, error) {
	c := callerFrom(ctx)
	out := apigen.GetSession200JSONResponse{
		Principal:     apigen.PrincipalInfo{Id: c.p.ID, Kind: apigen.PrincipalInfoKind(c.p.Kind), DisplayName: c.p.DisplayName},
		AuthMethod:    apigen.Session,
		BasePath:      s.p.base,
		ServerVersion: s.p.o.ServerVersion,
	}
	if c.bearer {
		out.AuthMethod = apigen.Bearer
		if c.p.OrgID != uuid.Nil {
			if orgs, err := s.p.myOrgs(ctx, c.p.ID); err == nil {
				for _, o := range orgs {
					if o.ID == c.p.OrgID {
						info := orgInfo(o)
						out.Organization = info
					}
				}
			}
		}
		return out, nil
	}
	out.Csrf, out.SignInMethod = c.sess.CSRF, c.sess.Method
	orgs, err := s.p.myOrgs(ctx, c.p.ID)
	if err != nil {
		return nil, err
	}
	out.Organizations = []apigen.OrganizationInfo{}
	for _, o := range orgs {
		info := orgInfo(o)
		out.Organizations = append(out.Organizations, info)
		if o.ID == c.p.OrgID {
			out.Organization = info
		}
	}
	return out, nil
}

func orgInfo(o Org) apigen.OrganizationInfo {
	return apigen.OrganizationInfo{Id: o.ID, Path: o.Path, Name: o.Name, Status: apigen.OrganizationInfoStatus(o.Status), Handle: o.Handle}
}

func (s *apiServer) SwitchOrganization(ctx context.Context, req apigen.SwitchOrganizationRequestObject) (apigen.SwitchOrganizationResponseObject, error) {
	c := callerFrom(ctx)
	if c.bearer {
		return nil, apiErr(http.StatusBadRequest, apigen.ErrorErrorInvalid, "A token acts in its own organization; sign in to the portal to switch.")
	}
	if req.Body == nil || req.Body.Organization == "" {
		return nil, apiErr(http.StatusBadRequest, apigen.ErrorErrorInvalid, "organization is required")
	}
	o, err := s.p.switchOrg(ctx, c.sess, req.Body.Organization)
	if err != nil {
		return nil, err
	}
	c.p.OrgID, c.sess.OrgID = o.ID, o.ID
	res, err := s.GetSession(context.WithValue(ctx, callerKey{}, c), apigen.GetSessionRequestObject{})
	if err != nil {
		return nil, err
	}
	return apigen.SwitchOrganization200JSONResponse(res.(apigen.GetSession200JSONResponse)), nil
}

func (s *apiServer) GetAccount(ctx context.Context, _ apigen.GetAccountRequestObject) (apigen.GetAccountResponseObject, error) {
	c := callerFrom(ctx)
	ids, err := s.p.o.Identities.List(ctx, c.p.ID)
	if err != nil {
		return nil, err
	}
	out := apigen.GetAccount200JSONResponse{Identities: []apigen.LinkedIdentity{}, Providers: []apigen.Provider{}, Kind: c.p.Kind, SignInMethod: c.sess.Method}
	for _, id := range ids {
		out.Identities = append(out.Identities, apigen.LinkedIdentity{Issuer: id.Issuer, Subject: id.Subject, LinkedAt: id.LinkedAt})
	}
	if s.p.o.SSO != nil && s.p.o.SSO.Ready() == nil && !c.bearer {
		for _, pv := range s.p.o.SSO.Providers() {
			out.Providers = append(out.Providers, apigen.Provider{Id: pv.ID, DisplayName: pv.DisplayName})
		}
	}
	return out, nil
}

// --- conversions ----------------------------------------------------------------

func scopeOut(sc memory.Scope) apigen.Scope {
	out := apigen.Scope{Id: sc.ID, Level: sc.Level, Slug: sc.Slug, Name: sc.Name, Depth: sc.Depth, Path: sc.Path}
	if sc.ParentID != nil {
		out.ParentId = *sc.ParentID
	}
	return out
}

func scopesOut(ss []memory.Scope) []apigen.Scope {
	out := make([]apigen.Scope, 0, len(ss))
	for _, sc := range ss {
		out = append(out, scopeOut(sc))
	}
	return out
}

func (p *Portal) card(m memory.SearchResult, names map[uuid.UUID]string) apigen.MemoryCard {
	c := apigen.MemoryCard{Id: m.ID, OriginScope: m.OriginScope, Inherited: m.Inherited, Kind: string(m.Kind), Status: string(m.Status),
		Trust: apigen.MemoryCardTrust(m.Trust), Revision: m.Revision, Title: m.Title, Excerpt: p.render.Excerpt(m.Content, excerptChars),
		Source: p.render.Link(m.SourceURI), CreatedBy: m.CreatedBy, CreatedByName: names[m.CreatedBy], UpdatedAt: m.UpdatedAt}
	if m.ApprovedBy != nil {
		c.ApprovedByName = names[*m.ApprovedBy]
	}
	if m.ApprovedAt != nil {
		c.ApprovedAt = *m.ApprovedAt
	}
	return c
}

func memRef(id uuid.UUID, title, scope string, status memory.Status, trust memory.Trust) apigen.MemoryRef {
	return apigen.MemoryRef{Id: id, Title: title, OriginScope: scope, Status: string(status), Trust: string(trust)}
}

func refOfResult(m memory.SearchResult) apigen.MemoryRef {
	return memRef(m.ID, m.Title, m.OriginScope, m.Status, m.Trust)
}

func refOfMemory(m memory.Memory) apigen.MemoryRef {
	return memRef(m.ID, m.Title, m.OriginScope, m.Status, m.Trust)
}

func kindsOut() []string {
	out := make([]string, len(memory.Kinds))
	for i, k := range memory.Kinds {
		out[i] = string(k)
	}
	return out
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func parseDate(s string, endOfDay bool) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}
	}
	if endOfDay {
		t = t.Add(24 * time.Hour)
	}
	return t
}

func count(n int, truncated bool) string {
	if truncated {
		return itoa(n) + "+"
	}
	return itoa(n)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for ; n > 0; n /= 10 {
		i--
		b[i] = byte('0' + n%10)
	}
	return string(b[i:])
}

// --- scopes ------------------------------------------------------------------------

// ListScopes lists the scopes the viewer can browse into: those with a
// membership and the descendants of cascading grants. Ancestors readable
// only by inheritance are not listed, and a scope the viewer cannot read is
// not revealed, including its name.
func (s *apiServer) ListScopes(ctx context.Context, _ apigen.ListScopesRequestObject) (apigen.ListScopesResponseObject, error) {
	scopes, err := s.p.o.Memory.BrowsableScopes(ctx, principal(ctx))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(scopes, func(a, b memory.Scope) int { return strings.Compare(a.Path, b.Path) })
	base := 0
	for i, sc := range scopes {
		if i == 0 || sc.Depth < base {
			base = sc.Depth
		}
	}
	out := apigen.ListScopes200JSONResponse{Scopes: []apigen.ScopeTreeItem{}}
	for _, sc := range scopes {
		o := scopeOut(sc)
		out.Scopes = append(out.Scopes, apigen.ScopeTreeItem{Id: o.Id, ParentId: o.ParentId, Level: o.Level, Slug: o.Slug, Name: o.Name,
			Depth: o.Depth, Path: o.Path, Indent: min(sc.Depth-base, 8)})
	}
	return out, nil
}

func (s *apiServer) GetScopePage(ctx context.Context, rq apigen.GetScopePageRequestObject) (apigen.GetScopePageResponseObject, error) {
	pr, q := principal(ctx), rq.Params
	bf := memory.BrowseFilter{Since: parseDate(q.Since, false), Until: parseDate(q.Until, true), Limit: memory.MaxLimit}
	if q.Kind != "" {
		bf.Kinds = []string{q.Kind}
	}
	if q.Trust != "" {
		bf.Trusts = []string{q.Trust}
	}
	if q.Status != "" {
		bf.Statuses = []string{q.Status}
	}
	pg, err := s.p.o.Memory.ScopePage(ctx, pr, q.Scope, bf)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, m := range pg.Own {
		ids = append(ids, m.CreatedBy)
	}
	for _, g := range pg.Inherited {
		for _, m := range g.Memories {
			ids = append(ids, m.CreatedBy)
		}
	}
	for _, m := range pg.Referenced {
		ids = append(ids, m.CreatedBy)
	}
	names := s.p.o.Memory.DisplayNames(ctx, pr, ids)
	out := apigen.GetScopePage200JSONResponse{Scope: scopeOut(pg.Scope), Role: string(pg.Role), Ancestors: scopesOut(pg.Ancestors),
		Own: []apigen.MemoryCard{}, Inherited: []apigen.InheritedGroup{}, Overrides: []apigen.Override{},
		CanReview: pg.Role.AtLeast(memory.RoleMaintainer), CanWrite: pg.Role.AtLeast(memory.RoleWriter), Kinds: kindsOut(), Limit: memory.MaxLimit}
	for _, m := range pg.Own {
		out.Own = append(out.Own, s.p.card(m, names))
	}
	// Overrides come from the service (they do not depend on which memories
	// the filters list): an inherited memory is collapsed whenever an
	// approved memory in a lower scope overrides it.
	hidden := map[uuid.UUID]bool{}
	for overridden, by := range pg.Overridden {
		m, ok1 := pg.Referenced[overridden]
		o, ok2 := pg.Referenced[by[0]]
		if !ok1 || !ok2 {
			continue
		}
		hidden[overridden] = true
		out.Overrides = append(out.Overrides, apigen.Override{Overridden: s.p.card(m, names), By: s.p.card(o, names)})
	}
	slices.SortFunc(out.Overrides, func(a, b apigen.Override) int { return strings.Compare(a.Overridden.Title, b.Overridden.Title) })
	shown := 0
	for _, g := range pg.Inherited {
		grp := apigen.InheritedGroup{Scope: scopeOut(g.Scope), Memories: []apigen.MemoryCard{}}
		for _, m := range g.Memories {
			if hidden[m.ID] && !q.Overridden {
				out.Hidden++
				continue
			}
			grp.Memories = append(grp.Memories, s.p.card(m, names))
		}
		shown += len(grp.Memories)
		if len(grp.Memories) > 0 {
			out.Inherited = append(out.Inherited, grp)
		}
	}
	out.OwnCount = count(len(pg.Own), pg.OwnTruncated)
	out.InheritedCount = count(shown, pg.InheritedTruncated)
	return out, nil
}

func (s *apiServer) ListMembers(ctx context.Context, rq apigen.ListMembersRequestObject) (apigen.ListMembersResponseObject, error) {
	pr := principal(ctx)
	ms, err := s.p.o.Memory.ListMembers(ctx, pr, rq.Params.Scope)
	if err != nil {
		return nil, err
	}
	_, sc, err := s.p.o.Memory.EffectiveRoleOn(ctx, pr, rq.Params.Scope)
	if err != nil {
		return nil, err
	}
	out := apigen.ListMembers200JSONResponse{Scope: scopeOut(sc), Members: []apigen.Member{}}
	for _, m := range ms {
		out.Members = append(out.Members, apigen.Member{PrincipalId: m.PrincipalID, DisplayName: m.DisplayName, Role: string(m.Role),
			Cascade: m.Cascade, Source: m.Source, UpdatedAt: m.UpdatedAt})
	}
	return out, nil
}

func (s *apiServer) GetAuditLog(ctx context.Context, rq apigen.GetAuditLogRequestObject) (apigen.GetAuditLogResponseObject, error) {
	pr, q := principal(ctx), rq.Params
	f := memory.AuditFilter{Actor: q.Actor, Client: q.Client, Action: q.Action, Outcome: q.Outcome, Target: q.Target}
	for _, d := range []struct {
		s   string
		dst **time.Time
		end bool
	}{{q.Since, &f.Since, false}, {q.Until, &f.Until, true}} {
		if d.s != "" {
			t := parseDate(d.s, d.end)
			if t.IsZero() {
				return nil, &memory.ValidationError{Msg: "Dates must use YYYY-MM-DD"}
			}
			*d.dst = &t
		}
	}
	rows, err := s.p.o.Memory.FilteredAuditLog(ctx, pr, q.Scope, memory.MaxLimit, f)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, e := range rows {
		if e.ActorID != nil {
			ids = append(ids, *e.ActorID)
		}
	}
	names := s.p.o.Memory.DisplayNames(ctx, pr, ids)
	out := apigen.GetAuditLog200JSONResponse{Scope: q.Scope, Rows: []apigen.AuditRow{}, Limit: memory.MaxLimit}
	for _, e := range rows {
		b, _ := json.Marshal(e.Details["attribution"])
		var a memory.Attribution
		_ = json.Unmarshal(b, &a)
		detail, _ := json.MarshalIndent(e.Details, "", "  ")
		row := apigen.AuditRow{Id: e.ID, OccurredAt: e.OccurredAt, Action: e.Action, TargetType: e.TargetType, TargetId: e.TargetID,
			Outcome: e.Outcome, RequestId: e.RequestID, Client: a.Summary(), Detail: string(detail)}
		if e.ActorID != nil {
			row.ActorId, row.ActorName = *e.ActorID, names[*e.ActorID]
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// --- search --------------------------------------------------------------------------

func (s *apiServer) SearchMemories(ctx context.Context, rq apigen.SearchMemoriesRequestObject) (apigen.SearchMemoriesResponseObject, error) {
	pr, q := principal(ctx), rq.Params
	out := apigen.SearchMemories200JSONResponse{Scope: q.Scope, Query: strings.TrimSpace(q.Q), Mode: string(q.Mode),
		Results: []apigen.SearchHit{}, Kinds: kindsOut()}
	if out.Scope == "" {
		scopes, err := s.p.o.Memory.BrowsableScopes(ctx, pr)
		if err != nil {
			return nil, err
		}
		if len(scopes) == 0 {
			return out, nil
		}
		slices.SortFunc(scopes, func(a, b memory.Scope) int { return b.Depth - a.Depth })
		out.Scope = scopes[0].Path
	}
	in := search.Input{Scope: out.Scope, Query: out.Query, Limit: 30, IncludeOverridden: q.Overridden, IncludeSuperseded: q.Superseded}
	switch q.Mode {
	case "fulltext":
		in.Mode = search.ModeFullText
	case "vector":
		in.Mode = search.ModeVector
	default:
		out.Mode = "hybrid"
	}
	if out.Query == "" {
		return out, nil
	}
	if q.Kind != "" {
		in.Kinds = []string{q.Kind}
	}
	resp, err := s.p.o.Search.Search(ctx, pr, in)
	if err != nil {
		return nil, err
	}
	out.Ran = true
	m := resp.Meta
	out.Meta = apigen.SearchMeta{Mode: m.Mode, Retrievers: nonNil(m.Retrievers), VectorStatus: m.Vector.Status, VectorMessage: m.Vector.Message,
		PendingEmbeddings: m.Vector.PendingEmbeddings, OverridesInEffect: m.OverridesInEffect, ScoreNote: m.ScoreNote}
	var ids []uuid.UUID
	for _, x := range resp.Results {
		ids = append(ids, x.CreatedBy)
		if x.ApprovedBy != nil {
			ids = append(ids, *x.ApprovedBy)
		}
	}
	names := s.p.o.Memory.DisplayNames(ctx, pr, ids)
	for i, x := range resp.Results {
		c := s.p.card(memory.SearchResult{ID: x.ID, OriginScope: x.OriginScope, Inherited: x.Inherited, Kind: x.Kind, Status: x.Status,
			Trust: x.Trust, Revision: x.Revision, Title: x.Title, Content: x.Content, SourceURI: x.SourceURI, CreatedBy: x.CreatedBy,
			UpdatedAt: x.UpdatedAt, ApprovedBy: x.ApprovedBy, ApprovedAt: x.ApprovedAt}, names)
		hit := apigen.SearchHit{Id: c.Id, OriginScope: c.OriginScope, Inherited: c.Inherited, Kind: c.Kind, Status: c.Status,
			Trust: apigen.SearchHitTrust(c.Trust), Revision: c.Revision, Title: c.Title, Excerpt: c.Excerpt, Source: c.Source,
			CreatedBy: c.CreatedBy, CreatedByName: c.CreatedByName, ApprovedByName: c.ApprovedByName, ApprovedAt: c.ApprovedAt,
			UpdatedAt: c.UpdatedAt, Score: x.Score, Retrievers: x.Retrievers, OverriddenBy: x.OverriddenBy, Similar: []apigen.Similar{}}
		// Show a similar inherited memory beside a result from a lower scope.
		if i < 10 && !x.Inherited {
			if cs, err := s.p.o.Memory.ConflictsFor(ctx, pr, x.ID); err == nil {
				for _, cc := range cs {
					if cc.Memory.ID == x.ID {
						hit.Similar = append(hit.Similar, apigen.Similar{Other: refOfResult(cc.Other), Similarity: cc.Similarity})
					}
				}
			}
		}
		out.Results = append(out.Results, hit)
	}
	return out, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// --- memory page ------------------------------------------------------------------------

// maxDiffedRevisions bounds the work a page view does: any writer can add
// revisions, and each diff builds a table of up to 1500x1500 cells.
const maxDiffedRevisions = 20

var eventLabels = map[string]string{
	"created": "Created", "revised": "New revision", "review_requested": "Review requested", "approved": "Approved",
	"review_rejected": "Review rejected", "superseded": "Superseded", "archived": "Archived",
	"promotion_finalized": "Promoted here", "promoted": "Promoted",
}

func (s *apiServer) GetMemory(ctx context.Context, rq apigen.GetMemoryRequestObject) (apigen.GetMemoryResponseObject, error) {
	pr, id, from := principal(ctx), rq.Id, rq.Params.Scope
	svc := s.p.o.Memory
	m, err := svc.Get(ctx, pr, id, from)
	if err != nil && from != "" {
		// A stale or foreign "viewed from" scope must not break the page or
		// reveal anything: fall back to a plain read.
		from = ""
		m, err = svc.Get(ctx, pr, id, "")
	}
	if err != nil {
		return nil, err
	}
	h, err := svc.History(ctx, pr, id)
	if err != nil {
		return nil, err
	}
	role, _, _ := svc.EffectiveRoleOn(ctx, pr, m.ScopeID.String())
	ids := []uuid.UUID{m.CreatedBy, m.RevisedBy}
	for _, e := range h.Events {
		ids = append(ids, e.ActorID)
	}
	for _, rv := range h.Revisions {
		ids = append(ids, rv.ChangedBy)
	}
	if m.Review != nil {
		ids = append(ids, m.Review.Reviewer)
	}
	names := svc.DisplayNames(ctx, pr, ids)

	full := apigen.MemoryFull{Id: m.ID, ScopeId: m.ScopeID, OriginScope: m.OriginScope, Inherited: m.Inherited, Kind: string(m.Kind),
		Status: string(m.Status), Trust: apigen.MemoryFullTrust(m.Trust), Revision: m.Revision, StateVersion: m.StateVersion, Title: m.Title,
		Content: m.Content, ContentTree: s.p.render.Tree(m.Content), Rationale: m.Rationale, RationaleTree: s.p.render.Tree(m.Rationale), Source: s.p.render.Link(m.SourceURI),
		Overrides: m.Overrides, CreatedByName: names[m.CreatedBy], RevisedByName: names[m.RevisedBy], CreatedAt: m.CreatedAt,
		UpdatedAt: m.UpdatedAt, CreatedVia: attributionOut(m.CreatedVia), RevisedVia: attributionOut(m.RevisedVia), OverrideStatus: m.OverrideStatus}
	if m.SupersededBy != nil {
		full.SupersededBy = *m.SupersededBy
	}
	if m.PromotedFrom != nil {
		full.PromotedFrom = *m.PromotedFrom
	}
	if m.Review != nil {
		full.ReviewDecision, full.ReviewRevision = m.Review.Decision, m.Review.Revision
		full.ReviewerName, full.ReviewedAt = names[m.Review.Reviewer], m.Review.ReviewedAt
	}
	out := apigen.GetMemory200JSONResponse{Memory: full, From: from, Role: string(role), CanWrite: role.AtLeast(memory.RoleWriter),
		Revisions: []apigen.RevisionView{}, Events: []apigen.EventView{}, Chain: []apigen.MemoryRef{}, Overrides: []apigen.MemoryRef{},
		Findings: []apigen.Finding{}, Conflicts: []apigen.Conflict{}, Kinds: kindsOut()}

	for i, rv := range h.Revisions {
		x := apigen.RevisionView{Revision: rv.Revision, Kind: string(rv.Kind), Title: rv.Title, ChangeNote: rv.ChangeNote,
			Author: names[rv.ChangedBy], CreatedAt: rv.CreatedAt, Fields: []string{}, Diff: []apigen.DiffLine{}, Attribution: attributionOut(rv.Attribution)}
		if i > 0 {
			prev := h.Revisions[i-1]
			if i >= len(h.Revisions)-maxDiffedRevisions {
				d, tooBig := lineDiff(prev.Content, rv.Content)
				if tooBig {
					x.DiffNote = "Content is too large to diff here."
				}
				for _, l := range d {
					x.Diff = append(x.Diff, apigen.DiffLine{Op: apigen.DiffLineOp(l.Op), Text: l.Text})
				}
			} else {
				x.DiffNote = "Diffs are shown for the most recent revisions only."
			}
			for _, c := range []struct {
				name string
				diff bool
			}{{"title", prev.Title != rv.Title}, {"kind", prev.Kind != rv.Kind}, {"rationale", prev.Rationale != rv.Rationale},
				{"source", prev.SourceURI != rv.SourceURI}, {"overrides", !sameIDs(prev.Overrides, rv.Overrides)}} {
				if c.diff {
					x.Fields = append(x.Fields, c.name)
				}
			}
		}
		out.Revisions = append(out.Revisions, x)
	}
	for i := len(h.Events) - 1; i >= 0; i-- { // newest first
		e := h.Events[i]
		label := eventLabels[e.Type]
		if label == "" {
			label = e.Type
		}
		out.Events = append(out.Events, apigen.EventView{Type: e.Type, Label: label, Actor: names[e.ActorID], Revision: e.Revision, CreatedAt: e.CreatedAt})
	}
	// Supersession chain, following only what the viewer can read.
	next := m.SupersededBy
	for hops := 0; next != nil && hops < 10; hops++ {
		n, err := svc.Get(ctx, pr, *next, "")
		if err != nil {
			break
		}
		out.Chain = append(out.Chain, refOfMemory(n))
		next = n.SupersededBy
	}
	if m.PromotedFrom != nil {
		if src, err := svc.Get(ctx, pr, *m.PromotedFrom, ""); err == nil {
			out.PromotedFrom = refOfMemory(src)
		}
	}
	for _, oid := range m.Overrides {
		if o, err := svc.Get(ctx, pr, oid, ""); err == nil {
			out.Overrides = append(out.Overrides, refOfMemory(o))
		}
	}
	if l, ok, err := svc.DocLinkOf(ctx, pr, id); err == nil && ok {
		out.ImportedFrom = apigen.ImportedFrom{Repo: l.Repo, Path: l.Path, Commit: l.Commit}
		if l.PendingSupersededBy != nil {
			out.ImportedFrom.PendingSupersededBy = *l.PendingSupersededBy
		}
	}
	if m.Status == memory.StatusActive && role.AtLeast(memory.RoleMaintainer) {
		out.CanReview = true
		fs, _ := svc.SecretScan(ctx, pr, id)
		out.Findings = findingsOut(fs)
	}
	if m.Status == memory.StatusActive {
		cs, _ := svc.ConflictsFor(ctx, pr, id)
		for _, c := range cs {
			// Only the deeper memory can override, and only a writer there.
			mark := c.Memory.ID == m.ID && out.CanWrite && !slices.Contains(m.Overrides, c.Other.ID)
			mine, other := refOfResult(c.Memory), refOfResult(c.Other)
			mine.Excerpt, other.Excerpt = s.p.render.Excerpt(c.Memory.Content, conflictExcerptChars), s.p.render.Excerpt(c.Other.Content, conflictExcerptChars)
			out.Conflicts = append(out.Conflicts, apigen.Conflict{Memory: mine, Other: other,
				Similarity: c.Similarity, CanMark: mark})
		}
		if out.CanReview && m.ScopeID != uuid.Nil {
			if chain, err := svc.VisibleScopes(ctx, pr, m.ScopeID.String()); err == nil && len(chain) > 1 {
				opt := apigen.PromoteOption{Parent: scopeOut(chain[1].Scope)}
				if role, _, err := svc.EffectiveRoleOn(ctx, pr, chain[1].ID.String()); err == nil {
					opt.DestMaintainer = role.AtLeast(memory.RoleMaintainer)
				}
				out.Promote = opt
			}
		}
	}
	return out, nil
}

func findingsOut(fs []secrets.Finding) []apigen.Finding {
	out := make([]apigen.Finding, 0, len(fs))
	for _, f := range fs {
		out = append(out, apigen.Finding{Field: f.Field, Rule: f.Rule})
	}
	return out
}

func sameIDs(a, b []uuid.UUID) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

// --- review queue ------------------------------------------------------------------------

func (s *apiServer) GetReviewQueue(ctx context.Context, rq apigen.GetReviewQueueRequestObject) (apigen.GetReviewQueueResponseObject, error) {
	pr, sp := principal(ctx), rq.Params.Scope
	svc := s.p.o.Memory
	items, err := svc.ReviewQueue(ctx, pr, sp, 50)
	if err != nil {
		return nil, err
	}
	_, sc, err := svc.EffectiveRoleOn(ctx, pr, sp)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, it := range items {
		ids = append(ids, it.CreatedBy, it.RevisedBy)
	}
	names := svc.DisplayNames(ctx, pr, ids)
	imported, err := svc.ImportedMemoryIDs(ctx, pr, sp)
	if err != nil {
		return nil, err
	}
	out := apigen.GetReviewQueue200JSONResponse{Scope: scopeOut(sc), Items: []apigen.QueueRow{}, Promotions: []apigen.PromotionRequest{},
		PendingSupersessions: []apigen.PendingSupersession{}}
	for i, it := range items {
		row := apigen.QueueRow{Id: it.ID, OriginScope: it.OriginScope, Kind: string(it.Kind), Trust: string(it.Trust), Revision: it.Revision,
			StateVersion: it.StateVersion, Title: it.Title, Author: names[it.RevisedBy], UpdatedAt: it.UpdatedAt, Requested: it.Requested,
			ProposesOverride: it.ProposesOverride, Imported: imported[it.ID]}
		if i < 25 {
			c, _ := svc.ConflictsFor(ctx, pr, it.ID)
			row.Conflicts = len(c)
		}
		out.Items = append(out.Items, row)
	}
	proms, err := svc.PendingPromotions(ctx, pr, sp)
	if err != nil {
		return nil, err
	}
	for _, r := range proms {
		out.Promotions = append(out.Promotions, s.p.promotionOut(r))
	}
	pending, err := svc.PendingDocSupersessions(ctx, pr, sp, 0)
	if err != nil && !errors.Is(err, memory.ErrForbidden) && !errors.Is(err, memory.ErrInherited) {
		return nil, err
	}
	for _, ps := range pending {
		out.PendingSupersessions = append(out.PendingSupersessions, apigen.PendingSupersession{MemoryId: ps.MemoryID,
			SupersededBy: ps.SupersededBy, Repo: ps.Repo, Path: ps.Path, Title: ps.Title, ReplacementTitle: ps.ReplacementTitle})
	}
	return out, nil
}

func (p *Portal) promotionOut(r memory.PromotionRequest) apigen.PromotionRequest {
	sn := r.Snapshot
	out := apigen.PromotionRequest{Id: r.ID, Status: r.Status, DestinationScopeId: r.DestinationScope, SubmittedBy: r.SubmittedBy,
		Rationale: r.Rationale, RationaleTree: p.render.Tree(r.Rationale), CreatedAt: r.CreatedAt,
		Snapshot: apigen.PromotionSnapshot{Kind: string(sn.Kind), Title: sn.Title, Content: sn.Content, ContentTree: p.render.Tree(sn.Content),
			Rationale: sn.Rationale, RationaleTree: p.render.Tree(sn.Rationale), Source: p.render.Link(sn.SourceURI), Revision: sn.Revision, SourceScope: sn.SourceScope,
			SubmittedByName: sn.SubmittedBy, SubmittedAt: sn.SubmittedAt}}
	if r.SourceMemoryID != nil {
		out.SourceMemoryId = *r.SourceMemoryID
	}
	if r.SourceScopeID != nil {
		out.SourceScopeId = *r.SourceScopeID
	}
	if r.DecidedBy != nil {
		out.DecidedBy = *r.DecidedBy
	}
	if r.DecidedAt != nil {
		out.DecidedAt = *r.DecidedAt
	}
	if r.ResultMemoryID != nil {
		out.ResultMemoryId = *r.ResultMemoryID
	}
	return out
}
