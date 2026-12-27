package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/mod/semver"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// npm's registry (docs/design/packages.md §2), at PackagesPrefix +
// {org}/npm/, for the org's scope: packuments, tarballs, npm publish and
// what npm changes with PUTs of the packument, dist-tags, search, and
// npm login with a Hagane token.

const (
	// maxNpmTarball is the largest tarball taken. The document carries it
	// in base64, with the metadata beside it.
	maxNpmTarball  = 64 << 20
	maxNpmDocument = maxNpmTarball/3*4 + 8<<20
	maxNpmMetadata = 2 << 20 // a version's document, readme and all
	maxNpmVersions = 10000   // in a packument
	npmAbbreviated = "application/vnd.npm.install-v1+json"
)

var (
	// npm's own rules, for the part after the scope.
	npmShortName = regexp.MustCompile(`^[a-z0-9~-][a-z0-9._~-]*$`)
	// Semver 2.0, without build metadata, which npm can't tell apart.
	npmVersion = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?$`)
	pkgTag     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,127}$`)
	// A tag mustn't read as a range (v1, 1.x), which npm would take it for.
	npmRangeLike = regexp.MustCompile(`^v?\d`)
	// What installing needs of a version (npm's abbreviated metadata).
	npmAbbreviatedKeys = []string{"name", "version", "deprecated", "dependencies", "optionalDependencies", "devDependencies",
		"bundleDependencies", "bundledDependencies", "peerDependencies", "peerDependenciesMeta", "acceptDependencies", "bin", "directories",
		"dist", "engines", "_hasShrinkwrap", "hasInstallScript", "cpu", "os", "libc", "funding", "license"}
	// What a packument says of the package, from its latest version.
	npmPackageKeys = []string{"description", "readme", "repository", "license", "keywords", "homepage", "author", "bugs", "maintainers"}
)

type npmError struct {
	status int
	msg    string
}

func (e *npmError) Error() string { return e.msg }

func npmErr(status int, msg string) error { return &npmError{status: status, msg: msg} }

var (
	errNpmNoPackage = npmErr(http.StatusNotFound, "No such package.")
	errNpmSignIn    = npmErr(http.StatusUnauthorized, "Sign in with a Hagane API token: npm config set //HOST/api/packages/ORG/npm/:_authToken TOKEN")
)

// npmRequest is a request to an org's npm registry.
type npmRequest struct {
	s    *Server
	w    http.ResponseWriter
	r    *http.Request
	org  string // as the path has it
	p    *Principal
	cred *Credential
}

func (s *Server) serveNpm(w http.ResponseWriter, r *http.Request, org, rest string) {
	q := &npmRequest{s: s, w: w, r: r, org: org}
	if err := q.serve(rest); err != nil {
		q.fail(err)
	}
}

func (q *npmRequest) fail(err error) {
	var e *npmError
	var p *Problem
	switch {
	case errors.As(err, &e):
	case errors.As(err, &p) && p.Status < 500:
		e = &npmError{status: p.Status, msg: p.Detail}
	default:
		if q.r.Context().Err() == nil {
			slog.ErrorContext(q.r.Context(), "npm", "method", q.r.Method, "path", q.r.URL.Path, "err", err)
		}
		e = &npmError{status: http.StatusInternalServerError, msg: "Something went wrong."}
	}
	if e.status == http.StatusUnauthorized {
		q.w.Header().Set("WWW-Authenticate", `Bearer realm="hagane"`)
	}
	q.json(e.status, map[string]any{"error": e.msg})
}

func (q *npmRequest) json(status int, v any) {
	h := q.w.Header()
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/json")
	}
	h.Set("Cache-Control", "no-store")
	q.w.WriteHeader(status)
	_ = json.NewEncoder(q.w).Encode(v)
}

