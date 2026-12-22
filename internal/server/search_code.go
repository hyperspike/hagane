package server

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/search"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Code search across repos (docs/design/search.md, P3): the repos whose
// code the request may read, from Postgres, then each one's graph search
// (GraphSearch, as searchGraphCode and searchGraphSemantic use), a few at
// once, merged. The fan-out is the distributed index's shape too, with
// the graph's per-repo searches as the shards.

const (
	// codeSearchRepos bounds a search's fan-out. A semantic search asks
	// for its query's embedding per repo, which the provider's
	// embeddings.QueryCache answers once (cmd/hagane).
	codeSearchRepos   = 50
	codeSearchWorkers = 8
)

// codeTarget is one repo a code search reads, at a branch.
type codeTarget struct {
	repo   *repoRow
	branch string
}

// codeTargets are the repos a code search covers, at most max, and how
// many more it names that it won't. Reads of the request's transaction
// happen here, before the fan-out: the graph's searches don't use it.
func codeTargets(ctx context.Context, repos []search.RepoName, orgs []string, branch string, max int) (
	targets []codeTarget, counts api.CodeSearchRepos, err error) {
	arg := db.CodeSearchReposParams{Repos: []string{}, Orgs: lowerAll(orgs), Lim: int32(max + 1)}
	for _, r := range repos {
		arg.Repos = append(arg.Repos, strings.ToLower(r.Owner+"/"+r.Name))
	}
	rows, err := q(ctx).CodeSearchRepos(ctx, arg)
	if err != nil {
		return nil, counts, internalError(err)
	}
	if len(rows) > max {
		// Count the rest only when there are some.
		arg.Lim = 10000
		all, err := q(ctx).CodeSearchRepos(ctx, arg)
		if err != nil {
			return nil, counts, internalError(err)
		}
		rows, counts.NotSearched = rows[:max], len(all)-max
	}
	for _, row := range rows {
		r := fromGetRepo(db.GetRepoRow(row))
		b, err := graphBranch(r, branch)
		if err != nil {
			return nil, counts, err
		}
		targets = append(targets, codeTarget{repo: r, branch: b})
	}
	return targets, counts, nil
}

// fanOut runs read on each target, codeSearchWorkers at once. A target
// with no graph is counted, not an error; the first other error is
// returned.
func fanOut[R any](ctx context.Context, targets []codeTarget, read func(context.Context, codeTarget) (R, error)) (
	out []R, withoutGraph int, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make([]R, len(targets))
	errs := make([]error, len(targets))
	sem := make(chan struct{}, codeSearchWorkers)
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			results[i], errs[i] = read(ctx, t)
			if errs[i] != nil && !errors.Is(errs[i], ErrNoGraph) {
				cancel()
			}
		}()
	}
	wg.Wait()
	for i, e := range errs {
		switch {
		case e == nil:
			out = append(out, results[i])
		case errors.Is(e, ErrNoGraph):
			withoutGraph++
		case err == nil || errors.Is(err, context.Canceled):
			err = graphError(e, targets[i].branch)
		}
	}
	return out, withoutGraph, err
}

func repoName(r *repoRow) api.RepositoryName {
	return api.RepositoryName{Owner: r.Owner, Name: r.Name}
}

