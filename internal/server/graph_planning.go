package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Issues and projects in the code graph (docs/design/planning.md §6, PL5;
// 00158). The graph of a repo's default branch has a synthetic file,
// .hagane/planning, of its issues and their projects. Every build of the
// default branch writes it; between builds, the graph queue follows issue
// and project events into graph_planning, and RunGraphBuilds' workers
// rewrite that file alone (GraphBuilder.WritePlanning).

// GraphPlanning is what enters a repo's planning file, as
// hagane_graph_planning reads it: the issues that aren't confidential, and
// the projects that may enter.
type GraphPlanning struct {
	Owner    string            `json:"owner"`
	Repo     string            `json:"repo"`
	Projects []PlanningProject `json:"projects"`
	Issues   []PlanningIssue   `json:"issues"`
}

// PlanningProject is a project with items of the repo's issues: a public
// one, or one of the repo's own org.
type PlanningProject struct {
	ID     string `json:"id"`
	Owner  string `json:"owner"`
	Number int64  `json:"number"`
	Title  string `json:"title"`
	Public bool   `json:"public"`
	Closed bool   `json:"closed"`
}

// PlanningIssue is an issue of the repo.
type PlanningIssue struct {
	Number      int64          `json:"number"`
	Title       string         `json:"title"`
	State       string         `json:"state"`
	StateReason string         `json:"state_reason"`
	Type        string         `json:"type"`
	Labels      []string       `json:"labels"`
	Fields      map[string]any `json:"fields"`
	// Parent and the links name an issue of the repo by Number, or one of
	// a public repo of the owner by Ref.
	Parent    *PlanningRef   `json:"parent"`
	BlockedBy []PlanningRef  `json:"blocked_by"`
	Blocking  []PlanningRef  `json:"blocking"`
	Related   []PlanningRef  `json:"related"`
	Projects  []PlanningItem `json:"projects"`
	// Merges are the merged pull requests that close it.
	Merges []PlanningMerge `json:"merges"`
}

// PlanningRef is the other end of a link.
type PlanningRef struct {
	Number int64  `json:"number,omitempty"`
	Ref    string `json:"ref,omitempty"`
	State  string `json:"state"`
}

// PlanningItem is the issue in a project: its status there, and the
// iterations it is in.
type PlanningItem struct {
	ProjectID  string              `json:"project_id"`
	Project    string              `json:"project"` // owner/N
	Title      string              `json:"title"`
	Status     string              `json:"status"`
	Iterations []PlanningIteration `json:"iterations"`
}

// PlanningIteration is one iteration of an iteration field.
type PlanningIteration struct {
	ID        string `json:"id"`
	Field     string `json:"field"`
	Title     string `json:"title"`
	StartDate string `json:"start_date"`
	Duration  int    `json:"duration"`
}

// PlanningMerge is a merged pull request, by its number and the commit
// that merged it.
type PlanningMerge struct {
	Pull   int64  `json:"pull"`
	Commit string `json:"commit"`
	Method string `json:"method"`
}

// GraphPlanningBuild is a planning file to write on its own, at the
// branch graph's head.
type GraphPlanningBuild struct {
	Repo     GraphRepo
	Name     string
	Branch   string
	Planning *GraphPlanning
}

// graphPlanning is what enters repo's planning file on branch, as the
// worker reads it; nil unless branch is the repo's default.
func (s *Server) graphPlanning(ctx context.Context, repo uuid.UUID, branch string) (*GraphPlanning, error) {
	b, err := s.store.Queries().GraphPlanning(ctx, db.GraphPlanningParams{RepoID: repo, Branch: branch})
	if err != nil || len(b) == 0 || string(b) == "null" {
		return nil, err
	}
	var p GraphPlanning
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("graph planning: %w", err)
	}
	return &p, nil
}

