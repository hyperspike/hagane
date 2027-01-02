package server

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/blake2b"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// PyPI's index (docs/design/packages.md §3), at PackagesPrefix +
// {org}/pypi/: twine's upload (the legacy API), the simple index as PEP 503
// HTML and PEP 691 JSON, with PEP 658 core metadata and PEP 592 yanks, and
// the files.

const (
	pkgPypi = "pypi"
	// maxPypiFile is the largest sdist or wheel taken.
	maxPypiFile = 1 << 30
	// maxPypiFields is what an upload's form may hold besides the file:
	// the long description is most of it.
	maxPypiFields   = 8 << 20
	maxPypiMetadata = 4 << 20 // a wheel's METADATA
	maxPypiVersions = 10000
	pypiJSON        = "application/vnd.pypi.simple.v1+json"
	pypiHTML        = "application/vnd.pypi.simple.v1+html"
	pypiAPIVersion  = "1.1"
)

var (
	// PEP 508's project names.
	pypiName     = regexp.MustCompile(`(?i)^([a-z0-9]|[a-z0-9][a-z0-9._-]*[a-z0-9])$`)
	pypiNameRuns = regexp.MustCompile(`[-_.]+`)
	// A wheel's name: {dist}-{version}(-{build})?-{python}-{abi}-{platform}.whl.
	pypiWheel = regexp.MustCompile(`^([^-]+)-([^-]+)(?:-\d[^-]*)?-[^-]+-[^-]+-[^-]+\.whl$`)
	// The form's fields that may come more than once.
	pypiLists = []string{"classifiers", "platform", "supported_platform", "requires_dist", "provides_dist", "obsoletes_dist", "requires_external",
		"project_urls", "provides_extras", "dynamic", "license_file", "requires", "provides", "obsoletes"}
	// What the form has that isn't the version's metadata.
	pypiNotMetadata = []string{":action", "protocol_version", "content", "md5_digest", "sha256_digest", "blake2_256_digest", "comment",
		"gpg_signature", "attestations", "filetype", "pyversion"}
	errPypiNoProject = npmErr(http.StatusNotFound, "No such project.")
)

// pypiNormalize is name as PEP 503 normalizes it.
func pypiNormalize(name string) string {
	return pypiNameRuns.ReplaceAllString(strings.ToLower(name), "-")
}

type pypiRequest struct {
	s    *Server
	w    http.ResponseWriter
	r    *http.Request
	org  string
	p    *Principal
	cred *Credential
}

func (s *Server) servePypi(w http.ResponseWriter, r *http.Request, org, rest string) {
	q := &pypiRequest{s: s, w: w, r: r, org: org}
	if err := q.serve(rest); err != nil {
		q.fail(err)
	}
}

func (q *pypiRequest) fail(err error) {
	var e *npmError
	var p *Problem
	switch {
	case errors.As(err, &e):
	case errors.As(err, &p) && p.Status < 500:
		e = &npmError{status: p.Status, msg: p.Detail}
	default:
		if q.r.Context().Err() == nil {
			slog.ErrorContext(q.r.Context(), "pypi", "method", q.r.Method, "path", q.r.URL.Path, "err", err)
		}
		e = &npmError{status: http.StatusInternalServerError, msg: "Something went wrong."}
	}
	if e.status == http.StatusUnauthorized {
		q.w.Header().Set("WWW-Authenticate", `Basic realm="hagane"`)
	}
	h := q.w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	q.w.WriteHeader(e.status)
	_, _ = io.WriteString(q.w, e.msg+"\n")
}

