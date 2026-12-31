package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/store/db"
)

// An imported repo's Git LFS files (docs/design/importers.md §2): those any
// commit that arrived names, less those here already, so that a worker
// that takes over goes on, and a sync brings only what is new. A file is
// kept only if its bytes have the hash its pointer gives.

const (
	importFileBatch = 50 // links asked for at once: they run out within the hour
	importFilesAt   = 4  // downloads at once
	importFileTries = 3
)

// lfsSource is where a repo's Git LFS files come from: GitHub's or
// GitLab's batch API, which are one API.
type lfsSource struct {
	forge string
	links func(context.Context, []importer.LFSObject) ([]importer.LFSLink, error)
	get   func(context.Context, importer.LFSLink) (io.ReadCloser, error)
}

// lfsSource signs in to the source for its Git LFS files.
func (j *importJob) lfsSource(ctx context.Context) (lfsSource, error) {
	if j.c.Kind == "gitlab" {
		c, p, _, err := j.gitlab(ctx)
		if err != nil {
			return lfsSource{}, err
		}
		return lfsSource{forge: "GitLab", get: c.LFSGet,
			links: func(ctx context.Context, fs []importer.LFSObject) ([]importer.LFSLink, error) {
				return c.LFSLinks(ctx, p.FullPath, fs)
			}}, nil
	}
	if giteaKind(j.c.Kind) {
		c, r, err := j.gitea(ctx)
		if err != nil {
			return lfsSource{}, err
		}
		return lfsSource{forge: c.Forge, get: c.LFSGet,
			links: func(ctx context.Context, fs []importer.LFSObject) ([]importer.LFSLink, error) {
				return c.LFSLinks(ctx, r.FullName, fs)
			}}, nil
	}
	c, r, _, err := j.source(ctx, map[string]string{"contents": "read", "metadata": "read"})
	if err != nil {
		return lfsSource{}, err
	}
	owner, name, _ := strings.Cut(r.FullName, "/")
	return lfsSource{forge: "GitHub", get: c.LFSGet,
		links: func(ctx context.Context, fs []importer.LFSObject) ([]importer.LFSLink, error) {
			return c.LFSLinks(ctx, owner, name, fs)
		}}, nil
}

type importFiles struct {
	*importJob
	src        lfsSource
	enterprise uuid.UUID
	total      int

	mu      sync.Mutex
	arrived int
	bytes   int64
	lost    int
	missing []api.ImportFile
}

func (f *importFiles) lose(x importer.File, why string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost++; len(f.missing) < 20 {
		f.missing = append(f.missing, api.ImportFile{Oid: x.OID, Path: cut(x.Path, 300), Size: x.Size, Why: why})
	}
}

// reserve takes room for a file, or says there is none.
func (f *importFiles) reserve(size int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bytes+size > f.s.lfsQuota {
		return false
	}
	f.bytes += size
	return true
}

func (f *importFiles) release(size int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bytes -= size
}

func (f *importFiles) report() api.ImportReport {
	return api.ImportReport{Lfs: &api.ImportFiles{Source: f.total, Arrived: f.arrived, Bytes: f.bytes, Missing: append([]api.ImportFile{}, f.missing...)}}
}

// refuse is why the repo fails, when it may not do without the lost ones.
func (f *importFiles) refuse() error {
	// Downloads run at once, so missing is in no fixed order: name the
	// first by path, the same one each time.
	x := slices.MinFunc(f.missing, func(a, b api.ImportFile) int { return strings.Compare(a.Path, b.Path) })
	more := ""
	if f.lost > 1 {
		more = fmt.Sprintf(" It is one of %d.", f.lost)
	}
	return importFatal(fmt.Sprintf("A Git LFS file can't come, %s: %s%s Accept missing files to import it all the same, or see to them and try again.", x.Path, x.Why, more))
}

func (j *importJob) files(ctx context.Context) error {
	all, whole, err := j.git.ImportFiles(ctx, j.c.GitdbID)
	if errors.Is(err, importer.ErrBusy) {
		return importLater{at: j.s.now().Add(time.Minute)}
	}
	if err != nil {
		return err
	}
	if !whole {
		return importFatal(fmt.Sprintf("Its history names more than %d Git LFS files, which is more than can be brought.", len(all)))
	}
	if len(all) == 0 {
		return j.phase(ctx, "scan", 0, "", api.ImportReport{})
	}
	eid, err := j.q.ImportEnterprise(ctx, db.ImportEnterpriseParams{ID: j.c.ID, Lease: j.c.Lease})
	if err := held(eid != uuid.Nil, err); err != nil {
		return err
	}
	rows, err := j.q.ImportFiles(ctx, db.ImportFilesParams{ID: j.c.ID, Lease: j.c.Lease})
	if err != nil {
		return err
	}
	f := &importFiles{importJob: j, enterprise: eid, total: len(all)}
	here := map[string]bool{}
	for _, r := range rows {
		here[r.Oid] = true
		f.bytes += r.Size
	}
	var want []importer.File
	var size int64
	for _, x := range all {
		switch {
		case here[x.OID]:
			f.arrived++
		case j.s.blobs == nil:
			f.lose(x, "This server has nowhere to keep Git LFS files.")
		case x.Size > j.s.lfsMaxObject:
			f.lose(x, fmt.Sprintf("It is %s, and a file here is at most %s.", sizeOf(x.Size), sizeOf(j.s.lfsMaxObject)))
		default:
			want = append(want, x)
			size += x.Size
		}
	}
	if !j.c.AcceptMissingLfs {
		// Known before anything is downloaded.
		if f.lost > 0 {
			return f.refuse()
		}
		if f.bytes+size > j.s.lfsQuota {
			return importFatal(fmt.Sprintf("Its Git LFS files take %s, and a repository here has room for %s. Accept missing files to bring what fits.",
				sizeOf(f.bytes+size), sizeOf(j.s.lfsQuota)))
		}
	}
	if len(want) > 0 {
		if f.src, err = j.lfsSource(ctx); err != nil {
			return err
		}
	}
	for part := range slices.Chunk(want, importFileBatch) {
		if err := f.bring(ctx, part); err != nil {
			return err
		}
		// Said as it goes, which also begins the count of tries again.
		if err := j.phase(ctx, "lfs", 0, "", f.report()); err != nil {
			return err
		}
	}
	if f.lost > 0 && !j.c.AcceptMissingLfs {
		return f.refuse()
	}
	return j.phase(ctx, "scan", 0, "", f.report())
}

