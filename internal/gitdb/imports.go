package gitdb

import (
	"context"

	gitv1 "github.com/hyperspike/gitdb/api/gen/gitdb/git/v1"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/server"
)

var _ importer.Git = (*Git)(nil)

// ImportFetch and ImportScan call as Hagane itself, never for a user:
// gitdb asks for OP_IMPORT, which no user has.

// ImportFetch implements importer.Git.
func (g *Git) ImportFetch(ctx context.Context, repo int64, f importer.Fetch) (importer.Fetched, error) {
	req := &gitv1.FetchMirrorRequest{Header: write(server.RepoKey{GitdbID: repo}), Remote: &gitv1.MirrorRemote{Url: f.URL},
		Refspecs: f.Refspecs, Prune: f.Prune, ImportHistory: true}
	if f.SecretRef != "" {
		req.Remote.Credential = &gitv1.MirrorCredential{SecretRef: f.SecretRef, Username: f.Username}
	}
	if f.Timeout > 0 {
		req.Timeout = durationpb.New(f.Timeout)
	}
	res, err := gitv1.NewMirrorServiceClient(g.c.Conn()).FetchMirror(ctx, req)
	if err != nil {
		return importer.Fetched{}, statusError(err)
	}
	return importer.Fetched{Generation: res.GetHeader().GetGeneration(), Changed: len(res.GetChanges())}, nil
}

// ImportScan implements importer.Git.
func (g *Git) ImportScan(ctx context.Context, repo int64) (importer.Scan, error) {
	res, err := gitv1.NewMirrorServiceClient(g.c.Conn()).GetImportScan(ctx, &gitv1.GetImportScanRequest{Repository: repoOf(server.RepoKey{GitdbID: repo})})
	if err != nil {
		return importer.Scan{}, statusError(err)
	}
	// A state this version doesn't know isn't done.
	st := res.GetState()
	out := importer.Scan{Done: st == gitv1.GetImportScanResponse_STATE_DONE || st == gitv1.GetImportScanResponse_STATE_NONE,
		Error: res.GetLastError(), LiveTokens: res.GetLiveTokens(), Findings: res.GetFindings()}
	for _, r := range res.GetRules() {
		out.Rules = append(out.Rules, importer.ScanRule{Rule: r.GetRuleId(), Category: r.GetCategory(), Findings: r.GetFindings()})
	}
	return out, nil
}
