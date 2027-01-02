package client

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/analyze"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// The client's own analysers (internal/analyze): `codeboard client findings
// analyze` runs them on the checked-out commit, and with --upload sends
// the findings to Hagane as the codeboard-go tool.

// AnalyzeCommit analyses a commit's Go code, its other source files and
// its graph. modCache, when set, is the Go module cache that third-party
// types are read from (GoModCache). files is the commit's extraction when
// the caller has one (a sync); nil extracts it again.
func AnalyzeCommit(ctx context.Context, repo *Repo, commit, modCache string, files []codegraph.File) (analyze.Commit, error) {
	fsys, err := repo.TreeFS(commit)
	if err != nil {
		return analyze.Commit{}, err
	}
	return analyze.All(ctx, extract.Options{Root: repo.Root, FS: fsys}, analyze.Options{ModCache: modCache, Files: files})
}

// GoModCache is the Go module cache the go command would use, found
// without running it: GOMODCACHE, else the first GOPATH entry's pkg/mod,
// each from the environment or the go command's env file (go env -w),
// else ~/go/pkg/mod. It is "" when that directory does not exist or
// HAGANE_CLIENT_ANALYZE_DEPS=off: third-party types are then unknown.
func GoModCache(getenv Getenv) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.EqualFold(strings.TrimSpace(getenv("HAGANE_CLIENT_ANALYZE_DEPS")), "off") {
		return ""
	}
	goEnv := map[string]string{}
	if dir := getenv("GOENV"); dir != "off" {
		file := dir
		if file == "" {
			if cfg, err := os.UserConfigDir(); err == nil {
				file = filepath.Join(cfg, "go", "env")
			}
		}
		if f, err := os.Open(file); err == nil { // #nosec G304 -- the go command's own settings file (GOENV)
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				if k, v, ok := strings.Cut(sc.Text(), "="); ok {
					goEnv[strings.TrimSpace(k)] = strings.TrimSpace(v)
				}
			}
			_ = f.Close()
		}
	}
	lookup := func(k string) string {
		if v := getenv(k); v != "" {
			return v
		}
		return goEnv[k]
	}
	dir := lookup("GOMODCACHE")
	if dir == "" {
		if gopath := lookup("GOPATH"); gopath != "" {
			dir = filepath.Join(filepath.SplitList(gopath)[0], "pkg", "mod")
		} else if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, "go", "pkg", "mod")
		}
	}
	if dir == "" || !filepath.IsAbs(dir) {
		return ""
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return dir
}