func (q *npmRequest) serve(rest string) error {
	// npm finds a tarball to delete from its URL's path, joined again to
	// the registry's.
	if again, ok := strings.CutPrefix(rest, strings.TrimPrefix(PackagesPrefix, "/")+q.org+"/npm/"); ok {
		rest = again
	}
	read := q.r.Method == http.MethodGet || q.r.Method == http.MethodHead
	if !read && !q.s.acceptingWrites() {
		st := q.s.maintenanceState()
		q.w.Header().Set("Retry-After", retryAfterSeconds(st, q.s.now()))
		return npmErr(http.StatusServiceUnavailable, st.Message())
	}
	if q.r.Header.Get("Authorization") != "" {
		if secret, ok := headerSecret(q.r); ok {
			var err error
			if q.p, q.cred, err = q.s.tokenCaller(q.r.Context(), secret); err != nil {
				return err
			}
		}
		if q.p == nil {
			return npmErr(http.StatusUnauthorized, "That isn't a Hagane API token, or it has expired.")
		}
	}
	segs := strings.Split(rest, "/")
	for i, s := range segs {
		u, err := url.PathUnescape(s)
		if err != nil {
			return errNpmNoPackage
		}
		segs[i] = u
	}
	m := q.r.Method
	if segs[0] == "-" {
		switch {
		case len(segs) == 2 && segs[1] == "ping" && read:
			q.json(http.StatusOK, map[string]any{})
			return nil
		case len(segs) == 2 && segs[1] == "whoami" && read:
			if q.p == nil {
				return errNpmSignIn
			}
			q.json(http.StatusOK, map[string]any{"username": q.p.Login})
			return nil
		case len(segs) == 3 && segs[1] == "user" && strings.HasPrefix(segs[2], "org.couchdb.user:") && m == http.MethodPut:
			return q.login(strings.TrimPrefix(segs[2], "org.couchdb.user:"))
		case len(segs) == 3 && segs[1] == "v1" && segs[2] == "search" && read:
			return q.search()
		case len(segs) >= 4 && segs[1] == "package":
			name, more, ok := npmSplit(segs[2:])
			if !ok || len(more) == 0 || more[0] != "dist-tags" || len(more) > 2 {
				return errNpmNoPackage
			}
			switch {
			case len(more) == 1 && read:
				return q.distTags(name)
			case len(more) == 2 && m == http.MethodPut:
				return q.setDistTag(name, more[1])
			case len(more) == 2 && m == http.MethodDelete:
				return q.deleteDistTag(name, more[1])
			}
			return npmErr(http.StatusMethodNotAllowed, "The registry doesn't do that.")
		}
		return npmErr(http.StatusNotFound, "There's nothing there.")
	}
	name, more, ok := npmSplit(segs)
	if !ok {
		return errNpmNoPackage
	}
	switch {
	case len(more) == 0 && read:
		return q.document(name)
	case len(more) == 0 && m == http.MethodPut:
		return q.put(name, "", false)
	case len(more) == 2 && more[0] == "-rev" && m == http.MethodPut:
		return q.put(name, more[1], true)
	case len(more) == 2 && more[0] == "-rev" && m == http.MethodDelete:
		return q.unpublish(name, more[1], "")
	case len(more) == 2 && more[0] == "-" && read:
		return q.tarball(name, more[1])
	case len(more) == 4 && more[0] == "-" && more[2] == "-rev" && m == http.MethodDelete:
		return q.unpublish(name, more[3], more[1])
	case len(more) == 0, len(more) == 2:
		return npmErr(http.StatusMethodNotAllowed, "The registry doesn't do that.")
	}
	return npmErr(http.StatusNotFound, "There's nothing there.")
}

// npmSplit is the package name segs start with, @scope/name whether or not
// the slash was escaped, and what's after it.
func npmSplit(segs []string) (name string, rest []string, ok bool) {
	if len(segs) == 0 || segs[0] == "" {
		return "", nil, false
	}
	switch {
	case !strings.HasPrefix(segs[0], "@") || strings.Contains(segs[0], "/"):
		return segs[0], segs[1:], true
	case len(segs) >= 2 && segs[1] != "":
		return segs[0] + "/" + segs[1], segs[2:], true
	}
	return "", nil, false
}

// short is name's part after the org's scope; ok is false for another
// scope's name, an unscoped one, or one npm wouldn't take.
func (q *npmRequest) short(name string) (string, bool) {
	scope, short, ok := strings.Cut(strings.TrimPrefix(name, "@"), "/")
	if !ok || !strings.HasPrefix(name, "@") || scope != strings.ToLower(q.org) || len(name) > 214 || !npmShortName.MatchString(short) {
		return "", false
	}
	return short, true
}

func (q *npmRequest) full(short string) string { return "@" + strings.ToLower(q.org) + "/" + short }

func (q *npmRequest) tx(f func(ctx context.Context, qs *db.Queries) error) error {
	return q.s.callerTx(q.r, q.p, q.cred, f)
}

// orgID is the org whose registry this is.
func (q *npmRequest) orgID(ctx context.Context, qs *db.Queries) (uuid.UUID, error) {
	o, err := qs.AuthorizeOrg(ctx, q.org)
	if store.NotFound(err) {
		return uuid.Nil, npmErr(http.StatusNotFound, "No such organization.")
	}
	return o.OrgID, err
}

// npmPackage is a package found, with its repo, once the caller may do
// perm there.
type npmPackage struct {
	id, org uuid.UUID
	updated time.Time
	repo    *repoRow
	short   string
}

func (p npmPackage) rev() string {
	b := sha256.Sum256([]byte(p.id.String() + p.updated.UTC().Format(time.RFC3339Nano)))
	return "1-" + hex.EncodeToString(b[:16])
}

// find is the package of name, in ctx as its repo is. It's errNpmNoPackage
// for one that isn't here, or that the caller mayn't know of.
func (q *npmRequest) find(ctx context.Context, qs *db.Queries, name, perm string) (context.Context, npmPackage, error) {
	short, ok := q.short(name)
	if !ok {
		return ctx, npmPackage{}, errNpmNoPackage
	}
	oid, err := q.orgID(ctx, qs)
	if err != nil {
		return ctx, npmPackage{}, err
	}
	loc, err := qs.PkgLocate(ctx, db.PkgLocateParams{Org: oid, Format: pkgNpm, Name: short})
	if store.NotFound(err) {
		return ctx, npmPackage{}, errNpmNoPackage
	}
	if err != nil {
		return ctx, npmPackage{}, err
	}
	ctx, repo, err := pkgRepo(ctx, qs, q.p, loc.RepoID, "", "", perm, errNpmNoPackage, npmErr)
	if err != nil {
		return ctx, npmPackage{}, err
	}
	return ctx, npmPackage{id: loc.ID, org: oid, updated: loc.UpdatedAt, repo: repo, short: short}, nil
}

