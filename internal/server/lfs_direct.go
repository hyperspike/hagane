package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Git LFS straight to and from the blob store (00127, docs/design/lfs.md
// §3, §4): the batch gives URLs signed for the bucket. An upload goes to a
// key of its own, and its URL takes only the file's bytes, which the store
// checks. The client then says it's done (verify), and the file is linked.

const (
	// lfsURLTTL is how long a signed URL may be used to start a transfer.
	lfsURLTTL = 15 * time.Minute
	// lfsUploadTTL is how long after the batch an upload may be finished.
	// It's longer than any transfer should take, as a late one is garbage
	// that nothing finds.
	lfsUploadTTL = 24 * time.Hour
	// maxLFSUploads is how many uploads of one file a repo may have in a
	// day; past it the file goes through Hagane, which leaves nothing in
	// the store that the quota doesn't count.
	maxLFSUploads = 10
	// lfsUploadHeader has the secret verify needs. It isn't Authorization:
	// git's http.extraHeader, as checkout sets it, would add another.
	lfsUploadHeader = "Hagane-Upload"
)

// CheckLFSUploads lets clients upload to the blob store itself once it has
// been seen to check what they send. A store that can't be asked is asked
// again after a while; until then uploads go through Hagane.
func (s *Server) CheckLFSUploads(ctx context.Context, again time.Duration) {
	d, ok := s.blobs.(blobstore.Direct)
	if !ok || !s.lfsDirect {
		return
	}
	for {
		err := d.CheckDirect(ctx)
		switch {
		case err == nil:
			s.lfsUploads.Store(true)
			slog.InfoContext(ctx, "git lfs: files go straight to and from the store", "store", d.Name())
			return
		case errors.Is(err, blobstore.ErrUnchecked):
			slog.WarnContext(ctx, "git lfs: uploads go through Hagane, and downloads straight from the store", "store", d.Name(), "err", err)
			return
		}
		slog.WarnContext(ctx, "git lfs: uploads go through Hagane until the store can be checked", "store", d.Name(), "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(again):
		}
	}
}

// lfsDirect is what of a batch goes to the store itself.
type lfsDirect struct {
	s                  *Server
	c                  lfsCaller
	store              blobstore.Direct
	downloads, uploads bool
	// pending is the bytes of the repo's uploads under way, besides the
	// batch's own files; crowded are those of its files with too many.
	pending int64
	crowded []string
	secret  string
	actions map[string]map[string]lfsAction
	add     db.LFSStartParams
}

func (s *Server) newLFSDirect(c lfsCaller, perm string) *lfsDirect {
	d := &lfsDirect{s: s, c: c}
	store, ok := s.blobs.(blobstore.Direct)
	if !ok || !s.lfsDirect {
		return d
	}
	d.store = store
	d.downloads = perm == lfsRead
	// An SVID is good for minutes, and may be gone when its upload is done.
	d.uploads = perm == lfsWrite && s.lfsUploads.Load() && (c.cred == nil || c.cred.Kind == "token")
	return d
}

// begin has the repo's uploads to itself, for the batch's quota.
func (d *lfsDirect) begin(ctx context.Context, repo *repoRow, oids []string) error {
	if !d.uploads {
		return nil
	}
	row, err := q(ctx).LFSPending(ctx, db.LFSPendingParams{Repo: uuid.MustParse(repo.ID), Oids: oids, Many: maxLFSUploads, Now: d.s.now()})
	if err != nil {
		return err
	}
	d.pending, d.crowded, d.actions = row.Bytes, row.Crowded, map[string]map[string]lfsAction{}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	d.secret = base64.RawURLEncoding.EncodeToString(secret)
	return nil
}

func (d *lfsDirect) takes(o lfsPointer) bool {
	return d.uploads && o.Size > 0 && o.Size <= blobstore.MaxDirectPut && !slices.Contains(d.crowded, o.OID)
}

func (d *lfsDirect) download(ctx context.Context, oid, key string) (lfsAction, error) {
	href, err := d.store.PresignGet(ctx, key, oid, lfsURLTTL)
	return lfsAction{Href: href, ExpiresIn: int64(lfsURLTTL.Seconds())}, err
}

// upload is a file's upload and verify actions; start makes them good.
func (d *lfsDirect) upload(ctx context.Context, repo *repoRow, o lfsPointer, objects string) (map[string]lfsAction, error) {
	if a := d.actions[o.OID]; a != nil {
		return a, nil // the batch names it twice
	}
	sum, err := hex.DecodeString(o.OID)
	if err != nil {
		return nil, err
	}
	id := uuid.New()
	key := lfsKey(repo.Enterprise, id)
	href, header, err := d.store.PresignPut(ctx, key, sum, o.Size, lfsURLTTL)
	if err != nil {
		return nil, err
	}
	header["Content-Type"] = "application/octet-stream"
	a := map[string]lfsAction{
		"upload": {Href: href, Header: header, ExpiresIn: int64(lfsURLTTL.Seconds())},
		// No expiry: git-lfs would send the whole file again when a slow
		// upload outlasts it.
		"verify": {Href: objects + "verify?" + url.Values{"upload": {id.String()}}.Encode(), Header: map[string]string{lfsUploadHeader: d.secret}},
	}
	d.actions[o.OID] = a
	d.add.Ids, d.add.Oids = append(d.add.Ids, id), append(d.add.Oids, o.OID)
	d.add.Sizes, d.add.Keys = append(d.add.Sizes, o.Size), append(d.add.Keys, key)
	return a, nil
}

// start records the batch's uploads, before the client is told of them.
func (d *lfsDirect) start(ctx context.Context, repo *repoRow) error {
	if len(d.add.Ids) == 0 {
		return nil
	}
	d.add.Repo, d.add.SshKey, d.add.SecretHash, d.add.Expires = uuid.MustParse(repo.ID), d.c.key, hashSecret(d.secret), d.s.now().Add(lfsUploadTTL)
	if d.c.cred != nil {
		id, err := uuid.Parse(d.c.cred.ID)
		if err != nil {
			return err
		}
		d.add.Credential = &id
	}
	return q(ctx).LFSStart(ctx, d.add)
}

var errNoLFSUpload = lfsFail(http.StatusNotFound, "There's no such upload, or it took too long. Push again.")

// lfsVerify finishes an upload: the client says the store has the bytes.
func (s *Server) lfsVerify(w http.ResponseWriter, r *http.Request, owner, name string) error {
	var in lfsPointer
	if err := readLFS(w, r, &in); err != nil {
		return err
	}
	id, err := uuid.Parse(r.URL.Query().Get("upload"))
	direct, ok := s.blobs.(blobstore.Direct)
	if err != nil || !ok {
		return errNoLFSUpload
	}
	ctx := r.Context()
	up, err := s.store.Queries().LFSUpload(ctx, db.LFSUploadParams{ID: id, SecretHash: hashSecret(r.Header.Get(lfsUploadHeader)), Now: s.now()})
	if store.NotFound(err) {
		return errNoLFSUpload
	}
	if err != nil {
		return err
	}
	if in.OID != up.Oid || in.Size != up.Size {
		return lfsFail(http.StatusUnprocessableEntity, "The upload is of another file.")
	}
	c, err := s.lfsUploader(ctx, up)
	if err != nil {
		return err
	}
	if up.Result == "" {
		size, sum, err := direct.Stat(ctx, up.BlobKey)
		if errors.Is(err, blobstore.ErrNotFound) {
			return lfsFail(http.StatusNotFound, "The file never arrived.")
		}
		if err != nil {
			return err
		}
		want, _ := hex.DecodeString(up.Oid)
		if size != up.Size || sum != nil && !bytes.Equal(sum, want) {
			slog.ErrorContext(ctx, "lfs: the store took bytes that aren't the file's", "key", up.BlobKey, "oid", up.Oid, "size", size)
			return lfsFail(http.StatusUnprocessableEntity, "The bytes aren't the file's: its hash or size differs.")
		}
	}
	var got db.LFSFinishRow
	err = s.lfsTx(r, c, owner, name, lfsWrite, func(ctx context.Context, repo *repoRow, _ []string) error {
		if repo.ID != up.RepoID.String() {
			return errNoLFSUpload
		}
		var err error
		if got, err = q(ctx).LFSFinish(ctx, db.LFSFinishParams{ID: id, Quota: s.lfsQuota, Now: s.now()}); store.NotFound(err) {
			return errNoLFSUpload
		}
		if err != nil {
			return err
		}
		if got.First && got.Result == "linked" {
			return s.recordUpload(ctx, c, repo, up.Oid, up.Size)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if got.Result == "quota" { // which is kept, so not an error above
		return lfsFail(http.StatusInsufficientStorage, lfsFull)
	}
	writeLFS(w, http.StatusOK, map[string]any{})
	return nil
}

// lfsUploader is who began an upload, as they are now: with the same API
// token or SSH key, if it's still good, and on its repo alone.
func (s *Server) lfsUploader(ctx context.Context, up db.LFSUploadRow) (lfsCaller, error) {
	if up.CredentialID != uuid.Nil {
		p, cred, ok, err := s.live(ctx, registryCaller{cred: up.CredentialID})
		if err != nil {
			return lfsCaller{}, err
		}
		if !ok {
			return lfsCaller{}, lfsFail(http.StatusUnauthorized, "The token the upload began with isn't good any more.")
		}
		return lfsCaller{p: p, cred: cred}, nil
	}
	c := lfsCaller{key: up.SshKey, scope: &gitScope{Repos: []int64{up.RepoGitdb}, MaxRole: "write"}}
	if c.deploy = up.PrincipalID == uuid.Nil; c.deploy {
		return c, nil
	}
	var err error
	c.p, c.gid, err = s.gitPrincipal(ctx, up.PrincipalID)
	return c, err
}
