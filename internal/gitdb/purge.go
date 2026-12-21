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
