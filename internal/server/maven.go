package server

import (
	"context"
	"crypto/md5"  //nolint:gosec // Maven's .md5, checked, never trusted
	"crypto/sha1" //nolint:gosec // Maven's .sha1, checked, never trusted
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Maven's repository (docs/design/packages.md §4), at PackagesPrefix +
// {org}/maven/, in Maven 2's layout: group/as/dirs/artifact/version/file.
// A package is groupId:artifactId. Maven and Gradle deploy a version a file
// at a time with PUTs; the POM makes the version, so files that come
// before it wait for it (pkg_pending). Checksum files are checked against
// the bytes, and maven-metadata.xml is Hagane's own, built from Postgres.

const (
	pkgMaven = "maven"

	maxMavenFile    = 1 << 30 // a jar, POM or anything else of a version
	maxMavenPOM     = 4 << 20
	maxMavenSmall   = 1 << 20 // a checksum or a client's maven-metadata.xml
	mavenPendingCap = 2 << 30 // one caller's files waiting for their POMs
	mavenMetadata   = "maven-metadata.xml"
	mavenVersions   = 10000 // in an artifact's maven-metadata.xml

	// DefaultMavenSnapshotBuilds is how many builds of a SNAPSHOT are kept.
	DefaultMavenSnapshotBuilds = 10
)

var (
	mavenGroupPart = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	mavenArtifact  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	mavenVersionRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]*$`)
	// A SNAPSHOT build's: 20261227.101010-3.
	mavenStamp = regexp.MustCompile(`^(\d{8}\.\d{6})-([1-9]\d{0,8})`)
	// Checksum files, by suffix.
	mavenSums = []string{"sha1", "md5", "sha256", "sha512"}

	errMavenMissing = npmErr(http.StatusNotFound, "Not found.")
	errMavenSignIn  = npmErr(http.StatusUnauthorized, "Sign in with a Hagane API token as the password, in settings.xml's <server> or Gradle's credentials.")
)

// mavenRequest is a request to an org's Maven repository.
type mavenRequest struct {
	s    *Server
	w    http.ResponseWriter
	r    *http.Request
	org  string
	p    *Principal
	cred *Credential
}

func (s *Server) serveMaven(w http.ResponseWriter, r *http.Request, org, rest string) {
	q := &mavenRequest{s: s, w: w, r: r, org: org}
	if err := q.serve(rest); err != nil {
		q.fail(err)
	}
}

// fail answers err as plain text, which Maven shows. A miss is a 401 to
// someone not signed in: Maven sends its credentials only when asked, and
// the answer is the same whether or not the package exists.
func (q *mavenRequest) fail(err error) {
	var e *npmError
	var p *Problem
	switch {
	case errors.Is(err, errMavenMissing) && q.p == nil:
		e = errMavenSignIn.(*npmError)
	case errors.As(err, &e):
	case errors.As(err, &p) && p.Status < 500:
		e = &npmError{status: p.Status, msg: p.Detail}
	default:
		if q.r.Context().Err() == nil {
			slog.ErrorContext(q.r.Context(), "maven", "method", q.r.Method, "path", q.r.URL.Path, "err", err)
		}
		e = &npmError{status: http.StatusInternalServerError, msg: "Something went wrong."}
	}
	if e.status == http.StatusUnauthorized {
		q.w.Header().Set("WWW-Authenticate", `Basic realm="Hagane"`)
	}
	q.text(e.status, e.msg+"\n")
}

func (q *mavenRequest) text(status int, s string) {
	h := q.w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	q.w.WriteHeader(status)
	if q.r.Method != http.MethodHead {
		_, _ = io.WriteString(q.w, s)
	}
}

// mavenCoords is what a path names.
type mavenCoords struct {
	group, artifact string
	version         string // "" for an artifact's maven-metadata.xml
	filename        string // less a checksum's suffix
	sum             string // the checksum asked for: sha1, md5, sha256, sha512; "" for the file
}

func (c mavenCoords) name() string   { return c.group + ":" + c.artifact }
func (c mavenCoords) snapshot() bool { return strings.HasSuffix(c.version, "-SNAPSHOT") }
func (c mavenCoords) metadata() bool { return c.filename == mavenMetadata }
func (c mavenCoords) dir() string {
	return strings.ReplaceAll(c.group, ".", "/") + "/" + c.artifact + "/"
}
func (c mavenCoords) withFile(f string) mavenCoords { c.filename, c.sum = f, ""; return c }

// parseMavenPath is the coordinates of a path below the repository.
func parseMavenPath(segs []string) (mavenCoords, bool) {
	var c mavenCoords
	n := len(segs)
	if n < 3 {
		return c, false
	}
	c.filename = segs[n-1]
	for _, s := range mavenSums {
		if base, ok := strings.CutSuffix(c.filename, "."+s); ok {
			c.filename, c.sum = base, s
			break
		}
	}
	var group []string
	switch {
	case c.filename == mavenMetadata && n >= 4 && strings.HasSuffix(segs[n-2], "-SNAPSHOT"):
		group, c.artifact, c.version = segs[:n-3], segs[n-3], segs[n-2]
	case c.filename == mavenMetadata:
		group, c.artifact = segs[:n-2], segs[n-2]
	case n >= 4:
		group, c.artifact, c.version = segs[:n-3], segs[n-3], segs[n-2]
	default:
		return c, false
	}
	for _, g := range group {
		if !mavenGroupPart.MatchString(g) {
			return c, false
		}
	}
	c.group = strings.Join(group, ".")
	if !mavenArtifact.MatchString(c.artifact) || len(c.name()) > 300 ||
		c.version != "" && (!mavenVersionRe.MatchString(c.version) || len(c.version) > 128 || strings.Contains(c.version, "..")) ||
		c.filename == "" || len(c.filename) > 255 {
		return c, false
	}
	return c, true
}

// mavenFile is a file's place in its version.
type mavenFile struct {
	// build is the version as its filename has it: the version, or a
	// SNAPSHOT's timestamped build (1.0-20261227.101010-3).
	build      string
	stamp      string // a SNAPSHOT build's timestamp; "" for a release, or a SNAPSHOT's plain name
	number     int    // its build number
	classifier string
	ext        string // jar, pom, jar.asc, …
}

// parseMavenFile is c's file's place, as Maven names it:
// artifactId-version[-classifier].extension.
func parseMavenFile(c mavenCoords) (mavenFile, bool) {
	var mf mavenFile
	rest, ok := strings.CutPrefix(c.filename, c.artifact+"-")
	if !ok || c.version == "" {
		return mf, false
	}
	var tail string
	if c.snapshot() {
		base := strings.TrimSuffix(c.version, "SNAPSHOT")
		after, ok := strings.CutPrefix(rest, base)
		if !ok {
			return mf, false
		}
		if t, ok := strings.CutPrefix(after, "SNAPSHOT"); ok {
			mf.build, tail = c.version, t
		} else if m := mavenStamp.FindStringSubmatch(after); m != nil {
			mf.build, mf.stamp, tail = base+m[0], m[1], after[len(m[0]):]
			mf.number, _ = strconv.Atoi(m[2])
		} else {
			return mf, false
		}
	} else {
		t, ok := strings.CutPrefix(rest, c.version)
		if !ok {
			return mf, false
		}
		mf.build, tail = c.version, t
	}
	switch {
	case strings.HasPrefix(tail, "."):
		mf.ext = tail[1:]
	case strings.HasPrefix(tail, "-"):
		mf.classifier, mf.ext, ok = strings.Cut(tail[1:], ".")
		if !ok || mf.classifier == "" {
			return mf, false
		}
	default:
		return mf, false
	}
	// An extension starting with a digit is another version's file
	// (widgets-1.0.1.jar isn't 1.0's).
	if mf.ext == "" || mf.ext[0] >= '0' && mf.ext[0] <= '9' || strings.Contains(mf.ext, "..") || strings.HasSuffix(mf.ext, ".") {
		return mf, false
	}
	return mf, true
}

func (mf mavenFile) pom() bool { return mf.ext == "pom" && mf.classifier == "" }

// pomName is the POM of the file's build, which makes it part of the
// version.
func (mf mavenFile) pomName(artifact string) string { return artifact + "-" + mf.build + ".pom" }

func mavenType(ext string) string {
	switch {
	case strings.HasSuffix(ext, ".asc"):
		return "application/pgp-signature"
	case ext == "pom" || ext == "xml":
		return "application/xml"
	case ext == "module" || ext == "json":
		return "application/json"
	case ext == "jar" || ext == "war" || ext == "ear" || ext == "aar":
		return "application/java-archive"
	}
	return "application/octet-stream"
}

func (q *mavenRequest) serve(rest string) error {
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
			return npmErr(http.StatusUnauthorized, "That isn't a Hagane API token, or it has expired. Use one as the password, with any username.")
		}
	}
	segs := strings.Split(rest, "/")
	for i, s := range segs {
		u, err := url.PathUnescape(s)
		if err != nil || u == "" || u == "." || u == ".." || strings.ContainsAny(u, "/\\") {
			return npmErr(http.StatusNotFound, "Not found.")
		}
		segs[i] = u
	}
	c, ok := parseMavenPath(segs)
	if !ok {
		return npmErr(http.StatusNotFound, "Not found: the path isn't Maven's layout, group/as/dirs/artifact/version/file.")
	}
	switch {
	case read && c.metadata():
		return q.getMetadata(c)
	case read:
		return q.getFile(c)
	case q.r.Method != http.MethodPut:
		return npmErr(http.StatusMethodNotAllowed, "The repository takes GET, HEAD and PUT.")
	case q.p == nil:
		return errMavenSignIn
	case c.metadata():
		return q.putMetadata(c)
	case c.sum != "":
		return q.putSum(c)
	}
	return q.deploy(c)
}

func (q *mavenRequest) tx(f func(ctx context.Context, qs *db.Queries) error) error {
	return q.s.callerTx(q.r, q.p, q.cred, f)
}

func (q *mavenRequest) orgID(ctx context.Context, qs *db.Queries) (uuid.UUID, error) {
	o, err := qs.AuthorizeOrg(ctx, q.org)
	if store.NotFound(err) {
		return uuid.Nil, errMavenMissing
	}
	return o.OrgID, err
}

// mavenPackage is a package found, with its repo.
type mavenPackage struct {
	id, org uuid.UUID
	updated time.Time
	repo    *repoRow
}

// find is c's package, once the caller may do perm in its repo, in ctx as
// its repo is; errMavenMissing for one that isn't here, or that the caller
// mayn't know of.
func (q *mavenRequest) find(ctx context.Context, qs *db.Queries, c mavenCoords, perm string) (context.Context, mavenPackage, error) {
	oid, err := q.orgID(ctx, qs)
	if err != nil {
		return ctx, mavenPackage{}, err
	}
	loc, err := qs.PkgLocate(ctx, db.PkgLocateParams{Org: oid, Format: pkgMaven, Name: c.name()})
	if store.NotFound(err) {
		return ctx, mavenPackage{}, errMavenMissing
	}
	if err != nil {
		return ctx, mavenPackage{}, err
	}
	ctx, repo, err := pkgRepo(ctx, qs, q.p, loc.RepoID, "", "", perm, errMavenMissing, npmErr)
	if err != nil {
		return ctx, mavenPackage{}, err
	}
	return ctx, mavenPackage{id: loc.ID, org: oid, updated: loc.UpdatedAt, repo: repo}, nil
}

// --- reading ---

// digestOf is a file's checksum of the kind Maven asked for.
func digestOf(f pkgFileInfo, sum string) string {
	switch sum {
	case "sha1":
		return f.Sha1
	case "md5":
		return f.Md5
	case "sha256":
		return f.Sha256
	}
	return f.Sha512
}

func sumOf(b []byte, sum string) string {
	var h hash.Hash
	switch sum {
	case "sha1":
		h = sha1.New() //nolint:gosec // Maven's
	case "md5":
		h = md5.New() //nolint:gosec // Maven's
	case "sha256":
		h = sha256.New()
	default:
		h = sha512.New()
	}
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// version is one of the package's versions, staged ones only with staged.
func mavenVersion(ctx context.Context, qs *db.Queries, id uuid.UUID, version string, staged bool) (db.PkgVersionsRow, bool, error) {
	rows, err := qs.PkgVersions(ctx, db.PkgVersionsParams{ID: id, Version: version, Staged: staged, Lim: 1})
	if err != nil || len(rows) == 0 {
		return db.PkgVersionsRow{}, false, err
	}
	return rows[0], true, nil
}

// newestBuild is, of a SNAPSHOT's files, the newest build's of the
// classifier and extension.
func newestBuild(c mavenCoords, files []pkgFileInfo, classifier, ext string) (pkgFileInfo, bool) {
	var best pkgFileInfo
	var bm mavenFile
	found := false
	for _, f := range files {
		mf, ok := parseMavenFile(c.withFile(f.Filename))
		if !ok || mf.stamp == "" || mf.classifier != classifier || mf.ext != ext {
			continue
		}
		if !found || buildAfter(mf, bm) {
			best, bm, found = f, mf, true
		}
	}
	return best, found
}

func buildAfter(a, b mavenFile) bool {
	if a.number != b.number {
		return a.number > b.number
	}
	return a.stamp > b.stamp
}

func (q *mavenRequest) getFile(c mavenCoords) error {
	mf, ok := parseMavenFile(c)
	if !ok {
		return errMavenMissing
	}
	var row db.PkgFileRow
	var sum string
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, c, packagesRead)
		if err != nil {
			return err
		}
		// A SNAPSHOT's plain name is its newest build's, for clients that
		// don't read its maven-metadata.xml.
		if c.snapshot() && mf.stamp == "" {
			v, ok, err := mavenVersion(ctx, qs, pkg.id, c.version, false)
			if err != nil || !ok {
				return errors.Join(err, errMavenMissing)
			}
			f, ok := newestBuild(c, pkgFiles(v.Files), mf.classifier, mf.ext)
			if !ok {
				return errMavenMissing
			}
			c.filename = f.Filename
		}
		if c.sum != "" {
			v, ok, err := mavenVersion(ctx, qs, pkg.id, c.version, true)
			if err != nil || !ok {
				return errors.Join(err, errMavenMissing)
			}
			for _, f := range pkgFiles(v.Files) {
				if f.Filename == c.filename {
					sum = digestOf(f, c.sum)
					return nil
				}
			}
			return errMavenMissing
		}
		row, err = qs.PkgFile(ctx, db.PkgFileParams{ID: pkg.id, Filename: c.filename})
		if store.NotFound(err) || err == nil && row.Version != c.version {
			return errMavenMissing
		}
		if err != nil {
			return err
		}
		if q.r.Method == http.MethodGet {
			q.s.signal(ctx, q.r, signals.RegistryPull, pkg.repo, map[string]any{"format": pkgMaven, "name": c.name(),
				"version": row.Version, "file": c.filename, "sha256": row.Sha256})
		}
		return nil
	})
	if errors.Is(err, errMavenMissing) && q.s.pkg.upstream != nil {
		return q.upstreamFile(c)
	}
	if err != nil {
		return err
	}
	if sum != "" {
		q.text(http.StatusOK, sum)
		return nil
	}
	if q.s.blobs == nil {
		return npmErr(http.StatusServiceUnavailable, "Packages' files aren't kept on this forge.")
	}
	etag := `"` + row.Sha256 + `"`
	h := q.w.Header()
	h.Set("ETag", etag)
	h.Set("Content-Type", row.ContentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("Content-Disposition", "attachment; filename="+strconv.Quote(c.filename))
	h.Set("X-Checksum-Sha1", row.Sha1)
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
		slog.ErrorContext(q.r.Context(), "maven: a file's blob is gone", "key", row.BlobKey, "package", c.name())
		return errMavenMissing
	}
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	_, err = io.Copy(q.w, body)
	return err
}

// upstreamFile is the seam for the dependency proxy: a file this org
// doesn't have here.
func (q *mavenRequest) upstreamFile(c mavenCoords) error {
	name := c.filename
	if c.sum != "" {
		name += "." + c.sum
	}
	body, err := q.s.pkg.upstream.File(q.r.Context(), q.org, pkgMaven, c.name(), c.version+"/"+name)
	if errors.Is(err, ErrNoUpstreamPackage) {
		return errMavenMissing
	}
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	q.w.Header().Set("Content-Type", "application/octet-stream")
	if q.r.Method == http.MethodHead {
		q.w.WriteHeader(http.StatusOK)
		return nil
	}
	_, err = io.Copy(q.w, body)
	return err
}

// mavenMetadataDoc is maven-metadata.xml, an artifact's or a SNAPSHOT's.
type mavenMetadataDoc struct {
	XMLName      xml.Name          `xml:"metadata"`
	ModelVersion string            `xml:"modelVersion,attr,omitempty"`
	GroupID      string            `xml:"groupId"`
	ArtifactID   string            `xml:"artifactId"`
	Version      string            `xml:"version,omitempty"`
	Versioning   mavenVersioningEl `xml:"versioning"`
}

type mavenVersioningEl struct {
	Latest           string                 `xml:"latest,omitempty"`
	Release          string                 `xml:"release,omitempty"`
	Snapshot         *mavenSnapshotEl       `xml:"snapshot,omitempty"`
	Versions         *mavenVersionsEl       `xml:"versions,omitempty"`
	LastUpdated      string                 `xml:"lastUpdated"`
	SnapshotVersions *mavenSnapshotVersions `xml:"snapshotVersions,omitempty"`
}

type mavenSnapshotEl struct {
	Timestamp   string `xml:"timestamp"`
	BuildNumber int    `xml:"buildNumber"`
}

type mavenVersionsEl struct {
	Version []string `xml:"version"`
}

type mavenSnapshotVersions struct {
	SnapshotVersion []mavenSnapshotVersion `xml:"snapshotVersion"`
}

type mavenSnapshotVersion struct {
	Classifier string `xml:"classifier,omitempty"`
	Extension  string `xml:"extension"`
	Value      string `xml:"value"`
	Updated    string `xml:"updated"`
}

const mavenTime = "20060102150405"

func mavenXML(doc mavenMetadataDoc) ([]byte, error) {
	b, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(append([]byte(xml.Header), b...), '\n'), nil
}

// artifactMetadata is the artifact's maven-metadata.xml: its released
// versions in Maven's order, the newest as latest, the newest that isn't
// a SNAPSHOT as release.
func artifactMetadata(c mavenCoords, rows []db.PkgVersionsRow, updated time.Time) ([]byte, error) {
	vs := make([]string, 0, len(rows))
	for _, r := range rows {
		vs = append(vs, r.Version)
	}
	sort.SliceStable(vs, func(i, j int) bool { return mavenCompare(vs[i], vs[j]) < 0 })
	doc := mavenMetadataDoc{GroupID: c.group, ArtifactID: c.artifact,
		Versioning: mavenVersioningEl{Versions: &mavenVersionsEl{Version: vs}, LastUpdated: updated.UTC().Format(mavenTime)}}
	if len(vs) > 0 {
		doc.Versioning.Latest = vs[len(vs)-1]
	}
	for i := len(vs) - 1; i >= 0; i-- {
		if !strings.HasSuffix(vs[i], "-SNAPSHOT") {
			doc.Versioning.Release = vs[i]
			break
		}
	}
	return mavenXML(doc)
}

// snapshotMetadata is a SNAPSHOT's maven-metadata.xml: its newest build,
// and each classifier's and extension's newest file.
func snapshotMetadata(c mavenCoords, v db.PkgVersionsRow) ([]byte, error) {
	type key struct{ classifier, ext string }
	newest := map[key]mavenFile{}
	var last mavenFile
	for _, f := range pkgFiles(v.Files) {
		mf, ok := parseMavenFile(c.withFile(f.Filename))
		if !ok || mf.stamp == "" {
			continue
		}
		k := key{mf.classifier, mf.ext}
		if was, ok := newest[k]; !ok || buildAfter(mf, was) {
			newest[k] = mf
		}
		if last.stamp == "" || buildAfter(mf, last) {
			last = mf
		}
	}
	if last.stamp == "" {
		return nil, errMavenMissing
	}
	keys := make([]key, 0, len(newest))
	for k := range newest {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].ext != keys[j].ext {
			return keys[i].ext < keys[j].ext
		}
		return keys[i].classifier < keys[j].classifier
	})
	svs := &mavenSnapshotVersions{}
	for _, k := range keys {
		mf := newest[k]
		svs.SnapshotVersion = append(svs.SnapshotVersion, mavenSnapshotVersion{Classifier: k.classifier, Extension: k.ext, Value: mf.build,
			Updated: strings.ReplaceAll(mf.stamp, ".", "")})
	}
	doc := mavenMetadataDoc{ModelVersion: "1.1.0", GroupID: c.group, ArtifactID: c.artifact, Version: c.version,
		Versioning: mavenVersioningEl{Snapshot: &mavenSnapshotEl{Timestamp: last.stamp, BuildNumber: last.number},
			LastUpdated: strings.ReplaceAll(last.stamp, ".", ""), SnapshotVersions: svs}}
	return mavenXML(doc)
}

func (q *mavenRequest) getMetadata(c mavenCoords) error {
	var b []byte
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, c, packagesRead)
		if err != nil {
			return err
		}
		if c.version == "" {
			rows, err := qs.PkgVersions(ctx, db.PkgVersionsParams{ID: pkg.id, Lim: mavenVersions})
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				return errMavenMissing
			}
			b, err = artifactMetadata(c, rows, pkg.updated)
			return err
		}
		v, ok, err := mavenVersion(ctx, qs, pkg.id, c.version, false)
		if err != nil || !ok {
			return errors.Join(err, errMavenMissing)
		}
		b, err = snapshotMetadata(c, v)
		return err
	})
	if errors.Is(err, errMavenMissing) && q.s.pkg.upstream != nil && c.version == "" {
		up, uerr := q.s.pkg.upstream.Metadata(q.r.Context(), q.org, pkgMaven, c.name(), false)
		switch {
		case errors.Is(uerr, ErrNoUpstreamPackage):
		case uerr != nil:
			return uerr
		default:
			b, err = up, nil
		}
	}
	if err != nil {
		return err
	}
	if c.sum != "" {
		q.text(http.StatusOK, sumOf(b, c.sum))
		return nil
	}
	etag := `"` + sumOf(b, "sha256") + `"`
	h := q.w.Header()
	h.Set("ETag", etag)
	h.Set("Content-Type", "application/xml")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox")
	if etagMatches(q.r.Header.Get("If-None-Match"), etag) {
		q.w.WriteHeader(http.StatusNotModified)
		return nil
	}
	h.Set("Content-Length", strconv.Itoa(len(b)))
	q.w.WriteHeader(http.StatusOK)
	if q.r.Method != http.MethodHead {
		_, err = q.w.Write(b)
	}
	return err
}

// --- deploying ---

// putMetadata takes a client's maven-metadata.xml, and its checksums, and
// ignores them: Hagane's own is built from the versions.
func (q *mavenRequest) putMetadata(c mavenCoords) error {
	if _, err := io.Copy(io.Discard, http.MaxBytesReader(q.w, q.r.Body, maxMavenSmall)); err != nil {
		return npmErr(http.StatusRequestEntityTooLarge, "maven-metadata.xml is at most 1 MiB.")
	}
	err := q.tx(func(ctx context.Context, qs *db.Queries) error {
		_, _, err := q.find(ctx, qs, c, packagesWrite)
		return err
	})
	if errors.Is(err, errMavenMissing) {
		return npmErr(http.StatusNotFound, "No such package here: a version is made by its POM, which must be deployed with its files.")
	}
	if err != nil {
		return err
	}
	q.text(http.StatusCreated, "")
	return nil
}

// putSum checks a checksum file against the bytes of the file it's of,
// the version's or the caller's waiting for its POM. It isn't kept: a GET
// of one is answered from the digests.
func (q *mavenRequest) putSum(c mavenCoords) error {
	b, err := io.ReadAll(http.MaxBytesReader(q.w, q.r.Body, 4<<10))
	if err != nil {
		return npmErr(http.StatusBadRequest, "A checksum file is a hex digest.")
	}
	claim := ""
	if fs := strings.Fields(string(b)); len(fs) > 0 {
		claim = strings.ToLower(fs[0])
	}
	var have string
	err = q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pkg, err := q.find(ctx, qs, c, packagesWrite)
		switch {
		case err == nil:
			v, ok, err := mavenVersion(ctx, qs, pkg.id, c.version, true)
			if err != nil {
				return err
			}
			if ok {
				for _, f := range pkgFiles(v.Files) {
					if f.Filename == c.filename {
						have = digestOf(f, c.sum)
						return nil
					}
				}
			}
		case !errors.Is(err, errMavenMissing):
			return err
		}
		oid, err := q.orgID(ctx, qs)
		if err != nil {
			return err
		}
		waiting, err := qs.PkgPending(ctx, db.PkgPendingParams{Org: oid, Format: pkgMaven, Name: c.name(), Version: c.version})
		for _, f := range waiting {
			if f.Filename == c.filename {
				have = digestOf(pkgFileInfo{Sha1: f.Sha1, Md5: f.Md5, Sha256: f.Sha256, Sha512: f.Sha512}, c.sum)
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	if have == "" {
		return npmErr(http.StatusNotFound, "No such file: deploy "+c.filename+" before its checksum.")
	}
	if claim != have {
		return npmErr(http.StatusBadRequest, fmt.Sprintf("%s's %s is %s, not %q.", c.filename, c.sum, have, claim))
	}
	q.text(http.StatusCreated, "")
	return nil
}

// mavenPOM is what Hagane reads of a POM.
type mavenPOM struct {
	XMLName     xml.Name `xml:"project"`
	GroupID     string   `xml:"groupId"`
	ArtifactID  string   `xml:"artifactId"`
	Version     string   `xml:"version"`
	Packaging   string   `xml:"packaging"`
	Name        string   `xml:"name"`
	Description string   `xml:"description"`
	URL         string   `xml:"url"`
	Parent      struct {
		GroupID string `xml:"groupId"`
		Version string `xml:"version"`
	} `xml:"parent"`
	Licenses []struct {
		Name string `xml:"name"`
		URL  string `xml:"url"`
	} `xml:"licenses>license"`
	SCM struct {
		URL                 string `xml:"url"`
		Connection          string `xml:"connection"`
		DeveloperConnection string `xml:"developerConnection"`
		Tag                 string `xml:"tag"`
	} `xml:"scm"`
}

func readPOM(path string) (*mavenPOM, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()
	var pom mavenPOM
	if err := xml.NewDecoder(io.LimitReader(fh, maxMavenPOM)).Decode(&pom); err != nil {
		return nil, npmErr(http.StatusBadRequest, "The POM isn't a Maven project's XML.")
	}
	if pom.GroupID == "" {
		pom.GroupID = pom.Parent.GroupID
	}
	if pom.Version == "" {
		pom.Version = pom.Parent.Version
	}
	return &pom, nil
}

// check is whether the POM is the coordinates' it's deployed at. A value
// still holding a property (${revision}) isn't checked.
func (pom *mavenPOM) check(c mavenCoords) error {
	for _, x := range [][3]string{{"groupId", pom.GroupID, c.group}, {"artifactId", pom.ArtifactID, c.artifact}, {"version", pom.Version, c.version}} {
		if x[1] != x[2] && !strings.Contains(x[1], "${") {
			return npmErr(http.StatusBadRequest, fmt.Sprintf("The POM's %s is %q, not %q as its path says.", x[0], x[1], x[2]))
		}
	}
	return nil
}

// links is where the POM says the code is: its scm's url and connections,
// then its url.
func (pom *mavenPOM) links() []string {
	var out []string
	for _, u := range []string{pom.SCM.URL, pom.SCM.Connection, pom.SCM.DeveloperConnection, pom.URL} {
		u = strings.TrimSpace(u)
		for _, p := range []string{"scm:git:", "scm:"} {
			u = strings.TrimPrefix(u, p)
		}
		if u != "" && !strings.Contains(u, "${") {
			out = append(out, u)
		}
	}
	return out
}

// metadata is the version's metadata: the POM's summary. repository is
// the link that names a repo here, or the scm's url, so the API shows it
// as npm's repository is.
func (pom *mavenPOM) metadata(repository string) ([]byte, error) {
	m := map[string]any{"groupId": pom.GroupID, "artifactId": pom.ArtifactID, "version": pom.Version}
	for k, v := range map[string]string{"packaging": pom.Packaging, "name": pom.Name, "description": strings.TrimSpace(pom.Description),
		"url": pom.URL, "repository": repository, "scmTag": pom.SCM.Tag} {
		if v != "" {
			m[k] = v
		}
	}
	if len(pom.Licenses) > 0 {
		var ls []map[string]string
		for _, l := range pom.Licenses {
			ls = append(ls, map[string]string{"name": l.Name, "url": l.URL})
		}
		m["licenses"], m["license"] = ls, pom.Licenses[0].Name
	}
	if repository == "" {
		if l := pom.links(); len(l) > 0 {
			m["repository"] = l[0]
		}
	}
	return json.Marshal(m)
}

// mavenPlan is where a deployed file goes.
type mavenPlan struct {
	pkg     uuid.UUID // the package; Nil for a new one
	org     uuid.UUID
	repo    *repoRow // its repo, or the one it will be; nil when the POM will say
	pomHere bool     // the file's build has its POM, so the file joins the version
	same    bool     // the file is the version's already, these very bytes
	link    string   // the POM's link that named the repo
}

// plan finds where f goes, once the caller may put it there; ctx has the
// repo, for the audit record.
func (q *mavenRequest) plan(ctx context.Context, qs *db.Queries, c mavenCoords, mf mavenFile, f *pkgFile, pom *mavenPOM) (context.Context, mavenPlan, error) {
	var pl mavenPlan
	oid, err := q.orgID(ctx, qs)
	if err != nil {
		return ctx, pl, err
	}
	pl.org = oid
	loc, err := qs.PkgLocate(ctx, db.PkgLocateParams{Org: oid, Format: pkgMaven, Name: c.name()})
	if err == nil {
		pl.pkg = loc.ID
		ctx, pl.repo, err = pkgRepo(ctx, qs, q.p, loc.RepoID, "", "", packagesWrite,
			npmErr(http.StatusForbidden, "The organization has a package of this name, in a repository you may not deploy to."), npmErr)
		if err != nil {
			return ctx, pl, err
		}
		had, err := qs.PkgFile(ctx, db.PkgFileParams{ID: loc.ID, Filename: f.name})
		switch {
		case err == nil && had.Sha256 == f.sha256:
			pl.same = true
			return ctx, pl, nil
		case err == nil:
			return ctx, pl, npmErr(http.StatusConflict, fmt.Sprintf("%s is deployed already: a release's files can't be replaced. Deploy a new version.", f.name))
		case !store.NotFound(err):
			return ctx, pl, err
		}
		if pom != nil {
			pl.pomHere = true
		} else if _, err := qs.PkgFile(ctx, db.PkgFileParams{ID: loc.ID, Filename: mf.pomName(c.artifact)}); err == nil {
			pl.pomHere = true
		} else if !store.NotFound(err) {
			return ctx, pl, err
		}
		return ctx, pl, nil
	}
	if !store.NotFound(err) {
		return ctx, pl, err
	}
	// A new package: the job's repo, or the one its POM names.
	id, err := qs.PkgJobRepo(ctx)
	if err != nil {
		return ctx, pl, err
	}
	var owner, name string
	if id == uuid.Nil {
		if pom == nil {
			return ctx, pl, nil // the POM will say
		}
		for _, l := range pom.links() {
			if o, r := q.s.repoNamed(l); r != "" && strings.EqualFold(o, q.org) {
				owner, name, pl.link = o, r, l
				break
			}
		}
		if name == "" {
			return ctx, pl, npmErr(http.StatusBadRequest, fmt.Sprintf("Say which repository of %s the package is from: set the POM's <scm><url> to %s/%s/REPO. "+
				"Its permissions and visibility will be the package's.", q.org, q.s.baseURL, q.org))
		}
	}
	ctx, pl.repo, err = pkgRepo(ctx, qs, q.p, id, owner, name, packagesWrite,
		npmErr(http.StatusNotFound, "No such repository: the POM's <scm><url> must name one of this organization's."), npmErr)
	if err != nil {
		return ctx, pl, err
	}
	if pl.repo.OrgID != oid.String() {
		return ctx, pl, npmErr(http.StatusBadRequest, "The job's repository isn't this organization's.")
	}
	pl.pomHere = pom != nil
	return ctx, pl, nil
}

// deploy is a PUT of one of a version's files. The POM makes the version,
// with the files of its build that came before it; a file after it joins
// the version. A release's files are never replaced; a SNAPSHOT gains a
// build at a time, and its old builds go.
func (q *mavenRequest) deploy(c mavenCoords) error {
	mf, ok := parseMavenFile(c)
	if !ok {
		return npmErr(http.StatusBadRequest, "That isn't a file of the version: Maven names one artifactId-version[-classifier].extension.")
	}
	if c.snapshot() && mf.stamp == "" {
		return npmErr(http.StatusBadRequest, "Deploy a SNAPSHOT's files with their build's timestamp, as Maven 3 and Gradle do: "+
			c.artifact+"-"+strings.TrimSuffix(c.version, "SNAPSHOT")+"20261227.101010-1.jar.")
	}
	f, ok, err := pkgSpool(q.r.Body, maxMavenFile)
	if err != nil {
		return npmErr(http.StatusBadRequest, "The file didn't arrive whole.")
	}
	if !ok {
		return npmErr(http.StatusRequestEntityTooLarge, fmt.Sprintf("A file is at most %d MiB.", maxMavenFile>>20))
	}
	defer f.drop()
	f.name, f.contentType = c.filename, mavenType(mf.ext)
	var pom *mavenPOM
	if mf.pom() {
		if f.size > maxMavenPOM {
			return npmErr(http.StatusRequestEntityTooLarge, "A POM is at most 4 MiB.")
		}
		if pom, err = readPOM(f.path); err != nil {
			return err
		}
		if err := pom.check(c); err != nil {
			return err
		}
	}
	var pl mavenPlan
	if err := q.tx(func(ctx context.Context, qs *db.Queries) (err error) {
		_, pl, err = q.plan(ctx, qs, c, mf, f, pom)
		return err
	}); err != nil {
		return err
	}
	if pl.same {
		q.text(http.StatusOK, "")
		return nil
	}
	if q.s.blobs == nil {
		return npmErr(http.StatusServiceUnavailable, "Packages' files aren't kept on this forge.")
	}
	repoID := ""
	if pl.repo != nil {
		repoID = pl.repo.ID
	} else {
		repoID = "pending/" + pl.org.String()
	}
	if err := q.s.pkgStore(q.r.Context(), pkgMaven, repoID, f); err != nil {
		return err
	}
	var staged, same bool
	err = q.tx(func(ctx context.Context, qs *db.Queries) error {
		ctx, pl, err := q.plan(ctx, qs, c, mf, f, pom)
		if err != nil {
			return err
		}
		if same = pl.same; same {
			return nil
		}
		if !pl.pomHere {
			return q.pend(ctx, qs, c, f, pl)
		}
		staged, err = q.publish(ctx, qs, c, mf, f, pom, pl)
		return err
	})
	if err != nil || same {
		q.s.pkgUnstore(q.r.Context(), f)
	}
	if err != nil {
		return err
	}
	if same {
		q.text(http.StatusOK, "")
		return nil
	}
	msg := ""
	if staged {
		msg = "Staged: an agent's version is listed once a person releases it (releaseLibraryVersion).\n"
	}
	q.text(http.StatusCreated, msg)
	return nil
}

// pend keeps a file until its build's POM comes.
func (q *mavenRequest) pend(ctx context.Context, qs *db.Queries, c mavenCoords, f *pkgFile, pl mavenPlan) error {
	arg := db.PkgPendParams{Org: pl.org, Format: pkgMaven, Name: c.name(), Version: c.version, Filename: f.name, Key: f.key, Size: f.size,
		Sha1: f.sha1, Md5: f.md5, Sha256: f.sha256, Sha512: f.sha512, ContentType: f.contentType, Cap: mavenPendingCap, Now: q.s.now()}
	if pl.repo != nil {
		id := pl.repo.uuid()
		arg.Repo = &id
	}
	refused, err := qs.PkgPend(ctx, arg)
	if err != nil {
		return pkgError(err)
	}
	switch refused {
	case "":
		return nil
	case "member":
		return npmErr(http.StatusForbidden, "You aren't of the organization, so you can't deploy a new package to it.")
	case "file":
		return npmErr(http.StatusConflict, fmt.Sprintf("%s is deployed already, or was and was deleted: a release's files can't be replaced.", f.name))
	case "taken":
		return npmErr(http.StatusConflict, fmt.Sprintf("Someone else's %s waits for its POM.", f.name))
	case "cap":
		return npmErr(http.StatusForbidden, fmt.Sprintf("Your files waiting for their POMs would pass %d MiB: deploy their POMs.", mavenPendingCap>>20))
	}
	return fmt.Errorf("maven: pending refused: %s", refused)
}

// publish adds f to its version, with, for a POM, the caller's files of
// its build that waited for it; and for a SNAPSHOT's POM, prunes its old
// builds. staged: an agent's, listed once a person releases it.
func (q *mavenRequest) publish(ctx context.Context, qs *db.Queries, c mavenCoords, mf mavenFile, f *pkgFile, pom *mavenPOM, pl mavenPlan) (bool, error) {
	files := []*pkgFile{f}
	var joined []string
	meta := []byte("{}")
	if pom != nil {
		var err error
		if meta, err = pom.metadata(pl.link); err != nil {
			return false, err
		}
		waiting, err := qs.PkgPending(ctx, db.PkgPendingParams{Org: pl.org, Format: pkgMaven, Name: c.name(), Version: c.version})
		if err != nil {
			return false, err
		}
		for _, w := range waiting {
			wf, ok := parseMavenFile(c.withFile(w.Filename))
			if !ok || wf.build != mf.build || w.Filename == f.name {
				continue
			}
			files = append(files, &pkgFile{name: w.Filename, contentType: w.ContentType, size: w.Size, sha1: w.Sha1, md5: w.Md5,
				sha256: w.Sha256, sha512: w.Sha512, key: w.BlobKey})
			joined = append(joined, w.Filename)
		}
	}
	in := pkgPublish{repo: pl.repo.uuid(), format: pkgMaven, name: c.name(), version: c.version, metadata: meta, files: files,
		display: c.name(), operationName: "mavenDeploy", extra: map[string]any{}}
	if mf.stamp != "" {
		in.extra["build"] = mf.build
	}
	row, err := q.s.publishPackage(ctx, qs, pl.repo, in)
	if err != nil {
		return false, pkgError(err)
	}
	switch row.Refused {
	case "":
	case "linked":
		return false, npmErr(http.StatusForbidden, "The organization has a package of this name, in another repository.")
	case "exists", "retired", "file":
		return false, npmErr(http.StatusConflict, fmt.Sprintf("%s can't be deployed: a release's files can't be replaced, deleted ones included. Deploy a new version.", f.name))
	case "quota":
		return false, npmErr(http.StatusForbidden, "The repository's packages have used up its quota.")
	case "agent":
		return false, npmErr(http.StatusForbidden, "An agent can't add to a released version.")
	default:
		return false, fmt.Errorf("maven: deploy refused: %s", row.Refused)
	}
	if len(joined) > 0 {
		if err := qs.PkgUnpend(ctx, db.PkgUnpendParams{Org: pl.org, Format: pkgMaven, Name: c.name(), Version: c.version, Filenames: joined}); err != nil {
			return false, err
		}
	}
	if pom != nil && c.snapshot() {
		if err := q.prune(ctx, qs, c, row.PackageID, pl.repo); err != nil {
			return false, err
		}
	}
	return row.Staged, q.s.writeEvents(ctx, stateFrom(ctx).events)
}

// prune deletes a SNAPSHOT's builds past the newest few.
func (q *mavenRequest) prune(ctx context.Context, qs *db.Queries, c mavenCoords, id uuid.UUID, repo *repoRow) error {
	keep := q.s.pkg.snapshotBuilds
	if keep <= 0 {
		keep = DefaultMavenSnapshotBuilds
	}
	v, ok, err := mavenVersion(ctx, qs, id, c.version, true)
	if err != nil || !ok {
		return err
	}
	files := pkgFiles(v.Files)
	builds := map[string]mavenFile{}
	for _, f := range files {
		if mf, ok := parseMavenFile(c.withFile(f.Filename)); ok && mf.stamp != "" {
			builds[mf.build] = mf
		}
	}
	if len(builds) <= keep {
		return nil
	}
	order := make([]mavenFile, 0, len(builds))
	for _, b := range builds {
		order = append(order, b)
	}
	sort.Slice(order, func(i, j int) bool { return buildAfter(order[i], order[j]) })
	old := map[string]bool{}
	var gone []string
	for _, b := range order[keep:] {
		old[b.build] = true
		gone = append(gone, b.build)
	}
	var names []string
	for _, f := range files {
		if mf, ok := parseMavenFile(c.withFile(f.Filename)); ok && old[mf.build] {
			names = append(names, f.Filename)
		}
	}
	n, err := qs.PkgPrune(ctx, db.PkgPruneParams{ID: id, Version: c.version, Filenames: names, Now: q.s.now()})
	if err != nil || n == 0 {
		return pkgErrorOrNil(err)
	}
	sort.Strings(gone)
	return q.s.pkgAudit(ctx, repo, "mavenDeploy", "package.deleted", pkgMaven, c.name(), c.version,
		map[string]any{"pruned": true, "builds": gone, "files": n, "kept": keep})
}

func pkgErrorOrNil(err error) error {
	if err == nil {
		return nil
	}
	return pkgError(err)
}

// --- the version order ---

// mavenCompare orders versions as Maven's ComparableVersion does, near
// enough: numbers by value; qualifiers alpha < beta < milestone < rc <
// snapshot < (a release) < sp < any other; 1.0 and 1 alike.
func mavenCompare(a, b string) int {
	x, y := mavenItems(a), mavenItems(b)
	for i := range max(len(x), len(y)) {
		var l, r *mavenItem
		if i < len(x) {
			l = &x[i]
		}
		if i < len(y) {
			r = &y[i]
		}
		if c := compareItem(l, r); c != 0 {
			return c
		}
	}
	return strings.Compare(a, b)
}

type mavenItem struct {
	num bool
	n   string // digits, without leading zeros
	q   string // a qualifier, normalized
}

var mavenQualifiers = map[string]int{"alpha": 0, "beta": 1, "milestone": 2, "rc": 3, "snapshot": 4, "": 5, "sp": 6}

func mavenItems(v string) []mavenItem {
	var out []mavenItem
	add := func(tok string) {
		if tok == "" {
			return
		}
		if tok[0] >= '0' && tok[0] <= '9' {
			n := strings.TrimLeft(tok, "0")
			out = append(out, mavenItem{num: true, n: n})
			return
		}
		switch tok {
		case "a":
			tok = "alpha"
		case "b":
			tok = "beta"
		case "m":
			tok = "milestone"
		case "cr":
			tok = "rc"
		case "ga", "final", "release":
			tok = ""
		}
		out = append(out, mavenItem{q: tok})
	}
	tok := ""
	for _, ch := range strings.ToLower(v) {
		switch {
		case ch == '.' || ch == '-' || ch == '_' || ch == '+':
			add(tok)
			tok = ""
		case tok != "" && (ch >= '0' && ch <= '9') != (tok[0] >= '0' && tok[0] <= '9'):
			add(tok)
			tok = string(ch)
		default:
			tok += string(ch)
		}
	}
	add(tok)
	for len(out) > 0 {
		l := out[len(out)-1]
		if l.num && l.n == "" || !l.num && l.q == "" {
			out = out[:len(out)-1]
			continue
		}
		break
	}
	return out
}

func compareItem(l, r *mavenItem) int {
	switch {
	case l == nil && r == nil:
		return 0
	case l == nil:
		return -compareItem(r, nil)
	case r == nil:
		if l.num {
			if l.n == "" {
				return 0
			}
			return 1
		}
		return compareQualifier(l.q, "")
	case l.num && r.num:
		if len(l.n) != len(r.n) {
			return cmpInt(len(l.n), len(r.n))
		}
		return strings.Compare(l.n, r.n)
	case l.num:
		return 1
	case r.num:
		return -1
	}
	return compareQualifier(l.q, r.q)
}

func compareQualifier(a, b string) int {
	ra, ok := mavenQualifiers[a]
	if !ok {
		ra = 7
	}
	rb, ok := mavenQualifiers[b]
	if !ok {
		rb = 7
	}
	if ra != rb {
		return cmpInt(ra, rb)
	}
	return strings.Compare(a, b)
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// mavenFileURL is where clients fetch a file of a version.
func (s *Server) mavenFileURL(owner, name, version, filename string) string {
	group, artifact, _ := strings.Cut(name, ":")
	c := mavenCoords{group: group, artifact: artifact}
	return s.libraryRegistry(pkgMaven, owner) + c.dir() + version + "/" + filename
}

// mavenInstall is the dependency, as Gradle writes it.
func mavenInstall(name, latest string) string {
	if latest == "" {
		return name
	}
	return name + ":" + latest
}
