// Command gogit-stale-pack checks whether a long-lived go-git Repository
// (as client.Repo holds for a watcher's life) still reads HEAD after git
// rewrites the object store underneath it: a commit followed by
// `git gc --prune=now`, which repacks everything into a new pack and
// deletes the old pack and loose objects.
//
//	go run ./research/scripts/gogit-stale-pack
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func run(dir string, args ...string) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("git %v: %v\n%s", args, err, out))
	}
}

func commit(dir, name string) {
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o600); err != nil {
		panic(err)
	}
	run(dir, "add", name)
	run(dir, "commit", "-qm", name)
}

func readHead(r *git.Repository, label string) {
	ref, err := r.Head()
	if err != nil {
		fmt.Printf("%-28s Head: %v\n", label, err)
		return
	}
	c, err := r.CommitObject(ref.Hash())
	if err != nil {
		fmt.Printf("%-28s head %s, CommitObject: %v\n", label, ref.Hash().String()[:12], err)
		return
	}
	// Walk every file and read it, as an extraction does.
	err = func() error {
		files, err := c.Files()
		if err != nil {
			return err
		}
		return files.ForEach(func(f *object.File) error { _, err := f.Contents(); return err })
	}()
	fmt.Printf("%-28s head %s, read all files: err=%v\n", label, ref.Hash().String()[:12], err)
}

func main() {
	dir, err := os.MkdirTemp("", "gogit-stale-pack")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	run(dir, "init", "-q", "-b", "main")
	commit(dir, "a")
	run(dir, "gc", "-q", "--prune=now") // start from a packed repository

	r, err := git.PlainOpen(dir)
	if err != nil {
		panic(err)
	}
	readHead(r, "opened:")

	commit(dir, "b")
	readHead(r, "after loose commit:")

	run(dir, "gc", "-q", "--prune=now")
	readHead(r, "after gc (same Repository):")

	commit(dir, "c")
	readHead(r, "after next commit:")

	fresh, err := git.PlainOpen(dir)
	if err != nil {
		panic(err)
	}
	readHead(fresh, "reopened:")
}
