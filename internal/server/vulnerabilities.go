package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The security overview's vulnerabilities (docs/design/security-overview.md):
// the sweep's copy of every repo's alerts, listed and counted for an org
// or an enterprise. The database decides which repos the request sees
// (hagane_vuln_scope); the handlers turn filters into its arguments.

// vulnScope is an org's overview (org set) or an enterprise's (ent set,
// and org when it is narrowed to one).
type vulnScope struct {
	org, ent *uuid.UUID
	// none: the enterprise's org filter names no org, so nothing matches.
	none bool
}

// vulnFilter is the filters the reads share.
type vulnFilter struct {
	kind, severity, state, repo string
	reachable                   *bool
	after, before               *time.Time
}

func (s *Server) vulnFilter(kind, severity, state, reachable, repo string, minAge, maxAge int) vulnFilter {
	f := vulnFilter{kind: kind, severity: severity, state: state, repo: repo}
	switch f.state {
	case "":
		f.state = "open"
	case "all":
		f.state = ""
	}
	if reachable != "" {
		b := reachable == "true"
		f.reachable = &b
	}
	now := s.now()
	if minAge > 0 {
		t := now.AddDate(0, 0, -minAge)
		f.before = &t
	}
	if maxAge > 0 {
		t := now.AddDate(0, 0, -maxAge)
		f.after = &t
	}
	return f
}

func (s *Server) orgVulnScope(ctx context.Context, org string) (vulnScope, error) {
	oid, err := orgID(ctx, org)
	if err != nil {
		return vulnScope{}, err
	}
	return vulnScope{org: &oid}, nil
}

func (s *Server) enterpriseVulnScope(ctx context.Context, slug, org string) (vulnScope, error) {
	eid, err := enterpriseID(ctx, slug)
	if err != nil {
		return vulnScope{}, err
	}
	sc := vulnScope{ent: &eid}
	if org != "" {
		o, err := q(ctx).AuthorizeOrg(ctx, org)
		switch {
		case store.NotFound(err):
			sc.none = true
		case err != nil:
			return sc, internalError(err)
		default:
			sc.org = &o.OrgID
		}
	}
	return sc, nil
}

// vulnCursor is a page's place: the last alert's rank, first seen time
// and id.
func vulnCursor(c api.CursorParam) (*int32, *time.Time, *uuid.UUID, error) {
	after, err := cursorOr(string(c))
	if err != nil || after == "" {
		return nil, nil, nil, err
	}
	bad := problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
	parts := strings.SplitN(after, "/", 3)
	if len(parts) != 3 {
		return nil, nil, nil, bad
	}
	r, rerr := strconv.ParseInt(parts[0], 10, 32)
	t, terr := time.Parse(time.RFC3339Nano, parts[1])
	id, ierr := uuid.Parse(parts[2])
	if rerr != nil || terr != nil || ierr != nil {
		return nil, nil, nil, bad
	}
	rank := int32(r)
	return &rank, &t, &id, nil
}

