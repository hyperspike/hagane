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
	since, until                  time.Time
	cursor                        api.CursorParam
	limit                         api.LimitParam
}

func (s *Server) signalPage(ctx context.Context, eid uuid.UUID, oid *uuid.UUID, f signalFilter) (api.SignalPage, error) {
	page := api.SignalPage{Items: []api.Signal{}}
	sq := signals.Query{EnterpriseID: eid, OrgID: oid, Outcome: f.outcome, Since: f.since, Until: f.until, Limit: limitOr(f.limit) + 1}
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
		Run: g.Run, SourceIp: g.SourceIP, UserAgent: g.UserAgent, Asn: g.ASN, Detail: g.Detail}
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
