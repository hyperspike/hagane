package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Commit statuses (00045): CI's word on a commit, by context. The latest
// in each context counts; required_status_checks rules read them for a
// pull request's head.

const maxStatuses = 1000

func (s *Server) CreateCommitStatus(ctx context.Context, req api.CreateCommitStatusRequestObject) (api.CreateCommitStatusResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	b := req.Body
	context_ := strings.TrimSpace(b.Context)
	if context_ == "" {
		context_ = "default"
	}
	if b.TargetUrl != "" {
		u, err := url.Parse(b.TargetUrl)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, invalid("target_url", "an http or https URL")
		}
	}
	switch b.State {
	case api.StatusPending, api.StatusSuccess, api.StatusFailure, api.StatusError:
	default:
		return nil, invalid("state", "one of pending, success, failure, error")
	}
	cs, _, _, err := s.git.ListCommits(ctx, sc.repo.key(), req.Sha, "", "", 1)
	if err != nil {
		return nil, gitError(err)
	}
	if len(cs) == 0 || cs[0].Id != req.Sha {
		return nil, problem(http.StatusNotFound, "not_found", "The repository has no such commit.")
	}
	n, err := q(ctx).CountCommitStatuses(ctx, db.CountCommitStatusesParams{RepoID: sc.rid, Sha: req.Sha})
	if err != nil {
		return nil, internalError(err)
	}
	if n >= maxStatuses {
		return nil, problem(http.StatusConflict, "too_many_statuses", fmt.Sprintf("The commit has %d statuses, the most it may have.", maxStatuses))
	}
	actor, behalf := sc.actor()
	row, err := q(ctx).CreateCommitStatus(ctx, db.CreateCommitStatusParams{RepoID: sc.rid, Sha: req.Sha, Context: context_,
		State: string(b.State), Description: b.Description, TargetUrl: b.TargetUrl, CreatorID: actor, OnBehalfOf: behalf, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if row.State == "success" {
		if err := s.nudgeAutoMerge(ctx, sc.rid, req.Sha); err != nil {
			return nil, internalError(err)
		}
	}
	by, err := refs(ctx, idsOf(row.CreatorID))
	if err != nil {
		return nil, internalError(err)
	}
	out := statusAPI(row, by)
	st := stateFrom(ctx)
	st.resource, st.detail = "commit:"+req.Sha, map[string]any{"context": context_, "state": row.State}
	emit(ctx, "status.created", "repo.contents.read", map[string]any{"status": out, "sha": req.Sha})
	return api.CreateCommitStatus201JSONResponse(out), nil
}

func (s *Server) GetCombinedStatus(ctx context.Context, req api.GetCombinedStatusRequestObject) (api.GetCombinedStatusResponseObject, error) {
	sc := s.issueScope(ctx)
	rows, err := q(ctx).LatestCommitStatuses(ctx, db.LatestCommitStatusesParams{RepoID: sc.rid, Sha: req.Sha})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 { // a commit the repo hasn't is a 404; one with no statuses, pending
		cs, _, _, err := s.git.ListCommits(ctx, sc.repo.key(), req.Sha, "", "", 1)
		if err != nil {
			return nil, gitError(err)
		}
		if len(cs) == 0 || cs[0].Id != req.Sha {
			return nil, problem(http.StatusNotFound, "not_found", "The repository has no such commit.")
		}
	}
	var ids []uuid.UUID
	for _, r := range rows {
		ids = append(ids, idsOf(r.CreatorID)...)
	}
	by, err := refs(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.CombinedStatus{Sha: req.Sha, Statuses: []api.CommitStatus{}}
	for _, r := range rows {
		out.Statuses = append(out.Statuses, statusAPI(r, by))
	}
	out.State = combined(rows)
	return api.GetCombinedStatus200JSONResponse(out), nil
}

// combined: failure if any failed, else pending if any is (or none
// reported), else success.
func combined(rows []db.CommitStatus) api.StatusState {
	if len(rows) == 0 {
		return api.StatusPending
	}
	st := api.StatusSuccess
	for _, r := range rows {
		switch r.State {
		case "failure", "error":
			return api.StatusFailure
		case "pending":
			st = api.StatusPending
		}
	}
	return st
}

func statusAPI(r db.CommitStatus, by map[uuid.UUID]api.PrincipalRef) api.CommitStatus {
	out := api.CommitStatus{Id: r.ID, Sha: r.Sha, Context: r.Context, State: api.StatusState(r.State), Description: r.Description,
		TargetUrl: r.TargetUrl, Source: api.CommitStatusSource(r.Source), CreatedAt: r.CreatedAt}
	if r.CreatorID != nil {
		c := refOf(by, r.CreatorID)
		out.Creator = c
	}
	if r.CheckRunID != nil {
		out.CheckRunId = *r.CheckRunID
	}
	return out
}

func idsOf(ids ...*uuid.UUID) []uuid.UUID {
	var out []uuid.UUID
	for _, id := range ids {
		if id != nil {
			out = append(out, *id)
		}
	}
	return out
}

// checkStates are a commit's latest status in each context: of all, and
// of those Actions wrote, which alone satisfy a required status check
// whose source is Actions' (rules.StatusCheckParams.Source).
type checkStates struct {
	latest, actions map[string]string
	seq             map[string]int64 // latest's
}

func newCheckStates() *checkStates {
	return &checkStates{latest: map[string]string{}, actions: map[string]string{}, seq: map[string]int64{}}
}

// add is the latest status in a context from a source.
func (c *checkStates) add(context, source, state string, seq int64) {
	if source == string(api.StatusFromActions) {
		c.actions[context] = state
	}
	if n, ok := c.seq[context]; !ok || seq > n {
		c.latest[context], c.seq[context] = state, seq
	}
}

// from are the states that may satisfy a check from source.
func (c *checkStates) from(source string) map[string]string {
	if source == rules.SourceActions {
		return c.actions
	}
	return c.latest
}

// missingChecks are a required_status_checks rule's contexts that
// haven't succeeded on a head.
func missingChecks(p *rules.StatusCheckParams, states *checkStates) []string {
	var missing []string
	for _, c := range p.Contexts {
		src := p.Source(c)
		switch st, ok := states.from(src)[c]; {
		case !ok && src == rules.SourceActions && states.latest[c] != "":
			missing = append(missing, c+" hasn't reported from Actions")
		case !ok:
			missing = append(missing, c+" hasn't reported")
		case st != "success":
			missing = append(missing, c+" is "+st)
		}
	}
	slices.Sort(missing)
	return missing
}
