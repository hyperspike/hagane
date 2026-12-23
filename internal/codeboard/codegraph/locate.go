package codegraph

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Locate maps file lines to the innermost declaration of ref's graph that
// contains them: the node a finding at that line is about. It returns ""
// for a line no declaration contains, or a file the graph does not have.
func (s *Service) Locate(ctx context.Context, p access.Caller, ref GraphRef, paths []string) (Graph, func(path string, line int) string, error) {
	type span struct {
		key        string
		start, end int
	}
	byFile := map[string][]span{}
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		if len(paths) == 0 {
			return nil
		}
		rows, err := q.CodeNodesInFiles(ctx, db.CodeNodesInFilesParams{GraphID: g.ID, Paths: paths})
		if err != nil {
			return err
		}
		for _, n := range rows {
			switch n.Kind {
			case "file", "package", RuleKind, ChurnKind:
				continue
			}
			if n.StartLine == nil || n.EndLine == nil || *n.StartLine <= 0 {
				continue
			}
			byFile[n.FilePath] = append(byFile[n.FilePath], span{n.Key, int(*n.StartLine), int(*n.EndLine)})
		}
		return nil
	})
	locate := func(path string, line int) string {
		best, size := "", -1
		for _, sp := range byFile[path] {
			if line < sp.start || line > sp.end {
				continue
			}
			// The smallest span wins; equal spans by key, so the answer is
			// the same on every upload.
			if n := sp.end - sp.start; size < 0 || n < size || n == size && sp.key < best {
				best, size = sp.key, n
			}
		}
		return best
	}
	return g, locate, err
}
