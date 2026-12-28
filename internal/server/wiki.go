package server

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/markup"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The wiki (docs/design/everyday.md, D8, 00270): <repo>.wiki in the repo's
// gitdb org, a git repo of Markdown files on one branch, main. It's made on
// the first edit; its readers and writers are the repo's, over git too
// (authz maps its gitdb id to the repo's).

const (
	wikiBranch   = "main"
	wikiMaxPages = 1000
	wikiMaxDepth = 4
)

// wikiName is the wiki's gitdb name beside the repo's.
func wikiName(repoGitdbName string) string { return repoGitdbName + ".wiki" }

// wikiKey is the wiki's gitdb key; ok is false when nobody has written it.
func wikiKey(r *repoRow, gitdbID int64) RepoKey { return RepoKey{ID: "wiki-" + r.ID, GitdbID: gitdbID} }

var wikiSegment = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} _.()&,+'-]{0,99}$`)

// wikiPath is a page name's file, or a 400.
func wikiPath(name string) (string, error) {
	segs := strings.Split(name, "/")
	if len(segs) > wikiMaxDepth {
		return "", invalid("page", "at most 4 levels deep")
	}
	for _, s := range segs {
		if !wikiSegment.MatchString(s) || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
			return "", invalid("page", "letters, digits, spaces and _ . ( ) & , + ' - in each part, between slashes")
		}
	}
	return name + ".md", nil
}

func wikiRef(name, p string) api.WikiPageRef {
	return api.WikiPageRef{Name: name, Path: p, Title: strings.ReplaceAll(path.Base(name), "-", " ")}
}

// wikiState is the repo's wiki: on or off, and its gitdb id if made.
func (s *Server) wikiState(ctx context.Context, r *repoRow) (bool, int64, error) {
	w, err := q(ctx).RepoWiki(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return false, 0, internalError(err)
	}
	return w.WikiEnabled, w.WikiGitdbID, nil
}

// wikiOn is the wiki's gitdb id, 0 if not made yet, or a 404 when it's off.
func (s *Server) wikiOn(ctx context.Context, r *repoRow) (int64, error) {
	on, id, err := s.wikiState(ctx, r)
	if err != nil {
		return 0, err
	}
	if !on {
		return 0, problem(http.StatusNotFound, "wiki_disabled", "This repository's wiki is turned off.")
	}
	return id, nil
}

func (s *Server) GetWiki(ctx context.Context, _ api.GetWikiRequestObject) (api.GetWikiResponseObject, error) {
	on, id, err := s.wikiState(ctx, s.repoFrom(ctx))
	if err != nil {
		return nil, err
	}
	return api.GetWiki200JSONResponse{Enabled: on, Exists: id != 0}, nil
}

func (s *Server) UpdateWiki(ctx context.Context, req api.UpdateWikiRequestObject) (api.UpdateWikiResponseObject, error) {
	r := s.repoFrom(ctx)
	if err := q(ctx).SetRepoWikiEnabled(ctx, db.SetRepoWikiEnabledParams{ID: uuid.MustParse(r.ID), Enabled: req.Body.Enabled}); err != nil {
		return nil, internalError(err)
	}
	_, id, err := s.wikiState(ctx, r)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+r.ID, map[string]any{"enabled": req.Body.Enabled}
	return api.UpdateWiki200JSONResponse{Enabled: req.Body.Enabled, Exists: id != 0}, nil
}

func (s *Server) ListWikiPages(ctx context.Context, _ api.ListWikiPagesRequestObject) (api.ListWikiPagesResponseObject, error) {
	r := s.repoFrom(ctx)
	id, err := s.wikiOn(ctx, r)
	if err != nil {
		return nil, err
	}
	out := api.WikiPageList{Items: []api.WikiPageRef{}}
	if id == 0 {
		return api.ListWikiPages200JSONResponse(out), nil
	}
	k := wikiKey(r, id)
	tip, ok, err := s.git.Branch(ctx, k, wikiBranch)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return api.ListWikiPages200JSONResponse(out), nil
	}
	// The repo's patterns apply to its wiki's pages too, for an agent.
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	// Breadth first, a directory a read, at most wikiMaxDepth deep.
	dirs := []string{""}
	for depth := 0; len(dirs) > 0 && depth < wikiMaxDepth; depth++ {
		var next []string
		for _, d := range dirs {
			token := ""
			for {
				t, _, err := s.git.TreeView(ctx, k, tip, d, token, 100, false)
				if err != nil {
					return nil, gitError(err)
				}
				for _, e := range t.Entries {
					switch {
					case hiddenEntry(hid, e):
					case e.Type == "tree":
						next = append(next, e.Path)
					case e.Type == "blob" && strings.HasSuffix(e.Path, ".md"):
						if len(out.Items) == wikiMaxPages {
							out.Truncated = true
							return api.ListWikiPages200JSONResponse(out), nil
						}
						out.Items = append(out.Items, wikiRef(strings.TrimSuffix(e.Path, ".md"), e.Path))
					}
				}
				if token = t.NextCursor; token == "" {
					break
				}
			}
		}
		dirs = next
	}
	return api.ListWikiPages200JSONResponse(out), nil
}

