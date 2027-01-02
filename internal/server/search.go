package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/search"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Forge-wide search (docs/design/search.md). A search.Backend finds the
// ids; what a page shows is then read here, under RLS, whatever found
// them.

// searchPage reads a search's cursor (an offset, as for issues, since
// the order varies) and limit, keeping to the first search.MaxResults.
func searchPage(cursor api.CursorParam, limit api.LimitParam) (search.Page, error) {
	off, err := pageOf(string(cursor))
	if err != nil {
		return search.Page{}, err
	}
	p := search.Page{Offset: off, Limit: limitOr(limit)}
	if p.Offset >= search.MaxResults {
		return p, problem(http.StatusBadRequest, "too_far", "Only the first "+strconv.Itoa(search.MaxResults)+
			" matches can be paged to; narrow the query.")
	}
	p.Limit = min(p.Limit, search.MaxResults-p.Offset)
	return p, nil
}

// nextCursor is the cursor after p, if a page could follow it.
func nextCursor(p search.Page, h search.Hits) string {
	next := p.Offset + p.Limit
	if len(h.Items) < p.Limit || next >= h.Total || next >= search.MaxResults {
		return ""
	}
	return encodeCursor(strconv.Itoa(next))
}

// badQuery is a search.Error as the API's 400.
func badQuery(err error) error {
	var e *search.Error
	if errors.As(err, &e) {
		return &Problem{Status: http.StatusBadRequest, Code: "invalid_query", Title: "Bad Request", Detail: e.Msg,
			Errors: []FieldError{{Field: "q", Message: e.Msg}}}
	}
	return internalError(err)
}

func hitIDs(h search.Hits) []uuid.UUID {
	ids := make([]uuid.UUID, len(h.Items))
	for i, it := range h.Items {
		ids[i] = it.ID
	}
	return ids
}

func (s *Server) searcher() search.Backend {
	if s.search != nil {
		return s.search
	}
	return pgSearch{}
}

