-- Stored source (migration 00023). App role under RLS unless noted.

-- name: PresentCodeBlobs :many
SELECT sha256 FROM code_blobs WHERE scope_id = @scope_id AND sha256 = ANY(@hashes::bytea[]);

-- name: InsertCodeBlob :execrows
INSERT INTO code_blobs (scope_id, org_id, sha256, content, created_by)
VALUES (@scope_id, @org_id, sha256(@content::bytea), @content::bytea, @created_by)
ON CONFLICT (scope_id, sha256) DO NOTHING;

-- name: GetCodeBlob :one
SELECT content FROM code_blobs WHERE scope_id = @scope_id AND sha256 = @sha256;

-- name: PurgeScopeBlobs :one
SELECT cb_purge_scope_blobs(@changed::uuid, @dep_default::text, @dep_max::text)::bigint AS purged;

-- Operator: blobs of scopes below full, under changed (or everywhere).
-- name: DeleteBlobsBelowFull :execrows
DELETE FROM code_blobs b
WHERE (sqlc.narg('changed')::uuid IS NULL
       OR b.scope_id IN (SELECT c.descendant_id FROM scope_closure c WHERE c.ancestor_id = sqlc.narg('changed')::uuid))
  AND cb_source_mode(b.scope_id, @dep_default::text, @dep_max::text) <> 'full';

-- name: SourceModeSQL :one
SELECT cb_source_mode(@target::uuid, @dep_default::text, @dep_max::text)::text AS mode;

-- name: GCCodeBlobs :one
SELECT cb_gc_code_blobs(make_interval(secs => @grace_seconds::float8), @max_rows::integer)::bigint AS deleted;

-- The stored content a graph's file node names (attrs.blob), if any.
-- name: FileBlobOf :one
SELECT coalesce(attrs->>'blob', '')::text AS blob FROM code_nodes
WHERE graph_id = @graph_id AND kind = 'file' AND file_path = @file_path
ORDER BY key LIMIT 1;

-- Section nodes of a graph with a given title, for doc_section by title.
-- name: SectionsByTitle :many
SELECT key FROM code_nodes WHERE graph_id = @graph_id AND kind = 'section' AND lower(name) = lower(@title::text)
ORDER BY key LIMIT 11;

-- graph_grep (migration 00024): the graph's stored files whose text matches.
-- name: GrepGraphSource :many
SELECT file_path::text, content::text FROM cb_grep_graph_source(@graph_id::uuid, @pattern::text, @is_regex::boolean,
    @case_sensitive::boolean, @path_prefix::text, @max_files::integer);
