package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/orgstorage"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Git LFS (00115, docs/design/lfs.md): the git-lfs protocol, at
// /{owner}/{repo}(.git)/info/lfs. Bytes stream through Hagane, which hashes
// them on the way, or go straight to a store that checks the hash itself
// (lfs_direct.go), so a file is linked to a repo only once whoever pushed
// it has sent it. It isn't in the OpenAPI spec: the protocol is git-lfs's.

const (
	// DefaultLFSQuota is what the files uploaded to a repo may take, and
	// DefaultLFSMaxObject one file.
	DefaultLFSQuota     = 50 << 30
	DefaultLFSMaxObject = 10 << 30

	lfsJSON       = "application/vnd.git-lfs+json"
	maxLFSBatch   = 1000
	maxLFSRequest = 4 << 20
	lfsRead       = "repo.contents.read"
	lfsWrite      = "repo.branches.write"
	// lfsUnlockAll is who may remove someone else's lock.
	lfsUnlockAll = "repo.rulesets.write"
	gitdbToken   = "gdb_"
	lfsFull      = "The repository's Git LFS storage is full."
)

var (
	lfsPath = regexp.MustCompile(`^/([A-Za-z0-9][A-Za-z0-9._-]*)/([A-Za-z0-9][A-Za-z0-9._-]*?)(?:\.git)?/info/lfs/(.+)$`)
	lfsOID  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// IsLFSPath says whether r is git-lfs's.
func IsLFSPath(r *http.Request) bool { return lfsPath.MatchString(r.URL.Path) }

// lfsError is an answer git-lfs shows its user.
type lfsError struct {
	status int
	msg    string
	body   map[string]any // with the message, a conflicting lock
}

func (e *lfsError) Error() string { return e.msg }

func lfsFail(status int, msg string) error { return &lfsError{status: status, msg: msg} }

// gitScope is what a git token Hagane signed is held to (CreateGitToken).
type gitScope struct {
	Repos   []int64 `json:"repos"`
	MaxRole string  `json:"max_role"`
}

// lfsCaller is who asks: no one (p nil), a credential of Hagane's, or the
// principal of a git token, by gid, within scope. With a token from
// git-lfs-authenticate, key is gitdb's id of the SSH key; deploy means it's
// a deploy key, and p is nil.
type lfsCaller struct {
	p       *Principal
	cred    *Credential
	gid     int64
	scope   *gitScope
	key     int64
	deploy  bool
	token   string
	expires time.Time
}

// lfsAuth is r's caller, from its Authorization header only.
func (s *Server) lfsAuth(r *http.Request) (lfsCaller, error) {
	if r.Header.Get("Authorization") == "" {
		return lfsCaller{}, nil
	}
	secret, ok := headerSecret(r)
	if !ok {
		return lfsCaller{}, lfsFail(http.StatusUnauthorized, "That authorization isn't understood.")
	}
	if strings.HasPrefix(secret, gitdbToken) {
		// Not 401: git-lfs would have the credential helper forget a token
		// that works for git.
		return lfsCaller{}, lfsFail(http.StatusForbidden, "Hagane can't check a gitdb token. Use a Hagane API token for Git LFS.")
	}
	ctx := r.Context()
	p, c, err := s.tokenCaller(ctx, secret)
	if err != nil {
		return lfsCaller{}, err
	}
	if p != nil {
		return lfsCaller{p: p, cred: c}, nil
	}
	if s.issuer == nil {
		return lfsCaller{}, lfsFail(http.StatusUnauthorized, "Invalid token.")
	}
	if c, ok, err := s.lfsSSHCaller(ctx, secret); ok || err != nil {
		return c, err
	}
	extra := struct {
		Scope *gitScope `json:"gitdb_scope"`
	}{}
	claims, err := s.issuer.Verify(ctx, secret, GitdbAudience, &extra)
	if err != nil {
		return lfsCaller{}, lfsFail(http.StatusUnauthorized, "Invalid token.")
	}
	id, err := uuid.Parse(claims.Subject)
	if err != nil {
		return lfsCaller{}, lfsFail(http.StatusUnauthorized, "Invalid token.")
	}
	p, gid, err := s.gitPrincipal(ctx, id)
	if err != nil {
		return lfsCaller{}, err
	}
	if extra.Scope == nil {
		extra.Scope = &gitScope{}
	}
	return lfsCaller{p: p, gid: gid, scope: extra.Scope}, nil
}

// gitPrincipal is who a token Hagane signed is for, and gitdb's id of them.
func (s *Server) gitPrincipal(ctx context.Context, id uuid.UUID) (*Principal, int64, error) {
	row, err := s.store.Queries().GitTokenPrincipal(ctx, id)
	if store.NotFound(err) || err == nil && row.GitdbID == 0 {
		return nil, 0, lfsFail(http.StatusUnauthorized, "Invalid token.")
	}
	if err != nil {
		return nil, 0, err
	}
	p := &Principal{ID: row.ID.String(), Login: row.Login, Kind: row.Kind, Enterprise: row.EnterpriseID.String()}
	if row.Kind == "agent" {
		p.OnBehalfOf, p.OnBehalfLogin = row.OnBehalfOf.String(), row.OnBehalfLogin
	}
	return p, row.GitdbID, nil
}

// lfsTx runs f in a transaction as c, once c holds perm in the repo.
func (s *Server) lfsTx(r *http.Request, c lfsCaller, owner, name, perm string, f func(ctx context.Context, repo *repoRow, perms []string) error) error {
	return s.callerTx(r, c.p, c.cred, func(ctx context.Context, qs *db.Queries) error {
		repo, perms, err := c.repo(ctx, qs, owner, name, perm, clientIP(r))
		if err != nil {
			return err
		}
		if c.cred != nil && c.cred.Job && perm == lfsRead {
			if err := s.auditCrossRead(ctx, r, c.cred, uuid.MustParse(repo.ID), "lfs", "read"); err != nil {
				return lfsFail(http.StatusServiceUnavailable, "Hagane can't record this read now.")
			}
		}
		return c.run(ctx, repo, perms, perm, f)
	})
}

// repo is the repo c names, and what c may do there. The error, when c
// can't have perm, says why, if c may know.
func (c lfsCaller) repo(ctx context.Context, qs *db.Queries, owner, name, perm, ip string) (*repoRow, []string, error) {
	if c.deploy {
		return c.deployRepo(ctx, qs, owner, name, ip)
	}
	// A repo the caller can't see isn't there; without a credential,
	// git-lfs asks for one.
	hidden := lfsFail(http.StatusNotFound, "No such repository.")
	if c.p == nil {
		hidden = lfsFail(http.StatusUnauthorized, "Sign in with a Hagane API token as the password.")
	}
	a, err := qs.AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: owner, Name: name})
	if store.NotFound(err) || err == nil && a.Deleted {
		return nil, nil, hidden
	}
	if err != nil {
		return nil, nil, err
	}
	perms := a.Effective
	if why := unmet(a, perm); why != "" {
		return nil, nil, lfsFail(http.StatusForbidden, why)
	}
	if !slices.Contains(perms, lfsRead) {
		return nil, nil, hidden
	}
	row, err := qs.GetRepo(ctx, a.RepoID)
	if err != nil {
		return nil, nil, err
	}
	repo := fromGetRepo(row)
	if c.scope != nil {
		// What gitdb would let the token do: AuthorizeRepo knows no
		// credential here, so nothing of the org's single sign-on; the
		// address is held to the org's IP allowlist, as gitdb's is.
		if c.scope.Repos != nil && !slices.Contains(c.scope.Repos, repo.GitdbID) || repo.GitdbID == 0 {
			return nil, nil, hidden
		}
		if err := c.checkSSHKey(ctx, qs, repo.GitdbID); err != nil {
			return nil, nil, err
		}
		g, err := qs.GitdbCheckFrom(ctx, db.GitdbCheckFromParams{Principal: c.gid, Repo: repo.GitdbID, Ip: ip})
		if err != nil {
			return nil, nil, err
		}
		if perms = g.Perms; g.Frozen || !slices.Contains(perms, lfsRead) {
			return nil, nil, hidden
		}
		if g.IpRefused && !slices.Contains(perms, perm) {
			return nil, nil, lfsRefusedIP
		}
	}
	if c.p == nil && !slices.Contains(perms, perm) {
		return nil, nil, hidden
	}
	return repo, perms, nil
}