// WriteGraphPlanning claims the planning rewrite due first and runs it,
// and says whether there was one. Its own failure is recorded on its row.
func (s *Server) WriteGraphPlanning(ctx context.Context, b GraphBuilder) (bool, error) {
	qs := s.store.Queries()
	rows, err := qs.GraphPlanningClaim(ctx, db.GraphPlanningClaimParams{Now: s.now(),
		Lease: pgtype.Interval{Microseconds: graphBuildLease.Microseconds(), Valid: true}})
	if err != nil || len(rows) == 0 {
		return false, err
	}
	c := rows[0]
	repo := GraphRepo{RepoKey: RepoKey{ID: c.RepoID.String(), GitdbID: c.GitdbID}, OrgID: c.OrgID.String()}
	bctx, cancel := context.WithTimeout(ctx, graphBuildTimeout)
	pl, err := s.graphPlanning(bctx, c.RepoID, c.Branch)
	if err == nil && pl != nil {
		_, err = b.WritePlanning(bctx, GraphPlanningBuild{Repo: repo, Name: c.Name, Branch: c.Branch, Planning: pl})
	}
	cancel()
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	msg := ""
	if err != nil {
		msg = err.Error()
		slog.Warn("graph planning: write failed", "repo", c.Owner+"/"+c.Name, "attempt", c.Attempts, "err", err)
	}
	return true, qs.GraphPlanningDone(context.WithoutCancel(ctx), db.GraphPlanningDoneParams{RepoID: c.RepoID,
		QueuedAt: c.QueuedAt, Err: msg, Now: s.now()})
}

// readableProjects are the projects whose part of r's planning file the
// request may read (hagane_graph_readable_projects). A failure reads none:
// the graph then shows no project.
func readableProjects(ctx context.Context, repo string) []string {
	id, err := uuid.Parse(repo)
	if err != nil {
		return nil
	}
	ids, err := q(ctx).GraphReadableProjects(ctx, id)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.WarnContext(ctx, "graph: readable projects", "repo", repo, "err", err)
		}
		return nil
	}
	out := make([]string, 0, len(ids))
	for _, p := range ids {
		out = append(out, p.String())
	}
	return out
}

// ListGraphIssuesTouching is the listGraphIssuesTouching operation:
// issues_touching.
func (s *Server) ListGraphIssuesTouching(ctx context.Context, req api.ListGraphIssuesTouchingRequestObject) (api.ListGraphIssuesTouchingResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-issues-touching", p.IfNoneMatch, func(repo GraphRepo) (api.GraphIssuesTouching, error) {
		return s.graph.IssuesTouching(ctx, repo, req.Key, p)
	})
	if err != nil || same {
		return api.ListGraphIssuesTouching304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphIssuesTouching200JSONResponse{Body: body, Headers: api.ListGraphIssuesTouching200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// GetGraphIssueCode is the getGraphIssueCode operation: code_of.
func (s *Server) GetGraphIssueCode(ctx context.Context, req api.GetGraphIssueCodeRequestObject) (api.GetGraphIssueCodeResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-issue-code", p.IfNoneMatch, func(repo GraphRepo) (api.GraphIssueCode, error) {
		out, err := s.graph.IssueCode(ctx, repo, req.Number, p)
		if errors.Is(err, ErrNoNode) {
			return out, problem(http.StatusNotFound, "not_found", fmt.Sprintf("The graph of %s has no issue #%d. "+
				"It has the repo's issues that aren't confidential, on the default branch, for readers of its issues.", p.Ref, req.Number))
		}
		return out, err
	})
	if err != nil || same {
		return api.GetGraphIssueCode304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphIssueCode200JSONResponse{Body: body, Headers: api.GetGraphIssueCode200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// ListGraphBlockedNear is the listGraphBlockedNear operation: blocked_near.
func (s *Server) ListGraphBlockedNear(ctx context.Context, req api.ListGraphBlockedNearRequestObject) (api.ListGraphBlockedNearResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-blocked-near", p.IfNoneMatch, func(repo GraphRepo) (api.GraphBlockedNear, error) {
		return s.graph.BlockedNear(ctx, repo, p)
	})
	if err != nil || same {
		return api.ListGraphBlockedNear304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphBlockedNear200JSONResponse{Body: body, Headers: api.ListGraphBlockedNear200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}