// --- reading ---

// upstream answers a read of a name this org doesn't have here: the seam
// for the dependency proxy. Without one, it's a 404.
func (q *npmRequest) upstream(name string, abbreviated bool) error {
	u := q.s.pkg.upstream
	if u == nil {
		return errNpmNoPackage
	}
	b, err := u.Metadata(q.r.Context(), q.org, pkgNpm, name, abbreviated)
	if errors.Is(err, ErrNoUpstreamPackage) {
		return errNpmNoPackage
	}
	if err != nil {
		return err
	}
	q.w.Header().Set("Content-Type", "application/json")
	_, err = q.w.Write(b)
	return err
}

func (q *npmRequest) document(name string) error {
	abbreviated := strings.Contains(q.r.Header.Get("Accept"), npmAbbreviated) && q.r.URL.Query().Get("write") != "true"
	var doc map[string]any
	var etag string
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, name, packagesRead)
		if err != nil {
			return err
		}
		etag = `"` + pkg.rev() + `"`
		if etagMatches(q.r.Header.Get("If-None-Match"), etag) {
			return nil
		}
		doc, err = q.packument(ctx, qs, pkg, abbreviated)
		return err
	})
	if err == errNpmNoPackage {
		return q.upstream(name, abbreviated)
	}
	if err != nil {
		return err
	}
	h := q.w.Header()
	h.Set("ETag", etag)
	h.Set("Vary", "Accept, Authorization")
	if doc == nil {
		q.w.WriteHeader(http.StatusNotModified)
		return nil
	}
	if abbreviated {
		h.Set("Content-Type", npmAbbreviated)
	}
	q.json(http.StatusOK, doc)
	return nil
}

// tarballURL is where clients fetch a version's tarball.
func (q *npmRequest) tarballURL(short, filename string) string {
	return q.s.baseURL + PackagesPrefix + url.PathEscape(q.org) + "/npm/@" + strings.ToLower(q.org) + "/" + short + "/-/" + filename
}

func npmFilename(short, version string) string { return short + "-" + version + ".tgz" }

// integrity is a sha512's SRI, as npm writes it.
func integrity(sha512hex string) string {
	b, _ := hex.DecodeString(sha512hex)
	return "sha512-" + base64.StdEncoding.EncodeToString(b)
}

// packument is npm's document of the package: its released versions,
// tags and times; abbreviated, only what installing needs.
func (q *npmRequest) packument(ctx context.Context, qs *db.Queries, pkg npmPackage, abbreviated bool) (map[string]any, error) {
	rows, err := qs.PkgVersions(ctx, db.PkgVersionsParams{ID: pkg.id, Lim: maxNpmVersions})
	if err != nil {
		return nil, err
	}
	tags, err := qs.PkgTags(ctx, pkg.id)
	if err != nil {
		return nil, err
	}
	who := idSet{}
	for i := range rows {
		who.add(&rows[i].PublishedBy)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, err
	}
	full := q.full(pkg.short)
	distTags := map[string]string{}
	for _, t := range tags {
		distTags[t.Tag] = t.Version
	}
	versions := map[string]any{}
	times := map[string]any{"modified": pkg.updated.UTC()}
	metas := map[string]map[string]any{}
	var created time.Time
	newest := ""
	for _, v := range rows {
		m := map[string]any{}
		if err := json.Unmarshal(v.Metadata, &m); err != nil {
			return nil, err
		}
		metas[v.Version] = m
		doc := q.versionDoc(pkg.short, v, m, by)
		if abbreviated {
			small := map[string]any{}
			for _, k := range npmAbbreviatedKeys {
				if x, ok := doc[k]; ok {
					small[k] = x
				}
			}
			doc = small
		}
		versions[v.Version] = doc
		times[v.Version] = v.ReleasedAt.UTC()
		if created.IsZero() || v.CreatedAt.Before(created) {
			created = v.CreatedAt
		}
		if newest == "" || semver.Compare("v"+v.Version, "v"+newest) > 0 {
			newest = v.Version
		}
	}
	if abbreviated {
		return map[string]any{"name": full, "modified": pkg.updated.UTC(), "dist-tags": distTags, "versions": versions}, nil
	}
	if !created.IsZero() {
		times["created"] = created.UTC()
	}
	out := map[string]any{"_id": full, "name": full, "_rev": pkg.rev(), "dist-tags": distTags, "versions": versions, "time": times}
	latest := distTags["latest"]
	if latest == "" {
		latest = newest
	}
	for _, k := range npmPackageKeys {
		if x, ok := metas[latest][k]; ok {
			out[k] = x
		}
	}
	return out, nil
}

