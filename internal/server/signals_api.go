package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/geoip"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Reading security signals (security-signals.md §2): an enterprise's
// owners read all of its signals, an org's owners those about its repos.
// Rows hold ids; logins and repo names are read from Hagane's database
// now, as the caller may see them.

func (s *Server) noSignals() error {
	return problem(http.StatusServiceUnavailable, "not_configured", "This forge records no security signals: it has no signals database.")
}

type signalFilter struct {
	actor, repo, classes, outcome string
	// principal and onBehalfOf narrow by id, for the caller's own.
	principal, onBehalfOf *uuid.UUID
	since, until          time.Time
	cursor                api.CursorParam
	limit                 api.LimitParam
}

func (s *Server) signalPage(ctx context.Context, eid uuid.UUID, oid *uuid.UUID, f signalFilter) (api.SignalPage, error) {
	page := api.SignalPage{Items: []api.Signal{}}
	sq := signals.Query{EnterpriseID: eid, OrgID: oid, PrincipalID: f.principal, OnBehalfOf: f.onBehalfOf, Outcome: f.outcome,
		Since: f.since, Until: f.until, Limit: limitOr(f.limit) + 1}
	if f.classes != "" {
		for c := range strings.SplitSeq(f.classes, ",") {
			if c = strings.TrimSpace(c); c != "" {
				sq.Classes = append(sq.Classes, c)
			}
		}
	}
	if f.actor != "" {
		ids, err := q(ctx).SignalPrincipalByLogin(ctx, db.SignalPrincipalByLoginParams{EnterpriseID: eid, Login: f.actor})
		if err != nil {
			return page, internalError(err)
		}
		if len(ids) == 0 {
			return page, nil
		}
		sq.PrincipalID = &ids[0]
	}
	if f.repo != "" {
		owner, name, ok := strings.Cut(f.repo, "/")
		if !ok {
			return page, problem(http.StatusBadRequest, "invalid_repo", "A repo is owner/name.")
		}
		a, err := q(ctx).AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: owner, Name: name})
		if store.NotFound(err) {
			return page, nil
		}
		if err != nil {
			return page, internalError(err)
		}
		sq.RepoID = &a.RepoID
	}
	after, err := cursorOr(string(f.cursor))
	if err != nil {
		return page, err
	}
	if after != "" {
		at, id, ok := strings.Cut(after, "/")
		t, terr := time.Parse(time.RFC3339Nano, at)
		n, nerr := strconv.ParseInt(id, 10, 64)
		if !ok || terr != nil || nerr != nil {
			return page, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		sq.BeforeAt, sq.BeforeID = t, n
	}
	rows, err := s.sigStore.List(ctx, sq)
	if err != nil {
		return page, internalError(err)
	}
	if len(rows) == sq.Limit {
		last := rows[len(rows)-2]
		next := encodeCursor(last.At.Format(time.RFC3339Nano) + "/" + strconv.FormatInt(last.ID, 10))
		page.NextCursor, rows = next, rows[:len(rows)-1]
	}
	names, err := signalNames(ctx, rows)
	if err != nil {
		return page, err
	}
	for _, g := range rows {
		page.Items = append(page.Items, names.toAPI(g))
	}
	return page, nil
}

// signalNamer holds the names a page of signals refers to.
type signalNamer struct {
	principals map[uuid.UUID]db.SignalPrincipalsRow
	orgs       map[uuid.UUID]string
	repos      map[uuid.UUID]string
}

