package server

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/hyperspike/hagane/internal/search"
	"github.com/hyperspike/hagane/internal/store/db"
)

// indexSearch answers issue searches from an index outside Postgres
// (docs/design/search.md, P5). Postgres still says what the request may
// read, and answers what the index can't: a search while some of it is
// unreachable, and a check of given issues, which must be exact. It
// answers for repos and orgs too: they're few, and the search is mostly
// working out which ones the caller can see.
type indexSearch struct {
	pgSearch
	ix search.IssueIndex
}

func (x indexSearch) Issues(ctx context.Context, sq search.Issues, p search.Page) (search.Hits, error) {
	// The index knows no types or fields: Postgres answers those.
	sq, err := narrowPlanning(ctx, sq)
	if err != nil {
		return search.Hits{}, err
	}
	// Whether a link counts depends on who asks, which the index doesn't
	// know: Postgres answers those.
	if sq.Only != nil || sq.Relational() {
		return x.pgSearch.Issues(ctx, sq, p)
	}
	iq := search.IndexedIssues{Issues: sq}
	iq.Labels = lowerAll(sq.Labels)
	arg := db.SearchScopeParams{Repos: []string{}, Orgs: lowerAll(sq.Orgs)}
	for _, r := range sq.Repos {
		arg.Repos = append(arg.Repos, strings.ToLower(r.Owner+"/"+r.Name))
	}
	if p := principalFrom(ctx); p != nil {
		iq.Viewer = uuidPtr(p.ID)
	}
	if len(sq.Authors) > 0 {
		if iq.Author, err = login(ctx, sq.Authors[0]); err != nil {
			return search.Hits{}, err
		}
	}
	if len(sq.Assignees) > 0 {
		if iq.Assignee, err = login(ctx, sq.Assignees[0]); err != nil {
			return search.Hits{}, err
		}
	}
	rows, err := q(ctx).SearchScope(ctx, arg)
	if err != nil {
		return search.Hits{}, err
	}
	scope := make([]search.RepoScope, len(rows))
	for i, r := range rows {
		scope[i] = search.RepoScope{Repo: r.RepoID, Pulls: r.Pulls, Confidential: r.Confidential, Authored: r.Authored, Assigned: r.Assigned}
	}
	h, err := x.ix.SearchIssues(ctx, scope, iq, p)
	if err != nil {
		if ctx.Err() != nil {
			return search.Hits{}, err
		}
		if !errors.Is(err, search.ErrIndexUnavailable) {
			slog.WarnContext(ctx, "issue index", "err", err)
		}
		return x.pgSearch.Issues(ctx, sq, p)
	}
	return h, nil
}
