package graphsvc

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/server"
)

var _ server.GraphTextSearch = (*Service)(nil)

// textSearchFiles bounds the files one search across repos reads lines
// from: a match is a line, and most files that match hold several.
const textSearchFiles = 500

// GrepRepos searches the targets' branch text, indexed as each graph was
// built (codegraph.IndexText), in one query: each repo's lines in path and
// line order, the repos in the targets' order. A target whose text isn't
// indexed gets nil. Lines are placed in their declarations when the graph
// is at the commit its text is.
func (s *Service) GrepRepos(ctx context.Context, targets []server.GraphTarget, q server.GraphGrepQuery) ([]*api.GraphGrepResult, error) {
	out := make([]*api.GraphGrepResult, len(targets))
	if len(targets) == 0 {
		return out, nil
	}
	if len(strings.TrimSpace(q.Pattern)) < 2 {
		return nil, &server.GraphInvalid{Msg: "pattern needs at least two characters"}
	}
	expr := regexp.QuoteMeta(q.Pattern)
	if q.Regex {
		expr = q.Pattern
	}
	if !q.CaseSensitive {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, &server.GraphInvalid{Msg: fmt.Sprintf("pattern is not a valid regular expression: %v", err)}
	}
	c, err := readerOf(targets)
	if err != nil {
		return nil, err
	}
	refs := make([]codegraph.TextRef, len(targets))
	for i, t := range targets {
		refs[i] = codegraph.TextRef{RepoID: c.Grants.ReadRepos[i], Ref: t.Branch}
	}
	indexed, err := s.graph.TextRefs(ctx, c, refs)
	if err != nil {
		return nil, mapErr(err)
	}
	commits := map[codegraph.TextRef]string{}
	for _, r := range indexed {
		commits[codegraph.TextRef{RepoID: r.RepoID, Ref: r.Ref}] = r.Commit
	}
	// The indexed targets, in the targets' order, which SearchText keeps.
	var search []codegraph.TextRef
	var ord []int // search's index into targets
	for i, r := range refs {
		commit, ok := commits[r]
		if !ok {
			continue
		}
		out[i] = &api.GraphGrepResult{Ref: r.Ref, CommitId: commit, Matches: []api.GraphGrepMatch{}}
		search = append(search, codegraph.TextRef{RepoID: r.RepoID, Ref: r.Ref, Commit: commit})
		ord = append(ord, i)
	}
	if len(search) == 0 {
		return out, nil
	}
	files, err := s.graph.SearchText(ctx, c, search, codegraph.GrepInput{Pattern: q.Pattern, Regex: q.Regex,
		CaseSensitive: q.CaseSensitive, PathPrefix: strings.TrimPrefix(q.PathPrefix, "/")}, textSearchFiles+1)
	if err != nil {
		return nil, mapErr(err)
	}
	capped := len(files) > textSearchFiles
	if capped {
		files = files[:textSearchFiles]
	}
	paths := map[int][]string{}
	n := 0
files:
	for _, f := range files {
		r := out[ord[f.Ord]]
		counted := false
		for line, text := range strings.Split(f.Content, "\n") {
			if !re.MatchString(text) {
				continue
			}
			if n == q.Limit {
				capped = true
				break files
			}
			r.Matches = append(r.Matches, api.GraphGrepMatch{File: f.Path, Line: line + 1, Text: clip(strings.TrimSpace(text))})
			n++
			if !counted {
				r.Files++
				paths[ord[f.Ord]] = append(paths[ord[f.Ord]], f.Path)
				counted = true
			}
		}
	}
	if capped {
		// Which repo was cut isn't known: say so of the last with lines.
		for i := len(out) - 1; i >= 0; i-- {
			if out[i] != nil && len(out[i].Matches) > 0 {
				out[i].Capped = true
				break
			}
		}
	}
	// Each repo's lines in their declarations, from its graph, when it is
	// at the commit its text is.
	for i, ps := range paths {
		rc, err := read(targets[i].Repo, targets[i].Branch, "")
		if err != nil {
			return nil, err
		}
		g, place, err := s.graph.Locate(ctx, rc.Caller, rc.ref, ps)
		if err != nil || g.HeadCommit != out[i].CommitId {
			continue
		}
		for j, m := range out[i].Matches {
			out[i].Matches[j].Node = place(m.File, m.Line)
		}
	}
	return out, nil
}

// readerOf is the caller reading every target: theirs (one caller reads
// them all), with read on each repo and org, ReadRepos in the targets'
// order.
func readerOf(targets []server.GraphTarget) (access.Caller, error) {
	c, _, err := caller(targets[0].Repo)
	if err != nil {
		return access.Caller{}, err
	}
	c.Grants = access.Grants{}
	orgs := map[uuid.UUID]bool{}
	for _, t := range targets {
		repo, err := uuid.Parse(t.Repo.ID)
		if err != nil {
			return access.Caller{}, fmt.Errorf("graph: repo id %q: %w", t.Repo.ID, err)
		}
		c.Grants.ReadRepos = append(c.Grants.ReadRepos, repo)
		if org, err := uuid.Parse(t.Repo.OrgID); err == nil && !orgs[org] {
			orgs[org] = true
			c.Grants.ReadOrgs = append(c.Grants.ReadOrgs, org)
		}
	}
	return c, nil
}
