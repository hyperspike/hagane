// Package client runs beside a coding session: it watches the repository
// for commits, extracts each commit's code graph and sends the changes to
// the Codeboard server, and serves a local stdio MCP server that forwards
// to the server's tools. See docs/decisions/client.md.
package client

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// ErrNoCommits means HEAD points at an unborn branch.
var ErrNoCommits = errors.New("the repository has no commits yet")

// Repo is a local git repository, read with go-git.
type Repo struct {
	// cur is the open repository, replaced by Reopen.
	cur atomic.Pointer[git.Repository]
	// Root is the working tree; GitDir the directory holding HEAD (for a
	// linked worktree, its private git directory).
	Root, GitDir string
}

// git is the open repository.
func (r *Repo) git() *git.Repository { return r.cur.Load() }

// Reopen replaces the open repository with a fresh one. go-git reads the
// list of packfiles and their indexes once per open repository, so after
// git repacks (git gc, often run automatically after a commit or pull) the
// one a long-lived watcher holds reports "object not found" for HEAD, and
// "packfile not found" for every later commit, until it is reopened.
// Readers holding the old repository finish with it undisturbed.
func (r *Repo) Reopen() error {
	g, err := openGit(r.Root)
	if err != nil {
		return err
	}
	r.cur.Store(g)
	return nil
}

func openGit(dir string) (*git.Repository, error) {
	g, err := git.PlainOpenWithOptions(dir, &git.PlainOpenOptions{DetectDotGit: true, EnableDotGitCommonDir: true})
	if err != nil {
		return nil, fmt.Errorf("open git repository at %s: %w", dir, err)
	}
	return g, nil
}

// Ignored reports whether git ignores a path relative to dir, a directory
// in the working tree, by the .gitignore files and .git/info/exclude. A
// working tree holds build output a commit's tree never does (Cargo's
// target/), so reading it as the sync would read the commit leaves that out.
func (r *Repo) Ignored(dir string) (func(rel string) bool, error) {
	wt, err := r.git().Worktree()
	if err != nil {
		return nil, err
	}
	// go-git's working tree refuses paths under .git, so info/exclude is
	// read from the git directory: a linked worktree's is in the common one.
	ps := excludePatterns(r.GitDir)
	more, err := gitignore.ReadPatterns(wt.Filesystem, nil)
	if err != nil {
		return nil, fmt.Errorf("read ignore patterns: %w", err)
	}
	m := gitignore.NewMatcher(append(ps, more...))
	root, err := filepath.EvalSymlinks(r.Root)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return nil, err
	}
	prefix, err := filepath.Rel(root, abs)
	if err != nil || prefix == ".." || strings.HasPrefix(prefix, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%s is outside the working tree %s", dir, r.Root)
	}
	prefix = filepath.ToSlash(prefix)
	return func(rel string) bool {
		return m.Match(strings.Split(path.Join(prefix, rel), "/"), false)
	}, nil
}

// excludePatterns reads info/exclude from gitDir, or from the common
// directory a linked worktree's gitDir names.
func excludePatterns(gitDir string) []gitignore.Pattern {
	dir := gitDir
	if b, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil { //nolint:gosec // G304: the user's own git directory
		dir = strings.TrimSpace(string(b))
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(gitDir, dir)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "info", "exclude")) //nolint:gosec // G304: as above
	if err != nil {
		return nil
	}
	var ps []gitignore.Pattern
	for line := range strings.Lines(string(b)) {
		line = strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "#") {
			ps = append(ps, gitignore.ParsePattern(line, nil))
		}
	}
	return ps
}

// OpenRepo opens the repository containing dir.
func OpenRepo(dir string) (*Repo, error) {
	r, err := openGit(dir)
	if err != nil {
		return nil, err
	}
	wt, err := r.Worktree()
	if err != nil {
		return nil, fmt.Errorf("a working tree is required: %w", err)
	}
	root := wt.Filesystem.Root()
	gitDir, err := gitDirOf(root)
	if err != nil {
		return nil, err
	}
	repo := &Repo{Root: root, GitDir: gitDir}
	repo.cur.Store(r)
	return repo, nil
}

