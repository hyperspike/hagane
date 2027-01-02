package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Packages, as the API has them (00128, docs/design/registry.md §7): what
// was pushed to the registry (registry.go), by whom, and its tags.

// packageRef is where clients find a repo's image; "" when there's no
// registry, or OCI can't spell the name.
func (s *Server) packageRef(owner, repo, image string) string {
	if s.registry == nil {
		return ""
	}
	name := strings.ToLower(owner + "/" + repo)
	if image != "" {
		name += "/" + image
	}
	if _, ok := parsePackageName(name); !ok {
		return ""
	}
	host := s.baseURL
	if u := s.registry.URL; u != nil {
		host = u.String()
	}
	u, err := url.Parse(host)
	if err != nil {
		return ""
	}
	return u.Host + "/" + name
}

func noPackage() error {
	return problem(http.StatusNotFound, "not_found", "The repository has no such package.")
}

func noVersion() error {
	return problem(http.StatusNotFound, "not_found", "The package has no such version.")
}

// packageError is err from changing a package.
func packageError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "HGHLD" {
		return problem(http.StatusConflict, "held", "A legal hold covers the repository, so its packages are kept.")
	}
	return internalError(err)
}

func (s *Server) packagePage(ctx context.Context, arg db.PackageListParams, cursor api.CursorParam, limit api.LimitParam) (api.PackagePage, error) {
	page := api.PackagePage{Items: []api.Package{}}
	off, err := pageOffset(cursor)
	if err != nil {
		return page, err
	}
	lim := limitOr(limit)
	arg.Off, arg.Lim = int32(off), int32(lim+1) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	rows, err := q(ctx).PackageList(ctx, arg)
	if err != nil {
		return page, internalError(err)
	}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	for _, r := range rows {
		page.Items = append(page.Items, api.Package{Name: s.packageRef(r.Owner, r.Repo, r.Image), Image: r.Image, Owner: r.Owner, Repo: r.Repo,
			TagCount: int(r.TagCount), LatestTag: r.LatestTag, LatestDigest: r.LatestDigest, UpdatedAt: r.UpdatedAt})
	}
	return page, nil
}

func (s *Server) ListPackages(ctx context.Context, req api.ListPackagesRequestObject) (api.ListPackagesResponseObject, error) {
	sc := s.issueScope(ctx)
	page, err := s.packagePage(ctx, db.PackageListParams{RepoID: &sc.rid}, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListPackages200JSONResponse(page), nil
}

func (s *Server) ListOrgPackages(ctx context.Context, req api.ListOrgPackagesRequestObject) (api.ListOrgPackagesResponseObject, error) {
	org, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	page, err := s.packagePage(ctx, db.PackageListParams{Org: &org.OrgID}, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgPackages200JSONResponse(page), nil
}

// hasPackage is a 404 for a package that isn't there.
func hasPackage(ctx context.Context, sc scope, image string) error {
	ok, err := q(ctx).HasPackage(ctx, db.HasPackageParams{Repo: sc.rid, Image: image})
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return noPackage()
	}
	return nil
}

func versionsAPI(ctx context.Context, rows []db.PackageVersionsRow) ([]api.PackageVersion, error) {
	who := idSet{}
	for i := range rows {
		who.add(&rows[i].PushedBy)
		who.add(&rows[i].OnBehalfOf)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]api.PackageVersion, len(rows))
	for i, r := range rows {
		v := api.PackageVersion{Digest: r.Digest, MediaType: r.MediaType, ArtifactType: r.ArtifactType, Size: r.Bytes, Tags: r.Tags,
			Annotations: map[string]string{}, CreatedAt: r.CreatedAt, PushedBy: someone(by, r.PushedBy), OnBehalfOf: someone(by, r.OnBehalfOf)}
		if err := json.Unmarshal(r.Annotations, &v.Annotations); err != nil {
			return nil, internalError(err)
		}
		if r.RunNumber != 0 {
			v.Run = &api.PackageRun{Number: r.RunNumber, Workflow: r.Workflow, CommitId: r.CommitSha}
		}
		out[i] = v
	}
	return out, nil
}

// someone is id's ref; nil for the zero id, or one who's gone.
func someone(by map[uuid.UUID]api.PrincipalRef, id uuid.UUID) *api.PrincipalRef {
	if p, ok := by[id]; ok {
		return &p
	}
	return nil
}

func (s *Server) ListPackageVersions(ctx context.Context, req api.ListPackageVersionsRequestObject) (api.ListPackageVersionsResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := hasPackage(ctx, sc, req.Params.Image); err != nil {
		return nil, err
	}
	off, err := pageOffset(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).PackageVersions(ctx, db.PackageVersionsParams{Repo: sc.rid, Image: req.Params.Image, Off: int32(off), Lim: int32(lim + 1)}) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	var page api.PackageVersionPage
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	if page.Items, err = versionsAPI(ctx, rows); err != nil {
		return nil, err
	}
	return api.ListPackageVersions200JSONResponse(page), nil
}

