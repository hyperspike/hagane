package graphsvc

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/server"
)

// Search (server.GraphSearch): grep reads git, at the commit the branch's
// graph reflects, and places each line in the graph's declarations;
// semantic search ranks the graph's symbol embeddings.

const (
	defaultGrep = 50
	maxGrep     = 500
	grepLine    = 240 // characters of a matching line
)

// Grep searches a branch's files by text.
func (s *Service) Grep(ctx context.Context, r server.GraphRepo, p api.SearchGraphCodeParams) (api.GraphGrepResult, error) {
	if s.git == nil {
		return api.GraphGrepResult{}, &server.GraphNotFound{Msg: "This Hagane serves no source to search."}
	}
	if strings.TrimSpace(p.Pattern) == "" || len(strings.TrimSpace(p.Pattern)) < 2 {
		return api.GraphGrepResult{}, &server.GraphInvalid{Msg: "pattern needs at least two characters"}
	}
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphGrepResult{}, err
	}
	// The graph first: grep searches the commit it reflects.
	g, _, err := s.graph.Locate(ctx, c.Caller, c.ref, nil)
	if err != nil {
		return api.GraphGrepResult{}, mapErr(err)
	}
	limit := p.Limit
	if limit <= 0 {
		limit = defaultGrep
	}
	limit = min(limit, maxGrep)
	q := server.GrepQuery{Pattern: p.Pattern, Fixed: !p.Regex, IgnoreCase: !p.CaseSensitive, Max: limit + 1}
	if p.PathPrefix != "" {
		q.Paths = []string{strings.TrimPrefix(p.PathPrefix, "/")}
	}
	res, err := s.git.Grep(ctx, r.RepoKey, g.HeadCommit, q)
	if err != nil {
		return api.GraphGrepResult{}, err
	}
	out := api.GraphGrepResult{Ref: g.Ref, CommitId: g.HeadCommit, Matches: make([]api.GraphGrepMatch, 0, len(res.Matches)), Capped: res.Truncated}
	if len(res.Matches) > limit {
		res.Matches, out.Capped = res.Matches[:limit], true
	}
	var paths []string
	for i, m := range res.Matches {
		if i == 0 || m.Path != res.Matches[i-1].Path {
			paths = append(paths, m.Path)
		}
	}
	out.Files = len(paths)
	if len(paths) == 0 {
		return out, nil
	}
	_, at, err := s.graph.Locate(ctx, c.Caller, c.ref, paths)
	if err != nil {
		return api.GraphGrepResult{}, mapErr(err)
	}
	for _, m := range res.Matches {
		out.Matches = append(out.Matches, api.GraphGrepMatch{File: m.Path, Line: m.Line, Text: clip(strings.TrimSpace(m.Text)), Node: at(m.Path, m.Line)})
	}
	return out, nil
}

// clip cuts a line to grepLine characters, on a rune boundary.
func clip(s string) string {
	if utf8.RuneCountInString(s) <= grepLine {
		return s
	}
	return string([]rune(s)[:grepLine-1]) + "…"
}

// Semantic searches a branch's symbols by meaning.
func (s *Service) Semantic(ctx context.Context, r server.GraphRepo, p api.SearchGraphSemanticParams) (api.GraphSearchResult, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphSearchResult{}, err
	}
	g, ns, meta, err := s.graph.SearchNodesOpts(ctx, c.Caller, c.ref, codegraph.SearchOptions{Query: p.Q, Kinds: p.Kind, Limit: p.Limit,
		IncludeDocs: p.IncludeDocs, Names: p.Names})
	if errors.Is(err, codegraph.ErrSemanticUnavailable) {
		return api.GraphSearchResult{}, server.ErrSemanticUnavailable
	}
	if err != nil {
		return api.GraphSearchResult{}, mapErr(err)
	}
	out := api.GraphSearchResult{Ref: g.Ref, CommitId: g.HeadCommit, Nodes: nodes(ns), Model: meta.Model,
		MinSimilarity: meta.MinSimilarity, PendingEmbeddings: meta.Pending}
	if p.IncludeSource {
		if out.SourceNote, err = s.inlineSource(ctx, r, c, g, p.SourceChars, out.Nodes, false); err != nil {
			return api.GraphSearchResult{}, err
		}
	}
	return out, nil
}