// gitDirOf resolves root/.git, following a "gitdir:" file (worktrees and
// submodules).
func gitDirOf(root string) (string, error) {
	dotGit := filepath.Join(root, ".git")
	fi, err := os.Stat(dotGit)
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return dotGit, nil
	}
	b, err := os.ReadFile(dotGit) //nolint:gosec // G304: the .git file of the user's own checkout
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return "", fmt.Errorf("%s is neither a directory nor a gitdir file", dotGit)
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	return filepath.Clean(dir), nil
}

// Head is the checked-out commit and the branch it is on.
type Head struct {
	Commit string
	// Ref is the branch name, or "HEAD" when detached.
	Ref string
}

// Head reads HEAD.
func (r *Repo) Head() (Head, error) {
	ref, err := r.git().Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return Head{}, ErrNoCommits
	}
	if err != nil {
		return Head{}, err
	}
	h := Head{Commit: ref.Hash().String(), Ref: "HEAD"}
	if ref.Name().IsBranch() {
		h.Ref = ref.Name().Short()
	}
	return h, nil
}

// Unchanged reports whether the working tree's copy of rel, a
// slash-separated repository path, is byte for byte the file committed at
// HEAD. Any doubt (no such file at HEAD, a symlink, an unreadable file)
// means false.
func (r *Repo) Unchanged(rel string) bool {
	ref, err := r.git().Head()
	if err != nil {
		return false
	}
	b, ok := r.commitBlob(ref.Hash(), rel)
	return ok && r.matchesBlob(rel, b)
}

// blobInfo is a regular file's blob in a commit.
type blobInfo struct {
	size int64
	hash plumbing.Hash
}

// commitBlob is rel's blob in commit, if it is a regular file there.
func (r *Repo) commitBlob(commit plumbing.Hash, rel string) (blobInfo, bool) {
	c, err := r.git().CommitObject(commit)
	if err != nil {
		return blobInfo{}, false
	}
	f, err := c.File(rel)
	if err != nil || !f.Mode.IsFile() {
		return blobInfo{}, false
	}
	return blobInfo{size: f.Size, hash: f.Hash}, true
}

// matchesBlob reports whether the working tree's copy of rel is a regular
// file with exactly b's content.
func (r *Repo) matchesBlob(rel string, b blobInfo) bool {
	root, err := os.OpenRoot(r.Root)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	name := filepath.FromSlash(rel)
	fi, err := root.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != b.size {
		return false
	}
	data, err := root.ReadFile(name)
	return err == nil && plumbing.ComputeHash(plumbing.BlobObject, data) == b.hash
}

// IsAncestor reports whether ancestor is commit or one of its ancestors.
// known is false when ancestor is not in the local repository (for example
// a commit a teammate pushed that has not been fetched).
func (r *Repo) IsAncestor(ancestor, commit string) (known, is bool, err error) {
	if ancestor == commit {
		return true, true, nil
	}
	a, err := r.git().CommitObject(plumbing.NewHash(ancestor))
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	c, err := r.git().CommitObject(plumbing.NewHash(commit))
	if err != nil {
		return false, false, err
	}
	is, err = a.IsAncestor(c)
	return true, is, err
}