func (s *Server) GetPackageVersion(ctx context.Context, req api.GetPackageVersionRequestObject) (api.GetPackageVersionResponseObject, error) {
	sc := s.issueScope(ctx)
	if !ociDigest.MatchString(req.Digest) { // "" would be any version
		return nil, invalid("digest", "not a sha256 digest")
	}
	rows, err := q(ctx).PackageVersions(ctx, db.PackageVersionsParams{Repo: sc.rid, Image: req.Params.Image, Digest: req.Digest, Lim: 1})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 {
		return nil, noVersion()
	}
	vs, err := versionsAPI(ctx, rows)
	if err != nil {
		return nil, err
	}
	v, r := vs[0], rows[0]
	out := api.PackageVersionDetail{Digest: v.Digest, MediaType: v.MediaType, ArtifactType: v.ArtifactType, Size: v.Size, Tags: v.Tags,
		Annotations: v.Annotations, PushedBy: v.PushedBy, OnBehalfOf: v.OnBehalfOf, Run: v.Run, CreatedAt: v.CreatedAt, Subject: r.Subject,
		Platforms: []api.PackagePlatform{}, Referrers: []api.PackageReferrer{}}
	for i, d := range r.Children {
		out.Platforms = append(out.Platforms, api.PackagePlatform{Digest: d, Platform: r.Platforms[i]})
	}
	of, err := q(ctx).PackageReferrers(ctx, db.PackageReferrersParams{Repo: sc.rid, Image: req.Params.Image, Subject: r.Digest, Lim: 100})
	if err != nil {
		return nil, internalError(err)
	}
	for _, x := range of {
		out.Referrers = append(out.Referrers, api.PackageReferrer{Digest: x.Digest, ArtifactType: x.ArtifactType})
	}
	return api.GetPackageVersion200JSONResponse(out), nil
}

func tagsAPI(ctx context.Context, rows []db.PackageTagListRow) ([]api.PackageTag, error) {
	who := idSet{}
	for i := range rows {
		who.add(&rows[i].MovedBy)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]api.PackageTag, len(rows))
	for i, r := range rows {
		out[i] = api.PackageTag{Name: r.Tag, Digest: r.Digest, MovedBy: someone(by, r.MovedBy), MovedAt: r.MovedAt, Immutable: r.Immutable}
	}
	return out, nil
}

func (s *Server) ListPackageTags(ctx context.Context, req api.ListPackageTagsRequestObject) (api.ListPackageTagsResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := hasPackage(ctx, sc, req.Params.Image); err != nil {
		return nil, err
	}
	off, err := pageOffset(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).PackageTagList(ctx, db.PackageTagListParams{Repo: sc.rid, Image: req.Params.Image, Off: int32(off), Lim: int32(lim + 1)}) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	var page api.PackageTagPage
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	if page.Items, err = tagsAPI(ctx, rows); err != nil {
		return nil, err
	}
	return api.ListPackageTags200JSONResponse(page), nil
}

// packageChanged audits a change to image, and tells webhooks.
func (s *Server) packageChanged(ctx context.Context, sc scope, event, image string, detail map[string]any) {
	name := strings.ToLower(sc.repo.Owner + "/" + sc.repo.Name)
	if image != "" {
		name += "/" + image
	}
	detail["package"] = map[string]any{"name": name, "image": image}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+sc.repo.ID, detail
	emit(ctx, event, packagesRead, detail)
}

func (s *Server) SetPackageTag(ctx context.Context, req api.SetPackageTagRequestObject) (api.SetPackageTagResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	image, digest := req.Params.Image, req.Body.Digest
	if !ociTag.MatchString(req.Tag) {
		return nil, invalid("tag", "not a tag's name")
	}
	if !ociDigest.MatchString(digest) {
		return nil, invalid("digest", "not a sha256 digest")
	}
	row, err := q(ctx).PackagePoint(ctx, db.PackagePointParams{Repo: sc.rid, Image: image, Tag: req.Tag, Digest: digest, Now: s.now()})
	if err != nil {
		return nil, packageError(err)
	}
	switch row.Refused {
	case "missing":
		return nil, noVersion()
	case "agent":
		return nil, problem(http.StatusForbidden, "agent_denied", "An agent's workflow run may set only tags that start with agent-. The agent itself, or a person, can set others.")
	case "immutable":
		return nil, problem(http.StatusConflict, "immutable", "The tag is immutable in this repository, and names another image.")
	}
	detail := map[string]any{"tag": req.Tag, "digest": digest}
	if row.Previous != "" {
		detail["previous"] = row.Previous
	}
	if row.Tagged {
		s.packageChanged(ctx, sc, "package.tagged", image, detail)
	} else {
		stateFrom(ctx).resource = "repo:" + sc.repo.ID
	}
	rows, err := q(ctx).PackageTagList(ctx, db.PackageTagListParams{Repo: sc.rid, Image: image, Tag: req.Tag, Lim: 1})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 { // may push, but not pull
		return api.SetPackageTag200JSONResponse{Name: req.Tag, Digest: digest, MovedAt: s.now()}, nil
	}
	tags, err := tagsAPI(ctx, rows)
	if err != nil {
		return nil, err
	}
	return api.SetPackageTag200JSONResponse(tags[0]), nil
}