func (q *pypiRequest) serve(rest string) error {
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
			return npmErr(http.StatusUnauthorized, "That isn't a Hagane API token, or it has expired. Sign in as __token__ with a token as the password.")
		}
	}
	segs := strings.Split(rest, "/")
	for i, s := range segs {
		u, err := url.PathUnescape(s)
		if err != nil {
			return errPypiNoProject
		}
		segs[i] = u
	}
	switch {
	case (rest == "" || rest == "legacy/" || rest == "legacy") && q.r.Method == http.MethodPost:
		return q.upload()
	case rest == "" && read:
		http.Redirect(q.w, q.r, PackagesPrefix+url.PathEscape(q.org)+"/pypi/simple/", http.StatusFound)
		return nil
	case segs[0] == "simple" && len(segs) == 1 && read:
		http.Redirect(q.w, q.r, q.r.URL.Path+"/", http.StatusMovedPermanently)
		return nil
	case segs[0] == "simple" && len(segs) == 2 && segs[1] == "" && read:
		return q.projects()
	case segs[0] == "simple" && (len(segs) == 2 || len(segs) == 3 && segs[2] == "") && read:
		if norm := pypiNormalize(segs[1]); norm != segs[1] || len(segs) == 2 {
			// PEP 503: a name that isn't normalized redirects to the one that is.
			http.Redirect(q.w, q.r, PackagesPrefix+url.PathEscape(q.org)+"/pypi/simple/"+url.PathEscape(norm)+"/", http.StatusMovedPermanently)
			return nil
		}
		return q.project(segs[1])
	case segs[0] == "files" && len(segs) == 3 && read:
		return q.file(segs[1], segs[2])
	case segs[0] == "simple" || segs[0] == "files" || rest == "":
		return npmErr(http.StatusMethodNotAllowed, "The index doesn't do that.")
	}
	return npmErr(http.StatusNotFound, "There's nothing there.")
}

func (q *pypiRequest) tx(f func(ctx context.Context, qs *db.Queries) error) error {
	return q.s.callerTx(q.r, q.p, q.cred, f)
}

func (q *pypiRequest) orgID(ctx context.Context, qs *db.Queries) (uuid.UUID, error) {
	o, err := qs.AuthorizeOrg(ctx, q.org)
	if store.NotFound(err) {
		return uuid.Nil, npmErr(http.StatusNotFound, "No such organization.")
	}
	return o.OrgID, err
}

type pypiProject struct {
	id      uuid.UUID
	updated time.Time
	repo    *repoRow
	name    string // normalized
}

// find is the project of the normalized name, once the caller may do
// perm on its repo: errPypiNoProject for one that isn't here, or that the
// caller mayn't know of.
func (q *pypiRequest) find(ctx context.Context, qs *db.Queries, name, perm string) (context.Context, pypiProject, error) {
	oid, err := q.orgID(ctx, qs)
	if err != nil {
		return ctx, pypiProject{}, err
	}
	loc, err := qs.PkgLocate(ctx, db.PkgLocateParams{Org: oid, Format: pkgPypi, Name: name})
	if store.NotFound(err) {
		return ctx, pypiProject{}, errPypiNoProject
	}
	if err != nil {
		return ctx, pypiProject{}, err
	}
	ctx, repo, err := pkgRepo(ctx, qs, q.p, loc.RepoID, "", "", perm, errPypiNoProject, npmErr)
	if err != nil {
		return ctx, pypiProject{}, err
	}
	return ctx, pypiProject{id: loc.ID, updated: loc.UpdatedAt, repo: repo, name: name}, nil
}

// --- the simple index ---

// pypiFormat is what the client asked for by Accept: the JSON (PEP 691),
// or HTML, as the type to answer with.
func pypiFormat(accept string) string {
	best, bestQ := "text/html", -1.0
	for _, part := range strings.Split(accept, ",") {
		mt, params, _ := strings.Cut(part, ";")
		mt = strings.ToLower(strings.TrimSpace(mt))
		qv := 1.0
		for _, p := range strings.Split(params, ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.TrimSpace(k) == "q" {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					qv = f
				}
			}
		}
		var kind string
		switch mt {
		case pypiJSON, pypiHTML, "text/html":
			kind = mt
		case "*/*", "text/*", "application/*":
			kind = "text/html"
		default:
			continue
		}
		if qv > bestQ && qv > 0 {
			best, bestQ = kind, qv
		}
	}
	return best
}

