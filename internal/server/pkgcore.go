package server

import (
	"context"
	"crypto/md5"  //nolint:gosec // Maven's clients check it; it's never trusted here
	"crypto/sha1" //nolint:gosec // npm's shasum and Maven's .sha1; sha512 is what's trusted
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Package registries' shared core (00310, docs/design/packages.md §1): what
// npm's door (npm.go) uses, and PyPI's and Maven's will. A package belongs
// to a repo, whose permissions, visibility and quota are its; clients find
// it at its org's address for its format, PackagesPrefix + {org}/{format}/.
// The files are the blob store's. These paths aren't in the OpenAPI spec:
// the protocols are the formats'. The management API is (libraries.go).

// PackagesPrefix is where each org's registries are.
const PackagesPrefix = "/api/packages/"

const (
	pkgNpm = "npm"

	packagesDelete = "repo.packages.delete"
)

type pkgOptions struct {
	quota    int64
	upstream PackageUpstream
	// snapshotBuilds is how many builds of a Maven SNAPSHOT are kept.
	snapshotBuilds int
}

// PackageUpstream is the seam for the dependency proxy: reads of a package
// that isn't here fall through to it. Publishing never does, so a name the
// org has is always its own.
type PackageUpstream interface {
	// Metadata is the upstream's document for name, as the format serves
	// it and rewritten to be fetched from here; ErrNoUpstreamPackage when
	// it has none.
	Metadata(ctx context.Context, org, format, name string, abbreviated bool) ([]byte, error)
	// File is one of its files, as the document named it.
	File(ctx context.Context, org, format, name, filename string) (io.ReadCloser, error)
}

// ErrNoUpstreamPackage is a PackageUpstream's answer for a name it hasn't.
var ErrNoUpstreamPackage = errors.New("packages: the upstream has no such package")

// Packages serves PackagesPrefix: {org}/{format}/ and what's below it.
func (s *Server) Packages() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, ok := strings.CutPrefix(r.URL.EscapedPath(), PackagesPrefix)
		org, rest, _ := strings.Cut(rest, "/")
		format, rest, _ := strings.Cut(rest, "/")
		switch {
		case !ok || org == "":
			http.NotFound(w, r)
		case format == pkgNpm:
			s.serveNpm(w, r, org, rest)
		case format == pkgPypi:
			s.servePypi(w, r, org, rest)
		case format == pkgMaven:
			s.serveMaven(w, r, org, rest)
		default:
			http.NotFound(w, r)
		}
	})
}

// pkgFile is a file spooled to disk, with every digest any format's
// clients check.
type pkgFile struct {
	name, contentType              string
	path                           string
	size                           int64
	sha1, md5, sha256, sha512, key string
	sha512raw                      []byte
}

// pkgSpool copies r, at most max bytes, to a temporary file and digests
// it. ok is false when it's longer. The caller removes it (drop).
func pkgSpool(r io.Reader, max int64) (f *pkgFile, ok bool, err error) {
	tmp, err := os.CreateTemp("", "hagane-package-*")
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tmp.Close() }()
	f = &pkgFile{path: tmp.Name()}
	hs := []hash.Hash{sha1.New(), md5.New(), sha256.New(), sha512.New()} //nolint:gosec // see the imports
	w := []io.Writer{tmp}
	for _, h := range hs {
		w = append(w, h)
	}
	n, err := io.Copy(io.MultiWriter(w...), io.LimitReader(r, max+1))
	if err != nil {
		f.drop()
		return nil, false, err
	}
	if n > max {
		f.drop()
		return nil, false, nil
	}
	f.size = n
	f.sha1, f.md5, f.sha256 = hex.EncodeToString(hs[0].Sum(nil)), hex.EncodeToString(hs[1].Sum(nil)), hex.EncodeToString(hs[2].Sum(nil))
	f.sha512raw = hs[3].Sum(nil)
	f.sha512 = hex.EncodeToString(f.sha512raw)
	return f, true, nil
}

func (f *pkgFile) drop() {
	if f != nil && f.path != "" {
		_ = os.Remove(f.path)
	}
}

// store puts the file in the blob store under a key of its own.
func (s *Server) pkgStore(ctx context.Context, format, repoID string, f *pkgFile) error {
	if s.blobs == nil {
		return errors.New("packages: no blob store")
	}
	fh, err := os.Open(f.path)
	if err != nil {
		return err
	}
	defer func() { _ = fh.Close() }()
	f.key = "packages/" + format + "/" + repoID + "/" + uuid.NewString()
	return s.blobs.Put(ctx, f.key, fh, f.size)
}

// pkgUnstore deletes a stored file whose publish didn't happen.
func (s *Server) pkgUnstore(ctx context.Context, f *pkgFile) {
	if f.key == "" {
		return
	}
	if err := s.blobs.Delete(context.WithoutCancel(ctx), f.key); err != nil {
		slog.WarnContext(ctx, "packages: a refused publish's file", "key", f.key, "err", err)
	}
}

// pkgPublish is a publish, as hagane_pkg_publish takes it.
type pkgPublish struct {
	repo          uuid.UUID
	format, name  string
	version       string
	metadata      []byte
	fresh         bool
	tags          []string
	files         []*pkgFile
	display       string // the name clients write, for the audit record
	extra         map[string]any
	operationName string
}

