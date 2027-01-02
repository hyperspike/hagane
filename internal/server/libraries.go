package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The packages of the registries' core (00334, docs/design/packages.md
// §1), as the API has them: npm's now, PyPI's and Maven's later. "Library"
// keeps them apart from images, which the API calls packages. The
// protocols themselves are the formats' (npm.go).

// libraryName is the name clients write: npm's has the org's scope.
func libraryName(format, owner, name string) string {
	if format == pkgNpm {
		return "@" + strings.ToLower(owner) + "/" + name
	}
	return name
}

// libraryRegistry is the org's address for the format.
func (s *Server) libraryRegistry(format, owner string) string {
	return s.baseURL + PackagesPrefix + url.PathEscape(owner) + "/" + format + "/"
}

func libraryInstall(format, name string) string {
	if format == pkgNpm {
		return "npm install " + name
	}
	if format == pkgPypi {
		return "pip install " + name
	}
	return ""
}

func noLibrary() error {
	return problem(http.StatusNotFound, "not_found", "The repository has no such package.")
}

func libraryOf(format string, r db.PkgListRow) api.Library {
	return api.Library{Format: api.LibraryFormat(format), Name: libraryName(format, r.Owner, r.Name), Owner: r.Owner, Repo: r.Repo,
		Latest: r.Latest, Description: r.Description, VersionCount: int(r.VersionCount), UpdatedAt: r.UpdatedAt}
}

func (s *Server) libraryPage(ctx context.Context, arg db.PkgListParams, cursor api.CursorParam, limit api.LimitParam) (api.LibraryPage, error) {
	page := api.LibraryPage{Items: []api.Library{}}
	off, err := pageOffset(cursor)
	if err != nil {
		return page, err
	}
	lim := limitOr(limit)
	arg.Off, arg.Lim = int32(off), int32(lim+1) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	rows, err := q(ctx).PkgList(ctx, arg)
	if err != nil {
		return page, internalError(err)
	}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	for _, r := range rows {
		page.Items = append(page.Items, libraryOf(arg.Format, r))
	}
	return page, nil
}

