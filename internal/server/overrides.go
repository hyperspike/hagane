package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Emergency overrides (docs/design/emergency-override.md). The database
// keeps them, and its clock decides what's active: hagane_override_start,
// hagane_override_end, and hagane_ruleset_bypassed, which every ruleset
// check reads.

func (s *Server) StartEmergencyOverride(ctx context.Context, req api.StartEmergencyOverrideRequestObject) (api.StartEmergencyOverrideResponseObject, error) {
	b := req.Body
	owner, name, ok := strings.Cut(b.Repo, "/")
	if !ok || owner == "" || name == "" {
		return nil, invalid("repo", "owner/name")
	}
	if p := principalFrom(ctx); p == nil || p.Kind != "user" {
		return nil, problem(http.StatusForbidden, "not_a_person", "Only a person starts an emergency override: never a bot or an agent.")
	}
	reason := strings.TrimSpace(b.Reason)
	if n := len([]rune(reason)); n < 20 || n > 2000 {
		return nil, invalid("reason", "20 to 2000 characters: why the rules must give way")
	}
	minutes := b.Minutes
	if minutes == 0 {
		minutes = 60
	}
	if minutes < 1 || minutes > 240 {
		return nil, invalid("minutes", "1 to 240")
	}
	// A repo you can't see is as one that doesn't exist.
	a, err := q(ctx).AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: owner, Name: name})
	if store.NotFound(err) || (err == nil && (a.Deleted || !slices.Contains(a.Effective, "repo.metadata.read"))) {
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no repo by that name that you can see.")
	} else if err != nil {
		return nil, internalError(err)
	}
	row, err := q(ctx).GetRepo(ctx, a.RepoID)
	if err != nil {
		return nil, internalError(err)
	}
	repo := fromGetRepo(row)
	o, err := q(ctx).StartOverride(ctx, db.StartOverrideParams{RepoID: a.RepoID, Number: b.IssueNumber, Reason: reason, Minutes: int32(minutes)})
	switch {
	case store.IsCode(err, "P0002"): // no_data_found
		return nil, problem(http.StatusNotFound, "not_found", "The repo has no such issue or pull request.")
	case store.IsCode(err, "23505"):
		return nil, problem(http.StatusConflict, "active", "You hold an override on the repo already; end it to start another.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "Only a person with enterprise.overrides.write starts an override.")
	case err != nil:
		return nil, internalError(err)
	}
	out, err := overrideAPI(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "repo:" + repo.ID
	st.orgID = uuid.MustParse(repo.OrgID)
	st.detail = map[string]any{"override": o.ID, "repo": out.Repo, "issue_number": out.IssueNumber, "reason": o.Reason,
		"minutes": minutes, "ends_at": o.EndsAt}
	// It's read as its thread's events are.
	iss, err := q(ctx).GetIssue(ctx, db.GetIssueParams{RepoID: a.RepoID, Number: b.IssueNumber})
	if err != nil {
		return nil, internalError(err)
	}
	emitIn(ctx, repo, "override.started", issuePerm(iss.Confidential), map[string]any{
		"override": overridePayload(out), "issue": map[string]any{"number": out.IssueNumber},
		"repository": map[string]any{"id": repo.ID, "full_name": out.Repo}})
	return api.StartEmergencyOverride201JSONResponse(out), nil
}

func (s *Server) EndEmergencyOverride(ctx context.Context, req api.EndEmergencyOverrideRequestObject) (api.EndEmergencyOverrideResponseObject, error) {
	before, err := q(ctx).GetOverride(ctx, req.OverrideId)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	o, err := q(ctx).EndOverride(ctx, req.OverrideId)
	switch {
	case store.IsCode(err, "P0002"):
		return nil, notFound()
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "Only its holder, or another with enterprise.overrides.write, ends an override.")
	case err != nil:
		return nil, internalError(err)
	}
	out, err := overrideAPI(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "repo:" + before.RepoID.String()
	st.detail = map[string]any{"override": o.ID, "repo": out.Repo, "issue_number": out.IssueNumber, "holder": out.Holder,
		"was_active": before.Active}
	return api.EndEmergencyOverride200JSONResponse(out), nil
}

func (s *Server) ListEmergencyOverrides(ctx context.Context, req api.ListEmergencyOverridesRequestObject) (api.ListEmergencyOverridesResponseObject, error) {
	lim := limitOr(req.Params.Limit)
	arg := db.ListOverridesParams{ActiveOnly: req.Params.Active, Lim: int32(lim + 1)} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if c := req.Params.Cursor; c != "" {
		t, err := time.Parse(time.RFC3339Nano, c)
		if err != nil {
			return nil, invalid("cursor", "a cursor from the last page")
		}
		arg.Before = &t
	}
	rows, err := q(ctx).ListOverrides(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.EmergencyOverridePage{Items: []api.EmergencyOverride{}}
	for i, r := range rows {
		if i == lim {
			out.NextCursor = rows[i-1].StartedAt.Format(time.RFC3339Nano)
			break
		}
		out.Items = append(out.Items, overrideRow(db.GetOverrideRow(r)))
	}
	return api.ListEmergencyOverrides200JSONResponse(out), nil
}

func (s *Server) ListRepoEmergencyOverrides(ctx context.Context, req api.ListRepoEmergencyOverridesRequestObject) (api.ListRepoEmergencyOverridesResponseObject, error) {
	sc := s.issueScope(ctx)
	rows, err := q(ctx).ListOverrides(ctx, db.ListOverridesParams{ActiveOnly: true, RepoID: &sc.rid, Lim: 100})
	if err != nil {
		return nil, internalError(err)
	}
	out := api.EmergencyOverridePage{Items: []api.EmergencyOverride{}}
	for _, r := range rows {
		out.Items = append(out.Items, overrideRow(db.GetOverrideRow(r)))
	}
	return api.ListRepoEmergencyOverrides200JSONResponse(out), nil
}

func overrideAPI(ctx context.Context, id uuid.UUID) (api.EmergencyOverride, error) {
	r, err := q(ctx).GetOverride(ctx, id)
	if err != nil {
		return api.EmergencyOverride{}, internalError(err)
	}
	return overrideRow(r), nil
}

func overrideRow(r db.GetOverrideRow) api.EmergencyOverride {
	out := api.EmergencyOverride{Id: r.ID, Repo: r.Repo, IssueNumber: r.IssueNumber, Holder: r.HolderLogin,
		Reason: r.Reason, Active: r.Active, StartedAt: r.StartedAt, EndsAt: r.EndsAt, EndedBy: r.EndedByLogin}
	if r.EndedAt != nil {
		out.EndedAt = *r.EndedAt
	}
	return out
}

func overridePayload(o api.EmergencyOverride) map[string]any {
	return map[string]any{"id": o.Id, "holder": o.Holder, "reason": o.Reason, "started_at": o.StartedAt, "ends_at": o.EndsAt}
}