func (s *Server) vulnPage(ctx context.Context, sc vulnScope, f vulnFilter, cursor api.CursorParam, limit api.LimitParam) (api.VulnerabilityAlertPage, error) {
	page := api.VulnerabilityAlertPage{Items: []api.VulnerabilityAlert{}}
	if sc.none {
		return page, nil
	}
	lim := limitOr(limit)
	rank, at, id, err := vulnCursor(cursor)
	if err != nil {
		return page, err
	}
	rows, err := q(ctx).Vulnerabilities(ctx, db.VulnerabilitiesParams{OrgID: sc.org, EnterpriseID: sc.ent, Kind: f.kind, Severity: f.severity,
		State: f.state, Repo: f.repo, Reachable: f.reachable, OpenedAfter: f.after, OpenedBefore: f.before, AfterRank: rank, AfterAt: at,
		AfterID: id, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if err != nil {
		return page, internalError(err)
	}
	if len(rows) > lim {
		last := rows[lim-1]
		page.NextCursor = encodeCursor(strconv.Itoa(int(last.Rank)) + "/" + last.FirstSeenAt.UTC().Format(time.RFC3339Nano) + "/" + last.ID.String())
		rows = rows[:lim]
	}
	for _, r := range rows {
		a := api.VulnerabilityAlert{Id: r.ID, Kind: api.VulnerabilityKind(r.Kind), Severity: api.VulnerabilitySeverity(r.Severity),
			State: api.VulnerabilityState(r.State), Repo: r.OrgLogin + "/" + r.RepoName, Level: api.VulnerabilityAlertLevel(r.Level),
			Reachable: r.Reachable, Title: r.Title, Summary: r.Summary, Location: r.Location, Tool: r.Tool, FixedIn: r.FixedIn,
			Aliases: r.Aliases, Url: r.Url, Ref: r.Ref, CommitId: r.CommitID, FirstSeenAt: r.FirstSeenAt.UTC(), LastSeenAt: r.LastSeenAt.UTC()}
		if r.ClosedAt.Unix() > 0 {
			a.ClosedAt = r.ClosedAt.UTC()
		}
		page.Items = append(page.Items, a)
	}
	return page, nil
}

// vulnTopRepos is how many repos the summary names.
const vulnTopRepos = 10

func (s *Server) vulnSummary(ctx context.Context, sc vulnScope, f vulnFilter, days int) (api.VulnerabilitySummary, error) {
	out := api.VulnerabilitySummary{Counts: []api.VulnerabilityCount{}, TopRepos: []api.VulnerabilityRepoCount{},
		Trend: []api.VulnerabilityTrendPoint{}}
	if days <= 0 {
		days = 30
	}
	today := s.now().UTC().Truncate(24 * time.Hour)
	from := today.AddDate(0, 0, 1-days)
	if sc.none {
		for d := from; !d.After(today); d = d.AddDate(0, 0, 1) {
			out.Trend = append(out.Trend, api.VulnerabilityTrendPoint{Day: openapi_types.Date{Time: d}})
		}
		return out, nil
	}
	counts, err := q(ctx).VulnerabilityCounts(ctx, db.VulnerabilityCountsParams{OrgID: sc.org, EnterpriseID: sc.ent, Kind: f.kind,
		Severity: f.severity, State: f.state, Repo: f.repo, Reachable: f.reachable, OpenedAfter: f.after, OpenedBefore: f.before})
	if err != nil {
		return out, internalError(err)
	}
	for _, c := range counts {
		if c.Kind == "" {
			out.Total, out.Repos = c.N, c.Repos
			continue
		}
		out.Counts = append(out.Counts, api.VulnerabilityCount{Kind: api.VulnerabilityKind(c.Kind), Severity: api.VulnerabilitySeverity(c.Severity), N: c.N})
		addSeverity(&out.BySeverity, c.Severity, c.N)
		switch c.Kind {
		case "dependency":
			out.ByKind.Dependency += c.N
			if c.Reachable {
				out.Reachable += c.N
			}
		case "code":
			out.ByKind.Code += c.N
		case "secret":
			out.ByKind.Secret += c.N
		}
	}
	top, err := q(ctx).VulnerabilityTopRepos(ctx, db.VulnerabilityTopReposParams{OrgID: sc.org, EnterpriseID: sc.ent, Kind: f.kind,
		Severity: f.severity, State: f.state, Repo: f.repo, Reachable: f.reachable, OpenedAfter: f.after, OpenedBefore: f.before, Lim: vulnTopRepos})
	if err != nil {
		return out, internalError(err)
	}
	for _, t := range top {
		out.TopRepos = append(out.TopRepos, api.VulnerabilityRepoCount{Repo: t.OrgLogin + "/" + t.RepoName, N: t.N,
			BySeverity: api.VulnerabilitySeverityCounts{Critical: t.Critical, High: t.High, Medium: t.Medium, Low: t.Low, Unknown: t.Unknown}})
	}
	trend, err := q(ctx).VulnerabilityTrend(ctx, db.VulnerabilityTrendParams{OrgID: sc.org, EnterpriseID: sc.ent, Kind: f.kind,
		Severity: f.severity, Repo: f.repo, Reachable: f.reachable, FromDay: pgtype.Date{Time: from, Valid: true},
		ToDay: pgtype.Date{Time: today, Valid: true}})
	if err != nil {
		return out, internalError(err)
	}
	for _, t := range trend {
		out.Trend = append(out.Trend, api.VulnerabilityTrendPoint{Day: openapi_types.Date{Time: t.Day.Time}, Open: t.Open})
	}
	synced, err := q(ctx).VulnerabilitySynced(ctx, db.VulnerabilitySyncedParams{OrgID: sc.org, EnterpriseID: sc.ent})
	if err != nil {
		return out, internalError(err)
	}
	if synced.Oldest.Unix() > 0 {
		out.SyncedAt = synced.Oldest.UTC()
	}
	out.UnreadRepos = synced.Unread
	return out, nil
}

func addSeverity(c *api.VulnerabilitySeverityCounts, sev string, n int64) {
	switch sev {
	case "critical":
		c.Critical += n
	case "high":
		c.High += n
	case "medium":
		c.Medium += n
	case "low":
		c.Low += n
	default:
		c.Unknown += n
	}
}

func (s *Server) ListOrgVulnerabilities(ctx context.Context, req api.ListOrgVulnerabilitiesRequestObject) (api.ListOrgVulnerabilitiesResponseObject, error) {
	sc, err := s.orgVulnScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p := req.Params
	f := s.vulnFilter(string(p.Kind), string(p.Severity), string(p.State), string(p.Reachable), p.Repo, p.MinAgeDays, p.MaxAgeDays)
	page, err := s.vulnPage(ctx, sc, f, p.Cursor, p.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgVulnerabilities200JSONResponse(page), nil
}

func (s *Server) GetOrgVulnerabilitySummary(ctx context.Context, req api.GetOrgVulnerabilitySummaryRequestObject) (api.GetOrgVulnerabilitySummaryResponseObject, error) {
	sc, err := s.orgVulnScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p := req.Params
	f := s.vulnFilter(string(p.Kind), string(p.Severity), string(p.State), string(p.Reachable), p.Repo, p.MinAgeDays, p.MaxAgeDays)
	out, err := s.vulnSummary(ctx, sc, f, p.Days)
	if err != nil {
		return nil, err
	}
	return api.GetOrgVulnerabilitySummary200JSONResponse(out), nil
}

func (s *Server) ListEnterpriseVulnerabilities(ctx context.Context, req api.ListEnterpriseVulnerabilitiesRequestObject) (api.ListEnterpriseVulnerabilitiesResponseObject, error) {
	p := req.Params
	sc, err := s.enterpriseVulnScope(ctx, req.Enterprise, p.Org)
	if err != nil {
		return nil, err
	}
	f := s.vulnFilter(string(p.Kind), string(p.Severity), string(p.State), string(p.Reachable), p.Repo, p.MinAgeDays, p.MaxAgeDays)
	page, err := s.vulnPage(ctx, sc, f, p.Cursor, p.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseVulnerabilities200JSONResponse(page), nil
}

func (s *Server) GetEnterpriseVulnerabilitySummary(ctx context.Context, req api.GetEnterpriseVulnerabilitySummaryRequestObject) (api.GetEnterpriseVulnerabilitySummaryResponseObject, error) {
	p := req.Params
	sc, err := s.enterpriseVulnScope(ctx, req.Enterprise, p.Org)
	if err != nil {
		return nil, err
	}
	f := s.vulnFilter(string(p.Kind), string(p.Severity), string(p.State), string(p.Reachable), p.Repo, p.MinAgeDays, p.MaxAgeDays)
	out, err := s.vulnSummary(ctx, sc, f, p.Days)
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseVulnerabilitySummary200JSONResponse(out), nil
}
