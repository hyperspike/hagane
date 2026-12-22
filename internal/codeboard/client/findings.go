package client

import (
	"context"

	"github.com/hyperspike/hagane/internal/codeboard/findings"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
)

// FindingsUpload is what the server did with an upload, per tool.
type FindingsUpload struct {
	GraphCommit string                           `json:"graph_commit"`
	Tools       []*codeboardv1.FindingToolResult `json:"tools"`
}

// UploadFindings sends SARIF runs (findings.ParseSARIF) for a branch at a
// commit (docs/decisions/code-graph-findings.md). Per tool, they replace
// the branch's earlier findings on the server.
func (s *Syncer) UploadFindings(ctx context.Context, ref, commit string, runs []findings.Run) (FindingsUpload, error) {
	req := &codeboardv1.UploadFindingsRequest{Scope: s.Scope, Repo: s.RepoName, Ref: ref, Commit: commit}
	for _, r := range runs {
		run := &codeboardv1.FindingRun{Tool: r.Tool, ToolVersion: r.Version, Skipped: int32(r.Skipped)}
		for _, f := range r.Findings {
			run.Findings = append(run.Findings, &codeboardv1.Finding{RuleId: f.RuleID, Level: f.Level, Category: f.Category,
				Path: f.Path, StartLine: int32(f.StartLine), EndLine: int32(f.EndLine), Message: f.Message,
				Fingerprint: f.Fingerprint, Suppressed: f.Suppressed})
		}
		req.Runs = append(req.Runs, run)
	}
	res, err := s.API.graphClient().UploadFindings(ctx, req)
	if err != nil {
		return FindingsUpload{}, apiError(err)
	}
	return FindingsUpload{GraphCommit: res.GetGraphCommit(), Tools: res.GetTools()}, nil
}
