package client

import (
	"context"
	"strings"
	"time"

	"vouchersecurity.com/codeboard/internal/analyze"
	"vouchersecurity.com/codeboard/internal/extract"
)

// The client's own analysers (internal/analyze), opted into per repository
// with "analyze = on" in .codeboard/config: after each sync that ingests a
// commit, the client analyses the commit's Go code and uploads the findings
// as the codeboard-go tool, replacing the branch's previous ones.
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

// AnalyzeCommit analyses a commit's Go code and its other source files.
func AnalyzeCommit(ctx context.Context, repo *Repo, commit string) (analyze.Commit, error) {
	fsys, err := repo.TreeFS(commit)
	if err != nil {
		return analyze.Commit{}, err
	}
	return analyze.All(ctx, extract.Options{Root: repo.Root, FS: fsys})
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
func (s *Syncer) analyzeAfterIngest(ctx context.Context, head Head) *AnalysisOutcome {
	if s.NoAnalyze || !AnalyzeEnabled(s.Repo.Root, nil) {
		return nil
	}
	start := time.Now()
	out := &AnalysisOutcome{}
	res, err := AnalyzeCommit(ctx, s.Repo, head.Commit)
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
