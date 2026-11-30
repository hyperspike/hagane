-- name: GetReferenceTier :one
SELECT t.org_id, t.principal_id, s.path, t.created_at
FROM reference_tier t JOIN scopes s ON s.id = t.org_id;

-- name: InsertReferenceTier :exec
INSERT INTO reference_tier (org_id, principal_id) VALUES (@org_id, @principal_id);

-- name: GetPrivateModules :one
SELECT patterns FROM org_private_modules WHERE org_id = @org_id;

-- name: UpsertPrivateModules :exec
INSERT INTO org_private_modules (org_id, patterns, updated_by) VALUES (@org_id, @patterns, sqlc.narg(updated_by))
ON CONFLICT (org_id) DO UPDATE SET patterns = EXCLUDED.patterns, updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: DeletePrivateModules :execrows
DELETE FROM org_private_modules WHERE org_id = @org_id;

-- name: AllPrivateModules :many
SELECT org_id, patterns FROM org_private_modules;

-- name: ReadSumDBState :one
SELECT value FROM reference_sumdb_state WHERE name = @name;

-- name: InsertSumDBState :execrows
INSERT INTO reference_sumdb_state (name, value) VALUES (@name, @value) ON CONFLICT (name) DO NOTHING;

-- name: SwapSumDBState :execrows
UPDATE reference_sumdb_state SET value = @new, updated_at = now() WHERE name = @name AND value = @old;

-- name: GetReferenceFetch :one
SELECT * FROM reference_fetches WHERE ecosystem = @ecosystem AND package = @package AND version = @version;

-- name: RecordReferenceFetchOK :exec
INSERT INTO reference_fetches (ecosystem, package, version, status, hash, verified, missing, attempts)
VALUES (@ecosystem, @package, @version, 'ok', @hash, @verified, @missing::text[], 1)
ON CONFLICT (ecosystem, package, version) DO UPDATE
SET status = 'ok', hash = EXCLUDED.hash, verified = EXCLUDED.verified, missing = EXCLUDED.missing,
    attempts = reference_fetches.attempts + 1, last_error = NULL, next_attempt_at = NULL, updated_at = now();

-- Backs off exponentially from an hour to a week.
-- name: RecordReferenceFetchFailed :exec
INSERT INTO reference_fetches (ecosystem, package, version, status, attempts, last_error, next_attempt_at)
VALUES (@ecosystem, @package, @version, 'failed', 1, @last_error, now() + interval '1 hour')
ON CONFLICT (ecosystem, package, version) DO UPDATE
SET status = 'failed', attempts = reference_fetches.attempts + 1, last_error = EXCLUDED.last_error,
    next_attempt_at = now() + least(interval '1 hour' * power(2, least(reference_fetches.attempts, 8)), interval '7 days'),
    updated_at = now();

-- name: ReferenceGraph :one
SELECT g.id, coalesce(g.head_commit, '')::text AS head_commit, coalesce(g.extractor, '')::text AS extractor
FROM code_graphs g JOIN code_repos r ON r.id = g.repo_id
WHERE r.scope_id = @scope_id AND r.name = @repo AND g.ref = @ref;

-- Tier graphs an older extractor built, to extract again (callback
-- summaries need the current extractor's invokes edges).
-- name: StaleReferenceGraphs :many
SELECT r.name AS repo, g.ref
FROM code_graphs g JOIN code_repos r ON r.id = g.repo_id
WHERE g.org_id = cb_reference_org() AND g.head_commit IS NOT NULL AND g.extractor IS DISTINCT FROM @extractor::text
  -- Not while no repository fetches dependencies (migration 00047).
  AND cb_reference_fetching()
ORDER BY r.name, g.ref
LIMIT @max_rows;

-- Which callback fields each exported function or method of a tier graph
-- may invoke: those it or a function it calls (transitively, within the
-- graph) invokes. Replaces the graph's summaries.
-- name: DeleteCallbackSummaries :exec
DELETE FROM code_callback_summaries WHERE graph_id = @graph_id;

-- name: InsertCallbackSummaries :execrows
WITH RECURSIVE reach(f, n) AS (
    SELECT n.id, n.id FROM code_nodes n
    WHERE n.graph_id = @graph_id AND n.kind IN ('function', 'method') AND n.name ~ '^[A-Z]'
    UNION
    SELECT r.f, e.dst FROM reach r
    JOIN code_edges e ON e.src = r.n AND e.graph_id = @graph_id AND e.kind IN ('calls', 'indirect_call')
)
INSERT INTO code_callback_summaries (org_id, scope_id, graph_id, func_node, slot_node)
SELECT DISTINCT g.org_id, g.scope_id, g.id, r.f, e.dst
FROM reach r
JOIN code_edges e ON e.src = r.n AND e.graph_id = @graph_id AND e.kind = 'invokes'
JOIN code_graphs g ON g.id = @graph_id
ON CONFLICT DO NOTHING;

-- name: ReferenceGraphPackages :many
SELECT qualified_name::text FROM code_nodes WHERE graph_id = @graph_id AND kind = 'package' AND qualified_name IS NOT NULL;

-- name: ResolveExternalRefs :one
SELECT cb_reference_resolve(@graph_id, @ecosystem, @package, @version)::bigint AS resolved;

-- name: MarkExternalRefs :one
SELECT cb_reference_mark(@ecosystem, @package, @version, @attempted)::bigint AS marked;

-- name: TouchReferenceUsers :one
SELECT cb_reference_touch(@graph_id)::bigint AS touched;

-- name: ReferenceRequests :many
SELECT ecosystem, package, version, dirs FROM reference_requests WHERE ecosystem = @ecosystem ORDER BY requested_at LIMIT 50;

-- name: DeleteReferenceRequest :exec
DELETE FROM reference_requests WHERE ecosystem = @ecosystem AND package = @package AND version = @version;

-- name: ResolveExternalRefsMap :one
SELECT cb_reference_resolve_map(@graph_id, @ecosystem, @package, @version, @targets::text[], @nodes::uuid[])::bigint AS resolved;

-- The names a tier graph's nodes answer to, for resolving uses by path:
-- qualified names, and the re-exports its module files list.
-- name: ReferenceGraphIndex :many
SELECT id, key, kind, coalesce(qualified_name, '')::text AS qualified_name, coalesce(attrs->'reexports', 'null'::jsonb) AS reexports,
       coalesce(attrs->>'path', '')::text AS path
FROM code_nodes WHERE graph_id = @graph_id;