func (s *Server) SearchIssues(ctx context.Context, req api.SearchIssuesRequestObject) (api.SearchIssuesResponseObject, error) {
	sq, err := search.ParseIssues(string(req.Params.Q))
	if err != nil {
		return nil, badQuery(err)
	}
	p, err := searchPage(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	var h search.Hits
	if s.issueSem != nil && sq.Text != "" && sq.Sort == "best-match" {
		h, err = s.fusedIssues(ctx, sq, p)
	} else {
		h, err = s.searcher().Issues(ctx, sq, p)
	}
	if err != nil {
		return nil, badQuery(err)
	}
	items, err := issueHits(ctx, h)
	if err != nil {
		return nil, err
	}
	page := api.IssueSearchPage{Items: items, TotalCount: h.Total, NextCursor: nextCursor(p, h)}
	return api.SearchIssues200JSONResponse(page), nil
}

func (s *Server) SearchRepositories(ctx context.Context, req api.SearchRepositoriesRequestObject) (api.SearchRepositoriesResponseObject, error) {
	sq, err := search.ParseRepos(string(req.Params.Q))
	if err != nil {
		return nil, badQuery(err)
	}
	p, err := searchPage(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	h, err := s.searcher().Repos(ctx, sq, p)
	if err != nil {
		return nil, badQuery(err)
	}
	rows, err := q(ctx).ReposByID(ctx, hitIDs(h))
	if err != nil {
		return nil, internalError(err)
	}
	byID := make(map[uuid.UUID]db.ReposByIDRow, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	page := api.RepositorySearchPage{Items: []api.Repository{}, TotalCount: h.Total, NextCursor: nextCursor(p, h)}
	for _, it := range h.Items {
		if r, ok := byID[it.ID]; ok {
			page.Items = append(page.Items, s.toAPI(fromGetRepo(db.GetRepoRow(r))))
		}
	}
	return api.SearchRepositories200JSONResponse(page), nil
}

func (s *Server) SearchOrgs(ctx context.Context, req api.SearchOrgsRequestObject) (api.SearchOrgsResponseObject, error) {
	sq, err := search.ParseOrgs(string(req.Params.Q))
	if err != nil {
		return nil, badQuery(err)
	}
	p, err := searchPage(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	h, err := s.searcher().Orgs(ctx, sq, p)
	if err != nil {
		return nil, badQuery(err)
	}
	rows, err := q(ctx).OrgsByID(ctx, hitIDs(h))
	if err != nil {
		return nil, internalError(err)
	}
	byID := make(map[uuid.UUID]db.OrgsByIDRow, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	page := api.OrganizationSearchPage{Items: []api.Organization{}, TotalCount: h.Total, NextCursor: nextCursor(p, h)}
	for _, it := range h.Items {
		o, ok := byID[it.ID]
		if !ok {
			continue
		}
		perms := []string{}
		for _, p := range o.Effective {
			if specmeta.Permissions[p] == "org" {
				perms = append(perms, p)
			}
		}
		slices.Sort(perms)
		page.Items = append(page.Items, api.Organization{Id: o.ID, Login: o.Login, Name: o.Name, CreatedAt: o.CreatedAt,
			ViewerPermissions: perms, AvatarUrl: orgAvatarURL(ctx, o.Login, o.AvatarHash)})
	}
	return api.SearchOrgs200JSONResponse(page), nil
}

// pgSearch answers searches with Postgres's text indexes, in the
// request's transaction (so under its RLS).
type pgSearch struct{}

var _ search.Backend = pgSearch{}

// likeFragment is text lowercased for LIKE, its wildcards escaped.
func likeFragment(text string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(text))
}

func lowerAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = strings.ToLower(s)
	}
	return out
}

func hitsOf[R any](rows []R, f func(R) (uuid.UUID, float64, int32)) search.Hits {
	h := search.Hits{Items: make([]search.Hit, 0, len(rows))}
	for _, r := range rows {
		id, score, total := f(r)
		h.Items = append(h.Items, search.Hit{ID: id, Score: score})
		h.Total = int(total)
	}
	return h
}

// login resolves a login for a filter; one that names nobody (the caller
// can see) is uuid.Nil, which matches nothing.
func login(ctx context.Context, l string) (*uuid.UUID, error) {
	id, err := q(ctx).PrincipalByLogin(ctx, l)
	if store.NotFound(err) {
		return &uuid.Nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func (pgSearch) Issues(ctx context.Context, sq search.Issues, p search.Page) (search.Hits, error) {
	types, fields, err := searchPlanning(ctx, sq)
	if err != nil {
		return search.Hits{}, err
	}
	arg := db.SearchIssuesParams{Text: sq.Text, Kind: sq.Kind, State: sq.State, Merged: sq.Merged, Draft: sq.Draft,
		Repos: []string{}, Orgs: lowerAll(sq.Orgs), Labels: lowerAll(sq.Labels), Sort: sq.Sort, Descending: sq.Desc,
		Off: int32(p.Offset), Lim: int32(p.Limit), OnlyIds: sq.Only, Confidential: sq.Confidential, // #nosec G115 -- searchPage keeps Offset and Limit within search.MaxResults (1000)
		HasSubIssues: sq.SubIssues, Blocked: sq.Blocked, Blocking: sq.Blocking, Types: types, Fields: fields}
	if sq.Only != nil && len(sq.Only) == 0 {
		return search.Hits{}, nil
	}
	for _, r := range sq.Repos {
		arg.Repos = append(arg.Repos, strings.ToLower(r.Owner+"/"+r.Name))
	}
	if len(sq.Authors) > 0 {
		if arg.AuthorID, err = login(ctx, sq.Authors[0]); err != nil {
			return search.Hits{}, err
		}
	}
	if len(sq.Assignees) > 0 {
		if arg.AssigneeID, err = login(ctx, sq.Assignees[0]); err != nil {
			return search.Hits{}, err
		}
	}
	if sq.Parent != nil {
		if arg.ParentID, err = parentOf(ctx, *sq.Parent); err != nil {
			return search.Hits{}, err
		}
	}
	if sq.Project != nil {
		if arg.ProjectID, err = projectOf(ctx, *sq.Project); err != nil {
			return search.Hits{}, err
		}
	}
	rows, err := q(ctx).SearchIssues(ctx, arg)
	if err != nil {
		return search.Hits{}, err
	}
	return hitsOf(rows, func(r db.SearchIssuesRow) (uuid.UUID, float64, int32) { return r.ID, r.Score, r.Total }), nil
}

func (pgSearch) Repos(ctx context.Context, sq search.Repos, p search.Page) (search.Hits, error) {
	rows, err := q(ctx).SearchRepos(ctx, db.SearchReposParams{Text: sq.Text, Fragment: likeFragment(sq.Text),
		Orgs: lowerAll(sq.Orgs), Topics: lowerAll(sq.Topics), Visibility: sq.Visibility, Archived: sq.Archived,
		Sort: sq.Sort, Descending: sq.Desc, Off: int32(p.Offset), Lim: int32(p.Limit)}) // #nosec G115 -- searchPage keeps Offset and Limit within search.MaxResults (1000)
	if err != nil {
		return search.Hits{}, err
	}
	return hitsOf(rows, func(r db.SearchReposRow) (uuid.UUID, float64, int32) { return r.ID, r.Score, r.Total }), nil
}

func (pgSearch) Orgs(ctx context.Context, sq search.Orgs, p search.Page) (search.Hits, error) {
	rows, err := q(ctx).SearchOrgs(ctx, db.SearchOrgsParams{Text: strings.ToLower(sq.Text), Fragment: likeFragment(sq.Text),
		Sort: sq.Sort, Descending: sq.Desc, Off: int32(p.Offset), Lim: int32(p.Limit)}) // #nosec G115 -- searchPage keeps Offset and Limit within search.MaxResults (1000)
	if err != nil {
		return search.Hits{}, err
	}
	return hitsOf(rows, func(r db.SearchOrgsRow) (uuid.UUID, float64, int32) { return r.ID, r.Score, r.Total }), nil
}

// projectOf resolves project: as the request reads it; one it can't read
// is uuid.Nil, which has no items.
func projectOf(ctx context.Context, n search.ProjectName) (*uuid.UUID, error) {
	a, err := q(ctx).AuthorizeProject(ctx, db.AuthorizeProjectParams{Owner: n.Owner, Number: n.Number})
	if store.NotFound(err) || (err == nil && !slices.Contains(a.Effective, "project.read")) {
		return &uuid.Nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a.ProjectID, nil
}

// parentOf resolves parent-issue: as the request reads it; one it can't
// read is uuid.Nil, which is nobody's parent.
func parentOf(ctx context.Context, n search.IssueName) (*uuid.UUID, error) {
	r, err := q(ctx).RepoByName(ctx, db.RepoByNameParams{Owner: n.Repo.Owner, Name: n.Repo.Name})
	if store.NotFound(err) {
		return &uuid.Nil, nil
	}
	if err != nil {
		return nil, err
	}
	i, err := q(ctx).GetIssue(ctx, db.GetIssueParams{RepoID: r.ID, Number: n.Number})
	if store.NotFound(err) {
		return &uuid.Nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &i.ID, nil
}
