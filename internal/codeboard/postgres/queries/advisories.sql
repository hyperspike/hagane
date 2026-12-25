-- Vulnerability advisories matched to a graph's dependencies
-- (internal/codegraph/advisories.go; docs/decisions/dependency-advisories.md).
-- RLS decides what each caller sees: every authenticated principal the
-- advisories and the reference tier, tenants their own graphs.

-- name: GraphDependencyNodes :many
SELECT id, key, name, attrs FROM code_nodes WHERE graph_id = @graph_id AND kind = 'dependency' ORDER BY key;

-- The advisories affecting any of the packages, given as names and as
-- "ecosystem:name" keys; withdrawn ones left out.
-- name: AdvisoriesForPackages :many
SELECT a.id, a.aliases, a.summary, a.severity, a.database_severity, a.published, a.modified,
       f.ecosystem, f.package, f.ranges, f.versions, f.symbols
FROM advisory_affected f JOIN advisories a ON a.id = f.advisory_id
WHERE a.withdrawn IS NULL AND f.package = ANY(@packages::text[])
  AND (f.ecosystem || ':' || f.package) = ANY(@keys::text[])
ORDER BY a.id, f.ord;

-- A graph's external references by dependency version.
-- name: GraphExternalRefVersions :many
SELECT ecosystem, package, version, count(*)::bigint AS uses, count(resolved_node)::bigint AS resolved
FROM code_external_refs WHERE graph_id = @graph_id
GROUP BY ecosystem, package, version;

-- Imports of dependency nodes from code: not from another dependency, a
-- manifest's node, or a file of a manifest language.
-- name: CodeImportsOfDependencies :many
SELECT e.dst, count(*)::bigint AS imports
FROM code_edges e JOIN code_nodes s ON s.id = e.src
WHERE e.graph_id = @graph_id AND e.dst = ANY(@deps::uuid[]) AND s.kind <> 'dependency'
  AND NOT (s.attrs ? 'manifest') AND coalesce(s.language, '') = ANY(@languages::text[])
GROUP BY e.dst;

-- Nodes of a dependency graph an advisory names, by key or qualified name.
-- name: AdvisorySymbolNodes :many
SELECT id, key FROM code_nodes
WHERE graph_id = @graph_id AND (key = ANY(@symbols::text[]) OR qualified_name = ANY(@symbols::text[]));

-- The nodes of a dependency graph that reach seeds over calls and
-- references within it, up to max_depth steps.
-- name: NodesReaching :many
WITH RECURSIVE r(id, depth) AS (
    SELECT s, 0 FROM unnest(@seeds::uuid[]) AS s
    UNION
    SELECT e.src, r.depth + 1 FROM code_edges e JOIN r ON e.dst = r.id
    WHERE e.graph_id = @graph_id AND e.kind IN ('calls', 'references') AND r.depth < @max_depth::integer
)
SELECT DISTINCT r.id::uuid AS id FROM r LIMIT @max_rows;

-- A graph's uses of one dependency version that resolve to any of nodes.
-- name: UsesResolvingTo :many
SELECT x.resolved_node, x.kind, coalesce(x.line, 0)::integer AS line, s.key, s.kind AS node_kind, s.name, s.file_path, s.start_line
FROM code_external_refs x JOIN code_nodes s ON s.id = x.src
WHERE x.graph_id = @graph_id AND x.ecosystem = @ecosystem AND x.package = @package AND x.version = @version
  AND x.resolved_node = ANY(@nodes::uuid[])
ORDER BY s.file_path, x.line
LIMIT @max_rows;

-- name: AdvisorySources :many
SELECT ecosystem, imported_at, records FROM advisory_sources ORDER BY ecosystem;

-- The reference tier's graphs of the dependency versions named, as pairs
-- (repos[i] at refs[i]): the versions a graph's dependencies are at.
-- name: ReferenceGraphsAt :many
SELECT g.id, r.name AS repo, g.ref
FROM (SELECT unnest(@repos::text[]) AS repo, unnest(@refs::text[]) AS ref) w
JOIN code_repos r ON r.name = w.repo
JOIN code_graphs g ON g.repo_id = r.id AND g.ref = w.ref
WHERE g.org_id = cb_reference_org() AND g.head_commit IS NOT NULL;

-- Uses, in the dependency graphs named, of a package whose graph at the
-- version the walk is at holds nodes: matched by target key, since a
-- dependency's uses carry the version its own manifest asks for, which
-- need not be the one the asking graph is at (x.version says which).
-- name: RefsIntoNodes :many
SELECT x.graph_id, x.src, x.version
FROM code_external_refs x
JOIN code_nodes n ON n.graph_id = @target_graph AND n.key = x.target_key
WHERE x.graph_id = ANY(@graphs::uuid[]) AND x.ecosystem = @ecosystem AND x.package = @package
  AND x.kind IN ('calls', 'references') AND n.id = ANY(@nodes::uuid[])
LIMIT @max_rows;

-- Calls and references, in the dependency graphs named, of a package,
-- whatever they target: for walks that resolve targets by path, or that
-- ask only whether the package is used.
-- name: RefsOfPackage :many
SELECT x.graph_id, x.src, x.version, x.target_key
FROM code_external_refs x
WHERE x.graph_id = ANY(@graphs::uuid[]) AND x.ecosystem = @ecosystem AND x.package = @package
  AND x.kind IN ('calls', 'references')
LIMIT @max_rows;

-- The code importing a dependency node, as CodeImportsOfDependencies
-- counts it: the importing node and where.
-- name: CodeImportSitesOfDependency :many
SELECT s.key, s.kind, s.file_path, coalesce(e.line, s.start_line, 0)::integer AS line
FROM code_edges e JOIN code_nodes s ON s.id = e.src
WHERE e.graph_id = @graph_id AND e.dst = @dep AND s.kind <> 'dependency'
  AND NOT (s.attrs ? 'manifest') AND coalesce(s.language, '') = ANY(@languages::text[])
ORDER BY s.file_path, line, s.key
LIMIT @max_rows;

-- A graph's external references into one package, any version: the
-- using node, where, the target and what it resolved to.
-- name: UseSitesOfPackage :many
SELECT s.key, s.kind AS node_kind, s.file_path, coalesce(x.line, 0)::integer AS line, x.kind, x.version, x.target_key,
       r.key AS resolved_key
FROM code_external_refs x JOIN code_nodes s ON s.id = x.src
LEFT JOIN code_nodes r ON r.id = x.resolved_node
WHERE x.graph_id = @graph_id AND x.ecosystem = @ecosystem AND x.package = @package
ORDER BY s.file_path, x.line, s.key
LIMIT @max_rows;

-- The edges between a graph's dependencies (a lockfile's "this one
-- depends on that one"), by key: an SBOM's dependency graph.
-- name: GraphDependencyEdges :many
SELECT DISTINCT s.key AS src, d.key AS dst
FROM code_edges e JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
WHERE e.graph_id = @graph_id AND s.kind = 'dependency' AND d.kind = 'dependency' AND s.id <> d.id
ORDER BY 1, 2;
