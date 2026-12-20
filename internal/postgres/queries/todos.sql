-- Todos (migration 00057, docs/decisions/todos.md). RLS limits every
-- query to scopes the caller can read; the policies and todos_guard decide
-- who may change what.

-- name: InsertTodo :one
INSERT INTO todos (org_id, scope_id, title, body, created_by, created_agent, source_kind, source_key, repo, ref,
                   found_commit, evidence, attribution)
VALUES (@org_id, @scope_id, @title, @body, @created_by, sqlc.narg('created_agent'), sqlc.narg('source_kind'),
        sqlc.narg('source_key'), sqlc.narg('repo'), sqlc.narg('ref'), sqlc.narg('found_commit'), @evidence, @attribution)
ON CONFLICT (scope_id, repo, source_kind, source_key) WHERE source_key IS NOT NULL DO NOTHING
RETURNING *;

-- name: GetTodo :one
SELECT * FROM todos WHERE id = @id;

-- name: GetTodoForUpdate :one
SELECT * FROM todos WHERE id = @id FOR UPDATE;

-- name: TodoBySource :one
SELECT * FROM todos
WHERE scope_id = @scope_id AND repo = @repo AND source_kind = @source_kind AND source_key = @source_key;

-- name: ListTodos :many
-- Status '' means open and claimed; 'all' means every status.
SELECT * FROM todos
WHERE scope_id = @scope_id
  AND CASE @status::text WHEN '' THEN status <> 'done' WHEN 'all' THEN true ELSE status = @status::text END
  AND (NOT @mine::boolean OR claimed_by = @principal_id)
  AND (@source_kind::text = '' OR source_kind = @source_kind::text)
ORDER BY (status = 'done'), created_at, id
LIMIT @max_rows;

-- name: UpdateTodo :one
-- Writes every changeable column; the caller has read the row FOR UPDATE
-- and checked its revision.
UPDATE todos SET
    title = @title, body = @body, status = @status, revision = revision + 1,
    claimed_by = sqlc.narg('claimed_by'), claimed_agent = sqlc.narg('claimed_agent'), claimed_at = sqlc.narg('claimed_at'),
    completed_by = sqlc.narg('completed_by'), completed_at = sqlc.narg('completed_at'), resolution = @resolution,
    ref = sqlc.narg('ref'), found_commit = sqlc.narg('found_commit'), evidence = @evidence
WHERE id = @id AND revision = @revision
RETURNING *;

-- name: TodoPeople :many
-- Names for the principals and agents todos mention, as RLS lets the
-- caller see them.
SELECT p.id, p.display_name, coalesce(om.handle, '')::text AS handle
FROM principals p LEFT JOIN org_members om ON om.principal_id = p.id AND om.org_id = @org_id
WHERE p.id = ANY(@ids::uuid[]);

-- name: TodoAgents :many
SELECT a.id, a.principal_id, a.name, a.serial FROM agents a WHERE a.id = ANY(@ids::uuid[]);

-- name: ClaimedTodosCiting :many
-- Claimed todos that cite a problem in a repository branch's graph: the
-- ones whose claimant a sync of that branch may have to tell.
SELECT * FROM todos
WHERE scope_id = @scope_id AND repo = @repo AND coalesce(ref, '') = @ref::text AND status = 'claimed'
ORDER BY created_at, id
LIMIT 200;
