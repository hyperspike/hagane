package gitdb

import (
	"context"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/hyperspike/gitdb/api/gen/gitdb/admin/v1"
	gitv1 "github.com/hyperspike/gitdb/api/gen/gitdb/git/v1"

	"github.com/hyperspike/hagane/internal/restore"
)

// Restore is gitdb as hagane restore reconcile reads and settles it, with
// the server's own (site admin) credential.
type Restore struct{ G *Git }

// Orgs implements restore.Gitdb.
func (r Restore) Orgs(ctx context.Context) ([]string, error) {
	out, err := r.G.c.Admin.ListOrgs(ctx, &adminv1.ListOrgsRequest{})
	if err != nil {
		return nil, statusError(err)
	}
	names := make([]string, 0, len(out.GetOrgs()))
	for _, o := range out.GetOrgs() {
		names = append(names, o.GetName())
	}
	return names, nil
}

// Repos implements restore.Gitdb.
func (r Restore) Repos(ctx context.Context, org string) ([]restore.GitRepo, error) {
	out, err := r.G.c.Admin.ListRepos(ctx, &adminv1.ListReposRequest{Org: org})
	if err != nil {
		return nil, statusError(err)
	}
	repos := make([]restore.GitRepo, 0, len(out.GetRepos()))
	for _, x := range out.GetRepos() {
		repos = append(repos, restore.GitRepo{ID: x.GetId(), Path: x.GetPath(), WikiOf: x.GetWikiOf()})
	}
	return repos, nil
}

// DeletedRepos implements restore.Gitdb.
func (r Restore) DeletedRepos(ctx context.Context, org string) ([]restore.GitRepo, error) {
	out, err := r.G.c.Admin.ListDeletedRepos(ctx, &adminv1.ListDeletedReposRequest{Org: org})
	if err != nil {
		return nil, statusError(err)
	}
	repos := make([]restore.GitRepo, 0, len(out.GetRepos()))
	for _, x := range out.GetRepos() {
		repos = append(repos, restore.GitRepo{ID: x.GetId(), Path: x.GetPath(), Restorable: x.GetRestorable()})
	}
	return repos, nil
}

// DeleteRepo implements restore.Gitdb: deleted with gitdb's grace, so it
// can be brought back by hand.
func (r Restore) DeleteRepo(ctx context.Context, id int64) error {
	_, err := r.G.c.Admin.DeleteRepo(ctx, &adminv1.DeleteRepoRequest{Repository: &gitv1.Repository{Repo: &gitv1.Repository_Id{Id: id}}})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return statusError(err)
	}
	return nil
}

// RestoreRepo implements restore.Gitdb.
func (r Restore) RestoreRepo(ctx context.Context, path string, id int64) error {
	org, name, _ := strings.Cut(path, "/")
	_, err := r.G.c.Admin.RestoreRepo(ctx, &adminv1.RestoreRepoRequest{Org: org, RepoId: id, Name: name})
	if err != nil {
		return statusError(err)
	}
	return nil
}

// Refs implements restore.Gitdb: every ref under prefix, by name.
func (r Restore) Refs(ctx context.Context, id int64, prefix string) (map[string]string, error) {
	refs := map[string]string{}
	token := ""
	for {
		var out *gitv1.ListRefsResponse
		err := whileStarting(ctx, func() (err error) {
			out, err = r.G.c.Ref.ListRefs(ctx, &gitv1.ListRefsRequest{Header: &gitv1.ReadHeader{Repository: &gitv1.Repository{Repo: &gitv1.Repository_Id{Id: id}}},
				Prefixes: []string{prefix}, Page: &gitv1.Page{Size: 1000, Token: token}})
			return err
		})
		if err != nil {
			return nil, statusError(err)
		}
		for _, ref := range out.GetRefs() {
			refs[ref.GetName()] = ref.GetTarget()
		}
		if token = out.GetNextPageToken(); token == "" {
			return refs, nil
		}
	}
}

// HasCommit implements restore.Gitdb.
func (r Restore) HasCommit(ctx context.Context, id int64, sha string) (bool, error) {
	err := whileStarting(ctx, func() error {
		_, err := r.G.c.Commit.GetCommit(ctx, &gitv1.GetCommitRequest{Header: &gitv1.ReadHeader{Repository: &gitv1.Repository{Repo: &gitv1.Repository_Id{Id: id}}},
			Revision: sha})
		return err
	})
	switch status.Code(err) {
	case codes.OK:
		return true, nil
	case codes.NotFound:
		return false, nil
	}
	return false, statusError(err)
}

// RevokeSSHKey implements restore.Gitdb.
func (r Restore) RevokeSSHKey(ctx context.Context, id int64) error { return r.G.RevokeSSHKey(ctx, id) }

// DisableSSHCA implements restore.Gitdb.
func (r Restore) DisableSSHCA(ctx context.Context, id int64) error { return r.G.DisableSSHCA(ctx, id) }

// PurgeRepo implements restore.Gitdb.
func (r Restore) PurgeRepo(ctx context.Context, id int64) error { return r.G.PurgeRepo(ctx, id) }

// EraseUser implements restore.Gitdb.
func (r Restore) EraseUser(ctx context.Context, id int64) error { return r.G.EraseUser(ctx, id) }

// EraseOrg implements restore.Gitdb.
func (r Restore) EraseOrg(ctx context.Context, org string) error { return r.G.EraseOrg(ctx, org) }

var _ restore.Gitdb = Restore{}

// startWait is how long whileStarting retries.
var startWait = 2 * time.Minute

// whileStarting calls f again while gitdb answers Unavailable, for up to
// startWait: during a restore, gitdb's router reconnects to the authz
// provider reconcile has just started, and refuses reads until it has.
func whileStarting(ctx context.Context, f func() error) error {
	deadline := time.Now().Add(startWait)
	for wait := 250 * time.Millisecond; ; wait = min(2*wait, 5*time.Second) {
		err := f()
		if status.Code(err) != codes.Unavailable || time.Now().Add(wait).After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}