// page answers with the index's document: v as JSON, or the HTML.
func (q *pypiRequest) page(etag string, v any, htmlDoc func() string) error {
	h := q.w.Header()
	h.Set("Vary", "Accept, Authorization")
	h.Set("Cache-Control", "no-cache")
	format := pypiFormat(q.r.Header.Get("Accept"))
	if etag != "" {
		etag = `"` + etag + "-" + strings.TrimPrefix(format, "application/vnd.pypi.simple.") + `"`
		h.Set("ETag", etag)
		if etagMatches(q.r.Header.Get("If-None-Match"), etag) {
			q.w.WriteHeader(http.StatusNotModified)
			return nil
		}
	}
	if format == pypiJSON {
		h.Set("Content-Type", pypiJSON)
		q.w.WriteHeader(http.StatusOK)
		return json.NewEncoder(q.w).Encode(v)
	}
	h.Set("Content-Type", format+"; charset=utf-8")
	q.w.WriteHeader(http.StatusOK)
	_, err := io.WriteString(q.w, htmlDoc())
	return err
}

// projects is the index's root: the org's projects the caller may read.
func (q *pypiRequest) projects() error {
	var names []string
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		oid, err := q.orgID(ctx, qs)
		if err != nil {
			return err
		}
		for off := 0; ; off += 1000 {
			rows, err := qs.PkgList(ctx, db.PkgListParams{Org: &oid, Format: pkgPypi, Lim: 1000, Off: int32(off)})
			if err != nil {
				return err
			}
			for _, r := range rows {
				names = append(names, r.Name)
			}
			if len(rows) < 1000 {
				return nil
			}
		}
	})
	if err != nil {
		return err
	}
	sort.Strings(names)
	list := []map[string]string{}
	for _, n := range names {
		list = append(list, map[string]string{"name": n})
	}
	return q.page("", map[string]any{"meta": map[string]string{"api-version": pypiAPIVersion}, "projects": list}, func() string {
		var b strings.Builder
		b.WriteString("<!DOCTYPE html>\n<html><head><meta name=\"pypi:repository-version\" content=\"" + pypiAPIVersion + "\"><title>Simple index</title></head><body>\n")
		for _, n := range names {
			fmt.Fprintf(&b, "<a href=\"%s/\">%s</a><br>\n", html.EscapeString(url.PathEscape(n)), html.EscapeString(n))
		}
		b.WriteString("</body></html>\n")
		return b.String()
	})
}

// pypiIndexFile is a file as the index lists it.
type pypiIndexFile struct {
	version  string
	file     pkgFileInfo
	requires string
	metadata string // the sha256 of its core metadata; "" for none
	yanked   bool
	reason   string
}

// project is a project's page of the index: its released versions' files.
func (q *pypiRequest) project(name string) error {
	var files []pypiIndexFile
	var versions []string
	var etag string
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, name, packagesRead)
		if err != nil {
			return err
		}
		etag = pkg.id.String() + "-" + strconv.FormatInt(pkg.updated.UnixNano(), 36)
		rows, err := qs.PkgVersions(ctx, db.PkgVersionsParams{ID: pkg.id, Lim: maxPypiVersions})
		if err != nil {
			return err
		}
		for _, v := range rows {
			var m struct {
				RequiresPython string `json:"requires_python"`
			}
			_ = json.Unmarshal(v.Metadata, &m)
			versions = append(versions, v.Version)
			all := pkgFiles(v.Files)
			meta := map[string]string{}
			for _, f := range all {
				if base, ok := strings.CutSuffix(f.Filename, ".metadata"); ok {
					meta[base] = f.Sha256
				}
			}
			for _, f := range all {
				if strings.HasSuffix(f.Filename, ".metadata") {
					continue
				}
				files = append(files, pypiIndexFile{version: v.Version, file: f, requires: m.RequiresPython, metadata: meta[f.Filename],
					yanked: v.IsDeprecated, reason: v.Deprecated})
			}
		}
		return nil
	})
	if errors.Is(err, errPypiNoProject) {
		return q.upstreamProject(name)
	}
	if err != nil {
		return err
	}
	listed := make([]pypiListed, 0, len(files))
	for _, f := range files {
		l := pypiListed{version: f.version, filename: f.file.Filename, sha256: f.file.Sha256, size: f.file.Size, requires: f.requires,
			metadata: f.metadata, yanked: f.yanked, reason: f.reason}
		if t, err := time.Parse(time.RFC3339Nano, f.file.CreatedAt); err == nil {
			l.uploaded = t.UTC().Format("2006-01-02T15:04:05.000000Z")
		}
		listed = append(listed, l)
	}
	return q.projectPage(name, etag, listed, versions)
}