func (s *Server) SearchCode(ctx context.Context, req api.SearchCodeRequestObject) (api.SearchCodeResponseObject, error) {
	sq, err := search.ParseCode(string(req.Params.Q))
	if err != nil {
		return nil, badQuery(err)
	}
	limit := limitOr(req.Params.Limit)
	targets, counts, err := codeTargets(ctx, sq.Repos, sq.Orgs, sq.Branch, codeSearchRepos)
	if err != nil {
		return nil, err
	}
	out := api.CodeSearchResult{Items: []api.CodeSearchMatch{}}
	if s.graph == nil {
		counts.WithoutGraph = len(targets)
		out.Repositories = counts
		return api.SearchCode200JSONResponse(out), nil
	}
	type found struct {
		t   codeTarget
		res api.GraphGrepResult
	}
	// Each repo gives up to limit+1 lines, so a cut anywhere shows.
	res, none, err := fanOut(ctx, targets, func(ctx context.Context, t codeTarget) (found, error) {
		g, err := s.graph.Grep(ctx, graphRepo(ctx, t.repo), api.SearchGraphCodeParams{Ref: api.GraphBranchParam(t.branch),
			Pattern: sq.Pattern, Regex: sq.Regex, CaseSensitive: sq.CaseSensitive, PathPrefix: sq.Path, Limit: limit + 1})
		return found{t, g}, err
	})
	if err != nil {
		return nil, err
	}
	counts.WithoutGraph, counts.Searched = none, len(res)
	out.Repositories = counts
	// Targets came by owner and name, and each repo's lines by path and
	// line, so appending in order keeps the order the spec promises.
	for _, f := range res {
		out.Capped = out.Capped || f.res.Capped
		for _, m := range f.res.Matches {
			out.Items = append(out.Items, api.CodeSearchMatch{Repository: repoName(f.t.repo), Ref: f.res.Ref, CommitId: f.res.CommitId,
				File: m.File, Line: m.Line, Node: m.Node, Text: m.Text})
		}
	}
	if len(out.Items) > limit {
		out.Items, out.Capped = out.Items[:limit], true
	}
	return api.SearchCode200JSONResponse(out), nil
}

func (s *Server) SearchCodeSemantic(ctx context.Context, req api.SearchCodeSemanticRequestObject) (api.SearchCodeSemanticResponseObject, error) {
	sq, err := search.ParseSymbols(string(req.Params.Q))
	if err != nil {
		return nil, badQuery(err)
	}
	limit := limitOr(req.Params.Limit)
	targets, counts, err := codeTargets(ctx, sq.Repos, sq.Orgs, sq.Branch, codeSearchRepos)
	if err != nil {
		return nil, err
	}
	out := api.CodeSymbolResult{Items: []api.CodeSymbolMatch{}}
	if s.graph == nil {
		counts.WithoutGraph = len(targets)
		out.Repositories = counts
		return api.SearchCodeSemantic200JSONResponse(out), nil
	}
	type found struct {
		t   codeTarget
		res api.GraphSearchResult
	}
	res, none, err := fanOut(ctx, targets, func(ctx context.Context, t codeTarget) (found, error) {
		g, err := s.graph.Semantic(ctx, graphRepo(ctx, t.repo), api.SearchGraphSemanticParams{Ref: api.GraphBranchParam(t.branch),
			Q: sq.Text, Kind: sq.Kinds, Limit: limit})
		return found{t, g}, err
	})
	if errors.Is(err, ErrSemanticUnavailable) {
		return nil, problem(http.StatusServiceUnavailable, "semantic_unavailable",
			"This Hagane has no embedding model for semantic search. Use searchCode to search by text.")
	}
	if err != nil {
		return nil, err
	}
	counts.WithoutGraph, counts.Searched = none, len(res)
	out.Repositories = counts
	for _, f := range res {
		out.PendingEmbeddings += f.res.PendingEmbeddings
		if out.Model == "" {
			out.Model = f.res.Model
		}
		for _, n := range f.res.Nodes {
			out.Items = append(out.Items, api.CodeSymbolMatch{Repository: repoName(f.t.repo), Ref: f.res.Ref, CommitId: f.res.CommitId, Node: n})
		}
	}
	// Most similar first; a match without a similarity last; then by repo,
	// as the fan-out gave them.
	slices.SortStableFunc(out.Items, func(a, b api.CodeSymbolMatch) int {
		return cmp.Compare(similarity(b.Node), similarity(a.Node))
	})
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
	}
	return api.SearchCodeSemantic200JSONResponse(out), nil
}

func similarity(n api.GraphNode) float32 {
	if n.Similarity == nil {
		return -1
	}
	return *n.Similarity
}
