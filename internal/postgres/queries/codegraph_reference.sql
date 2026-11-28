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