// pypiListed is a file as a project's page lists it: the org's own, or an
// upstream's.
type pypiListed struct {
	version, filename, sha256 string
	size                      int64 // -1 when it isn't known
	uploaded                  string
	requires                  string
	metadata                  string // the sha256 of its core metadata; "" for none
	yanked                    bool
	reason                    string
}

// projectPage answers with a project's page of files, which link to
// files/{name}/{filename} here.
func (q *pypiRequest) projectPage(name, etag string, files []pypiListed, versions []string) error {
	sort.SliceStable(files, func(i, j int) bool {
		if c := comparePyVersions(files[i].version, files[j].version); c != 0 {
			return c < 0
		}
		return files[i].filename < files[j].filename
	})
	slices.SortFunc(versions, comparePyVersions)
	// Relative to the project's page, so they work at whatever address
	// the index was reached by.
	link := func(f pypiListed) string {
		return "../../files/" + url.PathEscape(name) + "/" + url.PathEscape(f.filename)
	}
	out := []map[string]any{}
	for _, f := range files {
		j := map[string]any{"filename": f.filename, "url": link(f), "hashes": map[string]string{"sha256": f.sha256}, "yanked": false}
		if f.size >= 0 {
			j["size"] = f.size
		}
		if f.uploaded != "" {
			j["upload-time"] = f.uploaded
		}
		if f.requires != "" {
			j["requires-python"] = f.requires
		}
		if f.metadata != "" {
			j["core-metadata"] = map[string]string{"sha256": f.metadata}
			j["dist-info-metadata"] = j["core-metadata"]
		} else {
			j["core-metadata"], j["dist-info-metadata"] = false, false
		}
		if f.yanked {
			j["yanked"] = true
			if f.reason != "" {
				j["yanked"] = f.reason
			}
		}
		out = append(out, j)
	}
	if versions == nil {
		versions = []string{}
	}
	doc := map[string]any{"meta": map[string]string{"api-version": pypiAPIVersion}, "name": name, "files": out, "versions": versions}
	return q.page(etag, doc, func() string {
		var b strings.Builder
		n := html.EscapeString(name)
		b.WriteString("<!DOCTYPE html>\n<html><head><meta name=\"pypi:repository-version\" content=\"" + pypiAPIVersion + "\"><title>Links for " + n + "</title></head><body>\n")
		b.WriteString("<h1>Links for " + n + "</h1>\n")
		for _, f := range files {
			b.WriteString(`<a href="` + html.EscapeString(link(f)+"#sha256="+f.sha256) + `"`)
			if f.requires != "" {
				b.WriteString(` data-requires-python="` + html.EscapeString(f.requires) + `"`)
			}
			if f.metadata != "" {
				b.WriteString(` data-dist-info-metadata="sha256=` + f.metadata + `" data-core-metadata="sha256=` + f.metadata + `"`)
			}
			if f.yanked {
				b.WriteString(` data-yanked="` + html.EscapeString(f.reason) + `"`)
			}
			b.WriteString(">" + html.EscapeString(f.filename) + "</a><br>\n")
		}
		b.WriteString("</body></html>\n")
		return b.String()
	})
}

