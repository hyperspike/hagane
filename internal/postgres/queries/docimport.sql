-- Decision record imports (migration 00038). App role under RLS unless
-- noted.

-- name: DocImportsEnabled :one
SELECT EXISTS (SELECT 1 FROM scope_doc_imports WHERE scope_id = @scope_id)::boolean AS enabled;

-- name: EnableDocImports :exec
INSERT INTO scope_doc_imports (scope_id, org_id, enabled_by)
VALUES (@scope_id, @org_id, sqlc.narg('enabled_by')::uuid)
ON CONFLICT (scope_id) DO NOTHING;

-- name: DisableDocImports :execrows
DELETE FROM scope_doc_imports WHERE scope_id = @scope_id;

-- name: DisableDocImportsBelowFullAs :one
SELECT cb_disable_doc_imports_below_full(@changed::uuid, @dep_default::text, @dep_max::text)::bigint AS disabled;

-- Operator: switches of scopes below full, under changed (or everywhere).
-- name: DisableDocImportsBelowFull :execrows
DELETE FROM scope_doc_imports d
WHERE (sqlc.narg('changed')::uuid IS NULL
       OR d.scope_id IN (SELECT c.descendant_id FROM scope_closure c WHERE c.ancestor_id = sqlc.narg('changed')::uuid))
  AND cb_source_mode(d.scope_id, @dep_default::text, @dep_max::text) <> 'full';

-- name: ListDocLinks :many
SELECT l.path, l.memory_id, l.blob, l.commit, l.pending_superseded_by
FROM memory_doc_links l WHERE l.repo_id = @repo_id
ORDER BY l.path;

-- Serializes imports of one document (and the path it was renamed from),
-- so two clients syncing at once cannot import it twice.
-- name: LockDocPath :exec
SELECT pg_advisory_xact_lock(hashtextextended(concat('cb_doc_link|', sqlc.arg(repo_id)::uuid, '|', sqlc.arg(path)::text), 0));

-- name: GetDocLink :one
SELECT * FROM memory_doc_links WHERE repo_id = @repo_id AND path = @path FOR UPDATE;

-- name: GetDocLinkByMemory :one
SELECT l.*, r.name AS repo_name FROM memory_doc_links l JOIN code_repos r ON r.id = l.repo_id
WHERE l.memory_id = @memory_id;

-- name: InsertDocLink :exec
INSERT INTO memory_doc_links (org_id, scope_id, repo_id, path, memory_id, blob, commit, updated_by)
VALUES (@org_id, @scope_id, @repo_id, @path, @memory_id, @blob, @commit, @updated_by);

-- name: UpdateDocLink :exec
UPDATE memory_doc_links
SET path = @new_path, blob = @blob, commit = @commit, updated_by = @updated_by, updated_at = now()
WHERE repo_id = @repo_id AND path = @path;

-- name: SetDocLinkPendingSupersede :exec
UPDATE memory_doc_links
SET pending_superseded_by = sqlc.narg('pending_superseded_by'), updated_by = @updated_by, updated_at = now()
WHERE memory_id = @memory_id;

-- name: DeleteDocLink :execrows
DELETE FROM memory_doc_links WHERE repo_id = @repo_id AND path = @path;

-- Pending supersessions in a scope, for the review queue.
-- name: PendingDocSupersessions :many
SELECT l.memory_id, l.pending_superseded_by::uuid AS superseded_by, l.path, r.name AS repo_name,
       old.title AS title, repl.title AS replacement_title
FROM memory_doc_links l
JOIN code_repos r ON r.id = l.repo_id
JOIN memories m ON m.id = l.memory_id
JOIN memory_revisions old ON old.memory_id = m.id AND old.revision = m.current_revision
JOIN memories rm ON rm.id = l.pending_superseded_by
JOIN memory_revisions repl ON repl.memory_id = rm.id AND repl.revision = rm.current_revision
WHERE l.scope_id = @scope_id AND l.pending_superseded_by IS NOT NULL AND m.status = 'active'
ORDER BY l.path
LIMIT @max_rows;

-- Memory ids in a scope imported from a document, for the review
-- queue's filter.
-- name: ImportedMemoryIDs :many
SELECT memory_id FROM memory_doc_links WHERE scope_id = @scope_id;