func (s *Server) DeletePackageTag(ctx context.Context, req api.DeletePackageTagRequestObject) (api.DeletePackageTagResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	was, err := q(ctx).PackageUntag(ctx, db.PackageUntagParams{Repo: sc.rid, Image: req.Params.Image, Tag: req.Tag})
	if err != nil {
		return nil, packageError(err)
	}
	if was == "" {
		return nil, problem(http.StatusNotFound, "not_found", "The package has no such tag.")
	}
	s.packageChanged(ctx, sc, "package.untagged", req.Params.Image, map[string]any{"tag": req.Tag, "digest": was})
	return api.DeletePackageTag204Response{}, nil
}

// deletePackage deletes a version, or with digest "" the package.
func (s *Server) deletePackage(ctx context.Context, image, digest string) error {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return err
	}
	row, err := q(ctx).PackageDelete(ctx, db.PackageDeleteParams{Repo: sc.rid, Image: image, Digest: digest, Now: s.now()})
	if err != nil {
		return packageError(err)
	}
	switch {
	case row.Refused == "index":
		return problem(http.StatusConflict, "in_index", "It's one platform of another version: delete that one.")
	case row.Refused != "" && digest == "":
		return noPackage()
	case row.Refused != "":
		return noVersion()
	}
	// An event stays small: the first of many, and how many there were.
	const most = 100
	detail := map[string]any{"count": len(row.Digests), "digests": row.Digests[:min(len(row.Digests), most)], "tags": row.Tags[:min(len(row.Tags), most)]}
	if digest != "" {
		detail["digest"] = digest
	}
	s.packageChanged(ctx, sc, "package.deleted", image, detail)
	return nil
}

func (s *Server) DeletePackageVersion(ctx context.Context, req api.DeletePackageVersionRequestObject) (api.DeletePackageVersionResponseObject, error) {
	if !ociDigest.MatchString(req.Digest) { // "" would be the package
		return nil, invalid("digest", "not a sha256 digest")
	}
	if err := s.deletePackage(ctx, req.Params.Image, req.Digest); err != nil {
		return nil, err
	}
	return api.DeletePackageVersion204Response{}, nil
}

func (s *Server) DeletePackage(ctx context.Context, req api.DeletePackageRequestObject) (api.DeletePackageResponseObject, error) {
	if err := s.deletePackage(ctx, req.Params.Image, ""); err != nil {
		return nil, err
	}
	return api.DeletePackage204Response{}, nil
}

func (s *Server) packageSettings(ctx context.Context, sc scope) (api.PackageSettings, error) {
	row, err := q(ctx).PackageSettings(ctx, sc.rid)
	if err != nil && !store.NotFound(err) {
		return api.PackageSettings{}, internalError(err)
	}
	out := api.PackageSettings{ImmutableTags: row.ImmutableTags, Used: row.Used, RetentionFrom: api.PackageSettingsRetentionFromNone}
	if out.ImmutableTags == nil {
		out.ImmutableTags = []string{}
	}
	switch {
	case row.Retention != nil:
		out.RetentionFrom = api.PackageSettingsRetentionFromRepo
		out.Retention = retentionOf(row.Retention)
	case row.OrgRetention != nil:
		out.RetentionFrom = api.PackageSettingsRetentionFromOrg
		out.Retention = retentionOf(row.OrgRetention)
	}
	if s.registry != nil {
		out.Quota = s.registry.Quota
	}
	return out, nil
}

// retentionOf reads stored rules; ones that don't parse are none.
func retentionOf(b []byte) api.PackageRetention {
	var r api.PackageRetention
	_ = json.Unmarshal(b, &r)
	return r
}