// file is a file of a project, a staged version's too, or a wheel's core
// metadata (PEP 658: the wheel's URL with .metadata).
func (q *pypiRequest) file(name, filename string) error {
	if pypiNormalize(name) != name {
		return errPypiNoProject
	}
	var row db.PkgFileRow
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, name, packagesRead)
		if err != nil {
			return err
		}
		row, err = qs.PkgFile(ctx, db.PkgFileParams{ID: pkg.id, Filename: filename})
		if store.NotFound(err) {
			return npmErr(http.StatusNotFound, "No such file.")
		}
		if err != nil {
			return err
		}
		if q.r.Method == http.MethodGet && !strings.HasSuffix(filename, ".metadata") {
			q.s.signal(ctx, q.r, signals.RegistryPull, pkg.repo, map[string]any{"format": pkgPypi, "name": name, "version": row.Version, "sha256": row.Sha256})
		}
		return nil
	})
	if errors.Is(err, errPypiNoProject) {
		return q.upstreamFile(name, filename)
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
	h.Set("Content-Type", row.ContentType)
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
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
		slog.ErrorContext(q.r.Context(), "pypi: a file's blob is gone", "key", row.BlobKey, "project", name)
		return npmErr(http.StatusNotFound, "No such file.")
	}
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	_, err = io.Copy(q.w, body)
	return err
}

// --- uploading ---

// pypiForm is an upload's fields, and its file spooled.
type pypiForm struct {
	fields map[string][]string
	file   *pkgFile
}

func (f pypiForm) get(k string) string {
	if v := f.fields[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// readForm reads twine's multipart form, the file to disk as it comes.
func (q *pypiRequest) readForm() (pypiForm, error) {
	form := pypiForm{fields: map[string][]string{}}
	mt, _, _ := mime.ParseMediaType(q.r.Header.Get("Content-Type"))
	if mt != "multipart/form-data" {
		return form, npmErr(http.StatusBadRequest, "An upload is a multipart/form-data form, as twine sends it.")
	}
	q.r.Body = http.MaxBytesReader(q.w, q.r.Body, maxPypiFile+maxPypiFields+1<<20)
	parts, err := q.r.MultipartReader()
	if err != nil {
		return form, npmErr(http.StatusBadRequest, "The form isn't readable.")
	}
	left := int64(maxPypiFields)
	for {
		p, err := parts.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			form.file.drop()
			return form, npmErr(http.StatusBadRequest, "The form didn't arrive whole.")
		}
		if p.FormName() == "content" {
			if form.file != nil {
				form.file.drop()
				return form, npmErr(http.StatusBadRequest, "An upload has one file.")
			}
			f, ok, err := pkgSpool(p, maxPypiFile)
			if err != nil {
				return form, npmErr(http.StatusBadRequest, "The file didn't arrive whole.")
			}
			if !ok {
				return form, npmErr(http.StatusRequestEntityTooLarge, fmt.Sprintf("A file is at most %d MiB.", maxPypiFile>>20))
			}
			f.name = p.FileName()
			form.file = f
			continue
		}
		b, err := io.ReadAll(io.LimitReader(p, left+1))
		if err != nil {
			form.file.drop()
			return form, npmErr(http.StatusBadRequest, "The form didn't arrive whole.")
		}
		if left -= int64(len(b)); left < 0 {
			form.file.drop()
			return form, npmErr(http.StatusRequestEntityTooLarge, "The form's fields are at most 8 MiB.")
		}
		form.fields[p.FormName()] = append(form.fields[p.FormName()], string(b))
	}
	if form.file == nil {
		return form, npmErr(http.StatusBadRequest, "The upload has no file (content).")
	}
	return form, nil
}

// pypiFileParts is the project name and version a distribution's
// filename has, and its kind; ok is false for a name that's neither a
// wheel nor an sdist.
func pypiFileParts(filename string) (name, version, kind string, ok bool) {
	if m := pypiWheel.FindStringSubmatch(filename); m != nil {
		return m[1], m[2], "bdist_wheel", true
	}
	for _, ext := range []string{".tar.gz", ".zip"} {
		if base, found := strings.CutSuffix(filename, ext); found {
			i := strings.LastIndex(base, "-")
			if i <= 0 || i == len(base)-1 {
				return "", "", "", false
			}
			return base[:i], base[i+1:], "sdist", true
		}
	}
	return "", "", "", false
}

// wheelMetadata is a wheel's .dist-info/METADATA, once it's of the project
// and version.
func wheelMetadata(path, name, version string) ([]byte, error) {
	bad := func(why string) error { return npmErr(http.StatusBadRequest, "The wheel "+why) }
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, bad("isn't a zip file.")
	}
	defer func() { _ = zr.Close() }()
	var found *zip.File
	for _, f := range zr.File {
		dir, file, ok := strings.Cut(f.Name, "/")
		if !ok || file != "METADATA" || !strings.HasSuffix(dir, ".dist-info") {
			continue
		}
		if found != nil {
			return nil, bad("has more than one .dist-info directory.")
		}
		found = f
	}
	if found == nil {
		return nil, bad("has no .dist-info/METADATA.")
	}
	dist := strings.TrimSuffix(strings.SplitN(found.Name, "/", 2)[0], ".dist-info")
	i := strings.LastIndex(dist, "-")
	if i <= 0 || pypiNormalize(dist[:i]) != name || normalizePyVersion(dist[i+1:]) != version {
		return nil, bad("'s .dist-info is another project's or version's.")
	}
	if found.UncompressedSize64 > maxPypiMetadata {
		return nil, bad("'s METADATA is too large.")
	}
	rc, err := found.Open()
	if err != nil {
		return nil, bad("'s METADATA isn't readable.")
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, maxPypiMetadata+1))
	if err != nil || len(b) > maxPypiMetadata {
		return nil, bad("'s METADATA isn't readable.")
	}
	hdr, err := textproto.NewReader(bufio.NewReader(bytes.NewReader(b))).ReadMIMEHeader()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, bad("'s METADATA isn't readable.")
	}
	if pypiNormalize(hdr.Get("Name")) != name || normalizePyVersion(hdr.Get("Version")) != version {
		return nil, npmErr(http.StatusBadRequest, fmt.Sprintf("The wheel's METADATA is %s %s, not the upload's.", hdr.Get("Name"), hdr.Get("Version")))
	}
	return b, nil
}