var lfsRefusedIP = lfsFail(http.StatusForbidden, unmetIP)

// run runs f for c, who holds perms in repo and needs perm.
func (c lfsCaller) run(ctx context.Context, repo *repoRow, perms []string, perm string,
	f func(ctx context.Context, repo *repoRow, perms []string) error) error {
	if c.scope != nil && c.scope.MaxRole != "" && c.scope.MaxRole != "write" {
		perms = []string{lfsRead}
	}
	if !slices.Contains(perms, perm) {
		return lfsFail(http.StatusForbidden, "You can't push to this repository.")
	}
	if perm == lfsWrite && repo.Archived {
		return lfsFail(http.StatusForbidden, "The repository is archived.")
	}
	return f(context.WithValue(ctx, repoKey, repo), repo, perms)
}

// LFS serves the git-lfs protocol.
func (s *Server) LFS() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := s.serveLFS(w, r); err != nil {
			var e *lfsError
			if !errors.As(err, &e) {
				if r.Context().Err() == nil {
					slog.ErrorContext(r.Context(), "lfs", "path", r.URL.Path, "err", err)
				}
				e = &lfsError{status: http.StatusInternalServerError, msg: "Something went wrong."}
			}
			if e.status == http.StatusUnauthorized {
				w.Header().Set("LFS-Authenticate", `Basic realm="hagane"`)
				w.Header().Set("WWW-Authenticate", `Basic realm="hagane"`)
			}
			body := map[string]any{"message": e.msg}
			for k, v := range e.body {
				body[k] = v
			}
			writeLFS(w, e.status, body)
		}
	})
}

func writeLFS(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", lfsJSON)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func readLFS(w http.ResponseWriter, r *http.Request, v any) error {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLFSRequest)).Decode(v)
	if err != nil && !errors.Is(err, io.EOF) {
		return lfsFail(http.StatusUnprocessableEntity, "The request isn't valid JSON: "+err.Error())
	}
	return nil
}

