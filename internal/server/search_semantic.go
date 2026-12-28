package server

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/search"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Semantic issue search (docs/design/search.md, P4): issues and pull
// requests found by meaning as well as by their words. The matches an
// IssueSemantic finds are only candidates: they go through the issue
// search's own filters and permissions (search.Issues.Only), and each
// page is read under RLS, as for any search.

// IssueSemantic finds issues by meaning (internal/issuesem).
type IssueSemantic interface {
	// SimilarIssues are the issues in repos closest to q, most similar
	// first, at most q.Limit. With q.Like, it's those closest to that
	// issue, which isn't one of them; ErrIssueNotEmbedded when it hasn't
	// been embedded yet.
	SimilarIssues(ctx context.Context, repos []uuid.UUID, q IssueSemanticQuery) ([]IssueSimilar, error)
}

// IssueSemanticQuery is what to find issues like: words, or an issue.
type IssueSemanticQuery struct {
	Text  string
	Like  uuid.UUID
	Limit int
}

// IssueSimilar is an issue found, and its cosine similarity.
type IssueSimilar struct {
	ID         uuid.UUID
	Similarity float64
}

// ErrIssueNotEmbedded is an issue the embedder hasn't reached yet.
var ErrIssueNotEmbedded = errors.New("the issue isn't embedded yet")

const (
	// fuseText is how many of a search's best text matches its semantic
	// matches are fused with; pages past them are the text's alone.
	fuseText = 100
	// fuseSemantic is how many semantic matches a search fuses in.
	fuseSemantic = 50
	// rrfK damps reciprocal rank fusion, as is usual.
	rrfK = 60
)

// issueSearchRepos are the repos whose issues the request may read.
func issueSearchRepos(ctx context.Context) ([]uuid.UUID, error) {
	return q(ctx).IssueSearchRepos(ctx)
}

// semanticCandidates are the issues semantic search finds for sq that sq's
// filters keep and the request may read, most similar first. Any failure
// is logged and gives none: text search still answers.
func (s *Server) semanticCandidates(ctx context.Context, sq search.Issues, like uuid.UUID, limit int) []uuid.UUID {
	repos, err := issueSearchRepos(ctx)
	if err != nil || len(repos) == 0 {
		return nil
	}
	found, err := s.issueSem.SimilarIssues(ctx, repos, IssueSemanticQuery{Text: sq.Text, Like: like, Limit: limit})
	if err != nil {
		if !errors.Is(err, ErrIssueNotEmbedded) {
			slog.WarnContext(ctx, "semantic issue search", "err", err)
		}
		return nil
	}
	if len(found) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(found))
	for i, f := range found {
		ids[i] = f.ID
	}
	f := sq
	f.Text, f.Only, f.Sort, f.Desc = "", ids, "created", true
	kept, err := s.searcher().Issues(ctx, f, search.Page{Limit: len(ids)})
	if err != nil {
		slog.WarnContext(ctx, "semantic issue search", "err", err)
		return nil
	}
	ok := make(map[uuid.UUID]bool, len(kept.Items))
	for _, h := range kept.Items {
		ok[h.ID] = true
	}
	return slices.DeleteFunc(ids, func(id uuid.UUID) bool { return !ok[id] })
}

// fusedIssues is an issue search by best match with semantic matches fused
// in: the first fuseText text matches and the semantic ones, by reciprocal
// rank fusion, and after them the rest of the text matches. total counts
// the semantic matches the text didn't find.
func (s *Server) fusedIssues(ctx context.Context, sq search.Issues, p search.Page) (search.Hits, error) {
	text, err := s.searcher().Issues(ctx, sq, search.Page{Limit: fuseText})
	if err != nil {
		return search.Hits{}, err
	}
	sem := s.semanticCandidates(ctx, sq, uuid.Nil, fuseSemantic)
	if len(sem) == 0 {
		return s.searcher().Issues(ctx, sq, p)
	}
	score := map[uuid.UUID]float64{}
	order := []uuid.UUID{}
	add := func(id uuid.UUID, rank int) {
		if _, ok := score[id]; !ok {
			order = append(order, id)
		}
		score[id] += 1 / float64(rrfK+rank+1)
	}
	for i, h := range text.Items {
		add(h.ID, i)
	}
	inText := len(order)
	for i, id := range sem {
		add(id, i)
	}
	fused := slices.Clone(order)
	slices.SortStableFunc(fused, func(a, b uuid.UUID) int { return cmp.Compare(score[b], score[a]) })
	out := search.Hits{Total: text.Total + len(order) - inText, Items: []search.Hit{}}
	for _, id := range fused[min(p.Offset, len(fused)):min(p.Offset+p.Limit, len(fused))] {
		out.Items = append(out.Items, search.Hit{ID: id, Score: score[id]})
	}
	// Past the fused matches, the text's next ones.
	if more := p.Limit - len(out.Items); more > 0 && text.Total > len(text.Items) {
		rest, err := s.searcher().Issues(ctx, sq, search.Page{Offset: len(text.Items) + max(0, p.Offset-len(fused)), Limit: more})
		if err != nil {
			return search.Hits{}, err
		}
		out.Items = append(out.Items, rest.Items...)
	}
	return out, nil
}