// pypiRepoURLs are the metadata's addresses that may name the project's
// repo, in the order they're tried: Project-URL's Source, Repository and Homepage, then
// Home-page.
func pypiRepoURLs(form map[string][]string) []string {
	byLabel := map[string]string{}
	for _, pu := range form["project_urls"] {
		label, u, ok := strings.Cut(pu, ",")
		if !ok {
			continue
		}
		// PEP 753's normalized labels: lower case, no punctuation or space.
		l := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, strings.ToLower(label))
		if _, ok := byLabel[l]; !ok {
			byLabel[l] = strings.TrimSpace(u)
		}
	}
	var out []string
	for _, l := range []string{"source", "sourcecode", "repository", "homepage"} {
		if u := byLabel[l]; u != "" {
			out = append(out, u)
		}
	}
	if v := form["home_page"]; len(v) > 0 && v[0] != "" {
		out = append(out, v[0])
	}
	return out
}

// upload is twine's upload of one file: an sdist or a wheel, which joins
// its version, made by the first file of it.
func (q *pypiRequest) upload() error {
	if q.p == nil {
		return npmErr(http.StatusUnauthorized, "Sign in as __token__, with a Hagane API token that has packages:write as the password.")
	}
	form, err := q.readForm()
	if err != nil {
		return err
	}
	f := form.file
	defer f.drop()
	if a := form.get(":action"); a != "file_upload" {
		return npmErr(http.StatusBadRequest, "This index takes only :action=file_upload.")
	}
	given := form.get("name")
	if !pypiName.MatchString(given) || len(given) > 200 {
		return npmErr(http.StatusBadRequest, "The name must be a valid project name (PEP 508): letters, digits, and . _ - between them.")
	}
	name := pypiNormalize(given)
	version := normalizePyVersion(form.get("version"))
	if version == "" {
		return npmErr(http.StatusBadRequest, "The version must be PEP 440's, without a local part (+...).")
	}
	fileName, fileVersion, kind, ok := pypiFileParts(f.name)
	if !ok || len(f.name) > 240 || strings.ContainsAny(f.name, "/\\ \t\r\n") {
		return npmErr(http.StatusBadRequest, "The file must be a wheel (.whl) or an sdist (.tar.gz, .zip), named as PEP 427 and PEP 625 say.")
	}
	if ft := form.get("filetype"); ft != "" && ft != kind {
		return npmErr(http.StatusBadRequest, fmt.Sprintf("The file is a %s, not the form's %s.", kind, ft))
	}
	if pypiNormalize(fileName) != name || normalizePyVersion(fileVersion) != version {
		return npmErr(http.StatusBadRequest, fmt.Sprintf("The file %s isn't %s %s.", f.name, given, version))
	}
	// The client's digests must be the bytes'.
	sum := strings.ToLower(form.get("sha256_digest"))
	if sum == "" {
		return npmErr(http.StatusBadRequest, "Send the file's sha256_digest.")
	}
	if subtle.ConstantTimeCompare([]byte(sum), []byte(f.sha256)) != 1 {
		return npmErr(http.StatusBadRequest, "The file's sha256 isn't the sha256_digest the form says.")
	}
	if md5 := form.get("md5_digest"); md5 != "" && !strings.EqualFold(md5, f.md5) {
		return npmErr(http.StatusBadRequest, "The file's md5 isn't the md5_digest the form says.")
	}
	if b2 := form.get("blake2_256_digest"); b2 != "" {
		got, err := blake2File(f.path)
		if err != nil {
			return err
		}
		if !strings.EqualFold(b2, got) {
			return npmErr(http.StatusBadRequest, "The file's blake2_256 isn't the blake2_256_digest the form says.")
		}
	}
	f.contentType = "application/octet-stream"
	files := []*pkgFile{f}
	if kind == "bdist_wheel" {
		meta, err := wheelMetadata(f.path, name, version)
		if err != nil {
			return err
		}
		mf, _, err := pkgSpool(bytes.NewReader(meta), maxPypiMetadata)
		if err != nil {
			return err
		}
		defer mf.drop()
		mf.name, mf.contentType = f.name+".metadata", "text/plain; charset=utf-8"
		files = append(files, mf)
	}

	// The version's metadata, from the form: what the first file of it says.
	meta := map[string]any{}
	for k, vs := range form.fields {
		if slices.Contains(pypiNotMetadata, k) || strings.HasPrefix(k, ":") {
			continue
		}
		if slices.Contains(pypiLists, k) {
			var l []string
			for _, v := range vs {
				if v != "" {
					l = append(l, v)
				}
			}
			if len(l) > 0 {
				meta[k] = l
			}
		} else if vs[0] != "" {
			meta[k] = vs[0]
		}
	}
	meta["name"], meta["version"] = given, version
	// description is Hagane's one-line summary everywhere; the long one
	// is the readme.
	if d, ok := meta["description"]; ok {
		meta["readme"] = d
	}
	delete(meta, "description")
	if s, ok := meta["summary"]; ok {
		meta["description"] = s
	}
	metadata, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	in := pkgPublish{format: pkgPypi, name: name, version: version, metadata: metadata, files: files, display: name,
		operationName: "pypiUpload", extra: map[string]any{"filetype": kind}}

	var repoID string
	err = q.tx(func(ctx context.Context, qs *db.Queries) error {
		oid, err := q.orgID(ctx, qs)
		if err != nil {
			return err
		}
		loc, err := qs.PkgLocate(ctx, db.PkgLocateParams{Org: oid, Format: pkgPypi, Name: name})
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
				for _, u := range pypiRepoURLs(form.fields) {
					if o, r := q.s.repoNamed(u); r != "" && strings.EqualFold(o, q.org) {
						owner, repo = o, r
						break
					}
				}
				if repo == "" {
					return npmErr(http.StatusBadRequest, fmt.Sprintf("Say which repository of %s the project is from: set a Project-URL named Source to %s/%s/REPO "+
						"([project.urls] Source in pyproject.toml). Its permissions and visibility will be the project's.", q.org, q.s.baseURL, q.org))
				}
			}
		}
		hidden := npmErr(http.StatusNotFound, "No such repository: the project's Source URL must name one of this organization's.")
		if err == nil && loc.ID != uuid.Nil {
			hidden = npmErr(http.StatusForbidden, "The organization has a project of this name, in a repository you may not upload to.")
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
	unstore := func() {
		for _, x := range files {
			q.s.pkgUnstore(q.r.Context(), x)
		}
	}
	for _, x := range files {
		if err := q.s.pkgStore(q.r.Context(), pkgPypi, repoID, x); err != nil {
			unstore()
			return err
		}
	}
	var row db.PkgPublishRow
	err = q.tx(func(ctx context.Context, qs *db.Queries) error {
		rid := uuid.MustParse(repoID)
		ctx, repo, err := pkgRepo(ctx, qs, q.p, rid, "", "", packagesWrite, errPypiNoProject, npmErr)
		if err != nil {
			return err
		}
		in.repo = rid
		if row, err = q.s.publishPackage(ctx, qs, repo, in); err != nil {
			return pkgError(err)
		}
		switch row.Refused {
		case "":
		case "linked":
			return npmErr(http.StatusForbidden, "The organization has a project of this name, in another repository.")
		case "file":
			return npmErr(http.StatusConflict, fmt.Sprintf("File already exists: %s. A file can't be replaced; upload a new version.", f.name))
		case "retired", "exists":
			return npmErr(http.StatusBadRequest, fmt.Sprintf("This filename has already been used: %s was deleted, and can't be uploaded again. Upload a new version.", f.name))
		case "quota":
			return npmErr(http.StatusForbidden, "The repository's packages have used up its quota.")
		case "agent":
			return npmErr(http.StatusForbidden, "An agent can't add files to a released version.")
		default:
			return fmt.Errorf("pypi: upload refused: %s", row.Refused)
		}
		return q.s.writeEvents(ctx, stateFrom(ctx).events)
	})
	if err != nil {
		unstore()
		return err
	}
	q.w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	q.w.WriteHeader(http.StatusOK)
	if row.Staged {
		_, _ = io.WriteString(q.w, "Staged: an agent's version is listed once a person releases it (releaseLibraryVersion).\n")
		return nil
	}
	_, _ = io.WriteString(q.w, "OK\n")
	return nil
}

// blake2File is the blake2b-256 of the file at path, in hex.
func blake2File(path string) (string, error) {
	fh, err := os.Open(path) // #nosec G304 -- path is a pkgSpool temporary file (blake2File's one caller)
	if err != nil {
		return "", err
	}
	defer func() { _ = fh.Close() }()
	h, _ := blake2b.New256(nil)
	if _, err := io.Copy(h, fh); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// pypiClaims adds what a version's metadata says of its source and
// licence to claims, as the API shows them.
func pypiClaims(m map[string]any, claims map[string]string) {
	fields := map[string][]string{}
	if l, ok := m["project_urls"].([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok {
				fields["project_urls"] = append(fields["project_urls"], s)
			}
		}
	}
	if h, ok := m["home_page"].(string); ok {
		fields["home_page"] = []string{h}
	}
	if us := pypiRepoURLs(fields); len(us) > 0 {
		claims["repository"] = us[0]
	}
	for _, k := range []string{"license_expression", "requires_python"} {
		if s, ok := m[k].(string); ok {
			claims[k] = s
		}
	}
}
