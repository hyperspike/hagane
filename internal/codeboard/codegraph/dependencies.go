package codegraph

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Dependency nodes (docs/decisions/package-manifests.md) stand for
// packages outside the repository: manifests and code import them, and
// lockfiles link them to each other. They answer graph_affected and
// graph_path, but they are not places in the repository: graph_hubs and
// the report leave them out, and hub scores and communities ignore their
// edges, so a crate everything uses neither soaks up rank nor glues
// unrelated communities together.

// Manifest nodes (a go.mod module, a Cargo package, a Maven or MSBuild
// project) carry attrs.manifest. They are build structure, not code: a
// package forty examples depend on would otherwise top graph_hubs, which
// lists them only with files.

// manifestNode reports a node marked attrs.manifest.
func manifestNode(attrs []byte) bool {
	if len(attrs) == 0 || !bytes.Contains(attrs, []byte(`"manifest"`)) {
		return false
	}
	var a struct {
		Manifest bool `json:"manifest"`
	}
	return json.Unmarshal(attrs, &a) == nil && a.Manifest
}

// DependencyNodeKind is the kind of dependency nodes
// (extract.DependencyKind).
const DependencyNodeKind = "dependency"

// outsideKinds are the node kinds hub scores and communities leave out,
// with their edges.
var outsideKinds = []string{DependencyNodeKind}

// outsideNodes lists a graph's nodes of outsideKinds.
func outsideNodes(ctx context.Context, q *db.Queries, graph uuid.UUID) (map[uuid.UUID]bool, error) {
	ids, err := q.CodeNodeIDsOfKinds(ctx, db.CodeNodeIDsOfKindsParams{GraphID: graph, Kinds: outsideKinds})
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}
