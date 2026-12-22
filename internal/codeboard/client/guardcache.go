package client

import (
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

// The client daemon answers hook-guard calls itself
// (docs/decisions/hook-guard-daemon.md). A guardCache keeps warm what each
// call would otherwise read again: the opened repository, the graph status
// with its files as a set, and HEAD's blobs. Session markers stay on disk,
// shared with the in-process hook.

const (
	// guardEntryTTL: entries unused for this long are dropped.
	guardEntryTTL = time.Hour
	// maxGuardDirs bounds the remembered working directories.
	maxGuardDirs = 1024
)

type guardCache struct {
	mu      sync.Mutex
	dirs    map[string]string // working directory: worktree root
	entries map[string]*guardEntry
	swept   time.Time
	now     func() time.Time
}

func newGuardCache() *guardCache {
	return &guardCache{dirs: map[string]string{}, entries: map[string]*guardEntry{}, now: time.Now}
}

// guardEntry is one worktree's warm state. Its mutex serializes calls:
// go-git's repository is not safe for concurrent reads.
type guardEntry struct {
	mu    sync.Mutex
	repo  *Repo
	guard Guard
	used  time.Time

	// status is graph.json as of statSize and statMod; files its Files.
	statSize int64
	statMod  time.Time
	statOK   bool
	status   GraphStatus
	files    map[string]struct{}

	// blobs are HEAD's blobs (and absences) for the files asked about, at
	// blobsAt.
	blobsAt plumbing.Hash
	blobs   map[string]blobLookup
}

type blobLookup struct {
	blob blobInfo
	ok   bool
}

// Decide answers one hook call as `codeboard client hook-guard` would.
// The payload's cwd must be absolute: the daemon's own directory means
// nothing to a session.
func (c *guardCache) Decide(in GuardInput, strict bool) string {
	if in.Cwd == "" || !filepath.IsAbs(in.Cwd) || in.SessionID == "" {
		return ""
	}
	now := c.now()
	e := c.entry(filepath.Clean(in.Cwd), now)
	if e == nil {
		return ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.used = now
	e.refreshStatus()
	head, _ := e.repo.Head()
	st := e.status
	o := GuardOptions{Strict: strict, Root: e.repo.Root, Head: head, Now: now, Status: &st,
		InGraph:   func(rel string) bool { _, ok := e.files[rel]; return ok },
		Unchanged: func(rel string) bool { return e.unchanged(head, rel) }}
	return e.guard.Decide(in, o)
}

// entry is the worktree containing dir, opened on first use; nil outside
// a repository.
func (c *guardCache) entry(dir string, now time.Time) *guardEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.swept) > time.Minute {
		c.swept = now
		for root, e := range c.entries {
			if e.mu.TryLock() {
				stale := now.Sub(e.used) > guardEntryTTL
				e.mu.Unlock()
				if stale {
					delete(c.entries, root)
				}
			}
		}
		for d, root := range c.dirs {
			if _, ok := c.entries[root]; !ok {
				delete(c.dirs, d)
			}
		}
	}
	if root, ok := c.dirs[dir]; ok {
		if e, ok := c.entries[root]; ok {
			return e
		}
	}
	repo, err := OpenRepo(dir)
	if err != nil {
		return nil
	}
	if e, ok := c.entries[repo.Root]; ok {
		c.remember(dir, repo.Root)
		return e
	}
	guard, err := DefaultGuard(repo.GitDir)
	if err != nil {
		return nil
	}
	e := &guardEntry{repo: repo, guard: guard, used: now}
	c.entries[repo.Root] = e
	c.remember(dir, repo.Root)
	return e
}

func (c *guardCache) remember(dir, root string) {
	if len(c.dirs) >= maxGuardDirs {
		clear(c.dirs)
	}
	c.dirs[dir] = root
}

// refreshStatus reloads graph.json when its size or modification time
// changed since it was read.
func (e *guardEntry) refreshStatus() {
	fi, err := os.Stat(filepath.Join(e.guard.Dir, "graph.json"))
	if err != nil {
		e.statOK, e.status, e.files = false, GraphStatus{}, nil
		return
	}
	if e.statOK && fi.Size() == e.statSize && fi.ModTime().Equal(e.statMod) {
		return
	}
	st, ok := e.guard.Status()
	e.statOK, e.statSize, e.statMod, e.status = ok, fi.Size(), fi.ModTime(), st
	e.files = make(map[string]struct{}, len(st.Files))
	for _, f := range st.Files {
		e.files[f] = struct{}{}
	}
}

// unchanged is Repo.Unchanged with HEAD's side cached per commit. The
// working copy is hashed every time.
func (e *guardEntry) unchanged(head Head, rel string) bool {
	if head.Commit == "" {
		return false
	}
	at := plumbing.NewHash(head.Commit)
	if at != e.blobsAt || e.blobs == nil {
		e.blobsAt, e.blobs = at, map[string]blobLookup{}
	}
	l, ok := e.blobs[rel]
	if !ok {
		l.blob, l.ok = e.repo.commitBlob(at, rel)
		e.blobs[rel] = l
	}
	return l.ok && e.repo.matchesBlob(rel, l.blob)
}