// versionDoc is a version's document as npm reads it: what was published,
// with Hagane's dist and deprecation.
func (q *npmRequest) versionDoc(short string, v db.PkgVersionsRow, m map[string]any, by map[uuid.UUID]api.PrincipalRef) map[string]any {
	doc := map[string]any{}
	for k, x := range m {
		doc[k] = x
	}
	full := q.full(short)
	doc["name"], doc["version"], doc["_id"] = full, v.Version, full+"@"+v.Version
	if files := pkgFiles(v.Files); len(files) > 0 {
		f := files[0]
		doc["dist"] = map[string]any{"tarball": q.tarballURL(short, f.Filename), "integrity": integrity(f.Sha512), "shasum": f.Sha1}
	}
	delete(doc, "deprecated")
	if v.IsDeprecated && v.Deprecated != "" {
		doc["deprecated"] = v.Deprecated
	}
	if p, ok := by[v.PublishedBy]; ok {
		doc["_npmUser"] = map[string]any{"name": p.Login}
	}
	return doc
}

func (q *npmRequest) tarball(name, filename string) error {
	var row db.PkgFileRow
	var short string
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, name, packagesRead)
		if err != nil {
			return err
		}
		short = pkg.short
		row, err = qs.PkgFile(ctx, db.PkgFileParams{ID: pkg.id, Filename: filename})
		if store.NotFound(err) {
			return npmErr(http.StatusNotFound, "No such tarball.")
		}
		if err != nil {
			return err
		}
		if q.r.Method == http.MethodGet {
			q.s.signal(ctx, q.r, signals.RegistryPull, pkg.repo, map[string]any{"format": pkgNpm, "name": q.full(pkg.short),
				"version": row.Version, "sha256": row.Sha256})
		}
		return nil
	})
	if err == errNpmNoPackage && q.s.pkg.upstream != nil {
		body, err := q.s.pkg.upstream.File(q.r.Context(), q.org, pkgNpm, name, filename)
		if errors.Is(err, ErrNoUpstreamPackage) {
			return errNpmNoPackage
		}
		if err != nil {
			return err
		}
		defer func() { _ = body.Close() }()
		q.w.Header().Set("Content-Type", "application/octet-stream")
		_, err = io.Copy(q.w, body)
		return err
	}
	if err != nil {
		return err
	}
	if q.s.blobs == nil {
		return npmErr(http.StatusServiceUnavailable, "Packages' files aren't kept on this forge.")
	}
	etag := `"` + row.Sha256 + `"`
	h := q.w.Header()
	h.Set("ETag", etag)
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("Content-Disposition", "attachment; filename="+strconv.Quote(filename))
	if etagMatches(q.r.Header.Get("If-None-Match"), etag) {
		q.w.WriteHeader(http.StatusNotModified)
		return nil
	}
	h.Set("Content-Length", strconv.FormatInt(row.Size, 10))
	if q.r.Method == http.MethodHead {
		q.w.WriteHeader(http.StatusOK)
		return nil
	}
	body, err := q.s.blobs.Get(context.WithoutCancel(q.r.Context()), row.BlobKey)
	if errors.Is(err, blobstore.ErrNotFound) {
		slog.ErrorContext(q.r.Context(), "npm: a tarball's blob is gone", "key", row.BlobKey, "package", short)
		return npmErr(http.StatusNotFound, "No such tarball.")
	}
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	_, err = io.Copy(q.w, body)
	return err
}

func (q *npmRequest) distTags(name string) error {
	out := map[string]string{}
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, name, packagesRead)
		if err != nil {
			return err
		}
		tags, err := qs.PkgTags(ctx, pkg.id)
		for _, t := range tags {
			out[t.Tag] = t.Version
		}
		return err
	})
	if err != nil {
		return err
	}
	q.json(http.StatusOK, out)
	return nil
}

func (q *npmRequest) search() error {
	v := q.r.URL.Query()
	text := strings.ToLower(strings.TrimSpace(v.Get("text")))
	text = strings.TrimPrefix(text, "@"+strings.ToLower(q.org)+"/")
	size, _ := strconv.Atoi(v.Get("size"))
	if size <= 0 || size > 250 {
		size = 20
	}
	from, _ := strconv.Atoi(v.Get("from"))
	from = max(from, 0)
	objects := []any{}
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		oid, err := q.orgID(ctx, qs)
		if err != nil {
			return err
		}
		rows, err := qs.PkgList(ctx, db.PkgListParams{Org: &oid, Format: pkgNpm, Q: text, Lim: int32(size), Off: int32(from)})
		for _, r := range rows {
			objects = append(objects, map[string]any{
				"package": map[string]any{"name": q.full(r.Name), "scope": strings.ToLower(q.org), "version": r.Latest, "description": r.Description,
					"date": r.UpdatedAt.UTC(), "links": map[string]string{"repository": q.s.baseURL + "/" + r.Owner + "/" + r.Repo}},
				"score":       map[string]any{"final": 1, "detail": map[string]any{"quality": 1, "popularity": 1, "maintenance": 1}},
				"searchScore": 1,
			})
		}
		return err
	})
	if err != nil {
		return err
	}
	q.json(http.StatusOK, map[string]any{"objects": objects, "total": len(objects) + from, "time": q.s.now().UTC().Format(time.RFC1123)})
	return nil
}

