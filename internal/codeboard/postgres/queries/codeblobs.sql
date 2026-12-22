-- Stored source (migration 00023). App role under RLS unless noted.

-- name: PresentCodeBlobs :many
SELECT sha256 FROM code_blobs WHERE repo_id = @repo_id AND sha256 = ANY(@hashes::bytea[]);

-- name: InsertCodeBlob :execrows
INSERT INTO code_blobs (repo_id, org_id, sha256, content, created_by)
VALUES (@repo_id, @org_id, sha256(@content::bytea), @content::bytea, @created_by)
ON CONFLICT (repo_id, sha256) DO NOTHING;

-- name: GetCodeBlob :one
SELECT content FROM code_blobs WHERE repo_id = @repo_id AND sha256 = @sha256;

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