// retentionJSON checks rules and gives them as stored: nil when they
// delete nothing and none is true.
func retentionJSON(r api.PackageRetention, none bool) ([]byte, error) {
	if r.UntaggedDays < 0 || r.UntaggedDays > 3650 {
		return nil, invalid("retention.untagged_days", "1 to 3650 days, or 0 for none")
	}
	if len(r.Tags) > 10 {
		return nil, invalid("retention.tags", "at most 10 rules")
	}
	for _, t := range r.Tags {
		if !tagPattern(t.Pattern) {
			return nil, invalid("retention.tags", "not a pattern of tags: "+t.Pattern)
		}
		if t.OlderThanDays < 1 || t.OlderThanDays > 3650 {
			return nil, invalid("retention.tags", "older_than_days is 1 to 3650")
		}
		if t.Keep < 0 || t.Keep > 1000 {
			return nil, invalid("retention.tags", "keep is 0 to 1000")
		}
	}
	if none && r.UntaggedDays == 0 && len(r.Tags) == 0 {
		return nil, nil
	}
	if r.Tags == nil {
		r.Tags = []api.PackageTagRule{}
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, internalError(err)
	}
	return b, nil
}

func (s *Server) GetPackageSettings(ctx context.Context, _ api.GetPackageSettingsRequestObject) (api.GetPackageSettingsResponseObject, error) {
	out, err := s.packageSettings(ctx, s.issueScope(ctx))
	if err != nil {
		return nil, err
	}
	return api.GetPackageSettings200JSONResponse(out), nil
}

func (s *Server) SetPackageSettings(ctx context.Context, req api.SetPackageSettingsRequestObject) (api.SetPackageSettingsResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	tags := []string{}
	seen := map[string]bool{}
	for _, t := range req.Body.ImmutableTags {
		if !tagPattern(t) {
			return nil, invalid("immutable_tags", "not a pattern of tags: "+t)
		}
		if !seen[t] {
			seen[t] = true
			tags = append(tags, t)
		}
	}
	if len(tags) > 20 {
		return nil, invalid("immutable_tags", "at most 20 patterns")
	}
	from := req.Body.RetentionFrom
	if from == "" {
		from = api.SetPackageSettingsRetentionFromOrg
	}
	if !from.Valid() {
		return nil, invalid("retention_from", "repo or org")
	}
	var rules []byte
	if from == api.SetPackageSettingsRetentionFromRepo {
		var err error
		if rules, err = retentionJSON(req.Body.Retention, false); err != nil {
			return nil, err
		}
	}
	if err := q(ctx).PackageSetSettings(ctx, db.PackageSetSettingsParams{Repo: sc.rid, ImmutableTags: tags, Retention: rules}); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+sc.repo.ID, map[string]any{"immutable_tags": tags, "retention_from": from}
	if rules != nil {
		st.detail["retention"] = json.RawMessage(rules)
	}
	out, err := s.packageSettings(ctx, sc)
	if err != nil {
		return nil, err
	}
	out.ImmutableTags = tags // whoever may set them may not be able to read them
	return api.SetPackageSettings200JSONResponse(out), nil
}

// GetOrgPackageSettings is the getOrgPackageSettings operation.
func (s *Server) GetOrgPackageSettings(ctx context.Context, req api.GetOrgPackageSettingsRequestObject) (api.GetOrgPackageSettingsResponseObject, error) {
	id, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b, err := q(ctx).OrgPackageSettings(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.OrgPackageSettings{Retention: retentionOf(b)}
	if out.Retention.Tags == nil {
		out.Retention.Tags = []api.PackageTagRule{}
	}
	return api.GetOrgPackageSettings200JSONResponse(out), nil
}

// SetOrgPackageSettings is the setOrgPackageSettings operation: {} removes
// the org's default.
func (s *Server) SetOrgPackageSettings(ctx context.Context, req api.SetOrgPackageSettingsRequestObject) (api.SetOrgPackageSettingsResponseObject, error) {
	id, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	rules, err := retentionJSON(req.Body.Retention, true)
	if err != nil {
		return nil, err
	}
	was, err := q(ctx).SetOrgPackageSettings(ctx, db.SetOrgPackageSettingsParams{Org: id, Retention: rules})
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "org:" + id.String()
	st.detail = map[string]any{"retention": json.RawMessage(jsonOrEmpty(rules)), "was": json.RawMessage(jsonOrEmpty(was))}
	out := api.OrgPackageSettings{Retention: retentionOf(rules)}
	if out.Retention.Tags == nil {
		out.Retention.Tags = []api.PackageTagRule{}
	}
	return api.SetOrgPackageSettings200JSONResponse(out), nil
}

func jsonOrEmpty(b []byte) []byte {
	if b == nil {
		return []byte("{}")
	}
	return b
}

// tagPattern says whether p is a tag, but for * and ?.
func tagPattern(p string) bool {
	if p == "" || len(p) > 128 {
		return false
	}
	for _, c := range p {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-*?", c) {
			return false
		}
	}
	return true
}