// login is npm login's legacy flow. Hagane has no passwords: the password
// must be an API token, which is given back as the one npm keeps.
func (q *npmRequest) login(user string) error {
	var in struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(q.r.Body, 64<<10)).Decode(&in); err != nil {
		return npmErr(http.StatusBadRequest, "That isn't a sign-in.")
	}
	p, _, err := q.s.tokenCaller(q.r.Context(), in.Password)
	if err != nil {
		return err
	}
	if p == nil || in.Password == "" {
		return npmErr(http.StatusUnauthorized, "Use a Hagane API token as the password: Hagane has no passwords.")
	}
	q.json(http.StatusCreated, map[string]any{"ok": true, "id": "org.couchdb.user:" + user, "token": in.Password})
	return nil
}

// --- tags ---

func (q *npmRequest) setDistTag(name, tag string) error {
	if q.p == nil {
		return errNpmSignIn
	}
	if !pkgTag.MatchString(tag) || npmRangeLike.MatchString(tag) {
		return npmErr(http.StatusBadRequest, "A tag starts with a letter, has letters, digits and . _ - after it, and doesn't read as a version.")
	}
	var version string
	if err := json.NewDecoder(io.LimitReader(q.r.Body, 4<<10)).Decode(&version); err != nil || version == "" {
		return npmErr(http.StatusBadRequest, "Send the version, as a JSON string.")
	}
	return q.change(name, packagesWrite, "npmDistTag", func(ctx context.Context, qs *db.Queries, pkg npmPackage) error {
		row, err := qs.PkgTag(ctx, db.PkgTagParams{ID: pkg.id, Tag: tag, Version: version, Now: q.s.now()})
		if err != nil {
			return err
		}
		switch row.Refused {
		case "missing":
			return npmErr(http.StatusNotFound, "The package has no such released version.")
		case "agent":
			return npmErr(http.StatusForbidden, "An agent sets only tags that start with agent-. A person sets the others, or approves the agent's setLibraryTag.")
		}
		if !row.Tagged {
			return nil
		}
		d := map[string]any{"tag": tag}
		if row.Previous != "" {
			d["previous"] = row.Previous
		}
		return q.s.pkgAudit(ctx, pkg.repo, "npmDistTag", "package.tagged", pkgNpm, q.full(pkg.short), version, d)
	})
}

func (q *npmRequest) deleteDistTag(name, tag string) error {
	if q.p == nil {
		return errNpmSignIn
	}
	return q.change(name, packagesDelete, "npmDistTag", func(ctx context.Context, qs *db.Queries, pkg npmPackage) error {
		was, err := qs.PkgUntag(ctx, db.PkgUntagParams{ID: pkg.id, Tag: tag, Now: q.s.now()})
		if err != nil {
			return pkgError(err)
		}
		if was == "" {
			return npmErr(http.StatusNotFound, "The package has no such tag.")
		}
		return q.s.pkgAudit(ctx, pkg.repo, "npmDistTag", "package.untagged", pkgNpm, q.full(pkg.short), was, map[string]any{"tag": tag})
	})
}

// change runs f on the package, once the caller may do perm, then sends
// the events, and answers {ok: true}.
func (q *npmRequest) change(name, perm, operation string, f func(ctx context.Context, qs *db.Queries, pkg npmPackage) error) error {
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, name, perm)
		if err != nil {
			return err
		}
		if err := f(ctx, qs, pkg); err != nil {
			return err
		}
		// After the audit records: the audit lock, then the outbox's.
		return q.s.writeEvents(ctx, stateFrom(ctx).events)
	})
	if err != nil {
		return err
	}
	q.json(http.StatusOK, map[string]any{"ok": true})
	return nil
}

// pkgError is err from changing a package, as a format's door says it.
func pkgError(err error) error {
	switch {
	case store.IsCode(err, "HGHLD"):
		return npmErr(http.StatusConflict, "A legal hold covers the repository, so its packages are kept.")
	case store.IsCode(err, "42501"):
		return npmErr(http.StatusForbidden, "You may not do that to the repository's packages.")
	}
	return err
}

// --- publishing, and npm's changes by PUT ---

// npmDocument is what npm PUTs: on a publish, one version and its tarball;
// otherwise the packument it read, changed.
type npmDocument struct {
	Name        string                     `json:"name"`
	DistTags    map[string]string          `json:"dist-tags"`
	Versions    map[string]json.RawMessage `json:"versions"`
	Attachments map[string]struct {
		Data   string `json:"data"`
		Length int64  `json:"length"`
	} `json:"_attachments"`
}

func (q *npmRequest) put(name, rev string, withRev bool) error {
	if q.p == nil {
		return errNpmSignIn
	}
	b, err := io.ReadAll(http.MaxBytesReader(q.w, q.r.Body, maxNpmDocument))
	if err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			return npmErr(http.StatusRequestEntityTooLarge, fmt.Sprintf("A tarball is at most %d MiB.", maxNpmTarball>>20))
		}
		return npmErr(http.StatusBadRequest, "The document didn't arrive whole.")
	}
	var doc npmDocument
	if err := json.Unmarshal(b, &doc); err != nil {
		return npmErr(http.StatusBadRequest, "That isn't a package document.")
	}
	if doc.Name != "" && doc.Name != name {
		return npmErr(http.StatusBadRequest, "The document names another package.")
	}
	if len(doc.Attachments) == 0 {
		return q.amend(name, rev, withRev, doc)
	}
	if withRev {
		return npmErr(http.StatusBadRequest, "A publish has no revision.")
	}
	return q.publish(name, doc)
}

