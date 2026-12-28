package codegraph

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// maxNodeFiles bounds one NodeFiles call's keys.
const maxNodeFiles = 10000

// NodeFiles is the file each of keys lives in, in ref's graph: for
// Hagane, which leaves out of an agent's answers the nodes of files
// hidden from it (docs/design/agent-hidden-files.md) when an answer names
// a node only by key. A key the graph doesn't have is left out; past
// maxNodeFiles keys, the rest are too.
func (s *Service) NodeFiles(ctx context.Context, p access.Caller, ref GraphRef, keys []string) (map[string]string, error) {
	out := map[string]string{}
	if len(keys) == 0 {
		return out, nil
	}
	if len(keys) > maxNodeFiles {
		keys = keys[:maxNodeFiles]
	}
	_, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		rows, err := q.CodeNodesByKeys(ctx, db.CodeNodesByKeysParams{GraphID: g.ID, Keys: keys})
		if err != nil {
			return err
		}
		for _, r := range rows {
			out[r.Key] = r.FilePath
		}
		return nil
	})
	return out, err
}