func (s *Server) serveLFS(w http.ResponseWriter, r *http.Request) error {
	m := lfsPath.FindStringSubmatch(r.URL.Path)
	if m == nil {
		return lfsFail(http.StatusNotFound, "Not found.")
	}
	owner, repo, rest := m[1], m[2], strings.Split(m[3], "/")
	// In maintenance, files are downloaded and locks listed and verified,
	// but nothing is uploaded, verified as uploaded, locked or unlocked.
	if !s.acceptingWrites() && (r.Method == http.MethodPut || m[3] == "objects/verify" ||
		(r.Method == http.MethodPost && rest[0] == "locks" && (len(rest) != 2 || rest[1] != "verify"))) {
		return s.lfsMaintenance(w)
	}
	if r.Method == http.MethodPost && m[3] == "objects/verify" {
		return s.lfsVerify(w, r, owner, repo) // it has a credential of its own
	}
	c, err := s.lfsAuth(r)
	if err != nil {
		return err
	}
	if c.p != nil && s.tenantLocked(r.Context(), c.p.Enterprise) {
		return lfsFail(http.StatusServiceUnavailable, tenantKeyUnavailable().Detail)
	}
	what := r.Method + " " + rest[0]
	if c.deploy && r.Method == http.MethodPost && rest[0] == "locks" && (len(rest) != 2 || rest[1] != "verify") {
		return lfsFail(http.StatusForbidden, "A deploy key can't lock files.")
	}
	switch {
	case s.blobs == nil && rest[0] == "objects":
		return lfsFail(http.StatusNotImplemented, "Git LFS isn't set up on this forge.")
	case what == "POST objects" && len(rest) == 2 && rest[1] == "batch":
		return s.lfsBatch(w, r, c, owner, repo)
	case what == "PUT objects" && len(rest) == 2 && lfsOID.MatchString(rest[1]):
		return s.lfsPut(w, r, c, owner, repo, rest[1])
	case what == "GET objects" && len(rest) == 2 && lfsOID.MatchString(rest[1]):
		return s.lfsGet(w, r, c, owner, repo, rest[1])
	case what == "GET locks" && len(rest) == 1:
		return s.lfsListLocks(w, r, c, owner, repo)
	case what == "POST locks" && len(rest) == 1:
		return s.lfsLock(w, r, c, owner, repo)
	case what == "POST locks" && len(rest) == 2 && rest[1] == "verify":
		return s.lfsVerifyLocks(w, r, c, owner, repo)
	case what == "POST locks" && len(rest) == 3 && rest[2] == "unlock":
		return s.lfsUnlock(w, r, c, owner, repo, rest[1])
	}
	return lfsFail(http.StatusNotFound, "Not found.")
}

// --- objects ---

type lfsPointer struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

type lfsAction struct {
	Href      string            `json:"href"`
	Header    map[string]string `json:"header,omitempty"`
	ExpiresIn int64             `json:"expires_in,omitempty"`
}

// lfsAction is what c does at href. A token from git-lfs-authenticate has to
// be in it: git-lfs sends that one only with the protocol's own requests,
// and would ask for a password for the files.
func (s *Server) lfsAction(c lfsCaller, href string, header map[string]string) lfsAction {
	a := lfsAction{Href: href, Header: header}
	if c.token != "" {
		if a.Header == nil {
			a.Header = map[string]string{}
		}
		a.Header["Authorization"] = "Bearer " + c.token
		a.ExpiresIn = max(int64(c.expires.Sub(s.now()).Seconds()), 1)
	}
	return a
}

type lfsObjectError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type lfsObject struct {
	lfsPointer
	// Authenticated has git-lfs send an action's own headers and no
	// credential: a bucket refuses a request with two.
	Authenticated bool                 `json:"authenticated,omitempty"`
	Actions       map[string]lfsAction `json:"actions,omitempty"`
	Error         *lfsObjectError      `json:"error,omitempty"`
}