func (q *npmRequest) publish(name string, doc npmDocument) error {
	short, ok := q.short(name)
	if !ok {
		return npmErr(http.StatusBadRequest, fmt.Sprintf("This registry publishes only names in the scope @%s, of npm's form: @%s/name.",
			strings.ToLower(q.org), strings.ToLower(q.org)))
	}
	if len(doc.Versions) != 1 || len(doc.Attachments) != 1 {
		return npmErr(http.StatusBadRequest, "A publish has one version and its tarball.")
	}
	var version string
	var raw json.RawMessage
	for v, r := range doc.Versions {
		version, raw = v, r
	}
	if !npmVersion.MatchString(version) || len(version) > 128 {
		return npmErr(http.StatusBadRequest, "The version must be semver 2.0 (1.2.3, 1.2.3-beta.1), without build metadata.")
	}
	if len(raw) > maxNpmMetadata {
		return npmErr(http.StatusRequestEntityTooLarge, "The version's document is at most 2 MiB, readme and all.")
	}
	meta := map[string]any{}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return npmErr(http.StatusBadRequest, "The version's document isn't an object.")
	}
	if meta["name"] != name || meta["version"] != version {
		return npmErr(http.StatusBadRequest, "The version's document names another package or version.")
	}
	var tags []string
	for tag, v := range doc.DistTags {
		if !pkgTag.MatchString(tag) || npmRangeLike.MatchString(tag) {
			return npmErr(http.StatusBadRequest, "A tag starts with a letter, has letters, digits and . _ - after it, and doesn't read as a version.")
		}
		if v != version {
			return npmErr(http.StatusBadRequest, "A publish tags only the version it publishes.")
		}
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	var att struct {
		Data   string
		Length int64
	}
	for _, a := range doc.Attachments {
		att.Data, att.Length = a.Data, a.Length
	}
	doc.Attachments = nil
	tgz, err := base64.StdEncoding.DecodeString(att.Data)
	att.Data = ""
	if err != nil {
		return npmErr(http.StatusBadRequest, "The tarball isn't base64.")
	}
	f, ok, err := pkgSpool(bytes.NewReader(tgz), maxNpmTarball)
	if err != nil {
		return err
	}
	if !ok {
		return npmErr(http.StatusRequestEntityTooLarge, fmt.Sprintf("A tarball is at most %d MiB.", maxNpmTarball>>20))
	}
	defer f.drop()
	f.name, f.contentType = npmFilename(short, version), "application/octet-stream"
	// The client's claims about the bytes must be the bytes'.
	dist, _ := meta["dist"].(map[string]any)
	if att.Length > 0 && att.Length != f.size {
		return npmErr(http.StatusBadRequest, "The tarball isn't the length the document says.")
	}
	if sri, _ := dist["integrity"].(string); sri != "" && !sriMatches(sri, f) {
		return npmErr(http.StatusBadRequest, "The tarball's sha512 isn't the integrity the document says.")
	}
	if sum, _ := dist["shasum"].(string); sum != "" && !strings.EqualFold(sum, f.sha1) {
		return npmErr(http.StatusBadRequest, "The tarball's sha1 isn't the shasum the document says.")
	}
	if err := tarballNames(tgz, name, version); err != nil {
		return err
	}
	claims := map[string]any{}
	for _, k := range []string{"gitHead", "repository"} {
		if x, ok := meta[k]; ok {
			claims[k] = x
		}
	}
	delete(meta, "dist")
	delete(meta, "_id")
	delete(meta, "_npmUser")
	delete(meta, "deprecated")
	metadata, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	in := pkgPublish{format: pkgNpm, name: short, version: version, metadata: metadata, fresh: true, tags: tags, files: []*pkgFile{f},
		display: name, operationName: "npmPublish", extra: map[string]any{"integrity": integrity(f.sha512)}}

	// The repo: the package's, or for a new one, the job's or the one its
	// metadata names.
	var repoID string
	err = q.tx(func(ctx context.Context, qs *db.Queries) error {
		oid, err := q.orgID(ctx, qs)
		if err != nil {
			return err
		}
		loc, err := qs.PkgLocate(ctx, db.PkgLocateParams{Org: oid, Format: pkgNpm, Name: short})
		var id uuid.UUID
		var owner, repo string
		switch {
		case err == nil:
			id = loc.RepoID
		case !store.NotFound(err):
			return err
		default:
			if id, err = qs.PkgJobRepo(ctx); err != nil {
				return err
			}
			if id == uuid.Nil {
				if owner, repo = q.s.repoNamed(meta["repository"]); repo == "" || !strings.EqualFold(owner, q.org) {
					return npmErr(http.StatusBadRequest, fmt.Sprintf("Say which repository of %s the package is from: set repository in package.json to %s/%s/REPO. "+
						"Its permissions and visibility will be the package's.", q.org, q.s.baseURL, q.org))
				}
			}
		}
		hidden := npmErr(http.StatusNotFound, "No such repository: the package's repository field must name one of this organization's.")
		if err == nil && loc.ID != uuid.Nil {
			hidden = npmErr(http.StatusForbidden, "The organization has a package of this name, in a repository you may not publish to.")
		}
		_, r, err := pkgRepo(ctx, qs, q.p, id, owner, repo, packagesWrite, hidden, npmErr)
		if err != nil {
			return err
		}
		if r.OrgID != oid.String() {
			return npmErr(http.StatusBadRequest, "The job's repository isn't this organization's.")
		}
		repoID = r.ID
		return nil
	})
	if err != nil {
		return err
	}
	if q.s.blobs == nil {
		return npmErr(http.StatusServiceUnavailable, "Packages' files aren't kept on this forge.")
	}
	if err := q.s.pkgStore(q.r.Context(), pkgNpm, repoID, f); err != nil {
		return err
	}
	var row db.PkgPublishRow
	err = q.tx(func(ctx context.Context, qs *db.Queries) error {
		rid := uuid.MustParse(repoID)
		ctx, repo, err := pkgRepo(ctx, qs, q.p, rid, "", "", packagesWrite, errNpmNoPackage, npmErr)
		if err != nil {
			return err
		}
		in.repo = rid
		in.extra["claims"] = claims
		if row, err = q.s.publishPackage(ctx, qs, repo, in); err != nil {
			return pkgError(err)
		}
		switch row.Refused {
		case "":
		case "linked":
			return npmErr(http.StatusForbidden, "The organization has a package of this name, in another repository.")
		case "exists", "retired", "file":
			return npmErr(http.StatusForbidden, fmt.Sprintf("You cannot publish over the previously published version %s: versions can't be replaced, deleted ones included.", version))
		case "quota":
			return npmErr(http.StatusForbidden, "The repository's packages have used up its quota.")
		case "agent":
			return npmErr(http.StatusForbidden, "An agent can't add to a released version.")
		default:
			return fmt.Errorf("npm: publish refused: %s", row.Refused)
		}
		return q.s.writeEvents(ctx, stateFrom(ctx).events)
	})
	if err != nil {
		q.s.pkgUnstore(q.r.Context(), f)
		return err
	}
	out := map[string]any{"ok": true, "id": name, "version": version}
	if row.Staged {
		out["staged"] = true
		out["message"] = "Staged: an agent's version is listed once a person releases it (releaseLibraryVersion)."
	}
	q.json(http.StatusCreated, out)
	return nil
}

