-- Reading the reference tier and external references from the graph
-- tools (docs/decisions/reference-graphs.md). RLS decides what each
-- caller sees: every authenticated principal the tier, tenants their own
-- external references.

-- name: DependencyGraph :one
SELECT g.id, r.name AS repo, g.ref, g.head_commit, g.extractor, g.state_version, g.analytics_due, g.updated_at, g.org_id
FROM code_graphs g JOIN code_repos r ON r.id = g.repo_id
WHERE g.org_id = cb_reference_org() AND r.name = @repo AND g.ref = @ref AND g.head_commit IS NOT NULL;

-- Versions of one dependency the tier holds, for a not-found message.
-- name: DependencyGraphVersions :many
SELECT g.ref
FROM code_graphs g JOIN code_repos r ON r.id = g.repo_id
WHERE g.org_id = cb_reference_org() AND r.name = @repo AND g.head_commit IS NOT NULL
ORDER BY g.ref
LIMIT 20;

-- A node's uses of dependency symbols, with the node each resolved to.
-- name: ExternalUsesOf :many
SELECT x.kind, x.ecosystem, x.package, x.version, x.target_key, coalesce(x.line, 0)::integer AS line,
       x.resolved_provenance, x.resolved_node
FROM code_external_refs x
WHERE x.src = @src
ORDER BY x.package, x.target_key, x.kind
LIMIT @max_rows;

-- The caller's code that uses a tier node, in the scopes the caller reads.
-- name: ExternalUsersOf :many
SELECT x.kind, coalesce(x.line, 0)::integer AS line, s.key, s.kind AS node_kind, s.name, s.qualified_name, s.file_path,
       s.start_line, r.name AS repo, g.ref, sc.path AS scope
FROM code_external_refs x
JOIN code_nodes s ON s.id = x.src
JOIN code_graphs g ON g.id = x.graph_id
JOIN code_repos r ON r.id = g.repo_id
JOIN scopes sc ON sc.id = x.scope_id
WHERE x.resolved_node = @node
ORDER BY sc.path, r.name, g.ref, s.key
LIMIT @max_rows;

-- name: CodeNodesByIDs :many
SELECT * FROM code_nodes WHERE id = ANY(@ids::uuid[]);

-- Upgrade impact (upgrade.go): a graph's uses of one dependency.
-- name: UsesOfDependency :many
SELECT x.kind, x.version, x.target_key, coalesce(x.line, 0)::integer AS line,
       s.key, s.kind AS node_kind, s.name, s.file_path, s.start_line
FROM code_external_refs x JOIN code_nodes s ON s.id = x.src
WHERE x.graph_id = @graph_id AND x.ecosystem = @ecosystem AND x.package = @package
ORDER BY x.target_key, s.file_path, x.line
LIMIT @max_rows;

-- name: FileReferenceRequest :exec
INSERT INTO reference_requests (ecosystem, package, version, dirs) VALUES (@ecosystem, @package, @version, @dirs::text[])
ON CONFLICT DO NOTHING;

-- name: ReferenceFetchStatus :one
SELECT status, last_error, next_attempt_at FROM reference_fetches
WHERE ecosystem = @ecosystem AND package = @package AND version = @version;

-- name: OrgPrivatePatterns :one
SELECT patterns FROM org_private_modules WHERE org_id = @org_id;

-- The exported declarations of the packages dirs that differ between two
-- versions' graphs: added (no before), removed (no after), or with
-- another signature or kind.
-- name: DependencyAPIDiff :many
WITH a AS (
    SELECT n.key, n.kind, n.signature FROM code_nodes n
    WHERE n.graph_id = @from_graph AND n.kind NOT IN ('file', 'package') AND split_part(n.key, '::', 1) = ANY(@dirs::text[])
      AND split_part(n.key, '::', 2) ~ '^[A-Z][A-Za-z0-9_]*(\.[A-Z][A-Za-z0-9_]*)?$'),
b AS (
    SELECT n.key, n.kind, n.signature FROM code_nodes n
    WHERE n.graph_id = @to_graph AND n.kind NOT IN ('file', 'package') AND split_part(n.key, '::', 1) = ANY(@dirs::text[])
      AND split_part(n.key, '::', 2) ~ '^[A-Z][A-Za-z0-9_]*(\.[A-Z][A-Za-z0-9_]*)?$')
SELECT coalesce(a.key, b.key)::text AS key, coalesce(a.kind, b.kind)::text AS kind,
       a.signature AS before, b.signature AS after, (a.key IS NULL)::boolean AS added, (b.key IS NULL)::boolean AS removed
FROM a FULL JOIN b ON a.key = b.key
WHERE a.key IS NULL OR b.key IS NULL OR a.signature IS DISTINCT FROM b.signature OR a.kind <> b.kind
ORDER BY 1;
