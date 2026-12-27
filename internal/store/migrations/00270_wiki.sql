-- +goose Up
-- The wiki (docs/design/everyday.md, D8): a git repo of Markdown files
-- beside the repo's own, <repo>.wiki in the same gitdb org, made on the
-- first edit. Its readers and writers are the repo's: gitdb asks about it
-- by its own id, which authz maps to the repo's (hagane_wiki_parent).

ALTER TABLE repos ADD COLUMN wiki_enabled boolean NOT NULL DEFAULT true;
ALTER TABLE repos ADD COLUMN wiki_gitdb_id bigint;
CREATE UNIQUE INDEX repos_wiki_gitdb_id ON repos (wiki_gitdb_id) WHERE wiki_gitdb_id IS NOT NULL;
-- <repo>.wiki is the wiki's name: no repo takes one. NOT VALID: a repo
-- named so already keeps its name, and has no wiki.
ALTER TABLE repos ADD CONSTRAINT repos_name_wiki CHECK (lower(name) !~ '\.wiki$') NOT VALID;

-- +goose StatementBegin
-- The gitdb id of the repo whose wiki is gitdb repo grid, or NULL: a
-- disabled wiki is no repo's, so nobody reads or writes it over git.
CREATE FUNCTION hagane_wiki_parent(grid bigint) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.gitdb_id FROM repos r WHERE r.wiki_gitdb_id = grid AND r.wiki_enabled AND r.deleted_at IS NULL
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Records the wiki gitdb made for repo, beside the request that asked for
-- it: gitdb has made it whether or not the request's transaction commits.
-- The first one recorded stays.
CREATE FUNCTION hagane_wiki_created(repo uuid, grid bigint) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE repos SET wiki_gitdb_id = coalesce(wiki_gitdb_id, grid) WHERE id = repo RETURNING wiki_gitdb_id
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_wiki_parent(bigint), hagane_wiki_created(uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_wiki_parent(bigint), hagane_wiki_created(uuid, bigint) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_wiki_created(uuid, bigint);
DROP FUNCTION hagane_wiki_parent(bigint);
ALTER TABLE repos DROP CONSTRAINT repos_name_wiki;
DROP INDEX repos_wiki_gitdb_id;
ALTER TABLE repos DROP COLUMN wiki_gitdb_id;
ALTER TABLE repos DROP COLUMN wiki_enabled;
