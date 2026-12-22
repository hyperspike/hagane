package codegraph

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// minInlineChars is the least budget worth starting another node with: a
// few lines, so a result does not end in a one-line stub.
const minInlineChars = 200

// MinInlineSourceChars is minInlineChars, for the client's local index.
const MinInlineSourceChars = minInlineChars

// NodeSources returns the stored text of nodes other tools listed
// (graph_node, graph_find and graph_search with include_source), keyed by
// node key. The nodes share one budget of maxChars, spent in the order
// given; a node that does not fit whole is cut, and the rest get none.
//
// It reads in its own transaction: each text's lines come from the node
// as it is now, so they agree with the text even when an ingest landed
// after the caller's listing. graph must be the listed graph's id; if the
// ref now resolves to another graph, nothing is returned.
//
// Source that cannot be served is not an error: the note says why (the
// scope's mode, inherited access, files never uploaded, the budget), and
// the caller's result stands without it. Packages span files and are
// skipped.
func (s *Service) NodeSources(ctx context.Context, p memory.Principal, ref GraphRef, graph uuid.UUID, keys []string,
	maxChars int) (map[string]SourceText, string, error) {
	if len(keys) == 0 {
		return nil, "", nil
	}
	if s.Policy == nil {
		return nil, "this server does not store source", nil
	}
	budget := clamp(maxChars, DefaultSourceChars, MaxSourceChars)
	out := map[string]SourceText{}
	var note string
	ctx, sp := span(ctx, "graph.node_sources", attribute.Int("codeboard.lookup.keys", len(keys)))
	defer sp.End()
	start := time.Now()
	defer func() {
		tier, bytes := "none", 0
		for _, st := range out {
			tier, bytes = "key", bytes+len(st.Text)
		}
		s.observe(ctx, "node_sources", tier, start, nil)
		s.served("node_sources", bytes)
	}()
	_, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		if g.ID != graph {
			note = "the branch's graph changed while answering; call again for source"
			return nil
		}
		if err := s.requireFull(ctx, q, g); err != nil {
			return err
		}
		rows, err := q.CodeNodesByKeysFull(ctx, db.CodeNodesByKeysFullParams{GraphID: g.ID, Keys: keys})
		if err != nil {
			return err
		}
		byKey := make(map[string]db.CodeNode, len(rows))
		for _, n := range rows {
			byKey[n.Key] = n
		}
		files := map[string]string{}
		var missing []string
		var firstMissing error
		for i, k := range keys {
			n, ok := byKey[k]
			if !ok || n.Kind == "package" {
				continue
			}
			if budget < minInlineChars {
				note = fmt.Sprintf("the source budget ran out after %d of %d nodes; raise source_chars or use graph_source", i, len(keys))
				break
			}
			content, ok := files[n.FilePath]
			if !ok {
				c, err := s.fileContent(ctx, q, g, n.FilePath)
				var un *ErrSourceUnavailable
				switch {
				case errors.As(err, &un):
					missing = append(missing, k)
					if firstMissing == nil {
						firstMissing = un
					}
					continue
				case err != nil:
					return err
				}
				content, files[n.FilePath] = c, c
			}
			st := cutTraced(ctx, content, n, false, 0, budget)
			budget -= len(st.Text)
			out[k] = st
		}
		if len(missing) > 0 {
			m := fmt.Sprintf("no source for %d node(s): %v", len(missing), firstMissing)
			if note != "" {
				m += "; " + note
			}
			note = m
		}
		return nil
	})
	var un *ErrSourceUnavailable
	if errors.As(err, &un) {
		return nil, un.Msg, nil
	}
	if err != nil {
		return nil, "", err
	}
	return out, note, nil
}
