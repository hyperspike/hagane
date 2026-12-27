package server

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/markup"
	mdrefs "github.com/hyperspike/hagane/internal/refs"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Autolinks (docs/design/everyday.md, D11, 00274): PROJ-123 in a body
// links to an outside tracker, as GitHub's autolinks do. A repo's own and
// its org's apply, the repo's first for one prefix.

func autolinkAPI(a db.Autolink) api.Autolink {
	return api.Autolink{Id: a.ID, KeyPrefix: a.KeyPrefix, UrlTemplate: a.UrlTemplate, IsAlphanumeric: a.Alphanumeric}
}

func autolinksAPI(as []db.Autolink) api.AutolinkList {
	out := api.AutolinkList{Items: []api.Autolink{}}
	for _, a := range as {
		out.Items = append(out.Items, autolinkAPI(a))
	}
	return out
}

func checkAutolink(b *api.CreateAutolink) error {
	if !strings.Contains(b.UrlTemplate, "<num>") {
		return invalid("url_template", "it has <num>, where the reference goes")
	}
	if u, err := url.Parse(strings.ReplaceAll(b.UrlTemplate, "<num>", "1")); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return invalid("url_template", "an http or https URL")
	}
	return nil
}

func createAutolink(ctx context.Context, p db.CreateAutolinkParams) (db.Autolink, error) {
	a, err := q(ctx).CreateAutolink(ctx, p)
	switch {
	case store.IsUniqueViolation(err, "autolinks_repo_prefix"), store.IsUniqueViolation(err, "autolinks_org_prefix"):
		return a, problem(http.StatusConflict, "autolink_exists", "There's an autolink for "+p.KeyPrefix+" here already.")
	case store.IsConstraint(err, "autolinks_limit"):
		return a, problem(http.StatusConflict, "too_many_autolinks", "There are at most 100 autolinks here.")
	case store.IsCode(err, "23514"):
		return a, invalid("key_prefix", "letters, digits and ._+/#:-, starting with a letter or digit; and a URL of no spaces or quotes")
	case err != nil:
		return a, internalError(err)
	}
	return a, nil
}

func alnumOf(b *bool) bool { return b == nil || *b }

