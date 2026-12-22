package codegraph

import (
	"context"
	"errors"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// DropResult reports what DropGraphs removed.
type DropResult struct {
	Repo string `json:"repo"`
	// Refs are the branches whose graphs were dropped.
	Refs         []string `json:"refs"`
	NodesDeleted int64    `json:"nodes_deleted"`
}

// DropGraphs empties the graph of repo at ref in scope, or every branch
// graph of repo when ref is empty, and hides them from listings
// (docs/decisions/code-graph-schema.md, "Dropping a graph"). It requires
// maintainer on the owning scope. In one transaction, for each graph, it
// deletes the nodes (and with them their edges, external references and
// embeddings), the stored layout and the branch's imported findings, clears the head commit and advances
// the state version, then audits the drop. The ingest history stays: it
// is append-only. A client that syncs the branch again sends a full
// extraction and the graph comes back.
func (s *Service) DropGraphs(ctx context.Context, p access.Caller, scope, repo, ref string) (DropResult, error) {
	repo, ref = strings.TrimSpace(repo), strings.TrimSpace(ref)
	if repo == "" {
		return DropResult{}, invalidf("repo is required")
	}
	res := DropResult{Repo: repo, Refs: []string{}}
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		q := tx.Q
		sc, err := memory.ResolveScopeTx(ctx, q, scope)
		if err != nil {
			return err
		}
		if err := memory.RequireRoleTx(ctx, q, p, sc.ID, memory.RoleMaintainer); err != nil {
			if errors.Is(err, memory.ErrInherited) {
				// Graphs are dropped only in their own scope, as they are written.
				return access.ErrForbidden
			}
			return err
		}
		graphs, err := q.LockCodeGraphsToDrop(ctx, db.LockCodeGraphsToDropParams{ScopeID: sc.ID, Repo: repo, Ref: ref})
		if err != nil {
			return access.MapDBError(err)
		}
		if len(graphs) == 0 {
			return access.ErrNotFound
		}
		scopeID := sc.ID
		for _, g := range graphs {
			// Edges, external references and embeddings go with their nodes.
			n, err := q.DeleteCodeNodesNotIn(ctx, db.DeleteCodeNodesNotInParams{GraphID: g.ID, Keep: []string{}})
			if err != nil {
				return access.MapDBError(err)
			}
			sv, err := q.ClearCodeGraph(ctx, g.ID)
			if err != nil {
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
			if _, err := q.DeleteBranchFindings(ctx, db.DeleteBranchFindingsParams{ScopeID: sc.ID, Repo: repo, Ref: g.Ref}); err != nil {
				return access.MapDBError(err)
			}
			if _, err := q.DeleteBranchFindingUploads(ctx, db.DeleteBranchFindingUploadsParams{ScopeID: sc.ID, Repo: repo,
				Ref: g.Ref}); err != nil {
				return access.MapDBError(err)
			}
			res.Refs = append(res.Refs, g.Ref)
			res.NodesDeleted += n
			if err := memory.AuditTx(ctx, tx, sc.OrgID, p.ID, "code_graph.drop", "code_graph", g.ID.String(), &scopeID,
				map[string]any{"repo": repo, "ref": g.Ref, "nodes_deleted": n, "state_version": sv}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if s.mem != nil {
			s.mem.AuditDenial(ctx, p, "code_graph.drop", "scope", scope, err)
		}
		return DropResult{}, err
	}
	return res, nil
}
