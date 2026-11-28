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
SELECT g.id, coalesce(g.head_commit, '')::text AS head_commit
FROM code_graphs g JOIN code_repos r ON r.id = g.repo_id
WHERE r.scope_id = @scope_id AND r.name = @repo AND g.ref = @ref;

-- name: ReferenceGraphPackages :many
SELECT qualified_name::text FROM code_nodes WHERE graph_id = @graph_id AND kind = 'package' AND qualified_name IS NOT NULL;

-- name: ResolveExternalRefs :one
SELECT cb_reference_resolve(@graph_id, @ecosystem, @package, @version)::bigint AS resolved;

-- name: MarkExternalRefs :one
SELECT cb_reference_mark(@ecosystem, @package, @version, @attempted)::bigint AS marked;