// publishPackage records a publish whose files are in the blob store, with
// its audit records and events, in the caller's transaction. refused is
// hagane_pkg_publish's reason, for the format to word.
func (s *Server) publishPackage(ctx context.Context, qs *db.Queries, repo *repoRow, in pkgPublish) (db.PkgPublishRow, error) {
	arg := db.PkgPublishParams{Repo: in.repo, Format: in.format, Name: in.name, Version: in.version, Metadata: in.metadata, Fresh: in.fresh,
		Tags: in.tags, Quota: s.pkg.quota, Now: s.now()}
	if arg.Tags == nil {
		arg.Tags = []string{}
	}
	for _, f := range in.files {
		arg.Filenames = append(arg.Filenames, f.name)
		arg.Keys = append(arg.Keys, f.key)
		arg.Sizes = append(arg.Sizes, f.size)
		arg.Sha1s = append(arg.Sha1s, f.sha1)
		arg.Md5s = append(arg.Md5s, f.md5)
		arg.Sha256s = append(arg.Sha256s, f.sha256)
		arg.Sha512s = append(arg.Sha512s, f.sha512)
		ct := f.contentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		arg.Types = append(arg.Types, ct)
	}
	row, err := qs.PkgPublish(ctx, arg)
	out := row
	if err != nil || row.Refused != "" {
		return out, err
	}
	files := []map[string]any{}
	var bytes int64
	for _, f := range in.files {
		files = append(files, map[string]any{"filename": f.name, "size": f.size, "sha256": f.sha256})
		bytes += f.size
	}
	d := map[string]any{"files": files, "size": bytes}
	if row.Staged {
		d["staged"], d["staged_tags"] = true, in.tags
	}
	if row.Linked {
		d["linked"] = true
	}
	for k, v := range in.extra {
		d[k] = v
	}
	if err := s.pkgAudit(ctx, repo, in.operationName, "package.published", in.format, in.display, in.version, d); err != nil {
		return out, err
	}
	for i, t := range row.Tags {
		td := map[string]any{"tag": t}
		if row.Previous[i] != "" {
			td["previous"] = row.Previous[i]
		}
		if err := s.pkgAudit(ctx, repo, in.operationName, "package.tagged", in.format, in.display, in.version, td); err != nil {
			return out, err
		}
	}
	return out, nil
}

// pkgAudit records a change a format's protocol made to a package, and
// queues its event; writeEvents sends them once the audit records are in.
func (s *Server) pkgAudit(ctx context.Context, repo *repoRow, operation, event, format, name, version string, detail map[string]any) error {
	pkg := map[string]any{"format": format, "name": name}
	if version != "" {
		pkg["version"] = version
	}
	detail["package"] = pkg
	emit(ctx, event, packagesRead, detail)
	return s.record(ctx, AuditRecord{Event: event, Operation: operation, Resource: "repo:" + repo.ID, Detail: detail}, "")
}

// pkgRepo is a repo a package request acts on, once the caller may do perm
// there, in ctx for the audit record and events; or why not. hidden is the
// answer for one the caller mayn't know of.
func pkgRepo(ctx context.Context, qs *db.Queries, p *Principal, id uuid.UUID, owner, name, perm string, hidden error,
	deny func(status int, msg string) error) (context.Context, *repoRow, error) {
	arg := db.AuthorizeRepoParams{Owner: owner, Name: name}
	if id != uuid.Nil {
		arg = db.AuthorizeRepoParams{ID: &id}
	}
	a, err := qs.AuthorizeRepo(ctx, arg)
	if store.NotFound(err) || err == nil && a.Deleted {
		return ctx, nil, hidden
	}
	if err != nil {
		return ctx, nil, err
	}
	if why := unmet(a, perm); why != "" {
		return ctx, nil, deny(http.StatusForbidden, why)
	}
	if !slices.Contains(a.Effective, perm) {
		if p == nil || !slices.Contains(a.Effective, "repo.metadata.read") && !slices.Contains(a.Effective, packagesRead) {
			return ctx, nil, hidden
		}
		return ctx, nil, deny(http.StatusForbidden, fmt.Sprintf("You need %s in %s, and a token that carries it (packages:%s).", perm, ownerName(owner, name, a.RepoID),
			strings.TrimPrefix(perm, "repo.packages.")))
	}
	row, err := qs.GetRepo(ctx, a.RepoID)
	if err != nil {
		return ctx, nil, err
	}
	repo := fromGetRepo(row)
	if perm != packagesRead && repo.Archived {
		return ctx, nil, deny(http.StatusForbidden, "The repository is archived.")
	}
	return context.WithValue(ctx, repoKey, repo), repo, nil
}

func ownerName(owner, name string, _ uuid.UUID) string {
	if owner != "" {
		return owner + "/" + name
	}
	return "the package's repository"
}

// pkgFileInfo is a file as hagane_pkg_versions lists it.
type pkgFileInfo struct {
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	Sha1        string `json:"sha1"`
	Md5         string `json:"md5"`
	Sha256      string `json:"sha256"`
	Sha512      string `json:"sha512"`
	ContentType string `json:"content_type"`
	CreatedAt   string `json:"created_at"`
}

func pkgFiles(b []byte) []pkgFileInfo {
	var out []pkgFileInfo
	_ = json.Unmarshal(b, &out)
	return out
}
