-- name: WikiParent :one
SELECT coalesce(hagane_wiki_parent(sqlc.arg(grid)::bigint), 0)::bigint AS parent;

-- name: RepoWiki :one
SELECT wiki_enabled, coalesce(wiki_gitdb_id, 0)::bigint AS wiki_gitdb_id FROM repos WHERE id = sqlc.arg(id);

-- name: SetRepoWikiGitdbID :execrows
UPDATE repos SET wiki_gitdb_id = sqlc.arg(gitdb_id)::bigint WHERE id = sqlc.arg(id) AND wiki_gitdb_id IS NULL;

-- name: SetRepoWikiEnabled :exec
UPDATE repos SET wiki_enabled = sqlc.arg(enabled) WHERE id = sqlc.arg(id);
