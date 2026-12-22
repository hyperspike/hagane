package server

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Review tiers (S5, G6; docs/design/s5-graph.md §3.3). A pull request's
// tier is low, medium or high: the review_tier rules of the rulesets on
// its base branch set a floor by the paths it changes, and its impact on
// the base branch's code graph can only raise it.

// The graph's thresholds: medium at any dependent or two communities;
// high at these.
const (
	tierHighDependents     = 25
	tierHighDependentFiles = 10
	tierHighCommunities    = 4
	tierMaxPaths           = 20
)

// tierTarget is what a pull request's tier is computed from.
type tierTarget struct {
	graph            GraphRepo
	sets             []rules.Ruleset
	repo             rules.Repo
	baseRef, headRef string // headRef is empty for a fork's pull request
	baseSha, headSha string
	files            []api.FileStat // from the merge base to the head
}

// tiered is a pull request's tier, and the rules that set it.
type tiered struct {
	api.PullReviewTier
	rules []rules.TierRule
}

func (s *Server) reviewTier(ctx context.Context, t tierTarget) (tiered, error) {
	out := tiered{PullReviewTier: api.PullReviewTier{Tier: api.TierLow, Floor: api.TierLow, Rulesets: []string{},
		Reasons: []api.ReviewTierReason{}, BaseSha: t.baseSha, HeadSha: t.headSha,
		Graph: api.ReviewTierGraph{State: api.TierGraphNotBuilt, DeletedTests: []string{}}}}
	var changed, deletedTests []string
	for _, f := range t.files {
		changed = append(changed, f.Path)
		if f.OldPath != "" && f.OldPath != f.Path {
			changed = append(changed, f.OldPath)
		}
		if f.Status == api.FileStatStatusDeleted && testPath(f.Path) {
			deletedTests = append(deletedTests, f.Path)
		}
	}
	raise := func(tier, source, summary, ruleset string, paths []string) {
		r := api.ReviewTierReason{Source: api.ReviewTierReasonSource(source), Tier: api.ReviewTier(tier), Summary: summary}
		if ruleset != "" {
			r.Ruleset = ruleset
		}
		if len(paths) > 0 {
			r.Paths, r.PathsCount = paths[:min(len(paths), tierMaxPaths)], len(paths)
		}
		out.Reasons = append(out.Reasons, r)
		if rules.TierRank(tier) > rules.TierRank(string(out.Tier)) {
			out.Tier = api.ReviewTier(tier)
		}
	}

	// The floor: the review_tier rules' paths.
	out.rules = rules.TierRules(t.sets, t.repo, fullRef(t.baseRef))
	for _, r := range out.rules {
		if !slices.Contains(out.Rulesets, r.Ruleset) {
			out.Rulesets = append(out.Rulesets, r.Ruleset)
		}
		floor, matched := r.Params.Floor(changed)
		for _, tier := range []string{rules.TierHigh, rules.TierMedium} {
			if ps := matched[tier]; len(ps) > 0 && rules.TierRank(tier) >= rules.TierRank(floor) {
				raise(tier, "path", fmt.Sprintf("%s %s the %s paths of %s.", count(len(ps), "changed file"), verb(len(ps), "match"), tier, r.Ruleset), r.Ruleset, ps)
			}
		}
		if rules.TierRank(floor) > rules.TierRank(string(out.Floor)) {
			out.Floor = api.ReviewTier(floor)
		}
	}

	// The graph raises it.
	if len(deletedTests) > 0 {
		out.Graph.DeletedTests = deletedTests[:min(len(deletedTests), tierMaxPaths)]
		raise(rules.TierHigh, "graph", fmt.Sprintf("Deletes %s.", count(len(deletedTests), "test file")), "", deletedTests)
	}
	if s.graph != nil {
		im, err := s.graph.Impact(ctx, t.graph, GraphImpactInput{Base: t.baseRef, Head: t.headRef, Files: changed})
		switch {
		case errors.Is(err, ErrNoGraph):
		case err != nil:
			return out, err
		default:
			g := &out.Graph
			g.State, g.BaseCommitId = api.TierGraphUsed, im.BaseCommitId
			mode := api.TierModeGraph
			if im.Mode == api.Files {
				mode = api.TierModeFiles
			}
			g.Mode = mode
			g.Dependents, g.DependentFiles, g.Communities = im.Dependents, len(im.DependentFiles), len(im.Communities)
			switch {
			case g.Dependents >= tierHighDependents:
				raise(rules.TierHigh, "graph", fmt.Sprintf("%d declarations depend on what it changes.", g.Dependents), "", nil)
			case g.DependentFiles >= tierHighDependentFiles:
				raise(rules.TierHigh, "graph", fmt.Sprintf("%d files depend on what it changes.", g.DependentFiles), "", nil)
			case g.Dependents > 0:
				raise(rules.TierMedium, "graph", fmt.Sprintf("%s in other files %s on what it changes.", count(g.Dependents, "declaration"), verb(g.Dependents, "depend")), "", nil)
			}
			switch {
			case g.Communities >= tierHighCommunities:
				raise(rules.TierHigh, "graph", fmt.Sprintf("It touches %d communities of the code.", g.Communities), "", nil)
			case g.Communities >= 2:
				raise(rules.TierMedium, "graph", fmt.Sprintf("It touches %d communities of the code.", g.Communities), "", nil)
			}
		}
		// A build of either branch still to come can change it.
		builds, err := s.store.Queries().GraphBuildsOf(ctx, db.GraphBuildsOfParams{RepoID: uuid.MustParse(t.graph.ID), Now: s.now()})
		if err != nil {
			return out, internalError(err)
		}
		for _, b := range builds {
			if b.Branch != t.baseRef && (t.headRef == "" || b.Branch != t.headRef) {
				continue
			}
			if b.State == "failed" {
				out.Graph.State, out.Graph.BuildRef, out.Graph.BuildError = api.TierGraphFailed, b.Branch, b.LastError
				break
			}
			out.Graph.State, out.Graph.BuildRef = api.TierGraphBuilding, b.Branch
		}
	}
	slices.SortStableFunc(out.Reasons, func(a, b api.ReviewTierReason) int {
		return rules.TierRank(string(b.Tier)) - rules.TierRank(string(a.Tier))
	})
	return out, nil
}

