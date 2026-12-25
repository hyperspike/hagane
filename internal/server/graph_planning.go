package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Issues and projects in the code graph (docs/design/planning.md §6, PL5;
// 00158). The graph of a repo's default branch has a synthetic file,
// .hagane/planning, of its issues and their projects. Builds never write
// it. The graph queue follows issue, project and repo events into
// graph_planning, a build of the default branch queues a rewrite too, and
// RunGraphBuilds' planning worker rewrites that file alone, apart from the
// builds (GraphBuilder.WritePlanning).

// GraphPlanning is what enters a repo's planning file, as
// hagane_graph_planning reads it: the issues that aren't confidential, and
// the projects that may enter.
type GraphPlanning struct {
	Owner    string            `json:"owner"`
	Repo     string            `json:"repo"`
	Projects []PlanningProject `json:"projects"`
	Issues   []PlanningIssue   `json:"issues"`
}

// PlanningProject is a project with items of the repo's issues, or linked
// to the repo: a public one, or one of the repo's own org.
type PlanningProject struct {
	ID     string `json:"id"`
	Owner  string `json:"owner"`
	Number int64  `json:"number"`
	Title  string `json:"title"`
	Public bool   `json:"public"`
	Closed bool   `json:"closed"`
	// Linked to the repo (00173): such a project enters with items here or not.
	Linked bool `json:"linked,omitempty"`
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

// GraphPlanningBuild is a rewrite of a repo's planning files: Planning
// into the graph of Branch, the default branch, at its head, and none in
// any other branch's graph. A nil Planning removes them all.
type GraphPlanningBuild struct {
	Repo     GraphRepo
	Name     string
	Branch   string
	Planning *GraphPlanning
	// Changes keeps the merges' changes, read from gitdb once.
	Changes MergeChanges
}

// MergeChange is what a merge commit changed against its first parent:
// its paths, and per path the new side's lines it touched.
type MergeChange struct {
	Paths []string         `json:"-"`
	Lines map[string][]int `json:"lines"`
}

// MergeChanges keeps a repo's merge commits' changes (graph_merge_changes).
type MergeChanges interface {
	Get(ctx context.Context, commits []string) (map[string]MergeChange, error)
	Put(ctx context.Context, commit string, c MergeChange) error
}

// ErrGraphBusy is a graph held by a write that outlasted the wait: try
// again shortly.
var ErrGraphBusy = errors.New("graph: busy")

// mergeChanges are repo's, in Hagane's database, as the worker.
type mergeChanges struct {
	s    *Server
	repo uuid.UUID
}

func (m mergeChanges) Get(ctx context.Context, commits []string) (map[string]MergeChange, error) {
	rows, err := m.s.store.Queries().GraphMergeChanges(ctx, db.GraphMergeChangesParams{RepoID: m.repo, Commits: commits})
	if err != nil {
		return nil, err
	}
	out := make(map[string]MergeChange, len(rows))
	for _, r := range rows {
		c := MergeChange{Paths: r.Paths}
		if err := json.Unmarshal(r.Lines, &c.Lines); err != nil {
			return nil, fmt.Errorf("merge change %s: %w", r.CommitID, err)
		}
		out[r.CommitID] = c
	}
	return out, nil
}

func (m mergeChanges) Put(ctx context.Context, commit string, c MergeChange) error {
	lines, err := json.Marshal(c.Lines)
	if err != nil {
		return err
	}
	if c.Paths == nil {
		c.Paths = []string{}
	}
	return m.s.store.Queries().GraphMergeChangePut(ctx, db.GraphMergeChangePutParams{RepoID: m.repo, CommitID: commit,
		Paths: c.Paths, Lines: lines, Now: m.s.now()})
}

// GraphPlanningWritten is what a rewrite did. Partial says some merges'
// diffs were left to read in the next rewrite, which is queued.
type GraphPlanningWritten struct {
	Written, Partial bool
	Changed          int64
}

// Rewrites: a partial one's rest is queued this long after, and a repo
// whose rewrites failed this many times in a row is logged as an error.
// A busy graph is tried again this long after, and at most this many
// partial rewrites run in a row; planning has this many workers.
const (
	graphPlanningRest     = 30 * time.Second
	graphPlanningAlarm    = 6
	graphPlanningBusy     = 10 * time.Second
	graphPlanningPartials = 50
	graphPlanningWorkers  = 3
	graphPlanningRemoval  = time.Minute
)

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

// queueGraphPlanning queues a rewrite of repo's planning after delay,
// through qs: the worker's, or a request's. With branch, only a build of
// the default branch queues one; with linked, the repos whose issues link
// to repo's are queued too.
func (s *Server) queueGraphPlanning(ctx context.Context, qs *db.Queries, repo uuid.UUID, branch *string, delay time.Duration, linked bool) error {
	return qs.GraphPlanningQueue(ctx, db.GraphPlanningQueueParams{RepoID: repo, Branch: branch, Now: s.now(),
		Delay: pgtype.Interval{Microseconds: delay.Microseconds(), Valid: true}, Linked: linked})
}

// WriteGraphPlanning claims the planning rewrite due first and runs it,
// and says whether there was one. Its own failure is recorded on its row,
// to be tried again with backoff, and never given up.
//
// When what enters can't be read, the repo's planning files are taken
// out, not left as they were: a rewrite is how a confidential or deleted
// issue leaves the graph, so a stale file must not stay while it fails.
func (s *Server) WriteGraphPlanning(ctx context.Context, b GraphBuilder) (bool, error) {
	qs := s.store.Queries()
	rows, err := qs.GraphPlanningClaim(ctx, db.GraphPlanningClaimParams{Now: s.now(),
		Lease: pgtype.Interval{Microseconds: graphBuildLease.Microseconds(), Valid: true}})
	if err != nil || len(rows) == 0 {
		return false, err
	}
	c := rows[0]
	repo := GraphRepo{RepoKey: RepoKey{ID: c.RepoID.String(), GitdbID: c.GitdbID}, OrgID: c.OrgID.String(), DefaultBranch: c.Branch}
	bctx, cancel := context.WithTimeout(ctx, graphBuildTimeout)
	build := GraphPlanningBuild{Repo: repo, Name: c.Name, Branch: c.Branch, Changes: mergeChanges{s, c.RepoID}}
	var w GraphPlanningWritten
	build.Planning, err = s.planningSource(bctx, c.RepoID, c.Branch)
	if err != nil {
		err = fmt.Errorf("read the planning: %w", err)
	} else {
		w, err = b.WritePlanning(bctx, build)
	}
	cancel()
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	msg := ""
	switch {
	case errors.Is(err, ErrGraphBusy):
		// A build holds a graph: again shortly, without counting a failure.
		if qerr := s.queueGraphPlanning(ctx, qs, c.RepoID, nil, graphPlanningBusy, false); qerr != nil {
			msg = err.Error() + "; " + qerr.Error()
		}
	case err != nil:
		// Fail closed: take the repo's planning out, with a context of its
		// own (the rewrite's may be what ran out), and try again later.
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), graphPlanningRemoval)
		build.Planning = nil
		if _, derr := b.WritePlanning(rctx, build); derr != nil {
			err = fmt.Errorf("%w; and taking it out: %w", err, derr)
		}
		rcancel()
		msg = err.Error()
		log := slog.Warn
		if c.Attempts >= graphPlanningAlarm {
			log = slog.Error
		}
		log("graph planning: write failed", "repo", c.Owner+"/"+c.Name, "attempt", c.Attempts, "err", err)
	default:
		queued, qerr := qs.GraphPlanningPartial(ctx, db.GraphPlanningPartialParams{RepoID: c.RepoID, Now: s.now(),
			Delay: pgtype.Interval{Microseconds: graphPlanningRest.Microseconds(), Valid: true}, Most: graphPlanningPartials,
			Partial: w.Partial})
		switch {
		case qerr != nil:
			slog.Warn("graph planning: queue the rest", "repo", c.Owner+"/"+c.Name, "err", qerr)
		case w.Partial && !queued:
			slog.Warn("graph planning: partial rewrites in a row hit the limit; the rest waits for the repo's next change",
				"repo", c.Owner+"/"+c.Name, "partials", graphPlanningPartials)
		}
	}
	return true, qs.GraphPlanningDone(context.WithoutCancel(ctx), db.GraphPlanningDoneParams{RepoID: c.RepoID,
		QueuedAt: c.QueuedAt, Err: msg, Now: s.now()})
}

// planningSource is what enters a repo's planning file: graphPlanning,
// unless a test says otherwise.
func (s *Server) planningSource(ctx context.Context, repo uuid.UUID, branch string) (*GraphPlanning, error) {
	if s.planningFrom != nil {
		return s.planningFrom(ctx, repo, branch)
	}
	return s.graphPlanning(ctx, repo, branch)
}

// wakeGraphPlanning wakes a planning worker a moment from now, after the
// request that queued a rewrite has committed.
func (s *Server) wakeGraphPlanning() {
	time.AfterFunc(time.Second, func() {
		select {
		case s.planWake <- struct{}{}:
		default:
		}
	})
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
