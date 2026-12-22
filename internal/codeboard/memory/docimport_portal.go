package memory

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// ImportedMemoryIDs is the set of memories owned by scope that were
// imported from a document, for the review queue's filter. A scope the
// caller cannot read is ErrNotFound.
func (s *Service) ImportedMemoryIDs(ctx context.Context, p Principal, scope string) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	err := postgres.WithActorReadTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		sc, err := resolveScope(ctx, tx.Q, scope)
		if err != nil {
			return err
		}
		if err := requireRole(ctx, tx.Q, p, sc.ID, RoleReader); err != nil {
			return err
		}
		ids, err := tx.Q.ImportedMemoryIDs(ctx, sc.ID)
		if err != nil {
			return err
		}
		for _, id := range ids {
			out[id] = true
		}
		return nil
	})
	return out, err
}
