package client

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/analyze"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// The client's own analysers (internal/analyze), opted into per repository
// with "analyze = on" in .codeboard/config: after each sync that ingests a
// commit, the client analyses the commit's Go code, its other source files
// and its graph, and uploads the findings as the codeboard-go,
// codeboard-source and codeboard-graph tools, each replacing the branch's
// previous ones.
// CODEBOARD_CLIENT_ANALYZE=off turns it off whatever the repository says.

// AnalyzeEnabled reports whether syncs of the repository at root analyse
// its code.
func AnalyzeEnabled(root string, getenv Getenv) bool {
	if analyzeOff(getenv) {
		return false
	}
	v, _ := repoConfigValue(root, "analyze")
	switch strings.ToLower(v) {
	case "on", "true", "yes":
		return true
	}
	return false
}

// analyzeOff is the developer's veto: CODEBOARD_CLIENT_ANALYZE=off.
func analyzeOff(getenv Getenv) bool {
	return getenv != nil && strings.EqualFold(strings.TrimSpace(getenv("CODEBOARD_CLIENT_ANALYZE")), "off")
}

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
// CODEBOARD_CLIENT_ANALYZE_DEPS=off: third-party types are then unknown.
func GoModCache(getenv Getenv) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.EqualFold(strings.TrimSpace(getenv("CODEBOARD_CLIENT_ANALYZE_DEPS")), "off") {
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
		if f, err := os.Open(file); err == nil { //nolint:gosec // the go command's own settings file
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

// AnalysisOutcome is what a sync's analysis found and uploaded.
type AnalysisOutcome struct {
	Findings   int    `json:"findings"`
	Introduced int    `json:"introduced"`
	Fixed      int    `json:"fixed"`
	Duration   string `json:"duration"`
	Error      string `json:"error,omitempty"`
}

// analyzeAfterIngest analyses the commit just ingested and uploads its
// findings, when the repository asks for it. A failure costs only the
// findings, so it is logged and reported, never failing the sync.
func (s *Syncer) analyzeAfterIngest(ctx context.Context, head Head, files []codegraph.File) *AnalysisOutcome {
	if s.NoAnalyze || !AnalyzeEnabled(s.Repo.Root, nil) {
		return nil
	}
	start := time.Now()
	out := &AnalysisOutcome{}
	res, err := AnalyzeCommit(ctx, s.Repo, head.Commit, s.ModCache, files)
	if err == nil {
		for _, w := range res.Warnings {
			s.logger().Debug("analysis", "warning", w)
		}
		for _, r := range res.Runs {
			out.Findings += len(r.Findings)
		}
		var up FindingsUpload
		if up, err = s.UploadFindings(ctx, head.Ref, head.Commit, res.Runs); err == nil {
			for _, t := range up.Tools {
				out.Introduced += int(t.GetIntroduced())
				out.Fixed += int(t.GetFixed())
			}
		}
	}
	out.Duration = time.Since(start).Round(time.Millisecond).String()
	if err != nil {
		out.Error = err.Error()
		s.logger().Warn("analysis", "commit", head.Commit, "err", err)
		return out
	}
	s.logger().Info("analysed", "commit", head.Commit, "packages", res.Packages, "files", res.Files, "findings", out.Findings,
		"introduced", out.Introduced, "fixed", out.Fixed, "duration", out.Duration)
	return out
}