// ListSimilarIssues is the listSimilarIssues operation: the issues and
// pull requests, in every repo the caller can read issues in, closest in
// meaning to this one, as duplicates are.
func (s *Server) ListSimilarIssues(ctx context.Context, req api.ListSimilarIssuesRequestObject) (api.ListSimilarIssuesResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if s.issueSem == nil {
		return nil, problem(http.StatusServiceUnavailable, "semantic_unavailable",
			"This Hagane has no embedding model for semantic search. Use searchIssues to search by words.")
	}
	limit := limitOr(req.Params.Limit)
	repos, err := issueSearchRepos(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.SimilarIssueList{Items: []api.IssueSearchHit{}}
	found, err := s.issueSem.SimilarIssues(ctx, repos, IssueSemanticQuery{Like: i.ID, Limit: limit})
	switch {
	case errors.Is(err, ErrIssueNotEmbedded):
		out.Pending = true
		return api.ListSimilarIssues200JSONResponse(out), nil
	case err != nil:
		return nil, internalError(err)
	}
	if len(found) == 0 {
		return api.ListSimilarIssues200JSONResponse(out), nil
	}
	ids := make([]uuid.UUID, len(found))
	sim := make(map[uuid.UUID]float64, len(found))
	for j, f := range found {
		ids[j], sim[f.ID] = f.ID, f.Similarity
	}
	// What the caller may read of them (an issue by repo.issues.read, a
	// pull request by it or repo.pulls.read), as an issue search finds it.
	kept, err := s.searcher().Issues(ctx, search.Issues{Only: ids, Sort: "created", Desc: true}, search.Page{Limit: len(ids)})
	if err != nil {
		return nil, internalError(err)
	}
	ok := make(map[uuid.UUID]bool, len(kept.Items))
	for _, h := range kept.Items {
		ok[h.ID] = true
	}
	ids = slices.DeleteFunc(ids, func(id uuid.UUID) bool { return !ok[id] })
	hits := search.Hits{}
	for _, id := range ids {
		hits.Items = append(hits.Items, search.Hit{ID: id, Score: sim[id]})
	}
	items, err := issueHits(ctx, hits)
	if err != nil {
		return nil, err
	}
	out.Items = items
	return api.ListSimilarIssues200JSONResponse(out), nil
}

// issueHits reads a page of issue hits under RLS, in hits' order, leaving
// out any gone or not the caller's to read since they were found.
func issueHits(ctx context.Context, h search.Hits) ([]api.IssueSearchHit, error) {
	out := []api.IssueSearchHit{}
	if len(h.Items) == 0 {
		return out, nil
	}
	rows, err := q(ctx).IssueHitsByID(ctx, hitIDs(h))
	if err != nil {
		return nil, internalError(err)
	}
	byID := make(map[uuid.UUID]db.IssueHitsByIDRow, len(rows))
	who := idSet{}
	for _, r := range rows {
		byID[r.ID] = r
		who.add(r.AuthorID, r.ImportAuthorID)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	for _, it := range h.Items {
		r, ok := byID[it.ID]
		if !ok {
			continue
		}
		hit := api.IssueSearchHit{Id: r.ID, Repository: api.RepositoryName{Owner: r.Owner, Name: r.Repo}, Number: r.Number,
			PullRequest: r.Kind == "pull", Title: r.Title, State: api.IssueState(r.State), Author: bylineOf(by, r.AuthorID, r.ImportAuthorID),
			Confidential: r.Confidential, Comments: int(r.Comments), Merged: r.Merged, Draft: r.Draft, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			Score: it.Score}
		if r.StateReason != nil {
			hit.StateReason = api.StateReason(*r.StateReason)
		}
		if r.ClosedAt != nil {
			hit.ClosedAt = *r.ClosedAt
		}
		out = append(out, hit)
	}
	return out, nil
}