// testPath says a path is a test file, by the conventions of the
// languages the graph extracts.
func testPath(p string) bool {
	base := path.Base(p)
	for _, dir := range strings.Split(path.Dir(p), "/") {
		if dir == "test" || dir == "tests" || dir == "__tests__" || dir == "spec" {
			return true
		}
	}
	stem := strings.TrimSuffix(base, path.Ext(base))
	return strings.HasSuffix(stem, "_test") || strings.HasPrefix(stem, "test_") || strings.HasSuffix(stem, ".test") ||
		strings.HasSuffix(stem, ".spec") || strings.HasSuffix(stem, "Test") || strings.HasSuffix(stem, "Tests") ||
		strings.HasSuffix(stem, "_spec")
}

// required is the approvals merging needs at the tier: the most of the
// active review_tier rules' count for it and the pull_request rules'.
func (t tiered) required(prs []rules.PRRule) int {
	n := 0
	for _, r := range t.rules {
		if !r.Evaluate {
			n = max(n, r.Params.Approvals.For(string(t.Tier)))
		}
	}
	for _, p := range prs {
		if p.Checks == nil && !p.Evaluate {
			n = max(n, p.Params.RequiredApprovals)
		}
	}
	return n
}

// GetPullReviewTier is the getPullReviewTier operation.
func (s *Server) GetPullReviewTier(ctx context.Context, req api.GetPullReviewTierRequestObject) (api.GetPullReviewTierResponseObject, error) {
	sc := s.issueScope(ctx)
	if !sc.has("repo.pulls.read") {
		return nil, noPull(req.Number)
	}
	pr, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	i, _, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).RepoRulesets(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	sets, rrepo := repoRulesets(rows), rules.Repo{Name: sc.repo.Name, DefaultBranch: sc.repo.DefaultBranch}
	t := tierTarget{graph: graphRepo(ctx, sc.repo), sets: sets, repo: rrepo, baseRef: pr.Base.Ref, baseSha: pr.Base.Sha,
		headSha: pr.Head.Sha}
	if !pr.Head.CrossRepo {
		t.headRef = pr.Head.Ref
	}
	if pr.Head.Sha != "" && pr.Base.Sha != "" {
		view, _, err := s.git.CompareView(ctx, sc.repo.key(), pr.Base.Sha, pr.Head.Sha, true, false)
		if err != nil {
			return nil, gitError(err)
		}
		t.files = view.Files
	}
	out, err := s.reviewTier(ctx, t)
	if err != nil {
		return nil, err
	}
	prs := rules.PullRequests(sets, rrepo, fullRef(pr.Base.Ref))
	out.RequiredApprovals = out.required(prs)
	dismiss := false
	for _, r := range prs {
		dismiss = dismiss || (r.Checks == nil && !r.Evaluate && r.Params.DismissStale)
	}
	approvers, _, err := s.approvers(ctx, sc, i, pr.Head.Sha, dismiss)
	if err != nil {
		return nil, err
	}
	out.Approvals = len(approvers)
	return api.GetPullReviewTier200JSONResponse(out.PullReviewTier), nil
}

