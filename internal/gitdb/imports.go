package gitdb

import (
	"context"
	"errors"
	"io"
	"strings"

	adminv1 "github.com/hyperspike/gitdb/api/gen/gitdb/admin/v1"
	gitv1 "github.com/hyperspike/gitdb/api/gen/gitdb/git/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/server"
)

var _ importer.Git = (*Git)(nil)

// ImportCreate implements importer.Git.
func (g *Git) ImportCreate(ctx context.Context, id, org string) (int64, error) {
	name := "import-" + id
	r, err := g.c.Admin.CreateRepo(ctx, &adminv1.CreateRepoRequest{Org: org, Name: name})
	gid := r.GetRepo().GetId()
	if status.Code(err) == codes.AlreadyExists {
		// An earlier try's, whose answer was lost: nothing else has the name.
		var found *adminv1.GetRepoResponse
		found, err = g.c.Admin.GetRepo(ctx, &adminv1.GetRepoRequest{Repository: &gitv1.Repository{Repo: &gitv1.Repository_Path{Path: org + "/" + name}}})
		gid = found.GetRepo().GetId()
	}
	if err != nil {
		return 0, statusError(err)
	}
	return gid, nil
}

// ImportName implements importer.Git.
func (g *Git) ImportName(ctx context.Context, repo int64, name string) error {
	k := server.RepoKey{GitdbID: repo}
	r, err := g.c.Admin.GetRepo(ctx, &adminv1.GetRepoRequest{Repository: repoOf(k)})
	if err != nil {
		return statusError(err)
	}
	if _, now, _ := strings.Cut(r.GetRepo().GetPath(), "/"); now == name {
		return nil
	}
	return g.RenameRepo(ctx, k, name, 0)
}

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

// ImportFiles implements importer.Git.
func (g *Git) ImportFiles(ctx context.Context, repo int64) ([]importer.File, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := gitv1.NewRepositoryServiceClient(g.c.Conn()).ListLFSPointers(ctx, &gitv1.ListLFSPointersRequest{Header: read(server.RepoKey{GitdbID: repo})})
	var out []importer.File
	for all := true; err == nil; {
		var m *gitv1.ListLFSPointersResponse
		if m, err = st.Recv(); errors.Is(err, io.EOF) {
			return out, all, nil
		}
		all = all && !m.GetTruncated()
		for _, p := range m.GetPointers() {
			out = append(out, importer.File{OID: p.GetOid(), Size: p.GetSize(), Path: strings.ToValidUTF8(string(p.GetPath()), "\uFFFD")})
		}
	}
	if status.Code(err) == codes.ResourceExhausted {
		return nil, false, importer.ErrBusy
	}
	return nil, false, statusError(err)
}