// links asks the source for files' links, by hash. refused is why it gives none
// at all: Git LFS is off there, or its bandwidth is used up.
func (f *importFiles) links(ctx context.Context, part []importer.File) (links map[string]importer.LFSLink, refused string, err error) {
	ask := make([]importer.LFSObject, len(part))
	for i, x := range part {
		ask[i] = importer.LFSObject{OID: x.OID, Size: x.Size}
	}
	ls, err := f.src.links(ctx, ask)
	if n := importer.Status(err); n >= 400 && n < 500 && n != http.StatusUnauthorized && n != http.StatusRequestTimeout {
		return nil, sourceError(err), nil
	}
	links = map[string]importer.LFSLink{}
	for _, l := range ls {
		links[l.OID] = l
	}
	return links, "", err
}

func (f *importFiles) bring(ctx context.Context, part []importer.File) error {
	links, refused, err := f.links(ctx, part)
	if err != nil {
		return err
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(importFilesAt)
	for _, x := range part {
		if refused != "" {
			f.lose(x, refused)
			continue
		}
		g.Go(func() error { return f.one(gctx, x, links[x.OID]) })
	}
	return g.Wait()
}

// one brings a file, with a new link for each try after the first. What
// isn't the file's own fault is an error, for the repo to be tried again.
func (f *importFiles) one(ctx context.Context, x importer.File, l importer.LFSLink) error {
	if !f.reserve(x.Size) {
		f.lose(x, fmt.Sprintf("There is no room: a repository here has %s.", sizeOf(f.s.lfsQuota)))
		return nil
	}
	why := ""
	var err error
	for try := 1; ; try++ {
		var again bool
		if why, again, err = f.try(ctx, x, l); err == nil && why == "" {
			f.mu.Lock()
			f.arrived++
			f.mu.Unlock()
			return nil
		}
		if !again || try == importFileTries || ctx.Err() != nil {
			break
		}
		ls, refused, lerr := f.links(ctx, []importer.File{x})
		if lerr != nil || refused != "" {
			why, err = refused, lerr
			break
		}
		l = ls[x.OID]
	}
	f.release(x.Size)
	if err == nil {
		f.lose(x, why)
	}
	return err
}

// try downloads a file once. why is what is wrong with the file, and err
// with anything else; again says another link may do better.
func (f *importFiles) try(ctx context.Context, x importer.File, l importer.LFSLink) (why string, again bool, err error) {
	none := f.src.forge + " doesn't have it."
	switch {
	case l.Error != nil && (l.Error.Code == http.StatusNotFound || l.Error.Code == http.StatusGone):
		return none, false, nil
	case l.Error != nil && l.Error.Code >= 500:
		return "", true, fmt.Errorf("%s answered %d for a Git LFS file", f.src.forge, l.Error.Code)
	case l.Error != nil:
		return f.src.forge + " refused it: " + cut(strings.ToValidUTF8(l.Error.Message, ""), 200), false, nil
	case l.Actions.Download == nil:
		return none, false, nil
	}
	body, err := f.src.get(ctx, l)
	if n := importer.Status(err); n == http.StatusNotFound || n == http.StatusGone {
		return none, false, nil
	}
	if err != nil {
		return "", true, lfsAway{err}
	}
	defer func() { _ = body.Close() }()
	ok, err := f.s.ImportLFS(ctx, f.c.RepoID, f.enterprise, x.OID, x.Size, body)
	switch {
	case errors.Is(err, ErrLFSBytes):
		return "What " + f.src.forge + " sent isn't the file its pointer names.", true, nil
	case err != nil:
		return "", true, err
	case !ok:
		return "There is no room for it.", false, nil
	}
	return "", false, nil
}

// lfsAway is a storage server's failure. Its status isn't the source's
// refusal, which would end the import.
type lfsAway struct{ err error }

func (e lfsAway) Error() string { return "Git LFS files didn't download: " + e.err.Error() }

// sizeOf is a size for people: "1.5 GiB".
func sizeOf(n int64) string {
	v, u := float64(n), "bytes"
	for _, x := range []string{"KiB", "MiB", "GiB", "TiB"} {
		if v < 1024 {
			break
		}
		v, u = v/1024, x
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + " " + u
}