// wikiHidden is a 404 for an agent's read or write of a wiki page (or
// file) at a path the repo hides from it, as for the repo's own files.
func (s *Server) wikiHidden(ctx context.Context, p string) error {
	hid, err := s.hidden(ctx)
	if err != nil {
		return err
	}
	if hid.Hidden(p) {
		return hiddenNotFound()
	}
	return nil
}

// wikiPage reads one page at the wiki's tip.
func (s *Server) wikiPage(ctx context.Context, r *repoRow, id int64, name, p string) (api.WikiPage, error) {
	if id == 0 {
		return api.WikiPage{}, problem(http.StatusNotFound, "not_found", "The wiki has no page "+name+".")
	}
	k := wikiKey(r, id)
	view, _, err := s.git.BlobView(ctx, k, wikiBranch, p)
	if isNotFound(err) {
		return api.WikiPage{}, problem(http.StatusNotFound, "not_found", "The wiki has no page "+name+".")
	}
	if err != nil {
		return api.WikiPage{}, gitError(err)
	}
	if view.File.Binary || view.File.Encoding != "utf-8" {
		return api.WikiPage{}, problem(http.StatusBadRequest, "not_renderable", "The page isn't text.")
	}
	dir := path.Dir(p)
	if dir == "." {
		dir = ""
	}
	base := "/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name)
	html, err := s.render(ctx, view.File.Content, markup.Base{Owner: r.Owner, Repo: r.Name, Ref: view.CommitId, Dir: dir,
		Pages: base + "/wiki/", Raw: mountFrom(ctx) + "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name) + "/wiki/raw"})
	if err != nil {
		return api.WikiPage{}, internalError(err)
	}
	ref := wikiRef(name, p)
	return api.WikiPage{Name: ref.Name, Title: ref.Title, Path: ref.Path, Body: view.File.Content, Html: html, CommitId: view.CommitId}, nil
}

func (s *Server) GetWikiPage(ctx context.Context, req api.GetWikiPageRequestObject) (api.GetWikiPageResponseObject, error) {
	r := s.repoFrom(ctx)
	p, err := wikiPath(req.Params.Name)
	if err != nil {
		return nil, err
	}
	if err := s.wikiHidden(ctx, p); err != nil {
		return nil, err
	}
	id, err := s.wikiOn(ctx, r)
	if err != nil {
		return nil, err
	}
	page, err := s.wikiPage(ctx, r, id, req.Params.Name, p)
	if err != nil {
		return nil, err
	}
	return api.GetWikiPage200JSONResponse(page), nil
}

// makeWiki makes the repo's wiki in gitdb and records it beside the
// request (hagane_wiki_created), as gitdb keeps it whatever the request's
// transaction does.
func (s *Server) makeWiki(ctx context.Context, r *repoRow) (int64, error) {
	gid, err := s.git.CreateRepo(AsService(ctx), NewRepo{ID: "wiki-" + r.ID, Org: r.GitdbOrg, Name: wikiName(GitdbName(r.Name)),
		ObjectFormat: r.ObjectFormat, DefaultBranch: wikiBranch})
	if err != nil {
		return 0, gitError(err)
	}
	var kept int64
	if err := s.store.Pool.QueryRow(context.WithoutCancel(ctx), `SELECT hagane_wiki_created($1, $2)`, r.ID, gid).Scan(&kept); err != nil {
		return 0, internalError(err)
	}
	return kept, nil
}

func (s *Server) SaveWikiPage(ctx context.Context, req api.SaveWikiPageRequestObject) (api.SaveWikiPageResponseObject, error) {
	r, b := s.repoFrom(ctx), req.Body
	if r.Archived {
		return nil, problem(http.StatusConflict, "archived", "The repository is archived.")
	}
	p, err := wikiPath(req.Params.Name)
	if err != nil {
		return nil, err
	}
	if err := s.wikiHidden(ctx, p); err != nil {
		return nil, err
	}
	id, err := s.wikiOn(ctx, r)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		if id, err = s.makeWiki(ctx, r); err != nil {
			return nil, err
		}
	}
	k := wikiKey(r, id)
	tip, exists, err := s.git.Branch(ctx, k, wikiBranch)
	if err != nil {
		return nil, gitError(err)
	}
	if b.ExpectedCommitId != "" && b.ExpectedCommitId != tip {
		return nil, problem(http.StatusConflict, "wiki_changed", "The wiki changed since you started; look at the page again before saving over it.")
	}
	kind, verb := "create", "Create "
	if exists {
		_, _, err := s.git.BlobView(ctx, k, tip, p)
		switch {
		case err == nil:
			kind, verb = "update", "Update "
		case !isNotFound(err):
			return nil, gitError(err)
		}
	}
	msg := strings.TrimSpace(b.Message)
	if msg == "" {
		msg = verb + req.Params.Name
	}
	c := Commit{Branch: wikiBranch, ExpectedTarget: tip, Message: msg + "\n", Author: authorOf(principalFrom(ctx), s.now()),
		Changes: []FileChange{{Kind: kind, Path: p, Content: []byte(b.Body)}}}
	sha, err := s.git.CommitFiles(ctx, k, c)
	if err != nil {
		return nil, gitError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+r.ID, map[string]any{"page": req.Params.Name, "commit": sha, "before": tip}
	page, err := s.wikiPage(ctx, r, id, req.Params.Name, p)
	if err != nil {
		return nil, err
	}
	return api.SaveWikiPage200JSONResponse(page), nil
}

func (s *Server) DeleteWikiPage(ctx context.Context, req api.DeleteWikiPageRequestObject) (api.DeleteWikiPageResponseObject, error) {
	r := s.repoFrom(ctx)
	if r.Archived {
		return nil, problem(http.StatusConflict, "archived", "The repository is archived.")
	}
	p, err := wikiPath(req.Params.Name)
	if err != nil {
		return nil, err
	}
	if err := s.wikiHidden(ctx, p); err != nil {
		return nil, err
	}
	id, err := s.wikiOn(ctx, r)
	if err != nil {
		return nil, err
	}
	if _, err := s.wikiPage(ctx, r, id, req.Params.Name, p); err != nil {
		return nil, err
	}
	k := wikiKey(r, id)
	tip, _, err := s.git.Branch(ctx, k, wikiBranch)
	if err != nil {
		return nil, gitError(err)
	}
	sha, err := s.git.CommitFiles(ctx, k, Commit{Branch: wikiBranch, ExpectedTarget: tip, Message: "Delete " + req.Params.Name + "\n",
		Author: authorOf(principalFrom(ctx), s.now()), Changes: []FileChange{{Kind: "delete", Path: p}}})
	if err != nil {
		return nil, gitError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+r.ID, map[string]any{"page": req.Params.Name, "commit": sha, "before": tip}
	return api.DeleteWikiPage204Response{}, nil
}

func (s *Server) ListWikiPageHistory(ctx context.Context, req api.ListWikiPageHistoryRequestObject) (api.ListWikiPageHistoryResponseObject, error) {
	r := s.repoFrom(ctx)
	p, err := wikiPath(req.Params.Name)
	if err != nil {
		return nil, err
	}
	if err := s.wikiHidden(ctx, p); err != nil {
		return nil, err
	}
	id, err := s.wikiOn(ctx, r)
	if err != nil {
		return nil, err
	}
	page := api.CommitPage{Items: []api.GitCommit{}}
	if id == 0 {
		return api.ListWikiPageHistory200JSONResponse(page), nil
	}
	token, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	cs, next, _, err := s.git.ListCommits(ctx, wikiKey(r, id), wikiBranch, p, token, limitOr(req.Params.Limit))
	if isNotFound(err) {
		return api.ListWikiPageHistory200JSONResponse(page), nil
	}
	if err != nil {
		return nil, gitError(err)
	}
	page.Items = append(page.Items, cs...)
	if next != "" {
		page.NextCursor = encodeCursor(next)
	}
	return api.ListWikiPageHistory200JSONResponse(page), nil
}

// wikiFollow keeps the wiki's gitdb name beside the repo's: renamed with
// it (to, with redirect), or to a deleted repo's tombstone and back.
func (s *Server) wikiFollow(ctx context.Context, r *repoRow, to string, redirect bool) error {
	_, id, err := s.wikiState(ctx, r)
	if err != nil || id == 0 {
		return err
	}
	d := renameRedirect
	if !redirect {
		d = 0
	}
	if err := s.git.RenameRepo(AsService(ctx), wikiKey(r, id), wikiName(to), d); err != nil {
		return gitError(err)
	}
	return nil
}

func (s *Server) GetWikiRaw(ctx context.Context, req api.GetWikiRawRequestObject) (api.GetWikiRawResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if err := checkPath(p.Path); err != nil {
		return nil, err
	}
	if err := s.wikiHidden(ctx, p.Path); err != nil {
		return nil, err
	}
	id, err := s.wikiOn(ctx, r)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, notFound()
	}
	ref := p.Ref
	if ref == "" {
		ref = wikiBranch
	}
	body, size, _, err := s.git.RawBlob(ctx, wikiKey(r, id), ref, p.Path)
	if err != nil {
		return nil, gitError(err)
	}
	return wikiRaw{api.GetWikiRaw200ApplicationoctetStreamResponse{Body: body, ContentLength: size}}, nil
}

// wikiRaw is rawBlob's for the wiki: inert on the forge's own origin.
type wikiRaw struct {
	api.GetWikiRaw200ApplicationoctetStreamResponse
}

func (b wikiRaw) VisitGetWikiRawResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-cache")
	return b.GetWikiRaw200ApplicationoctetStreamResponse.VisitGetWikiRawResponse(w)
}