func (s *Server) lfsBatch(w http.ResponseWriter, r *http.Request, c lfsCaller, owner, name string) error {
	var in struct {
		Operation string       `json:"operation"`
		Transfers []string     `json:"transfers"`
		Objects   []lfsPointer `json:"objects"`
		HashAlgo  string       `json:"hash_algo"`
	}
	if err := readLFS(w, r, &in); err != nil {
		return err
	}
	perm := lfsRead
	switch in.Operation {
	case "download":
	case "upload":
		if !s.acceptingWrites() {
			return s.lfsMaintenance(w)
		}
		perm = lfsWrite
	default:
		return lfsFail(http.StatusUnprocessableEntity, "The operation is upload or download.")
	}
	switch {
	case in.HashAlgo != "" && in.HashAlgo != "sha256":
		return lfsFail(http.StatusConflict, "Only sha256 is supported.")
	case len(in.Transfers) > 0 && !slices.Contains(in.Transfers, "basic"):
		return lfsFail(http.StatusUnprocessableEntity, "Only the basic transfer is supported.")
	case len(in.Objects) > maxLFSBatch:
		return lfsFail(http.StatusRequestEntityTooLarge, fmt.Sprintf("At most %d files at a time.", maxLFSBatch))
	}
	out := make([]lfsObject, len(in.Objects))
	direct := s.newLFSDirect(c, perm)
	err := s.lfsTx(r, c, owner, name, perm, func(ctx context.Context, repo *repoRow, _ []string) error {
		if perm == lfsRead {
			if err := s.lfsHidden(ctx, repo); err != nil {
				return err
			}
		}
		// A client can't decrypt what it would fetch from the store itself:
		// an enterprise with its own key has its files through Hagane.
		if direct.store != nil && s.tenantHasKey(ctx, repo.Enterprise) {
			direct.downloads, direct.uploads = false, false
		}
		rid := uuid.MustParse(repo.ID)
		oids := make([]string, len(in.Objects))
		for i, o := range in.Objects {
			oids[i] = o.OID
		}
		rows, err := q(ctx).LFSFind(ctx, db.LFSFindParams{Repo: rid, Oids: oids})
		if err != nil {
			return err
		}
		has, keys := map[string]int64{}, map[string]string{}
		for _, o := range rows {
			has[o.Oid], keys[o.Oid] = o.Size, o.BlobKey
		}
		var used int64
		var org db.RepoOrgStorageStateRow // the org's total and limit
		if err := direct.begin(ctx, repo, oids); err != nil {
			return err
		}
		if perm == lfsWrite {
			if used, err = q(ctx).LFSBytes(ctx, rid); err != nil {
				return err
			}
			used += direct.pending
			if org, err = q(ctx).RepoOrgStorageState(ctx, db.RepoOrgStorageStateParams{InstanceQuota: s.orgStorageQuota, Repo: rid}); err != nil {
				return err
			}
		}
		href := s.lfsBase(r) + "/" + repo.Owner + "/" + repo.Name + ".git/info/lfs/objects/"
		wanted := map[string]int64{}
		for i, o := range in.Objects {
			out[i].lfsPointer = o
			fail := func(code int, msg string) { out[i].Error = &lfsObjectError{Code: code, Message: msg} }
			size, ok := has[o.OID]
			switch {
			case !lfsOID.MatchString(o.OID) || o.Size < 0:
				fail(http.StatusUnprocessableEntity, "That isn't a SHA-256 and a size.")
			case ok && size != o.Size:
				fail(http.StatusUnprocessableEntity, fmt.Sprintf("The file is %d bytes, not %d.", size, o.Size))
			case perm == lfsRead && !ok:
				fail(http.StatusNotFound, "The file was never uploaded to this repository.")
			case perm == lfsRead && direct.downloads:
				a, err := direct.download(ctx, o.OID, keys[o.OID])
				if err != nil {
					return err
				}
				out[i].Authenticated, out[i].Actions = true, map[string]lfsAction{"download": a}
			case perm == lfsRead:
				out[i].Actions = map[string]lfsAction{"download": s.lfsAction(c, href+o.OID, nil)}
			case ok: // nothing to send
			case o.Size > s.lfsMaxObject:
				fail(http.StatusUnprocessableEntity, fmt.Sprintf("The file is over this forge's limit of %d bytes.", s.lfsMaxObject))
			default:
				first, twice := wanted[o.OID]
				if twice && first != o.Size {
					fail(http.StatusUnprocessableEntity, "The batch gives the file two sizes.")
					continue
				}
				if !twice {
					if used+o.Size > s.lfsQuota {
						fail(http.StatusInsufficientStorage, lfsFull)
						continue
					}
					if orgstorage.Refuses(org.Used, org.Quota, max(o.Size, 1)) {
						fail(http.StatusInsufficientStorage, orgstorage.Message(org.Used, org.Quota))
						continue
					}
					wanted[o.OID] = o.Size
					used += o.Size
					org.Used += o.Size
				}
				if direct.takes(o) {
					a, err := direct.upload(ctx, repo, o, href)
					if err != nil {
						return err
					}
					out[i].Authenticated, out[i].Actions = true, a
					continue
				}
				out[i].Actions = map[string]lfsAction{"upload": s.lfsAction(c, href+o.OID,
					map[string]string{"Content-Type": "application/octet-stream"})}
			}
		}
		if perm == lfsRead {
			var n, bytes int64
			for _, o := range out {
				if o.Error == nil {
					n, bytes = n+1, bytes+o.Size
				}
			}
			detail := map[string]any{"objects": n, "bytes": bytes, "direct": direct.downloads}
			if c.deploy {
				detail["deploy_key"] = c.key
			}
			if err := s.checkedSignal(ctx, r, signals.LFSDownload, repo, detail); err != nil {
				var p *Problem
				if errors.As(err, &p) {
					return lfsFail(p.Status, p.Detail)
				}
				return err
			}
		}
		return direct.start(ctx, repo)
	})
	if err != nil {
		return err
	}
	writeLFS(w, http.StatusOK, map[string]any{"transfer": "basic", "objects": out, "hash_algo": "sha256"})
	return nil
}