// TreeFS is a commit's tree as a read-only file system: exactly the files
// committed, never uncommitted edits or ignored files. Symlinks and
// submodules are left out.
func (r *Repo) TreeFS(commit string) (fs.FS, error) {
	c, err := r.git().CommitObject(plumbing.NewHash(commit))
	if err != nil {
		return nil, err
	}
	tree, err := c.Tree()
	if err != nil {
		return nil, err
	}
	t := &treeFS{files: map[string]*object.File{}, dirs: map[string][]fs.DirEntry{}, when: c.Committer.When}
	err = tree.Files().ForEach(func(f *object.File) error {
		if f.Mode != filemode.Regular && f.Mode != filemode.Executable {
			return nil
		}
		t.files[f.Name] = f
		return nil
	})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for name, f := range t.files {
		t.addEntry(path.Dir(name), entry{name: path.Base(name), size: f.Size})
		for dir := path.Dir(name); dir != "." && !seen[dir]; dir = path.Dir(dir) {
			seen[dir] = true
			t.addEntry(path.Dir(dir), entry{name: path.Base(dir), dir: true})
		}
	}
	for _, es := range t.dirs {
		slices.SortFunc(es, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	}
	return t, nil
}

// ReadBlob reads the git blob id, or reports too large (and reads
// nothing) when it is over max bytes.
func (r *Repo) ReadBlob(id string, max int64) (b []byte, tooLarge bool, err error) {
	blob, err := r.git().BlobObject(plumbing.NewHash(id))
	if err != nil {
		return nil, false, err
	}
	if blob.Size > max {
		return nil, true, nil
	}
	rc, err := blob.Reader()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rc.Close() }()
	b, err = io.ReadAll(io.LimitReader(rc, max+1))
	if err == nil && int64(len(b)) > max {
		return nil, true, nil
	}
	return b, false, err
}

type treeFS struct {
	files map[string]*object.File
	dirs  map[string][]fs.DirEntry
	when  time.Time
}

func (t *treeFS) addEntry(dir string, e entry) {
	e.when = t.when
	t.dirs[dir] = append(t.dirs[dir], e)
}

func (t *treeFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if f, ok := t.files[name]; ok {
		rc, err := f.Reader()
		if err != nil {
			return nil, err
		}
		return &blobFile{ReadCloser: rc, info: entry{name: path.Base(name), size: f.Size, when: t.when}}, nil
	}
	if es, ok := t.dirs[name]; ok || name == "." {
		return &dirFile{info: entry{name: path.Base(name), dir: true, when: t.when}, entries: es}, nil
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

func (t *treeFS) ReadDir(name string) ([]fs.DirEntry, error) {
	es, ok := t.dirs[name]
	if !ok && name != "." {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	return slices.Clone(es), nil
}

// entry is both fs.FileInfo and fs.DirEntry.
type entry struct {
	name string
	size int64
	dir  bool
	when time.Time
}

func (e entry) Name() string { return e.name }
func (e entry) Size() int64  { return e.size }
func (e entry) Mode() fs.FileMode {
	if e.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (e entry) ModTime() time.Time         { return e.when }
func (e entry) IsDir() bool                { return e.dir }
func (e entry) Sys() any                   { return nil }
func (e entry) Type() fs.FileMode          { return e.Mode().Type() }
func (e entry) Info() (fs.FileInfo, error) { return e, nil }

type blobFile struct {
	io.ReadCloser
	info entry
}

func (f *blobFile) Stat() (fs.FileInfo, error) { return f.info, nil }

type dirFile struct {
	info    entry
	entries []fs.DirEntry
	off     int
}

func (d *dirFile) Stat() (fs.FileInfo, error) { return d.info, nil }
func (d *dirFile) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.info.name, Err: errors.New("is a directory")}
}
func (d *dirFile) Close() error { return nil }
func (d *dirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	rest := d.entries[d.off:]
	if n <= 0 {
		d.off = len(d.entries)
		return slices.Clone(rest), nil
	}
	if len(rest) == 0 {
		return nil, io.EOF
	}
	n = min(n, len(rest))
	d.off += n
	return slices.Clone(rest[:n]), nil
}

// RemoteURL is the first URL of a configured remote.
func (r *Repo) RemoteURL(name string) (string, error) {
	rem, err := r.git().Remote(name)
	if err != nil {
		return "", err
	}
	if urls := rem.Config().URLs; len(urls) > 0 {
		return urls[0], nil
	}
	return "", fmt.Errorf("remote %s has no URL", name)
}

// BlobID is the git blob id of a file in the tree, which changes exactly
// when its content does.
func (t *treeFS) BlobID(name string) (string, bool) {
	f, ok := t.files[name]
	if !ok {
		return "", false
	}
	return f.Hash.String(), true
}