func (s *Server) ListRepoLibraries(ctx context.Context, req api.ListRepoLibrariesRequestObject) (api.ListRepoLibrariesResponseObject, error) {
	sc := s.issueScope(ctx)
	page, err := s.libraryPage(ctx, db.PkgListParams{RepoID: &sc.rid, Format: string(req.Format), Q: strings.ToLower(req.Params.Q)},
		req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListRepoLibraries200JSONResponse(page), nil
}

func (s *Server) ListOrgLibraries(ctx context.Context, req api.ListOrgLibrariesRequestObject) (api.ListOrgLibrariesResponseObject, error) {
	org, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	page, err := s.libraryPage(ctx, db.PkgListParams{Org: &org.OrgID, Format: string(req.Format), Q: strings.ToLower(req.Params.Q)},
		req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgLibraries200JSONResponse(page), nil
}

// library is the package of the name linked to the request's repo.
func library(ctx context.Context, sc scope, format api.LibraryFormatParam, name string) (uuid.UUID, error) {
	id, err := q(ctx).PkgID(ctx, db.PkgIDParams{Repo: sc.rid, Format: string(format), Name: name})
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	if id == uuid.Nil {
		return id, noLibrary()
	}
	return id, nil
}

func (s *Server) GetLibrary(ctx context.Context, req api.GetLibraryRequestObject) (api.GetLibraryResponseObject, error) {
	sc := s.issueScope(ctx)
	id, err := library(ctx, sc, req.Format, req.Name)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).PkgList(ctx, db.PkgListParams{RepoID: &sc.rid, Format: string(req.Format), Q: req.Name, Lim: 1000})
	if err != nil {
		return nil, internalError(err)
	}
	var lib api.Library
	for _, r := range rows {
		if r.ID == id {
			lib = libraryOf(string(req.Format), r)
		}
	}
	if lib.Name == "" {
		return nil, noLibrary()
	}
	tags, err := libraryTags(ctx, id)
	if err != nil {
		return nil, err
	}
	install := libraryInstall(string(req.Format), lib.Name)
	if req.Format == pkgMaven {
		install = mavenInstall(lib.Name, lib.Latest)
	}
	return api.GetLibrary200JSONResponse{Format: api.LibraryDetailFormat(lib.Format), Name: lib.Name, Owner: lib.Owner, Repo: lib.Repo,
		Latest: lib.Latest, Description: lib.Description, VersionCount: lib.VersionCount, UpdatedAt: lib.UpdatedAt,
		Registry: s.libraryRegistry(string(req.Format), lib.Owner), Install: install, Tags: tags}, nil
}

func libraryTags(ctx context.Context, id uuid.UUID) ([]api.LibraryTag, error) {
	rows, err := q(ctx).PkgTags(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	who := idSet{}
	for i := range rows {
		who.add(&rows[i].MovedBy)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := []api.LibraryTag{}
	for _, t := range rows {
		out = append(out, api.LibraryTag{Name: t.Tag, Version: t.Version, MovedBy: someone(by, t.MovedBy), MovedAt: t.MovedAt})
	}
	return out, nil
}

// libraryVersions is versions as the API has them.
func (s *Server) libraryVersions(ctx context.Context, sc scope, format, name string, rows []db.PkgVersionsRow) ([]api.LibraryVersion, error) {
	who := idSet{}
	for i := range rows {
		who.add(&rows[i].PublishedBy)
		who.add(&rows[i].OnBehalfOf)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]api.LibraryVersion, len(rows))
	for i, r := range rows {
		v := api.LibraryVersion{Version: r.Version, Released: r.Released, StagedTags: r.StagedTags, Tags: r.Tags, Files: []api.LibraryFile{},
			Claims: map[string]string{}, PublishedBy: someone(by, r.PublishedBy), OnBehalfOf: someone(by, r.OnBehalfOf), CreatedAt: r.CreatedAt}
		if r.Released {
			v.ReleasedAt = r.ReleasedAt
		}
		if r.IsDeprecated {
			v.Deprecated = &r.Deprecated
		}
		if r.RunNumber != 0 {
			v.Run = &api.PackageRun{Number: r.RunNumber, Workflow: r.Workflow, CommitId: r.CommitSha}
		}
		var m map[string]any
		_ = json.Unmarshal(r.Metadata, &m)
		for _, k := range []string{"gitHead", "description", "license"} {
			if x, ok := m[k].(string); ok {
				v.Claims[k] = x
			}
		}
		if owner, repo := s.repoNamed(m["repository"]); repo != "" {
			v.Claims["repository"] = owner + "/" + repo
		} else if x, ok := m["repository"].(string); ok {
			v.Claims["repository"] = x
		} else if x, ok := m["repository"].(map[string]any); ok {
			if u, ok := x["url"].(string); ok {
				v.Claims["repository"] = u
			}
		}
		if format == pkgPypi {
			pypiClaims(m, v.Claims)
		}
		for _, f := range pkgFiles(r.Files) {
			lf := api.LibraryFile{Filename: f.Filename, Size: f.Size, Sha1: f.Sha1, Sha256: f.Sha256, Sha512: f.Sha512, ContentType: f.ContentType}
			lf.CreatedAt = r.CreatedAt
			if format == pkgNpm {
				lf.Url = s.libraryRegistry(format, sc.repo.Owner) + libraryName(format, sc.repo.Owner, name) + "/-/" + f.Filename
			}
			if format == pkgPypi {
				lf.Url = s.libraryRegistry(format, sc.repo.Owner) + "files/" + url.PathEscape(name) + "/" + url.PathEscape(f.Filename)
			}
			if format == pkgMaven {
				lf.Url = s.mavenFileURL(sc.repo.Owner, name, r.Version, f.Filename)
			}
			v.Files = append(v.Files, lf)
		}
		out[i] = v
	}
	return out, nil
}

func (s *Server) ListLibraryVersions(ctx context.Context, req api.ListLibraryVersionsRequestObject) (api.ListLibraryVersionsResponseObject, error) {
	sc := s.issueScope(ctx)
	id, err := library(ctx, sc, req.Format, req.Name)
	if err != nil {
		return nil, err
	}
	off, err := pageOffset(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).PkgVersions(ctx, db.PkgVersionsParams{ID: id, Staged: true, Off: int32(off), Lim: int32(lim + 1)}) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	var page api.LibraryVersionPage
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	if page.Items, err = s.libraryVersions(ctx, sc, string(req.Format), req.Name, rows); err != nil {
		return nil, err
	}
	return api.ListLibraryVersions200JSONResponse(page), nil
}

// libraryVersion is one version, as the API has it.
func (s *Server) libraryVersion(ctx context.Context, sc scope, id uuid.UUID, format, name, version string) (api.LibraryVersion, error) {
	rows, err := q(ctx).PkgVersions(ctx, db.PkgVersionsParams{ID: id, Version: version, Staged: true, Lim: 1})
	if err != nil {
		return api.LibraryVersion{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.LibraryVersion{}, problem(http.StatusNotFound, "not_found", "The package has no such version.")
	}
	vs, err := s.libraryVersions(ctx, sc, format, name, rows)
	if err != nil {
		return api.LibraryVersion{}, err
	}
	return vs[0], nil
}

func (s *Server) GetLibraryVersion(ctx context.Context, req api.GetLibraryVersionRequestObject) (api.GetLibraryVersionResponseObject, error) {
	sc := s.issueScope(ctx)
	id, err := library(ctx, sc, req.Format, req.Name)
	if err != nil {
		return nil, err
	}
	v, err := s.libraryVersion(ctx, sc, id, string(req.Format), req.Name, req.Version)
	if err != nil {
		return nil, err
	}
	return api.GetLibraryVersion200JSONResponse(v), nil
}

// libraryChanged audits a change, as the request's own record, and tells
// webhooks.
func libraryChanged(ctx context.Context, sc scope, event, format, name, version string, detail map[string]any) {
	pkg := map[string]any{"format": format, "name": libraryName(format, sc.repo.Owner, name)}
	if version != "" {
		pkg["version"] = version
	}
	detail["package"] = pkg
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+sc.repo.ID, detail
	emit(ctx, event, packagesRead, detail)
}

func libraryError(err error) error {
	if store.IsCode(err, "HGHLD") {
		return problem(http.StatusConflict, "held", "A legal hold covers the repository, so its packages are kept.")
	}
	return internalError(err)
}

func (s *Server) deleteLibrary(ctx context.Context, format api.LibraryFormatParam, name, version string) error {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return err
	}
	id, err := library(ctx, sc, format, name)
	if err != nil {
		return err
	}
	row, err := q(ctx).PkgDelete(ctx, db.PkgDeleteParams{ID: id, Version: version, Now: s.now()})
	if err != nil {
		return libraryError(err)
	}
	if row.Refused != "" {
		return problem(http.StatusNotFound, "not_found", "The package has no such version.")
	}
	libraryChanged(ctx, sc, "package.deleted", string(format), name, version, map[string]any{"versions": row.Versions[:min(len(row.Versions), 100)],
		"count": len(row.Versions), "tags": row.Tags, "files": row.Files})
	return nil
}

func (s *Server) DeleteLibrary(ctx context.Context, req api.DeleteLibraryRequestObject) (api.DeleteLibraryResponseObject, error) {
	if err := s.deleteLibrary(ctx, req.Format, req.Name, ""); err != nil {
		return nil, err
	}
	return api.DeleteLibrary204Response{}, nil
}

func (s *Server) DeleteLibraryVersion(ctx context.Context, req api.DeleteLibraryVersionRequestObject) (api.DeleteLibraryVersionResponseObject, error) {
	if err := s.deleteLibrary(ctx, req.Format, req.Name, req.Version); err != nil {
		return nil, err
	}
	return api.DeleteLibraryVersion204Response{}, nil
}

func (s *Server) DeprecateLibraryVersion(ctx context.Context, req api.DeprecateLibraryVersionRequestObject) (api.DeprecateLibraryVersionResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	id, err := library(ctx, sc, req.Format, req.Name)
	if err != nil {
		return nil, err
	}
	var msg *string
	if req.Body.Message != "" {
		msg = &req.Body.Message
	}
	row, err := q(ctx).PkgDeprecate(ctx, db.PkgDeprecateParams{ID: id, Version: req.Version, Message: msg, Now: s.now()})
	if err != nil {
		return nil, libraryError(err)
	}
	if !row.Found {
		return nil, problem(http.StatusNotFound, "not_found", "The package has no such version.")
	}
	if row.Changed {
		libraryChanged(ctx, sc, "package.deprecated", string(req.Format), req.Name, req.Version, map[string]any{"message": req.Body.Message})
	} else {
		stateFrom(ctx).resource = "repo:" + sc.repo.ID
	}
	v, err := s.libraryVersion(ctx, sc, id, string(req.Format), req.Name, req.Version)
	if err != nil {
		return nil, err
	}
	return api.DeprecateLibraryVersion200JSONResponse(v), nil
}

func agentDenied(what string) error {
	return problem(http.StatusForbidden, "agent_denied", "An agent's workflow run can't "+what+": no person approves what it asks. A person, or the agent itself, can.")
}

func (s *Server) ReleaseLibraryVersion(ctx context.Context, req api.ReleaseLibraryVersionRequestObject) (api.ReleaseLibraryVersionResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	id, err := library(ctx, sc, req.Format, req.Name)
	if err != nil {
		return nil, err
	}
	var tags []string
	if req.Body != nil && req.Body.Tags != nil {
		tags = []string{}
		for _, t := range *req.Body.Tags {
			if !pkgTag.MatchString(t) || npmRangeLike.MatchString(t) {
				return nil, invalid("tags", "not a tag: "+t)
			}
			tags = append(tags, t)
		}
	}
	row, err := q(ctx).PkgRelease(ctx, db.PkgReleaseParams{ID: id, Version: req.Version, Tags: tags, Now: s.now()})
	if err != nil {
		return nil, libraryError(err)
	}
	switch row.Refused {
	case "missing":
		return nil, problem(http.StatusNotFound, "not_found", "The package has no such version.")
	case "released":
		return nil, problem(http.StatusConflict, "released", "The version was released already.")
	case "agent":
		return nil, agentDenied("release a version")
	}
	libraryChanged(ctx, sc, "package.released", string(req.Format), req.Name, req.Version, map[string]any{"tags": row.Tags, "previous": row.Previous})
	v, err := s.libraryVersion(ctx, sc, id, string(req.Format), req.Name, req.Version)
	if err != nil {
		return nil, err
	}
	return api.ReleaseLibraryVersion200JSONResponse(v), nil
}

func (s *Server) SetLibraryTag(ctx context.Context, req api.SetLibraryTagRequestObject) (api.SetLibraryTagResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	if npmRangeLike.MatchString(req.Tag) {
		return nil, invalid("tag", "a tag mustn't read as a version")
	}
	id, err := library(ctx, sc, req.Format, req.Name)
	if err != nil {
		return nil, err
	}
	row, err := q(ctx).PkgTag(ctx, db.PkgTagParams{ID: id, Tag: req.Tag, Version: req.Body.Version, Approvable: true, Now: s.now()})
	if err != nil {
		return nil, libraryError(err)
	}
	switch row.Refused {
	case "missing":
		return nil, problem(http.StatusNotFound, "not_found", "The package has no such released version.")
	case "agent":
		return nil, agentDenied("set tags but agent-*")
	}
	detail := map[string]any{"tag": req.Tag}
	if row.Previous != "" {
		detail["previous"] = row.Previous
	}
	if row.Tagged {
		libraryChanged(ctx, sc, "package.tagged", string(req.Format), req.Name, req.Body.Version, detail)
	} else {
		stateFrom(ctx).resource = "repo:" + sc.repo.ID
	}
	tags, err := libraryTags(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, t := range tags {
		if t.Name == req.Tag {
			return api.SetLibraryTag200JSONResponse(t), nil
		}
	}
	return api.SetLibraryTag200JSONResponse{Name: req.Tag, Version: req.Body.Version, MovedAt: s.now()}, nil
}

func (s *Server) DeleteLibraryTag(ctx context.Context, req api.DeleteLibraryTagRequestObject) (api.DeleteLibraryTagResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	id, err := library(ctx, sc, req.Format, req.Name)
	if err != nil {
		return nil, err
	}
	was, err := q(ctx).PkgUntag(ctx, db.PkgUntagParams{ID: id, Tag: req.Tag, Now: s.now()})
	if err != nil {
		return nil, libraryError(err)
	}
	if was == "" {
		return nil, problem(http.StatusNotFound, "not_found", "The package has no such tag.")
	}
	libraryChanged(ctx, sc, "package.untagged", string(req.Format), req.Name, was, map[string]any{"tag": req.Tag})
	return api.DeleteLibraryTag204Response{}, nil
}

func (s *Server) MoveLibrary(ctx context.Context, req api.MoveLibraryRequestObject) (api.MoveLibraryResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	a, err := q(ctx).AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: req.Org, Name: req.Body.Repo})
	if store.NotFound(err) || err == nil && a.Deleted {
		return nil, invalid("repo", "no such repository in the org")
	}
	if err != nil {
		return nil, internalError(err)
	}
	was, err := q(ctx).PkgMove(ctx, db.PkgMoveParams{Org: oid, Format: string(req.Format), Name: req.Name, Repo: a.RepoID, Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if was == uuid.Nil {
		return nil, problem(http.StatusNotFound, "not_found", "The org has no such package.")
	}
	st := stateFrom(ctx)
	st.resource = "org:" + oid.String()
	st.detail = map[string]any{"package": map[string]any{"format": string(req.Format), "name": libraryName(string(req.Format), req.Org, req.Name)},
		"repo": a.RepoID.String(), "was": was.String()}
	rows, err := q(ctx).PkgList(ctx, db.PkgListParams{RepoID: &a.RepoID, Format: string(req.Format), Q: req.Name, Lim: 1000})
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		if r.Name == req.Name {
			return api.MoveLibrary200JSONResponse(libraryOf(string(req.Format), r)), nil
		}
	}
	// Owners who may not read the repo's packages still moved it.
	return api.MoveLibrary200JSONResponse{Format: api.LibraryFormat(req.Format), Name: libraryName(string(req.Format), req.Org, req.Name),
		Owner: req.Org, Repo: req.Body.Repo, UpdatedAt: s.now()}, nil
}
