-- Source storage settings (migration 00022). Every statement runs as the
-- app role under RLS, or as the operator.

-- A scope and its ancestors, nearest first, with any explicit settings.
-- name: SourceSettingsChain :many
SELECT c.ancestor_id::uuid AS scope_id, s.path, s.depth, ss.mode, ss.ceiling
FROM scope_closure c
JOIN scopes s ON s.id = c.ancestor_id
LEFT JOIN scope_source_settings ss ON ss.scope_id = c.ancestor_id
WHERE c.descendant_id = @scope_id
ORDER BY c.distance;

-- The caller's rank on a scope: 1-3 for a role, 0 for inherited reading.
-- name: ScopeRankOf :one
SELECT coalesce(max(rank), -1)::integer AS rank FROM scope_access
WHERE principal_id = cb_principal() AND scope_id = @scope_id;

-- name: UpsertSourceMode :exec
INSERT INTO scope_source_settings (scope_id, org_id, mode, updated_by)
VALUES (@scope_id, @org_id, sqlc.narg('mode'), sqlc.narg('updated_by'))
ON CONFLICT (scope_id) DO UPDATE SET mode = EXCLUDED.mode, updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: UpsertSourceCeiling :exec
INSERT INTO scope_source_settings (scope_id, org_id, ceiling, updated_by)
VALUES (@scope_id, @org_id, sqlc.narg('ceiling'), sqlc.narg('updated_by'))
ON CONFLICT (scope_id) DO UPDATE SET ceiling = EXCLUDED.ceiling, updated_by = EXCLUDED.updated_by, updated_at = now();

-- Clearing a field deletes the row when that field is all it holds (a
-- row must hold a mode or a ceiling), else clears the field.
-- name: DeleteSourceModeOnly :exec
DELETE FROM scope_source_settings WHERE scope_id = @scope_id AND ceiling IS NULL;

-- name: DeleteSourceCeilingOnly :exec
DELETE FROM scope_source_settings WHERE scope_id = @scope_id AND mode IS NULL;

-- name: ClearSourceMode :exec
UPDATE scope_source_settings SET mode = NULL, updated_by = sqlc.narg('updated_by'), updated_at = now()
WHERE scope_id = @scope_id AND ceiling IS NOT NULL;

-- name: ClearSourceCeiling :exec
UPDATE scope_source_settings SET ceiling = NULL, updated_by = sqlc.narg('updated_by'), updated_at = now()
WHERE scope_id = @scope_id AND mode IS NOT NULL;
