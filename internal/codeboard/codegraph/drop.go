package codegraph

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// DropResult reports what DropGraphs removed.
type DropResult struct {
	RepoID uuid.UUID `json:"repo_id"`
	// Refs are the branches whose graphs were dropped.
	Refs         []string `json:"refs"`
	NodesDeleted int64    `json:"nodes_deleted"`
}

// DropGraphs empties the graph of repo at ref, or every branch graph of
// repo when ref is empty, and hides them from listings
// (docs/decisions/code-graph-schema.md, "Dropping a graph"). It requires
// admin on the repo. In one transaction, for each graph, it deletes the
// nodes (and with them their edges, external references and embeddings),
// the stored layout and the branch's imported findings, then clears the
// head commit and advances the state version. The ingest history stays:
// it is append-only. The next ingest of the branch is a full extraction,
// and the graph comes back.
func (s *Service) DropGraphs(ctx context.Context, p access.Caller, repo uuid.UUID, ref string) (DropResult, error) {
	ref = strings.TrimSpace(ref)
	if err := requireAdmin(p, repo); err != nil {
		return DropResult{}, err
	}
	res := DropResult{RepoID: repo, Refs: []string{}}
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		q := tx.Q
		graphs, err := q.LockCodeGraphsToDrop(ctx, db.LockCodeGraphsToDropParams{RepoID: repo, Ref: ref})
		if err != nil {
			return access.MapDBError(err)
		}
		if len(graphs) == 0 {
			return access.ErrNotFound
		}
		for _, g := range graphs {
			// Edges, external references and embeddings go with their nodes.
			n, err := q.DeleteCodeNodesNotIn(ctx, db.DeleteCodeNodesNotInParams{GraphID: g.ID, Keep: []string{}})
			if err != nil {
				return access.MapDBError(err)
			}
			if _, err := q.ClearCodeGraph(ctx, g.ID); err != nil {
				return access.MapDBError(err)
			}
			// After clearing: the database deletes the layout and the stored
			// report of an empty graph only.
			if _, err := q.DropCodeGraphLayout(ctx, g.ID); err != nil {
				return access.MapDBError(err)
			}
			if _, err := q.DropCodeGraphReport(ctx, g.ID); err != nil {
				return access.MapDBError(err)
			}
			// Imported findings describe the branch's code; they go too.
			if _, err := q.DeleteBranchFindings(ctx, db.DeleteBranchFindingsParams{RepoID: repo, Ref: g.Ref}); err != nil {
				return access.MapDBError(err)
			}
			if _, err := q.DeleteBranchFindingUploads(ctx, db.DeleteBranchFindingUploadsParams{RepoID: repo, Ref: g.Ref}); err != nil {
				return access.MapDBError(err)
			}
			res.Refs = append(res.Refs, g.Ref)
			res.NodesDeleted += n
		}
		return nil
	})
	if err != nil {
		return DropResult{}, err
	}
	return res, nil
}