func (s *Server) ListRepoAutolinks(ctx context.Context, _ api.ListRepoAutolinksRequestObject) (api.ListRepoAutolinksResponseObject, error) {
	rid := uuid.MustParse(s.repoFrom(ctx).ID)
	as, err := q(ctx).RepoAutolinks(ctx, &rid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.ListRepoAutolinks200JSONResponse(autolinksAPI(as)), nil
}

func (s *Server) GetRepoAutolink(ctx context.Context, req api.GetRepoAutolinkRequestObject) (api.GetRepoAutolinkResponseObject, error) {
	rid := uuid.MustParse(s.repoFrom(ctx).ID)
	as, err := q(ctx).RepoAutolinks(ctx, &rid)
	if err != nil {
		return nil, internalError(err)
	}
	for _, a := range as {
		if a.ID == req.AutolinkId {
			return api.GetRepoAutolink200JSONResponse(autolinkAPI(a)), nil
		}
	}
	return nil, problem(http.StatusNotFound, "not_found", "The repository has no such autolink.")
}

func (s *Server) CreateRepoAutolink(ctx context.Context, req api.CreateRepoAutolinkRequestObject) (api.CreateRepoAutolinkResponseObject, error) {
	r := s.repoFrom(ctx)
	if err := checkAutolink(req.Body); err != nil {
		return nil, err
	}
	rid := uuid.MustParse(r.ID)
	a, err := createAutolink(ctx, db.CreateAutolinkParams{RepoID: &rid, KeyPrefix: req.Body.KeyPrefix, UrlTemplate: req.Body.UrlTemplate,
		Alphanumeric: alnumOf(req.Body.IsAlphanumeric), At: s.now()})
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+r.ID, map[string]any{"autolink": a.ID, "key_prefix": a.KeyPrefix, "url_template": a.UrlTemplate}
	return api.CreateRepoAutolink201JSONResponse(autolinkAPI(a)), nil
}

func (s *Server) DeleteRepoAutolink(ctx context.Context, req api.DeleteRepoAutolinkRequestObject) (api.DeleteRepoAutolinkResponseObject, error) {
	r := s.repoFrom(ctx)
	rid := uuid.MustParse(r.ID)
	n, err := q(ctx).DeleteAutolink(ctx, db.DeleteAutolinkParams{ID: req.AutolinkId, RepoID: &rid})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The repository has no such autolink.")
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+r.ID, map[string]any{"autolink": req.AutolinkId}
	return api.DeleteRepoAutolink204Response{}, nil
}

func (s *Server) ListOrgAutolinks(ctx context.Context, req api.ListOrgAutolinksRequestObject) (api.ListOrgAutolinksResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	as, err := q(ctx).OrgAutolinks(ctx, &oid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.ListOrgAutolinks200JSONResponse(autolinksAPI(as)), nil
}

func (s *Server) CreateOrgAutolink(ctx context.Context, req api.CreateOrgAutolinkRequestObject) (api.CreateOrgAutolinkResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := checkAutolink(req.Body); err != nil {
		return nil, err
	}
	a, err := createAutolink(ctx, db.CreateAutolinkParams{OrgID: &oid, KeyPrefix: req.Body.KeyPrefix, UrlTemplate: req.Body.UrlTemplate,
		Alphanumeric: alnumOf(req.Body.IsAlphanumeric), At: s.now()})
	if err != nil {
		return nil, err
	}
	planningAudited(ctx, oid, "autolink:"+a.ID.String(), a.KeyPrefix)
	return api.CreateOrgAutolink201JSONResponse(autolinkAPI(a)), nil
}

func (s *Server) DeleteOrgAutolink(ctx context.Context, req api.DeleteOrgAutolinkRequestObject) (api.DeleteOrgAutolinkResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteAutolink(ctx, db.DeleteAutolinkParams{ID: req.AutolinkId, OrgID: &oid})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The org has no such autolink.")
	}
	planningAudited(ctx, oid, "autolink:"+req.AutolinkId.String(), "")
	return api.DeleteOrgAutolink204Response{}, nil
}

// autolinker finds a repo's autolinks' references in plain text.
type autolinker struct {
	re  *regexp.Regexp
	all []db.AppliedAutolinksRow // longest prefix first
}

func newAutolinker(rows []db.AppliedAutolinksRow) *autolinker {
	// Longest prefix first, so PROJ-1 is PROJ-'s and not P's.
	slices.SortFunc(rows, func(a, b db.AppliedAutolinksRow) int { return len(b.KeyPrefix) - len(a.KeyPrefix) })
	alts := make([]string, len(rows))
	for i, r := range rows {
		ref := `[0-9]+`
		if r.Alphanumeric {
			ref = `[A-Za-z0-9]+`
		}
		alts[i] = regexp.QuoteMeta(r.KeyPrefix) + ref
	}
	// A reference starts a word, and ends one.
	return &autolinker{all: rows,
		re: regexp.MustCompile(`(?i)(?:^|[^\pL\pN_])((?:` + strings.Join(alts, "|") + `))(?:$|[^\pL\pN_])`)}
}

func digits(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}

// links are text's autolinks. plain is text with all but plain text
// zeroed (refs.Plain), so offsets are the body's.
func (l *autolinker) links(plain string) []markup.Link {
	var out []markup.Link
	for at := 0; at < len(plain); {
		m := l.re.FindStringSubmatchIndex(plain[at:])
		if m == nil {
			break
		}
		start, end := at+m[2], at+m[3]
		tok := plain[start:end]
		for _, a := range l.all {
			p := a.KeyPrefix
			if len(tok) <= len(p) || !strings.EqualFold(tok[:len(p)], p) {
				continue
			}
			if ref := tok[len(p):]; a.Alphanumeric || digits(ref) {
				out = append(out, markup.Link{Start: start, End: end, Href: strings.ReplaceAll(a.UrlTemplate, "<num>", url.PathEscape(ref))})
				break
			}
		}
		// The character that ended it may start the next; a prefix starts
		// with a letter or digit, so ^ can't match there.
		at = end
	}
	return out
}

// withAutolinks adds bodies' autolinks to their links, keeping each list
// in order and dropping an autolink that overlaps a reference.
func (s *Server) withAutolinks(ctx context.Context, repo *repoRow, bodies []string, links [][]markup.Link) ([][]markup.Link, error) {
	rows, err := q(ctx).AppliedAutolinks(ctx, uuid.MustParse(repo.ID))
	if err != nil || len(rows) == 0 {
		return links, err
	}
	l := newAutolinker(rows)
	for i, b := range bodies {
		if b == "" {
			continue
		}
		plain, _ := mdrefs.Plain(b)
		found := l.links(plain)
		if len(found) == 0 {
			continue
		}
		have := links[i]
		merged := slices.Clone(have)
		for _, f := range found {
			if !slices.ContainsFunc(have, func(h markup.Link) bool { return f.Start < h.End && h.Start < f.End }) {
				merged = append(merged, f)
			}
		}
		slices.SortFunc(merged, func(a, b markup.Link) int { return a.Start - b.Start })
		links[i] = merged
	}
	return links, nil
}