func signalNames(ctx context.Context, rows []signals.Signal) (signalNamer, error) {
	n := signalNamer{principals: map[uuid.UUID]db.SignalPrincipalsRow{}, orgs: map[uuid.UUID]string{}, repos: map[uuid.UUID]string{}}
	var ps, os, rs []uuid.UUID
	for _, g := range rows {
		for _, p := range []*uuid.UUID{g.PrincipalID, g.OnBehalfOf} {
			if p != nil {
				ps = append(ps, *p)
			}
		}
		if g.OrgID != nil {
			os = append(os, *g.OrgID)
		}
		if g.RepoID != nil {
			rs = append(rs, *g.RepoID)
		}
	}
	if len(rows) == 0 {
		return n, nil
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
	rr, err := q(ctx).SignalRepos(ctx, rs)
	if err != nil {
		return n, internalError(err)
	}
	for _, r := range rr {
		n.repos[r.ID] = r.FullName
	}
	return n, nil
}

func (n signalNamer) toAPI(g signals.Signal) api.Signal {
	out := api.Signal{Id: g.ID, At: g.At, Class: g.Class, Outcome: api.SignalOutcome(g.Outcome), ActorKind: g.PrincipalKind,
		Run: g.Run, SourceIp: g.SourceIP, UserAgent: g.UserAgent, Asn: g.ASN, Country: g.Country, City: g.City, Detail: g.Detail}
	if out.Detail == nil {
		out.Detail = map[string]any{}
	}
	if g.PrincipalID != nil {
		out.ActorId = *g.PrincipalID
		out.Actor = n.principals[*g.PrincipalID].Login
	}
	if g.OnBehalfOf != nil {
		out.OnBehalfOf = n.principals[*g.OnBehalfOf].Login
	}
	if g.CredentialID != nil {
		out.CredentialId = *g.CredentialID
	}
	if g.OrgID != nil {
		out.Org = n.orgs[*g.OrgID]
	}
	if g.RepoID != nil {
		out.Repo = n.repos[*g.RepoID]
	}
	return out
}

func (s *Server) ListEnterpriseSignals(ctx context.Context, req api.ListEnterpriseSignalsRequestObject) (api.ListEnterpriseSignalsResponseObject, error) {
	if s.sigStore == nil {
		return nil, s.noSignals()
	}
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if err := needPerPerson(ctx, eid); err != nil {
		return nil, err
	}
	p := req.Params
	var oid *uuid.UUID
	if p.Org != "" {
		o, err := q(ctx).AuthorizeOrg(ctx, p.Org)
		if store.NotFound(err) {
			return api.ListEnterpriseSignals200JSONResponse{Items: []api.Signal{}}, nil
		}
		if err != nil {
			return nil, internalError(err)
		}
		oid = &o.OrgID
	}
	page, err := s.signalPage(ctx, eid, oid, signalFilter{actor: p.Actor, repo: p.Repo, classes: p.Class, outcome: string(p.Outcome),
		since: p.Since, until: p.Until, cursor: p.Cursor, limit: p.Limit})
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseSignals200JSONResponse(page), nil
}

func (s *Server) ListOrgSignals(ctx context.Context, req api.ListOrgSignalsRequestObject) (api.ListOrgSignalsResponseObject, error) {
	if s.sigStore == nil {
		return nil, s.noSignals()
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	eid, err := q(ctx).OrgEnterprise(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	if err := needPerPerson(ctx, eid); err != nil {
		return nil, err
	}
	p := req.Params
	repo := ""
	if p.Repo != "" {
		repo = req.Org + "/" + p.Repo
	}
	page, err := s.signalPage(ctx, eid, &oid, signalFilter{actor: p.Actor, repo: repo, classes: p.Class, outcome: string(p.Outcome),
		since: p.Since, until: p.Until, cursor: p.Cursor, limit: p.Limit})
	if err != nil {
		return nil, err
	}
	// An enterprise may keep its addresses from org owners (§2.5); then
	// the network is all they see of one.
	if !s.sigSettings.get(ctx, s, eid).orgAddresses {
		for i := range page.Items {
			it := &page.Items[i]
			if _, ok := it.Detail["network"]; !ok && it.SourceIp != "" {
				it.Detail["network"] = geoip.Network(it.SourceIp)
			}
			it.SourceIp = ""
		}
	}
	return api.ListOrgSignals200JSONResponse(page), nil
}

func (s *Server) VerifyEnterpriseSignals(ctx context.Context, req api.VerifyEnterpriseSignalsRequestObject) (api.VerifyEnterpriseSignalsResponseObject, error) {
	if s.sigStore == nil {
		return nil, s.noSignals()
	}
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	since, until := req.Params.Since, req.Params.Until
	if until.IsZero() {
		until = now
	}
	if since.IsZero() {
		since = until.Add(-24 * time.Hour)
	}
	since, until = since.UTC().Truncate(time.Hour), until.UTC()
	if !since.Before(until) || until.Sub(since) > 31*24*time.Hour {
		return nil, problem(http.StatusBadRequest, "invalid_range", "since must be before until, and at most 31 days before it.")
	}
	// Only hours already anchored are checked: the worker's cursor is the
	// first hour it hasn't anchored. Its functions run as no one.
	cur, err := s.store.Queries().PushCursor(ctx, anchorCursor)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.SignalVerification{Verified: true, Mismatches: []api.SignalHour{}}
	if cur == "" {
		return api.VerifyEnterpriseSignals200JSONResponse(out), nil
	}
	through, err := time.Parse(time.RFC3339, cur)
	if err != nil {
		return nil, internalError(err)
	}
	out.AnchoredThrough = through
	if through.Before(until) {
		until = through
	}
	anchors, err := q(ctx).SignalsAnchored(ctx, db.SignalsAnchoredParams{EnterpriseID: eid, Since: since, Until: until})
	if err != nil {
		return nil, internalError(err)
	}
	type anchor struct {
		rows int64
		sha  string
	}
	byHour := map[time.Time]anchor{}
	for _, a := range anchors {
		var d struct {
			From   time.Time `json:"from"`
			Rows   int64     `json:"rows"`
			SHA256 string    `json:"sha256"`
		}
		if err := json.Unmarshal(a.Detail, &d); err != nil {
			return nil, internalError(err)
		}
		byHour[d.From.UTC()] = anchor{rows: d.Rows, sha: d.SHA256}
	}
	for h := since; h.Before(until); h = h.Add(time.Hour) {
		d, err := s.sigStore.Verify(ctx, eid, h, h.Add(time.Hour))
		if err != nil {
			return nil, internalError(err)
		}
		out.HoursChecked++
		out.RowsChecked += d.Rows
		a, ok := byHour[h]
		if !ok && d.Rows == 0 {
			continue
		}
		if !ok || a.sha != d.SHA256 || a.rows != d.Rows {
			out.Verified = false
			out.Mismatches = append(out.Mismatches, api.SignalHour{From: h, Rows: d.Rows, Sha256: d.SHA256, AnchoredRows: a.rows,
				AnchoredSha256: a.sha})
		}
	}
	return api.VerifyEnterpriseSignals200JSONResponse(out), nil
}

// --- settings ---

func (s *Server) signalSettings(ctx context.Context, eid uuid.UUID) (api.SignalSettings, error) {
	row, err := q(ctx).GetSignalSettings(ctx, eid)
	if store.NotFound(err) {
		return api.SignalSettings{}, notFound()
	}
	if err != nil {
		return api.SignalSettings{}, internalError(err)
	}
	return api.SignalSettings{RetentionDays: int(row.SignalsRetentionDays), Geo: api.SignalSettingsGeo(row.SignalsGeo),
		OrgOwnersSeeAddresses: row.SignalsOrgAddresses, PerPersonViews: row.SignalsPerPersonViews, AsnDatabase: s.geo.Enabled(),
		GeoDatabase: s.geo.HasGeo()}, nil
}

// perPerson says whether eid's owners see people's signals and sightings:
// false in works-council mode (§7.2).
func perPerson(ctx context.Context, eid uuid.UUID) (bool, error) {
	row, err := q(ctx).GetSignalSettings(ctx, eid)
	if store.NotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, internalError(err)
	}
	return row.SignalsPerPersonViews, nil
}

// needPerPerson refuses a per-person view in works-council mode.
func needPerPerson(ctx context.Context, eid uuid.UUID) error {
	on, err := perPerson(ctx, eid)
	if err != nil {
		return err
	}
	if !on {
		return problem(http.StatusForbidden, "per_person_views_off",
			"The enterprise keeps people's signals from its owners (per_person_views is off): only findings are shown.")
	}
	return nil
}

func (s *Server) GetSignalSettings(ctx context.Context, req api.GetSignalSettingsRequestObject) (api.GetSignalSettingsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := s.signalSettings(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.GetSignalSettings200JSONResponse(out), nil
}

func (s *Server) UpdateSignalSettings(ctx context.Context, req api.UpdateSignalSettingsRequestObject) (api.UpdateSignalSettingsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	arg := db.SetSignalSettingsParams{EnterpriseID: eid, OrgAddresses: b.OrgOwnersSeeAddresses, PerPerson: b.PerPersonViews}
	detail := map[string]any{}
	if b.RetentionDays != nil {
		d := int32(*b.RetentionDays) // #nosec G115 -- the spec bounds retention_days to 30-3650
		arg.Days = &d
		detail["retention_days"] = *b.RetentionDays
	}
	if b.Geo != nil {
		g := string(*b.Geo)
		arg.Geo = &g
		detail["geo"] = g
	}
	if b.OrgOwnersSeeAddresses != nil {
		detail["org_owners_see_addresses"] = *b.OrgOwnersSeeAddresses
	}
	if b.PerPersonViews != nil {
		detail["per_person_views"] = *b.PerPersonViews
	}
	ok, err := q(ctx).SetSignalSettings(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change its signal settings.")
	}
	st := stateFrom(ctx)
	st.resource = "enterprise:" + eid.String()
	st.detail = detail
	// This process sees the change at once; the others within a minute.
	s.sigSettings.drop()
	out, err := s.signalSettings(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.UpdateSignalSettings200JSONResponse(out), nil
}

// --- sightings ---

func (s *Server) sightingList(ctx context.Context, sq signals.SightingQuery) (api.SightingList, error) {
	out := api.SightingList{Items: []api.Sighting{}}
	rows, err := s.sigStore.Sightings(ctx, sq)
	if err != nil {
		return out, internalError(err)
	}
	var ps []uuid.UUID
	for _, g := range rows {
		if g.PrincipalID != nil {
			ps = append(ps, *g.PrincipalID)
		}
	}
	logins := map[uuid.UUID]string{}
	if len(ps) > 0 {
		pr, err := q(ctx).SignalPrincipals(ctx, ps)
		if err != nil {
			return out, internalError(err)
		}
		for _, p := range pr {
			logins[p.ID] = p.Login
		}
	}
	for _, g := range rows {
		it := api.Sighting{CredentialId: g.CredentialID, Network: g.Network, Asn: g.ASN, UaFamily: g.UAFamily, FirstSeen: g.FirstSeen,
			LastSeen: g.LastSeen, Seen: g.Seen, LastIp: g.LastIP, Country: g.Country, City: g.City, NetworkTags: []string{}}
		if g.Lat != nil && g.Lon != nil {
			it.Location.Lat, it.Location.Lon = *g.Lat, *g.Lon
		}
		// The network's name and tags, as the forge's files have them now:
		// its last address, or else its first.
		ip := g.LastIP
		if ip == "" {
			ip, _, _ = strings.Cut(g.Network, "/")
		}
		if info := s.geo.Lookup(ip, geoip.GeoOff); info.ASN != 0 || len(info.Tags) > 0 {
			it.AsnName = info.ASNName
			it.NetworkTags = append(it.NetworkTags, info.Tags...)
		}
		if g.PrincipalID != nil {
			it.Actor = logins[*g.PrincipalID]
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}

func (s *Server) ListEnterpriseSightings(ctx context.Context, req api.ListEnterpriseSightingsRequestObject) (api.ListEnterpriseSightingsResponseObject, error) {
	if s.sigStore == nil {
		return nil, s.noSignals()
	}
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if err := needPerPerson(ctx, eid); err != nil {
		return nil, err
	}
	sq := signals.SightingQuery{EnterpriseID: eid, Limit: limitOr(req.Params.Limit)}
	if a := req.Params.Actor; a != "" {
		ids, err := q(ctx).SignalPrincipalByLogin(ctx, db.SignalPrincipalByLoginParams{EnterpriseID: eid, Login: a})
		if err != nil {
			return nil, internalError(err)
		}
		if len(ids) == 0 {
			return api.ListEnterpriseSightings200JSONResponse{Items: []api.Sighting{}}, nil
		}
		sq.PrincipalID = &ids[0]
	}
	out, err := s.sightingList(ctx, sq)
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseSightings200JSONResponse(out), nil
}

// ListOrgSightings is where credentials were used from on the org's
// resources (§7.2): the org's sightings, not the enterprise's, so a
// member's sign-ins and their other orgs stay out of it.
func (s *Server) ListOrgSightings(ctx context.Context, req api.ListOrgSightingsRequestObject) (api.ListOrgSightingsResponseObject, error) {
	if s.sigStore == nil {
		return nil, s.noSignals()
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	eid, err := q(ctx).OrgEnterprise(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	if err := needPerPerson(ctx, eid); err != nil {
		return nil, err
	}
	sq := signals.SightingQuery{EnterpriseID: eid, OrgID: &oid, Limit: limitOr(req.Params.Limit)}
	if a := req.Params.Actor; a != "" {
		ids, err := q(ctx).SignalPrincipalByLogin(ctx, db.SignalPrincipalByLoginParams{EnterpriseID: eid, Login: a})
		if err != nil {
			return nil, internalError(err)
		}
		if len(ids) == 0 {
			return api.ListOrgSightings200JSONResponse{Items: []api.Sighting{}}, nil
		}
		sq.PrincipalID = &ids[0]
	}
	out, err := s.sightingList(ctx, sq)
	if err != nil {
		return nil, err
	}
	// An enterprise may keep its addresses from org owners (§2.5): then
	// the network is all they see of a place.
	if !s.sigSettings.get(ctx, s, eid).orgAddresses {
		for i := range out.Items {
			out.Items[i].LastIp = ""
		}
	}
	return api.ListOrgSightings200JSONResponse(out), nil
}

func (s *Server) ListMySightings(ctx context.Context, req api.ListMySightingsRequestObject) (api.ListMySightingsResponseObject, error) {
	if s.sigStore == nil {
		return nil, s.noSignals()
	}
	p := principalFrom(ctx)
	pid := uuid.MustParse(p.ID)
	out, err := s.sightingList(ctx, signals.SightingQuery{EnterpriseID: uuid.MustParse(p.Enterprise), PrincipalID: &pid,
		Limit: limitOr(req.Params.Limit)})
	if err != nil {
		return nil, err
	}
	return api.ListMySightings200JSONResponse(out), nil
}

// --- yours (security-signals.md §7.1) ---

func (s *Server) ListMySignals(ctx context.Context, req api.ListMySignalsRequestObject) (api.ListMySignalsResponseObject, error) {
	if s.sigStore == nil {
		return nil, s.noSignals()
	}
	p := principalFrom(ctx)
	me := uuid.MustParse(p.ID)
	f := signalFilter{classes: req.Params.Class, outcome: string(req.Params.Outcome), since: req.Params.Since,
		cursor: req.Params.Cursor, limit: req.Params.Limit, principal: &me}
	if req.Params.Agents {
		f.principal, f.onBehalfOf = nil, &me
	}
	page, err := s.signalPage(ctx, uuid.MustParse(p.Enterprise), nil, f)
	if err != nil {
		return nil, err
	}
	return api.ListMySignals200JSONResponse(page), nil
}

// summaryDays is how many days the security page's sparklines cover.
const summaryDays = 30

func (s *Server) GetMySecuritySummary(ctx context.Context, _ api.GetMySecuritySummaryRequestObject) (api.GetMySecuritySummaryResponseObject, error) {
	if s.sigStore == nil {
		return nil, s.noSignals()
	}
	p := principalFrom(ctx)
	eid, me := uuid.MustParse(p.Enterprise), uuid.MustParse(p.ID)
	since := s.now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -(summaryDays - 1))
	uses, err := s.sigStore.Uses(ctx, eid, me, since, summaryDays)
	if err != nil {
		return nil, internalError(err)
	}
	counts, err := s.sigStore.Counts(ctx, eid, me, since)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.MySecuritySummary{Since: since, Days: summaryDays, Credentials: []api.CredentialUse{}, Counts: []api.SignalCount{}}
	for _, u := range uses {
		out.Credentials = append(out.Credentials, api.CredentialUse{CredentialId: u.CredentialID, Hours: u.Hours})
	}
	for _, c := range counts {
		out.Counts = append(out.Counts, api.SignalCount{Class: c.Class, Outcome: api.SignalCountOutcome(c.Outcome), Count: c.N})
	}
	return api.GetMySecuritySummary200JSONResponse(out), nil
}