// lfsBase is Hagane's address: the one people use, or else r's.
func (s *Server) lfsBase(r *http.Request) string {
	if s.gitURL != "" {
		return strings.TrimSuffix(s.gitURL, "/")
	}
	if s.baseURL != "" {
		return strings.TrimSuffix(s.baseURL, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// ErrLFSBytes is why a file was refused.
var ErrLFSBytes = errors.New("the bytes aren't the file's")

// checkedReader reads r, and fails at its end unless it was size bytes
// with the hash oid: a blob store keeps nothing of a reader that fails.
type checkedReader struct {
	r    io.Reader
	sum  hash.Hash
	n    int64
	size int64
	oid  string
}

func newChecked(r io.Reader, oid string, size int64) *checkedReader {
	return &checkedReader{r: r, sum: sha256.New(), oid: oid, size: size}
}

func (c *checkedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.sum.Write(p[:n])
	c.n += int64(n)
	if c.n > c.size || errors.Is(err, io.EOF) && (c.n != c.size || hex.EncodeToString(c.sum.Sum(nil)) != c.oid) {
		return n, ErrLFSBytes
	}
	return n, err
}

func lfsKey(enterprise string, id uuid.UUID) string { return "lfs/" + enterprise + "/" + id.String() }

// putLFS stores a file's bytes under a key of their own, checked. The key
// is new each time, so nobody is linked to bytes another repo sent, and an
// old key's removal can't take new bytes.
func (s *Server) putLFS(ctx context.Context, enterprise, oid string, size int64, body io.Reader) (string, error) {
	key := lfsKey(enterprise, uuid.New())
	// An enterprise's files are its own, whichever of its repos sent them.
	if eid, err := uuid.Parse(enterprise); err == nil {
		ctx = secrets.ForEnterprise(ctx, eid)
	}
	if err := s.blobs.Put(ctx, key, newChecked(body, oid, size), size); err != nil {
		s.dropLFS(ctx, key)
		return "", err
	}
	return key, nil
}

func (s *Server) dropLFS(ctx context.Context, key string) {
	if err := s.blobs.Delete(context.WithoutCancel(ctx), key); err != nil {
		slog.WarnContext(ctx, "lfs: a refused file's blob", "key", key, "err", err)
	}
}

func (s *Server) lfsPut(w http.ResponseWriter, r *http.Request, c lfsCaller, owner, name, oid string) error {
	size := r.ContentLength
	switch {
	case size < 0:
		return lfsFail(http.StatusLengthRequired, "The upload needs a Content-Length.")
	case size > s.lfsMaxObject:
		return lfsFail(http.StatusRequestEntityTooLarge, fmt.Sprintf("The file is over this forge's limit of %d bytes.", s.lfsMaxObject))
	}
	full := lfsFail(http.StatusInsufficientStorage, lfsFull)
	// Checked before the bytes arrive, in a transaction that doesn't wait
	// for them, and again to link them.
	var enterprise string
	err := s.lfsTx(r, c, owner, name, lfsWrite, func(ctx context.Context, repo *repoRow, _ []string) error {
		enterprise = repo.Enterprise
		used, err := q(ctx).LFSBytes(ctx, uuid.MustParse(repo.ID))
		if err == nil && used+size > s.lfsQuota {
			return full
		}
		if err != nil {
			return err
		}
		// The batch saw room for it; a full org now takes nothing.
		org, err := q(ctx).RepoOrgStorageState(ctx, db.RepoOrgStorageStateParams{InstanceQuota: s.orgStorageQuota, Repo: uuid.MustParse(repo.ID)})
		if err == nil && orgstorage.Refuses(org.Used, org.Quota, 0) {
			return lfsFail(http.StatusInsufficientStorage, orgstorage.Message(org.Used, org.Quota))
		}
		return err
	})
	if err != nil {
		return err
	}
	key, err := s.putLFS(r.Context(), enterprise, oid, size, r.Body)
	if errors.Is(err, ErrLFSBytes) {
		return lfsFail(http.StatusUnprocessableEntity, "The bytes aren't the file's: its hash or size differs.")
	}
	if err != nil {
		return err
	}
	linked := false
	err = s.lfsTx(r, c, owner, name, lfsWrite, func(ctx context.Context, repo *repoRow, _ []string) error {
		got, err := q(ctx).LFSAdd(ctx, db.LFSAddParams{Repo: uuid.MustParse(repo.ID), Oid: oid, Size: size, Key: key, Quota: s.lfsQuota, Now: s.now()})
		if err != nil {
			return err
		}
		switch got {
		case "quota":
			return full
		case "linked":
			if err := s.recordUpload(ctx, c, repo, oid, size); err != nil {
				return err
			}
		}
		linked = true
		return nil
	})
	if err != nil {
		// A commit that failed may have happened: its blob stays.
		if !linked {
			s.dropLFS(r.Context(), key)
		}
		return err
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

func (s *Server) lfsGet(w http.ResponseWriter, r *http.Request, c lfsCaller, owner, name, oid string) error {
	var o db.LFSFindRow
	err := s.lfsTx(r, c, owner, name, lfsRead, func(ctx context.Context, repo *repoRow, _ []string) error {
		if err := s.lfsHidden(ctx, repo); err != nil {
			return err
		}
		var err error
		o, err = s.findLFS(ctx, repo, oid)
		return err
	})
	if err != nil {
		return err
	}
	body, err := s.blobs.Get(r.Context(), o.BlobKey)
	if err != nil {
		return err
	}
	return sendLFS(w, body, o, oid)
}

// lfsHidden refuses an agent the download of a repo's Git LFS files when
// the repo hides any file from agents (docs/design/agent-hidden-files.md):
// an object is asked for by id, and nothing says which pointer it is
// behind, so none is given, as git itself isn't.
func (s *Server) lfsHidden(ctx context.Context, repo *repoRow) error {
	hid, err := s.hiddenFor(ctx, repo.ID)
	if err != nil {
		return err
	}
	if hid != nil {
		return lfsFail(http.StatusForbidden, "This repository hides files from agents, so an agent can't download its Git LFS files.")
	}
	return nil
}

func (s *Server) findLFS(ctx context.Context, repo *repoRow, oid string) (db.LFSFindRow, error) {
	rows, err := q(ctx).LFSFind(ctx, db.LFSFindParams{Repo: uuid.MustParse(repo.ID), Oids: []string{oid}})
	if err != nil {
		return db.LFSFindRow{}, err
	}
	if len(rows) == 0 {
		return db.LFSFindRow{}, lfsFail(http.StatusNotFound, "The file was never uploaded to this repository.")
	}
	return rows[0], nil
}

// sendLFS sends a file, as inert as getRawBlob's.
func sendLFS(w http.ResponseWriter, body io.ReadCloser, o db.LFSFindRow, name string) error {
	defer body.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(o.Size, 10))
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", `"`+o.Oid+`"`)
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, body); err != nil {
		slog.Warn("lfs: a download broke off", "oid", o.Oid, "err", err)
		panic(http.ErrAbortHandler) // the headers are sent
	}
	return nil
}

// ImportLFS stores a file of a repo that's being imported: for the
// importer's worker, for no one signed in. It says false when the repo's
// quota has no room for it.
func (s *Server) ImportLFS(ctx context.Context, repo, enterprise uuid.UUID, oid string, size int64, body io.Reader) (bool, error) {
	if s.blobs == nil {
		return false, errors.New("lfs: no blob store")
	}
	if !lfsOID.MatchString(oid) || size < 0 {
		return false, fmt.Errorf("lfs: %q of %d bytes isn't a file", oid, size)
	}
	if size > s.lfsMaxObject {
		return false, nil
	}
	key, err := s.putLFS(ctx, enterprise.String(), oid, size, body)
	if err != nil {
		return false, err
	}
	got, err := s.store.Queries().LFSImport(ctx, db.LFSImportParams{Repo: repo, Oid: oid, Size: size, Key: key, Quota: s.lfsQuota, Now: s.now()})
	if err != nil || got == "quota" {
		s.dropLFS(ctx, key)
	}
	return got != "quota" && err == nil, err
}

// --- pull requests from forks ---

const (
	pointerLine = `^oid sha256:[0-9a-f]{64}$`
	maxPointers = 10000
	// maxCarryCommits is how many of a pull request's commits, before its
	// head, are searched for files later ones replaced.
	maxCarryCommits = 50
)

// carryLFS gives to the files from has that the pointers at commit, as at
// has it, name: for a pull request's number, or for good when it's 0.
func (s *Server) carryLFS(ctx context.Context, from, to, at RepoKey, commit string, number int64) error {
	source, target := uuid.MustParse(from.ID), uuid.MustParse(to.ID)
	if lacks, err := s.store.Queries().LFSLacks(ctx, db.LFSLacksParams{Source: source, Target: target}); err != nil || !lacks {
		return err // as nearly always: no LFS, or nothing new
	}
	res, err := s.git.Grep(AsService(ctx), at, commit, GrepQuery{Pattern: pointerLine, Max: maxPointers})
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var oids []string
	for _, m := range res.Matches {
		if oid := strings.TrimPrefix(strings.TrimSpace(m.Text), "oid sha256:"); lfsOID.MatchString(oid) && !seen[oid] {
			seen[oid] = true
			oids = append(oids, oid)
		}
	}
	if res.Truncated {
		slog.WarnContext(ctx, "lfs: too many pointers to carry them all", "from", from.ID, "to", to.ID, "commit", commit)
	}
	if len(oids) == 0 {
		return nil
	}
	arg := db.LFSCarryParams{Source: source, Target: target, Oids: oids, Now: s.now()}
	if number != 0 {
		arg.Pull = &number
	}
	missing, err := s.store.Queries().LFSCarry(ctx, arg)
	if missing > 0 {
		slog.InfoContext(ctx, "lfs: files neither repo has", "from", from.ID, "to", to.ID, "commit", commit, "files", missing)
	}
	return err
}

// giveLFS gives a fork, for good, the files of its upstream's that the
// commits it just took name: those from old to tip.
func (s *Server) giveLFS(ctx context.Context, up, fork RepoKey, old, tip string) {
	err := s.carryLFS(ctx, up, fork, fork, tip, 0)
	if err == nil {
		err = s.carryPull(ctx, fork, up, 0, old, tip)
	}
	if err != nil {
		slog.WarnContext(ctx, "lfs: the upstream's files", "repo", fork.ID, "err", err)
	}
}

// carryPull gives the base the files a pull request's commits name, once
// they're mirrored: those its head had were given before.
func (s *Server) carryPull(ctx context.Context, base, head RepoKey, number int64, baseSHA, tip string) error {
	if baseSHA == "" {
		return nil
	}
	if lacks, err := s.store.Queries().LFSLacks(ctx, db.LFSLacksParams{Source: uuid.MustParse(head.ID), Target: uuid.MustParse(base.ID)}); err != nil || !lacks {
		return err
	}
	view, _, err := s.git.CompareView(AsService(ctx), base, baseSHA, tip, true, false)
	if err != nil {
		return err
	}
	n := 0
	for _, c := range view.Commits {
		if c.Id == tip {
			continue
		}
		if n++; n > maxCarryCommits {
			break
		}
		if err := s.carryLFS(ctx, head, base, base, c.Id, number); err != nil {
			return err
		}
	}
	return nil
}

// --- locks ---

func lfsLockJSON(l db.LFSLocksRow) map[string]any {
	return map[string]any{"id": l.ID.String(), "path": l.Path, "locked_at": l.CreatedAt, "owner": map[string]any{"name": l.OwnerLogin}}
}

// lfsPage is a page of the repo's locks, and the next one's cursor.
func (s *Server) lfsPage(ctx context.Context, repo *repoRow, arg db.LFSLocksParams, cursor string, limit int) ([]db.LFSLocksRow, string, error) {
	off := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 || n > 1<<30 {
			return nil, "", lfsFail(http.StatusUnprocessableEntity, "That isn't a cursor.")
		}
		off = n
	}
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	arg.Repo, arg.Off, arg.Lim = uuid.MustParse(repo.ID), int32(off), int32(limit+1)
	rows, err := q(ctx).LFSLocks(ctx, arg)
	if err != nil || len(rows) <= limit {
		return rows, "", err
	}
	return rows[:limit], strconv.Itoa(off + limit), nil
}

func (s *Server) lfsListLocks(w http.ResponseWriter, r *http.Request, c lfsCaller, owner, name string) error {
	p := r.URL.Query()
	arg := db.LFSLocksParams{Path: p.Get("path")}
	if v := p.Get("id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			writeLFS(w, http.StatusOK, map[string]any{"locks": []any{}})
			return nil
		}
		arg.ID = &id
	}
	limit, _ := strconv.Atoi(p.Get("limit"))
	out := map[string]any{}
	err := s.lfsTx(r, c, owner, name, lfsRead, func(ctx context.Context, repo *repoRow, _ []string) error {
		rows, next, err := s.lfsPage(ctx, repo, arg, p.Get("cursor"), limit)
		if err != nil {
			return err
		}
		hid, err := s.hiddenFor(ctx, repo.ID)
		if err != nil {
			return err
		}
		locks := []any{}
		for _, l := range rows {
			if !hid.Hidden(l.Path) {
				locks = append(locks, lfsLockJSON(l))
			}
		}
		if out["locks"] = locks; next != "" {
			out["next_cursor"] = next
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeLFS(w, http.StatusOK, out)
	return nil
}

func (s *Server) lfsVerifyLocks(w http.ResponseWriter, r *http.Request, c lfsCaller, owner, name string) error {
	var in struct {
		Cursor string `json:"cursor"`
		Limit  int    `json:"limit"`
	}
	if err := readLFS(w, r, &in); err != nil {
		return err
	}
	ours, theirs := []any{}, []any{}
	out := map[string]any{}
	err := s.lfsTx(r, c, owner, name, lfsWrite, func(ctx context.Context, repo *repoRow, _ []string) error {
		rows, next, err := s.lfsPage(ctx, repo, db.LFSLocksParams{}, in.Cursor, in.Limit)
		if err != nil {
			return err
		}
		hid, err := s.hiddenFor(ctx, repo.ID)
		if err != nil {
			return err
		}
		for _, l := range rows {
			if hid.Hidden(l.Path) {
				continue
			}
			if c.p != nil && l.OwnerID.String() == c.p.ID {
				ours = append(ours, lfsLockJSON(l))
			} else {
				theirs = append(theirs, lfsLockJSON(l))
			}
		}
		if next != "" {
			out["next_cursor"] = next
		}
		return err
	})
	if err != nil {
		return err
	}
	out["ours"], out["theirs"] = ours, theirs
	writeLFS(w, http.StatusOK, out)
	return nil
}

func (s *Server) lfsLock(w http.ResponseWriter, r *http.Request, c lfsCaller, owner, name string) error {
	var in struct {
		Path string `json:"path"`
		Ref  struct {
			Name string `json:"name"`
		} `json:"ref"`
	}
	if err := readLFS(w, r, &in); err != nil {
		return err
	}
	if checkPath(in.Path) != nil || len(in.Path) > 4096 || in.Path == "" || len(in.Ref.Name) > 255 {
		return lfsFail(http.StatusUnprocessableEntity, "That isn't a file's path.")
	}
	var lock db.LFSLocksRow
	err := s.lfsTx(r, c, owner, name, lfsWrite, func(ctx context.Context, repo *repoRow, _ []string) error {
		id, rid := uuid.New(), uuid.MustParse(repo.ID)
		n, err := q(ctx).LFSLock(ctx, db.LFSLockParams{ID: id, Repo: rid, Path: in.Path, Ref: in.Ref.Name, Owner: uuid.MustParse(c.p.ID), Now: s.now()})
		if err != nil {
			return err
		}
		rows, _, err := s.lfsPage(ctx, repo, db.LFSLocksParams{Path: in.Path}, "", 1)
		if err != nil {
			return err
		}
		if n == 0 {
			e := &lfsError{status: http.StatusConflict, msg: "The file is locked already."}
			if len(rows) > 0 {
				e.body = map[string]any{"lock": lfsLockJSON(rows[0])}
			}
			return e
		}
		lock = rows[0]
		return s.record(ctx, AuditRecord{Event: "lfs.lock.created", Operation: "lfsLock", Resource: "repo:" + repo.ID,
			Detail: map[string]any{"path": in.Path, "lock": id}}, "")
	})
	if err != nil {
		return err
	}
	writeLFS(w, http.StatusCreated, map[string]any{"lock": lfsLockJSON(lock)})
	return nil
}

func (s *Server) lfsUnlock(w http.ResponseWriter, r *http.Request, c lfsCaller, owner, name, lock string) error {
	var in struct {
		Force bool `json:"force"`
	}
	if err := readLFS(w, r, &in); err != nil {
		return err
	}
	none := lfsFail(http.StatusNotFound, "There's no such lock.")
	id, err := uuid.Parse(lock)
	if err != nil {
		return none
	}
	var was db.LFSLocksRow
	err = s.lfsTx(r, c, owner, name, lfsWrite, func(ctx context.Context, repo *repoRow, perms []string) error {
		rows, _, err := s.lfsPage(ctx, repo, db.LFSLocksParams{ID: &id}, "", 1)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return none
		}
		was = rows[0]
		if was.OwnerID.String() != c.p.ID {
			if !in.Force {
				return lfsFail(http.StatusForbidden, "The lock is "+was.OwnerLogin+"'s. A repository admin can remove it with --force.")
			}
			if !slices.Contains(perms, lfsUnlockAll) {
				return lfsFail(http.StatusForbidden, "The lock is "+was.OwnerLogin+"'s. Only a repository admin can remove it.")
			}
		}
		n, err := q(ctx).LFSUnlock(ctx, db.LFSUnlockParams{ID: id, Repo: uuid.MustParse(repo.ID)})
		if err != nil {
			return err
		}
		if n == 0 {
			return none
		}
		return s.record(ctx, AuditRecord{Event: "lfs.lock.deleted", Operation: "lfsUnlock", Resource: "repo:" + repo.ID,
			Detail: map[string]any{"path": was.Path, "lock": id, "owner": was.OwnerLogin}}, "")
	})
	if err != nil {
		return err
	}
	writeLFS(w, http.StatusOK, map[string]any{"lock": lfsLockJSON(was)})
	return nil
}

// --- the API, for the code view ---

func (s *Server) lfsFor(ctx context.Context, oid string) (db.LFSFindRow, error) {
	o, err := s.findLFS(ctx, s.repoFrom(ctx), oid)
	var e *lfsError
	if errors.As(err, &e) {
		return o, problem(e.status, "not_found", e.msg)
	}
	if err != nil {
		return o, internalError(err)
	}
	return o, nil
}

func (s *Server) GetLfsObject(ctx context.Context, req api.GetLfsObjectRequestObject) (api.GetLfsObjectResponseObject, error) {
	if err := s.lfsAPIHidden(ctx); err != nil {
		return nil, err
	}
	o, err := s.lfsFor(ctx, req.Oid)
	if err != nil {
		return nil, err
	}
	out := api.LfsObject{Oid: o.Oid, Size: o.Size}
	if req.Params.Path != "" {
		rows, _, err := s.lfsPage(ctx, s.repoFrom(ctx), db.LFSLocksParams{Path: req.Params.Path}, "", 1)
		if err != nil {
			return nil, internalError(err)
		}
		if len(rows) > 0 {
			out.Lock = api.LfsLock{Id: rows[0].ID, Path: rows[0].Path, Owner: rows[0].OwnerLogin, LockedAt: rows[0].CreatedAt}
		}
	}
	return api.GetLfsObject200JSONResponse(out), nil
}

// lfsAPIHidden refuses an agent the REST API's Git LFS reads (an object,
// its download) on a repo that hides files from agents, as lfsHidden does
// git-lfs's.
func (s *Server) lfsAPIHidden(ctx context.Context) error {
	hid, err := s.hidden(ctx)
	if err != nil {
		return err
	}
	if hid != nil {
		return problem(http.StatusForbidden, "hidden_from_agents",
			"This repository hides files from agents, so an agent can't read its Git LFS files.")
	}
	return nil
}

func (s *Server) DownloadLfsObject(ctx context.Context, req api.DownloadLfsObjectRequestObject) (api.DownloadLfsObjectResponseObject, error) {
	if s.blobs == nil {
		return nil, notFound()
	}
	if err := s.lfsAPIHidden(ctx); err != nil {
		return nil, err
	}
	o, err := s.lfsFor(ctx, req.Oid)
	if err != nil {
		return nil, err
	}
	// Read after the transaction, as getRawBlob's bytes are.
	body, err := s.blobs.Get(context.WithoutCancel(ctx), o.BlobKey)
	if err != nil {
		return nil, internalError(err)
	}
	name := fileName(req.Params.Name)
	if name == "" {
		name = o.Oid
	}
	return lfsBody{body, o, name}, nil
}

type lfsBody struct {
	body io.ReadCloser
	o    db.LFSFindRow
	name string
}

func (b lfsBody) VisitDownloadLfsObjectResponse(w http.ResponseWriter) error {
	return sendLFS(w, b.body, b.o, b.name)
}

// lfsMaintenance refuses an LFS write in maintenance: 503, which git-lfs
// retries after Retry-After, with the reason, which it shows.
func (s *Server) lfsMaintenance(w http.ResponseWriter) error {
	st := s.maintenanceState()
	w.Header().Set("Retry-After", retryAfterSeconds(st, s.now()))
	return lfsFail(http.StatusServiceUnavailable, st.Message())
}