// sriMatches says whether an SRI string names f's sha512; one with no
// sha512 can't be checked, and doesn't.
func sriMatches(sri string, f *pkgFile) bool {
	has := false
	for _, one := range strings.Fields(sri) {
		alg, sum, _ := strings.Cut(one, "-")
		if alg != "sha512" {
			continue
		}
		has = true
		sum, _, _ = strings.Cut(sum, "?")
		if b, err := base64.StdEncoding.DecodeString(sum); err == nil && bytes.Equal(b, f.sha512raw) {
			return true
		}
	}
	return !has
}

// tarballNames checks that the tarball's package.json is the package and
// version the document says, so what installs is what's listed.
func tarballNames(tgz []byte, name, version string) error {
	bad := npmErr(http.StatusBadRequest, "The tarball isn't a gzipped tar with a package.json.")
	z, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return bad
	}
	tr := tar.NewReader(z)
	for {
		h, err := tr.Next()
		if err != nil {
			return bad
		}
		dir, file, ok := strings.Cut(strings.TrimPrefix(h.Name, "./"), "/")
		if !ok || dir == "" || file != "package.json" || h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			continue
		}
		var pj struct{ Name, Version string }
		if err := json.NewDecoder(io.LimitReader(tr, maxNpmMetadata)).Decode(&pj); err != nil {
			return bad
		}
		if pj.Name != name || pj.Version != version {
			return npmErr(http.StatusBadRequest, fmt.Sprintf("The tarball's package.json is %s@%s, not %s@%s.", pj.Name, pj.Version, name, version))
		}
		return nil
	}
}

