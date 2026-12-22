-- A branch's text, for code search across repos (migration 00062).

-- name: BeginCodeText :exec
SELECT cb_code_text_begin(@repo_id::uuid, @ref::text, @commit::text);

-- name: AddCodeText :one
SELECT cb_code_text_add(@repo_id::uuid, @ref::text, @paths::text[], @contents::text[])::integer AS added;

-- name: DropCodeText :exec
SELECT cb_code_text_drop(@repo_id::uuid, @ref::text);

-- name: CodeTextRefs :many
SELECT repo_id::uuid, ref::text, commit::text FROM cb_code_text_refs(@repos::uuid[], @refs::text[]);

-- name: SearchCodeText :many
SELECT ord::integer, repo_id::uuid, ref::text, commit::text, file_path::text, content::text
FROM cb_code_text_search(@repos::uuid[], @refs::text[], @pattern::text, @is_regex::boolean, @case_sensitive::boolean,
    @path_prefix::text, @max_files::integer);