// graphBuilds are the repo's graph builds that aren't done.
func (s *Server) graphBuilds(ctx context.Context, repo uuid.UUID) ([]api.GraphBuild, error) {
	rows, err := s.store.Queries().GraphBuildsOf(ctx, db.GraphBuildsOfParams{RepoID: repo, Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]api.GraphBuild, 0, len(rows))
	for _, r := range rows {
		b := api.GraphBuild{Ref: r.Branch, CommitId: r.CommitID, State: api.GraphBuildState(r.State), Attempts: int(r.Attempts),
			LastError: r.LastError, QueuedAt: r.QueuedAt}
		if r.State == "building" && r.StartedAt.Unix() != 0 {
			b.StartedAt = r.StartedAt
		}
		if r.State == "failed" && r.FailedAt.Unix() != 0 {
			b.FailedAt = r.FailedAt
		}
		out = append(out, b)
	}
	return out, nil
}

// runTier is the review tier of the pull request a run is for, or "" when
// the run is for none or its tier can't be found (it then waits, under
// agent_approval tier).
func (s *Server) runTier(ctx context.Context, repo uuid.UUID, key RepoKey, defaultBranch string, t trigger) string {
	if t.number == 0 || t.before == "" || t.sha == "" {
		return ""
	}
	qs := s.store.Queries()
	name, err := qs.ActionsRepoName(ctx, repo)
	if err != nil {
		return ""
	}
	rows, err := qs.RepoRulesets(ctx, repo)
	if err != nil {
		return ""
	}
	view, _, err := s.git.CompareView(ctx, key, t.before, t.sha, true, false)
	if err != nil {
		return ""
	}
	tt := tierTarget{graph: GraphRepo{RepoKey: key}, sets: repoRulesets(rows), repo: rules.Repo{Name: name, DefaultBranch: defaultBranch},
		baseRef: t.baseRef, baseSha: t.before, headSha: t.sha, files: view.Files}
	if !t.fork {
		tt.headRef = t.headRef
	}
	out, err := s.reviewTier(ctx, tt)
	if err != nil {
		return ""
	}
	return string(out.Tier)
}

// count is n of noun, plural when n isn't 1.
func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// verb is a present-tense verb agreeing with n things.
func verb(n int, v string) string {
	if n != 1 {
		return v
	}
	if strings.HasSuffix(v, "ch") || strings.HasSuffix(v, "sh") || strings.HasSuffix(v, "s") {
		return v + "es"
	}
	return v + "s"
}
