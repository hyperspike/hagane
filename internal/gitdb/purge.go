package gitdb

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/hyperspike/gitdb/api/gen/gitdb/admin/v1"
	gitv1 "github.com/hyperspike/gitdb/api/gen/gitdb/git/v1"
)

// PurgeRepo erases repo id from gitdb at once, skipping gitdb's own
// delete grace: Hagane's retention was the grace. A repo gitdb no longer
// has is already purged.
func (g *Git) PurgeRepo(ctx context.Context, id int64) error {
	_, err := g.c.Admin.DeleteRepo(ctx, &adminv1.DeleteRepoRequest{
		Repository: &gitv1.Repository{Repo: &gitv1.Repository_Id{Id: id}}, Now: true})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return statusError(err)
	}
	return nil
}

// EraseUser erases principal id from gitdb for good: its name,
// identities and credentials (gitdb's EraseUser). One already erased is no
// error.
func (g *Git) EraseUser(ctx context.Context, id int64) error {
	_, err := g.c.Admin.EraseUser(ctx, &adminv1.EraseUserRequest{Id: id})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return statusError(err)
	}
	return nil
}

// EraseOrg starts erasing org from gitdb: its replicas, pools, backups and
// key go, by gitdb's reconciler. One already erased is no error.
func (g *Git) EraseOrg(ctx context.Context, org string) error {
	_, err := g.c.Admin.EraseOrg(ctx, &adminv1.EraseOrgRequest{Org: org})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return statusError(err)
	}
	return nil
}