// repoNamed is the owner and name of the repo here that npm's repository
// field names; "" when it names none of this forge's.
func (s *Server) repoNamed(field any) (owner, repo string) {
	var u string
	switch f := field.(type) {
	case string:
		u = f
	case map[string]any:
		u, _ = f["url"].(string)
	}
	base, err := url.Parse(s.baseURL)
	if err != nil || u == "" {
		return "", ""
	}
	u = strings.TrimPrefix(u, "git+")
	var path string
	if at, rest, ok := strings.Cut(u, ":"); ok && !strings.Contains(at, "/") && strings.Contains(at, "@") && !strings.HasPrefix(rest, "//") {
		// git@host:owner/repo.git
		if _, host, _ := strings.Cut(at, "@"); !strings.EqualFold(host, base.Hostname()) {
			return "", ""
		}
		path = rest
	} else {
		p, err := url.Parse(u)
		if err != nil || !strings.EqualFold(p.Hostname(), base.Hostname()) {
			return "", ""
		}
		path = p.Path
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 {
		return "", ""
	}
	return parts[0], strings.TrimSuffix(parts[1], ".git")
}

// amend is a PUT of the packument without a tarball: npm deprecate's, and
// with a revision, unpublish's, which leaves versions out. Only those
// changes are made.
func (q *npmRequest) amend(name, rev string, withRev bool, doc npmDocument) error {
	perm := packagesWrite
	if withRev {
		perm = packagesDelete
	}
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, name, packagesWrite)
		if err != nil {
			return err
		}
		if withRev && rev != pkg.rev() {
			return npmErr(http.StatusConflict, "The package has changed since you read it: try again.")
		}
		rows, err := qs.PkgVersions(ctx, db.PkgVersionsParams{ID: pkg.id, Lim: maxNpmVersions})
		if err != nil {
			return err
		}
		have := map[string]db.PkgVersionsRow{}
		for _, v := range rows {
			have[v.Version] = v
		}
		for v := range doc.Versions {
			if _, ok := have[v]; !ok {
				return npmErr(http.StatusBadRequest, "The package has no version "+v+".")
			}
		}
		full := q.full(pkg.short)
		var gone []string
		if withRev {
			for v := range have {
				if _, ok := doc.Versions[v]; !ok {
					gone = append(gone, v)
				}
			}
			if len(gone) == len(have) {
				return npmErr(http.StatusBadRequest, "To unpublish every version, delete the package.")
			}
		}
		if len(gone) > 0 {
			if _, _, err := pkgRepo(ctx, qs, q.p, pkg.repo.uuid(), "", "", perm, errNpmNoPackage, npmErr); err != nil {
				return err
			}
			sort.Strings(gone)
			for _, v := range gone {
				if err := q.deleteVersion(ctx, qs, pkg, v); err != nil {
					return err
				}
			}
		}
		for v, raw := range doc.Versions {
			var d struct {
				Deprecated *string `json:"deprecated"`
			}
			_ = json.Unmarshal(raw, &d)
			var msg *string
			if d.Deprecated != nil && *d.Deprecated != "" {
				msg = d.Deprecated
			}
			was := have[v]
			if msg == nil && (!was.IsDeprecated || was.Deprecated == "") || msg != nil && was.IsDeprecated && was.Deprecated == *msg {
				continue
			}
			row, err := qs.PkgDeprecate(ctx, db.PkgDeprecateParams{ID: pkg.id, Version: v, Message: msg, Now: q.s.now()})
			if err != nil {
				return pkgError(err)
			}
			if row.Changed {
				detail := map[string]any{"message": ""}
				if msg != nil {
					detail["message"] = *msg
				}
				if err := q.s.pkgAudit(ctx, pkg.repo, "npmDeprecate", "package.deprecated", pkgNpm, full, v, detail); err != nil {
					return err
				}
			}
		}
		// Unpublishing the version latest named moves latest, as npm asks.
		if withRev {
			if v := doc.DistTags["latest"]; v != "" && !slices.Contains(gone, v) {
				row, err := qs.PkgTag(ctx, db.PkgTagParams{ID: pkg.id, Tag: "latest", Version: v, Now: q.s.now()})
				if err != nil {
					return pkgError(err)
				}
				if row.Tagged {
					if err := q.s.pkgAudit(ctx, pkg.repo, "npmUnpublish", "package.tagged", pkgNpm, full, v, map[string]any{"tag": "latest"}); err != nil {
						return err
					}
				}
			}
		}
		return q.s.writeEvents(ctx, stateFrom(ctx).events)
	})
	if err != nil {
		return err
	}
	q.json(http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (r *repoRow) uuid() uuid.UUID { return uuid.MustParse(r.ID) }

// deleteVersion unpublishes a version (” for the package), audited.
func (q *npmRequest) deleteVersion(ctx context.Context, qs *db.Queries, pkg npmPackage, version string) error {
	row, err := qs.PkgDelete(ctx, db.PkgDeleteParams{ID: pkg.id, Version: version, Now: q.s.now()})
	if err != nil {
		return pkgError(err)
	}
	if row.Refused != "" {
		return npmErr(http.StatusNotFound, "The package has no such version.")
	}
	return q.s.pkgAudit(ctx, pkg.repo, "npmUnpublish", "package.deleted", pkgNpm, q.full(pkg.short), version,
		map[string]any{"versions": row.Versions[:min(len(row.Versions), 100)], "count": len(row.Versions), "tags": row.Tags})
}

// unpublish is npm unpublish's DELETE: of the package, or with filename,
// of the version whose tarball that is. One the PUT before it deleted is
// gone already.
func (q *npmRequest) unpublish(name, rev, filename string) error {
	if q.p == nil {
		return errNpmSignIn
	}
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, name, packagesDelete)
		if err != nil {
			return err
		}
		if rev != pkg.rev() {
			return npmErr(http.StatusConflict, "The package has changed since you read it: try again.")
		}
		version := ""
		if filename != "" {
			f, err := qs.PkgFile(ctx, db.PkgFileParams{ID: pkg.id, Filename: filename})
			if store.NotFound(err) {
				return nil
			}
			if err != nil {
				return err
			}
			version = f.Version
		}
		if err := q.deleteVersion(ctx, qs, pkg, version); err != nil {
			return err
		}
		return q.s.writeEvents(ctx, stateFrom(ctx).events)
	})
	if err != nil {
		return err
	}
	q.json(http.StatusOK, map[string]any{"ok": true})
	return nil
}
