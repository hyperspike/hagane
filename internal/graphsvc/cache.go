package graphsvc

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// The whole-graph reads, by graph version (docs/design/caching.md, C6).
// Each is the same for every reader of the repo: they read no planning
// (codegraph's Version), and a reader is any caller Hagane has let read
// the repo, which it decided before asking (rule 4).
var (
	hubsKind        = cache.JSON[api.GraphNodeList]("graph-hubs", 1, 24*time.Hour)
	communitiesKind = cache.JSON[api.GraphCommunityList]("graph-communities", 1, 24*time.Hour)
	cyclesKind      = cache.JSON[api.GraphCycleList]("graph-cycles", 1, 24*time.Hour)
	layoutKind      = cache.JSON[api.GraphLayout]("graph-layout", 1, 24*time.Hour)
)

// cached is read's answer through the results cache, by c's graph's
// version and params. version is the graph a read answered from; an
// answer from another version than the key's (an ingest between the
// two) is returned and not kept. Without a cache, or a graph to resolve,
// read runs as it is, and gives its own error.
func cached[T any](ctx context.Context, s *Service, k cache.Kind[T], c callerRef, params string,
	read func(context.Context) (T, codegraph.Graph, error)) (T, error) {
	if s.Results == nil {
		v, _, err := read(ctx)
		return v, err
	}
	g, err := s.graph.Version(ctx, c.Caller, c.ref)
	if err != nil {
		v, _, err := read(ctx)
		return v, err
	}
	key := fmt.Sprintf("%s:%d:%t:%s", g.ID, g.StateVersion, g.AnalyticsPending, params)
	return cache.GetIf(ctx, s.Results, k, key, func(ctx context.Context) (T, bool, error) {
		v, got, err := read(ctx)
		return v, err == nil && got.ID == g.ID && got.StateVersion == g.StateVersion && got.AnalyticsPending == g.AnalyticsPending, err
	})
}

// params is a read's parameters as part of a key.
func params(p any) string {
	b, _ := json.Marshal(p)
	return string(b)
}
